// Package push — Web Push (PWA) untuk notifikasi ke perangkat guru/owner:
// subscribe/unsubscribe perangkat, VAPID key persisten (app_settings),
// dan pengiriman notifikasi (dipanggil modul lain saat ada event:
// ujian dipublish, nilai dirilis, skor kecurangan, dsb).
package push

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpmw"
	"flowcbt/backend/internal/httpx"

	"github.com/SherClockHolmes/webpush-go"
	"github.com/go-chi/chi/v5"
)

type Module struct{ a *app.App }

func Init(a *app.App) *Module { return &Module{a: a} }

func (m *Module) Routes(r chi.Router) {
	r.Route("/push", func(r chi.Router) {
		r.Use(httpmw.RequireAuth(m.a.Cfg.JWTSecret, "owner", "teacher", "superadmin"))
		r.Get("/vapid-key", m.vapidKey)
		r.Post("/subscribe", m.subscribe)
		r.Post("/unsubscribe", m.unsubscribe)
	})
}

// vapidKeys mengambil atau membuat pasangan VAPID (persist di app_settings).
func (m *Module) vapidKeys(ctx context.Context) (string, string, error) {
	var raw *string
	if err := m.a.DB.Admin.QueryRow(ctx, `SELECT value FROM app_settings WHERE key='vapid_keys'`).Scan(&raw); err == nil && raw != nil {
		var k struct{ Public, Private string }
		if json.Unmarshal([]byte(*raw), &k) == nil && k.Public != "" && k.Private != "" {
			return k.Public, k.Private, nil
		}
	}
	pub, priv, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return "", "", err
	}
	b, _ := json.Marshal(map[string]string{"public": pub, "private": priv})
	if _, err := m.a.DB.Admin.Exec(ctx, `
		INSERT INTO app_settings(key, value) VALUES ('vapid_keys', $1)
		ON CONFLICT (key) DO NOTHING`, string(b)); err != nil {
		return "", "", err
	}
	// bila race (sudah ada), baca lagi
	var v string
	if err := m.a.DB.Admin.QueryRow(ctx, `SELECT value FROM app_settings WHERE key='vapid_keys'`).Scan(&v); err == nil {
		var k struct{ Public, Private string }
		if json.Unmarshal([]byte(v), &k) == nil && k.Public != "" {
			return k.Public, k.Private, nil
		}
	}
	return pub, priv, nil
}

func (m *Module) vapidKey(w http.ResponseWriter, r *http.Request) {
	pub, _, err := m.vapidKeys(r.Context())
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"public_key": pub})
}

type subscribeReq struct {
	Endpoint string `json:"endpoint" validate:"required,url"`
	Keys     struct {
		P256dh string `json:"p256dh" validate:"required"`
		Auth   string `json:"auth" validate:"required"`
	} `json:"keys" validate:"required"`
	UA string `json:"ua"`
}

func (m *Module) subscribe(w http.ResponseWriter, r *http.Request) {
	if !m.a.RL.Allow("push:sub:"+httpx.ClientIP(r), 10) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	var req subscribeReq
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if err := m.a.V.Struct(req); err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Data subscription tidak lengkap"))
		return
	}
	uid := ctxinfo.UserID(r.Context())
	_, err := m.a.DB.Admin.Exec(r.Context(), `
		INSERT INTO push_subscriptions(user_id, endpoint, p256dh, auth, ua)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (endpoint) DO UPDATE SET user_id=$1, p256dh=$3, auth=$4, ua=$5, last_used_at=now()`,
		uid, req.Endpoint, req.Keys.P256dh, req.Keys.Auth, req.UA)
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]string{"message": "Notifikasi push aktif untuk perangkat ini"})
}

func (m *Module) unsubscribe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Endpoint string `json:"endpoint" validate:"required"`
	}
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	_, _ = m.a.DB.Admin.Exec(r.Context(),
		`DELETE FROM push_subscriptions WHERE endpoint=$1 AND user_id=$2`, req.Endpoint, ctxinfo.UserID(r.Context()))
	httpx.OK(w, map[string]string{"message": "Notifikasi push dimatikan untuk perangkat ini"})
}

// NotifyUser mengirim Web Push ke semua perangkat user. Subscription yang
// sudah tidak valid (404/410) dihapus agar tidak menumpuk.
func (m *Module) NotifyUser(ctx context.Context, userID, title, body, link string) {
	if userID == "" {
		return
	}
	m.notify(ctx, `SELECT endpoint, p256dh, auth FROM push_subscriptions WHERE user_id=$1`, []any{userID}, title, body, link)
}

// NotifyTenantStaff mengirim ke semua akun staf (owner/teacher) satu tenant.
func (m *Module) NotifyTenantStaff(ctx context.Context, tenantID, title, body, link string) {
	if tenantID == "" {
		return
	}
	m.notify(ctx, `SELECT ps.endpoint, ps.p256dh, ps.auth FROM push_subscriptions ps
		JOIN users u ON u.id = ps.user_id
		WHERE u.tenant_id=$1 AND u.role IN ('owner','teacher')`, []any{tenantID}, title, body, link)
}

func (m *Module) notify(ctx context.Context, query string, args []any, title, body, link string) {
	pub, priv, err := m.vapidKeys(ctx)
	if err != nil {
		return
	}
	if link != "" && !strings.HasPrefix(link, "http") {
		link = strings.TrimRight(m.a.Cfg.PublicBaseURL, "/") + link
	}
	payload, _ := json.Marshal(map[string]string{
		"title": title, "body": body, "url": link, "tag": "flowcbt",
	})
	rows, err := m.a.DB.Admin.Query(ctx, query, args...)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var endpoint, p256dh, auth string
		if err := rows.Scan(&endpoint, &p256dh, &auth); err != nil {
			continue
		}
		sub := &webpush.Subscription{
			Endpoint: endpoint,
			Keys:     webpush.Keys{P256dh: p256dh, Auth: auth},
		}
		resp, err := webpush.SendNotification(payload, sub, &webpush.Options{
			VAPIDPublicKey:  pub,
			VAPIDPrivateKey: priv,
			TTL:             3600,
			Urgency:         webpush.UrgencyNormal,
		})
		if err != nil {
			continue
		}
		if resp != nil {
			if resp.StatusCode == 404 || resp.StatusCode == 410 {
				_, _ = m.a.DB.Admin.Exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint=$1`, endpoint)
			}
			resp.Body.Close()
		}
	}
}
