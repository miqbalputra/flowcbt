// Package telemetry — event produk/performa tanpa PII (EF-07).
// Identitas pengguna disamarkan dengan HMAC server; props dibatasi allowlist
// dan ukuran kecil; retensi 90 hari dibersihkan worker.
package telemetry

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpmw"
	"flowcbt/backend/internal/httpx"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

type Module struct{ a *app.App }

func Init(a *app.App) *Module { return &Module{a: a} }

func (m *Module) Routes(r chi.Router) {
	r.Route("/telemetry", func(r chi.Router) {
		r.Use(httpmw.RequireAuth(m.a.Cfg.JWTSecret, "owner", "teacher", "superadmin", "student"))
		r.Post("/events", m.ingest)
		r.Group(func(r chi.Router) {
			r.Use(httpmw.RequireRole("owner", "teacher", "superadmin"))
			r.Get("/summary", m.summary)
		})
	})
}

const (
	maxEventsPerRequest = 50
	maxPropsJSON        = 2 << 10
)

var allowedEvents = map[string]bool{
	"funnel.dashboard_view":           true,
	"funnel.student_import_started":   true,
	"funnel.student_import_completed": true,
	"funnel.question_set_created":     true,
	"funnel.exam_published":           true,
	"funnel.student_exam_started":     true,
	"funnel.answer_saved_ack":         true,
	"funnel.submit_completed":         true,
	"funnel.score_released_view":      true,
	"web_vital.lcp":                   true,
	"web_vital.inp":                   true,
	"web_vital.cls":                   true,
	"sync.batch_sent":                 true,
	"sync.retry":                      true,
	"sync.dead_letter":                true,
}

var allowedPropKeys = map[string]bool{
	"action": true, "step": true, "page": true, "code": true, "count": true,
	"queue_size": true, "retry_count": true, "dead_letter_count": true,
	"source": true, "kind": true, "metric": true, "value": true,
	"rating": true, "variant": true, "device_class": true,
}

