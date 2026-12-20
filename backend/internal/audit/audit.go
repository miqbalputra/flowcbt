// Package audit — viewer audit log (PRD: jejak aksi sensitif per tenant).
// GET /audit-logs (filter action/entity/q/rentang waktu + cursor keyset)
// dan GET /audit-logs/actions (daftar aksi untuk filter). RLS tenant aktif.
package audit

import (
	"encoding/base64"
	"net/http"
	"strconv"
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
	r.Route("/audit-logs", func(r chi.Router) {
		r.Use(httpmw.RequireAuth(m.a.Cfg.JWTSecret, "owner", "teacher", "superadmin"))
		r.Get("/", m.list)
		r.Get("/actions", m.actions)
	})
}

type row struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Actor     string    `json:"actor"`
	ActorRole string    `json:"actor_role"`
	Action    string    `json:"action"`
	Entity    string    `json:"entity"`
	EntityID  string    `json:"entity_id"`
	Meta      string    `json:"meta"`
}

func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	tenantID := ctxinfo.TenantID(r.Context())
	if tenantID == "" {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "NO_TENANT", "Akun tanpa tenant"))
		return
	}
	q := r.URL.Query()
	action := strings.TrimSpace(q.Get("action"))
	entity := strings.TrimSpace(q.Get("entity"))
	search := strings.TrimSpace(q.Get("q"))
	from, _ := time.Parse(time.RFC3339, q.Get("from"))
	to, _ := time.Parse(time.RFC3339, q.Get("to"))
	limit := 50
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 && v <= 100 {
		limit = v
	}
	// cursor keyset: base64("<created_at RFC3339Nano>|<id>")
	var curTime time.Time
	var curID int64
	if c := strings.TrimSpace(q.Get("cursor")); c != "" {
		if raw, err := base64.RawURLEncoding.DecodeString(c); err == nil {
			parts := strings.SplitN(string(raw), "|", 2)
			if len(parts) == 2 {
				if t, err := time.Parse(time.RFC3339Nano, parts[0]); err == nil {
					curTime = t
				}
				curID, _ = strconv.ParseInt(parts[1], 10, 64)
			}
		}
	}

	conds := []string{}
	args := []any{}
	add := func(cond string, vals ...any) {
		conds = append(conds, cond)
		args = append(args, vals...)
	}
	if action != "" {
		add("al.action = $"+itoa(len(args)+1), action)
	}
	if entity != "" {
		add("al.entity = $"+itoa(len(args)+1), entity)
	}
	if search != "" {
		add("(al.entity_id ILIKE $"+itoa(len(args)+1)+" OR al.meta::text ILIKE $"+itoa(len(args)+2)+")", "%"+search+"%", "%"+search+"%")
	}
	if !from.IsZero() {
		add("al.created_at >= $"+itoa(len(args)+1), from)
	}
	if !to.IsZero() {
		add("al.created_at <= $"+itoa(len(args)+1), to)
	}
	if !curTime.IsZero() {
		add("(al.created_at, al.id) < ($"+itoa(len(args)+1)+", $"+itoa(len(args)+2)+")", curTime, curID)
	}

	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}

	sql := `
	SELECT al.id, al.created_at, COALESCE(u.name, al.actor_role, 'sistem'), COALESCE(al.actor_role,''),
	       al.action, al.entity, al.entity_id, al.meta::text
	FROM audit_logs al LEFT JOIN users u ON u.id = al.actor_id
	` + where + `
	ORDER BY al.created_at DESC, al.id DESC
	LIMIT ` + strconv.Itoa(limit+1)

	rows := []row{}
	next := ""
	err := m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		rs, err := tx.Query(r.Context(), sql, args...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var it row
			if err := rs.Scan(&it.ID, &it.CreatedAt, &it.Actor, &it.ActorRole, &it.Action, &it.Entity, &it.EntityID, &it.Meta); err != nil {
				return err
			}
			rows = append(rows, it)
		}
		return rs.Err()
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	if len(rows) > limit {
		last := rows[limit-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(last.CreatedAt.Format(time.RFC3339Nano) + "|" + strconv.FormatInt(last.ID, 10)))
		rows = rows[:limit]
	}
	httpx.OK(w, map[string]any{"data": map[string]any{"rows": rows, "next_cursor": next}})
}

func (m *Module) actions(w http.ResponseWriter, r *http.Request) {
	tenantID := ctxinfo.TenantID(r.Context())
	var out []string
	err := m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		rs, err := tx.Query(r.Context(),
			`SELECT DISTINCT action FROM audit_logs ORDER BY action LIMIT 100`)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var a string
			if err := rs.Scan(&a); err != nil {
				return err
			}
			out = append(out, a)
		}
		return rs.Err()
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"data": map[string]any{"actions": out}})
}

func itoa(i int) string { return strconv.Itoa(i) }
