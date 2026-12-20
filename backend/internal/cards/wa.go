package cards

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// Kirim kartu ujian otomatis via WhatsApp Cloud API (Meta).
// Konfigurasi via env server (dibaca tiap request agar mudah di-rotate):
//   WA_CLOUD_TOKEN          — access token Meta (System User)
//   WA_CLOUD_PHONE_NUMBER_ID— ID nomor WhatsApp Business
//   WA_CLOUD_BASE_URL       — override base URL (default graph.facebook.com/v21.0), dipakai untuk uji.
// Bila belum di-set → 409 WA_NOT_CONFIGURED; FE jatuh kembali ke tautan wa.me manual.

const (
	waDefaultBase = "https://graph.facebook.com/v21.0"
	waHTTPTimeout = 15 * time.Second
)

func waConfigured() (token, phoneID, base string) {
	token = strings.TrimSpace(os.Getenv("WA_CLOUD_TOKEN"))
	phoneID = strings.TrimSpace(os.Getenv("WA_CLOUD_PHONE_NUMBER_ID"))
	base = strings.TrimSpace(os.Getenv("WA_CLOUD_BASE_URL"))
	if base == "" {
		base = waDefaultBase
	}
	return
}

// waNormalizePhone: "0812…"/"+62 812…"/"62812…" → "62812…" (digit saja, kode negara 62).
func waNormalizePhone(p string) string {
	d := make([]byte, 0, len(p))
	for i := 0; i < len(p); i++ {
		if p[i] >= '0' && p[i] <= '9' {
			d = append(d, p[i])
		}
	}
	s := string(d)
	switch {
	case strings.HasPrefix(s, "62"):
		return s
	case strings.HasPrefix(s, "0"):
		return "62" + strings.TrimPrefix(s, "0")
	case strings.HasPrefix(s, "8"):
		return "62" + s
	}
	return s
}

// waSendText mengirim pesan teks via Graph API. base bisa di-override untuk uji.
func waSendText(ctx context.Context, base, token, phoneID, to, body string) error {
	payload := map[string]any{
		"messaging_product": "whatsapp",
		"recipient_type":    "individual",
		"to":                to,
		"type":              "text",
		"text":              map[string]any{"body": body},
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(base, "/")+"/"+phoneID+"/messages", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: waHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("WhatsApp API %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// POST /exams/{examID}/cards/send-wa — kirim teks kartu ke semua (atau sebagian) peserta.
// Body opsional: {"student_ids": ["<uuid>", ...]}.
func (m *Module) sendCardsWA(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := m.tenant(w, r)
	if !ok {
		return
	}
	examID := chi.URLParam(r, "examID")
	if !isUUID(examID) {
		httpx.Error(w, httpx.ErrNotFound)
		return
	}
	if !m.a.RL.Allow("wa:"+tenantID, 30) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	token, phoneID, base := waConfigured()
	if token == "" || phoneID == "" {
		httpx.Error(w, httpx.NewErr(http.StatusConflict, "WA_NOT_CONFIGURED",
			"WhatsApp Cloud API belum dikonfigurasi server (WA_CLOUD_TOKEN, WA_CLOUD_PHONE_NUMBER_ID). Kartu tetap bisa dibuka manual via tautan WhatsApp."))
		return
	}
	var req struct {
		StudentIDs []string `json:"student_ids"`
	}
	_ = httpx.Decode(r, &req)
	want := map[string]bool{}
	for _, id := range req.StudentIDs {
		if isUUID(id) {
			want[id] = true
		}
	}

	var meta *examMeta
	var profile *schoolProfile
	rows := []cardRow{}
	err := m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		var err error
		if meta, err = loadExam(r.Context(), tx, examID); err != nil {
			return err
		}
		if profile, err = loadSchoolProfile(r.Context(), tx, tenantID); err != nil {
			return err
		}
		if rows, err = loadParticipants(r.Context(), tx, tenantID, examID); err != nil {
			return err
		}
		return ensureNumbers(r.Context(), tx, tenantID, examID, meta, profile, rows, false)
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}

	baseURL := m.publicBaseURL()
	sent, failed := 0, 0
	errs := []string{}
	for i := range rows {
		c := &rows[i]
		if len(want) > 0 && !want[c.StudentID] {
			continue
		}
		phone := waNormalizePhone(c.Phone)
		if phone == "" || len(phone) < 9 {
			failed++
			errs = append(errs, c.Name+": nomor HP tidak ada/tidak valid")
			continue
		}
		msg := waText(meta, profile, *c, baseURL)
		if err := waSendText(r.Context(), base, token, phoneID, phone, msg); err != nil {
			failed++
			errs = append(errs, c.Name+": "+err.Error())
			continue
		}
		sent++
	}
	// audit jejak pengiriman (tanpa isi pesan — bisa memuat data pribadi)
	_, _ = m.a.DB.Admin.Exec(r.Context(), `
		INSERT INTO audit_logs(tenant_id, actor_id, actor_role, action, entity, entity_id, meta)
		VALUES ($1,$2,$3,'cards_wa_sent','exam',$4,$5)`,
		tenantID, ctxinfo.UserID(r.Context()), ctxinfo.Role(r.Context()), examID,
		map[string]any{"sent": sent, "failed": failed})
	httpx.OK(w, map[string]any{"data": map[string]any{
		"sent": sent, "failed": failed, "errors": errs,
	}})
}