var (
	pageKeyRe   = regexp.MustCompile(`^[a-zA-Z0-9_:/.-]{1,80}$`)
	errorCodeRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{0,64}$`)
	deviceClass = map[string]bool{"mobile": true, "tablet": true, "desktop": true, "unknown": true}
)

type eventInput struct {
	Event       string          `json:"event"`
	Outcome     string          `json:"outcome"`
	ErrorCode   string          `json:"error_code"`
	DurationMS  *int            `json:"duration_ms"`
	DeviceClass string          `json:"device_class"`
	Props       json.RawMessage `json:"props"`
}

type ingestReq struct {
	Events []eventInput `json:"events"`
}

// sanitizeProps hanya menerima objek datar dengan key allowlist dan nilai
// primitif pendek. Key sensitif (nama, jawaban, token, dsb.) tidak mungkin
// lolos karena allowlist tertutup.
func sanitizeProps(raw json.RawMessage) map[string]any {
	out := map[string]any{}
	if len(raw) == 0 || string(raw) == "null" {
		return out
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var input map[string]any
	if err := dec.Decode(&input); err != nil {
		return out
	}
	for key, value := range input {
		if !allowedPropKeys[key] {
			continue
		}
		switch v := value.(type) {
		case bool:
			out[key] = v
		case string:
			text := strings.TrimSpace(v)
			if key == "page" {
				if !pageKeyRe.MatchString(text) {
					continue
				}
			}
			if len([]rune(text)) > 80 {
				text = string([]rune(text)[:80])
			}
			out[key] = text
		case json.Number:
			if f, err := v.Float64(); err == nil && f == f { // tolak NaN
				out[key] = f
			}
		}
	}
	return out
}

func validEvent(ev eventInput) bool {
	if !allowedEvents[ev.Event] {
		return false
	}
	if ev.Outcome != "" && ev.Outcome != "ok" && ev.Outcome != "error" && ev.Outcome != "cancelled" {
		return false
	}
	if !errorCodeRe.MatchString(ev.ErrorCode) {
		return false
	}
	if ev.DurationMS != nil && (*ev.DurationMS < 0 || *ev.DurationMS > 86_400_000) {
		return false
	}
	if ev.DeviceClass != "" && !deviceClass[ev.DeviceClass] {
		return false
	}
	return true
}

func pseudonym(secret, tenantID, actorID, actorKind string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(tenantID + ":" + actorKind + ":" + actorID))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

func (m *Module) ingest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	claims := ctxinfo.Claims(ctx)
	if claims == nil || strings.TrimSpace(claims.TenantID) == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "NO_TENANT", "Akun tanpa tenant"))
		return
	}
	var req ingestReq
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, err)
		return
	}
	if len(req.Events) == 0 || len(req.Events) > maxEventsPerRequest {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Jumlah event tidak valid"))
		return
	}
	actorKind := "staff"
	if claims.Typ == "student" || claims.Role == "student" {
		actorKind = "student"
	}
	pseudo := pseudonym(m.a.Cfg.JWTSecret, claims.TenantID, claims.UserID, actorKind)
	agent := strings.ToLower(r.Header.Get("User-Agent"))
	fallbackDevice := "unknown"
	if strings.Contains(agent, "mobile") {
		fallbackDevice = "mobile"
	} else if strings.Contains(agent, "tablet") {
		fallbackDevice = "tablet"
	} else if agent != "" {
		fallbackDevice = "desktop"
	}

	accepted := 0
	err := m.a.DB.WithTenant(ctx, claims.TenantID, func(tx pgx.Tx) error {
		for _, ev := range req.Events {
			if !validEvent(ev) {
				continue
			}
			outcome := ev.Outcome
			if outcome == "" {
				outcome = "ok"
			}
			class := ev.DeviceClass
			if class == "" {
				class = fallbackDevice
			}
			props, _ := json.Marshal(sanitizeProps(ev.Props))
			if len(props) > maxPropsJSON {
				props = []byte("{}")
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO telemetry_events(tenant_id, actor_kind, pseudonymous_id, event, outcome,
				  error_code, duration_ms, device_class, props)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
				claims.TenantID, actorKind, pseudo, ev.Event, outcome,
				ev.ErrorCode, ev.DurationMS, class, props); err != nil {
				return err
			}
			accepted++
		}
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"data": map[string]any{"accepted": accepted, "received": len(req.Events)}})
}

func (m *Module) summary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenantID := ctxinfo.TenantID(ctx)
	if tenantID == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "NO_TENANT", "Akun tanpa tenant"))
		return
	}
	type funnelRow struct {
		Event   string `json:"event"`
		Outcome string `json:"outcome"`
		Count   int64  `json:"count"`
	}
	type vitalsRow struct {
		Event string   `json:"event"`
		P75   *float64 `json:"p75"`
		Count int64    `json:"count"`
	}
	funnel := []funnelRow{}
	vitals := []vitalsRow{}
	err := m.a.DB.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT event, outcome, COUNT(1)::bigint
			FROM telemetry_events
			WHERE created_at >= now() - interval '30 days'
			GROUP BY event, outcome
			ORDER BY event, outcome`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var row funnelRow
			if err := rows.Scan(&row.Event, &row.Outcome, &row.Count); err != nil {
				rows.Close()
				return err
			}
			funnel = append(funnel, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		vrows, err := tx.Query(ctx, `
			SELECT event,
			       percentile_cont(0.75) WITHIN GROUP (
			         ORDER BY CASE WHEN event='web_vital.cls'
			                       THEN (props->>'value')::float8
			                       ELSE duration_ms END
			       )::float8,
			       COUNT(1)::bigint
			FROM telemetry_events
			WHERE created_at >= now() - interval '30 days'
			  AND event LIKE 'web_vital.%'
			  AND ((event='web_vital.cls' AND props ? 'value') OR duration_ms IS NOT NULL)
			GROUP BY event ORDER BY event`)
		if err != nil {
			return err
		}
		defer vrows.Close()
		for vrows.Next() {
			var row vitalsRow
			var p75 *float64
			if err := vrows.Scan(&row.Event, &p75, &row.Count); err != nil {
				return err
			}
			row.P75 = p75
			vitals = append(vitals, row)
		}
		return vrows.Err()
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"data": map[string]any{
		"window_days": 30, "funnel": funnel, "web_vitals": vitals,
		"generated_at": time.Now().UTC(),
	}})
}

// ErrDisabled dapat dipakai test/klien bila telemetri dimatikan.
var ErrDisabled = errors.New("telemetri dinonaktifkan")
