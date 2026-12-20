// Package search — pencarian global lintas entitas (bank soal, ujian, siswa,
// kelas) untuk command palette frontend (Ctrl+K). Semua query lewat pool
// RLS (WithTenant) sehingga isolasi tenant tetap terjaga (AC-9).
package search

import (
	"net/http"
	"strings"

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
	r.Route("/search", func(r chi.Router) {
		r.Use(httpmw.RequireAuth(m.a.Cfg.JWTSecret, "owner", "teacher", "superadmin"))
		r.Get("/", m.query)
	})
}

type hit struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Sub   string `json:"sub"`
	To    string `json:"to"`
}

type group struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Items []hit  `json:"items"`
}

func (m *Module) query(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	groups := []group{
		{Key: "exams", Label: "Ujian", Items: []hit{}},
		{Key: "qsets", Label: "Bank soal", Items: []hit{}},
		{Key: "students", Label: "Siswa", Items: []hit{}},
		{Key: "classes", Label: "Kelas", Items: []hit{}},
	}
	if len([]rune(q)) < 2 {
		httpx.OK(w, map[string]any{"q": q, "groups": groups})
		return
	}
	// RL cukup longgar untuk monitoring banyak guru (butuh auth token —
	// bukan endpoint publik, jadi brute-force tidak relevan di sini).
	if !m.a.RL.Allow("search:"+httpx.ClientIP(r), 120) {
		httpx.Error(w, httpx.ErrRateLimited)
		return
	}
	tenantID := ctxinfo.TenantID(r.Context())
	like := "%" + strings.ToLower(q) + "%"
	err := m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		// ujian: nama / kode ujian / token
		rows, err := tx.Query(r.Context(), `
			SELECT id, name, exam_code, status FROM exams
			WHERE lower(name) LIKE $1 OR lower(exam_code) LIKE $1 OR lower(token) LIKE $1
			ORDER BY updated_at DESC LIMIT 6`, like)
		if err != nil {
			return err
		}
		for rows.Next() {
			var h hit
			var code, status string
			var id string
			if err := rows.Scan(&id, &h.Title, &code, &status); err != nil {
				return err
			}
			h.ID, h.Sub, h.To = id, code+" · "+status, "/exams/"+id
			groups[0].Items = append(groups[0].Items, h)
		}
		rows.Close()
		// bank soal: judul / mapel / kode paket
		rows, err = tx.Query(r.Context(), `
			SELECT id, title, subject_name, exam_code FROM question_sets
			WHERE lower(title) LIKE $1 OR lower(subject_name) LIKE $1 OR lower(exam_code) LIKE $1
			ORDER BY updated_at DESC LIMIT 6`, like)
		if err != nil {
			return err
		}
		for rows.Next() {
			var h hit
			var subject, code, id string
			if err := rows.Scan(&id, &h.Title, &subject, &code); err != nil {
				return err
			}
			h.ID, h.Sub, h.To = id, subject+" · "+code, "/question-sets/"+id+"/edit"
			groups[1].Items = append(groups[1].Items, h)
		}
		rows.Close()
		// siswa: nama / NIS / kode siswa
		rows, err = tx.Query(r.Context(), `
			SELECT id, name, COALESCE(nis,''), student_code FROM students
			WHERE lower(name) LIKE $1 OR lower(COALESCE(nis,'')) LIKE $1 OR lower(student_code) LIKE $1
			ORDER BY name LIMIT 8`, like)
		if err != nil {
			return err
		}
		for rows.Next() {
			var h hit
			var nis, code, id string
			if err := rows.Scan(&id, &h.Title, &nis, &code); err != nil {
				return err
			}
			sub := code
			if nis != "" {
				sub += " · NIS " + nis
			}
			h.ID, h.Sub, h.To = id, sub, "/students/"+id
			groups[2].Items = append(groups[2].Items, h)
		}
		rows.Close()
		// kelas: nama
		rows, err = tx.Query(r.Context(), `
			SELECT id, name, academic_year FROM classes
			WHERE lower(name) LIKE $1 ORDER BY name LIMIT 5`, like)
		if err != nil {
			return err
		}
		for rows.Next() {
			var h hit
			var ay, id string
			if err := rows.Scan(&id, &h.Title, &ay); err != nil {
				return err
			}
			h.ID, h.Sub, h.To = id, ay, "/classes"
			groups[3].Items = append(groups[3].Items, h)
		}
		rows.Close()
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.OK(w, map[string]any{"q": q, "groups": groups})
}
