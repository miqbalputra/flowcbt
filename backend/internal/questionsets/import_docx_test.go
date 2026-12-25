package questionsets

import (
	"archive/zip"
	"bytes"
	"net/http"
	"strings"
	"testing"

	"flowcbt/backend/internal/app"
	"flowcbt/backend/internal/config"

	"github.com/go-chi/chi/v5"
)

func buildDocx(t *testing.T, bodyXML string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	doc := `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
<w:body>` + bodyXML + `</w:body></w:document>`
	if _, err := f.Write([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func wP(text string) string {
	return `<w:p><w:r><w:t xml:space="preserve">` + text + `</w:t></w:r></w:p>`
}

func TestDocxParagraphsAndRows(t *testing.T) {
	body := strings.Join([]string{
		wP("Bank Soal Matematika — Ulangan Harian"),
		wP("1. Hasil dari $2^3 + 3^2$ adalah …"),
		wP("A. 17"),
		wP("B. 18"),
		wP("C. 35"),
		wP("Kunci: A"),
		wP("Pembahasan: $2^3=8$, $3^2=9$, hasil 17."),
		wP("2. Sebutkan dua faktor prima dari 12!"),
		wP("Tipe: uraian"),
		wP("Poin: 5"),
	}, "")
	paras, err := docxParagraphs(buildDocx(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if len(paras) != 10 {
		t.Fatalf("paragraf = %d, want 10: %q", len(paras), paras)
	}
	rows, errs := docxToTemplateRows(paras)
	if len(errs) > 0 {
		t.Fatalf("errs: %v", errs)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2: %+v", len(rows), rows)
	}
	q1 := rows[0]
	if q1.Type != "mcq" || q1.Pertanyaan == "" || q1.Opts["A"] != "17" || q1.Opts["C"] != "35" || q1.Kunci != "A" {
		t.Fatalf("q1 salah: %+v", q1)
	}
	if !strings.Contains(q1.Pembahasan, "17") {
		t.Fatalf("pembahasan tidak terbaca: %q", q1.Pembahasan)
	}
	if _, _, _, _, _, _, err := q1.toQuestion(); err != nil {
		t.Fatalf("q1.toQuestion error: %v", err)
	}
	q2 := rows[1]
	if q2.Type != "essay" || q2.Points != 5 {
		t.Fatalf("q2 harus essay poin 5: %+v", q2)
	}
	if _, _, _, _, _, _, err := q2.toQuestion(); err != nil {
		t.Fatalf("q2.toQuestion error: %v", err)
	}
}

func TestDocxToTemplateRowsPGKompleks(t *testing.T) {
	lines := []string{
		"3. Pernyataan yang benar adalah …",
		"A. benar",
		"B. salah",
		"C. benar",
		"Kunci: A,C",
	}
	rows, _ := docxToTemplateRows(lines)
	if len(rows) != 1 || rows[0].Type != "mcq_complex" {
		t.Fatalf("kunci dengan koma harus jadi mcq_complex: %+v", rows)
	}
	if _, _, _, _, _, _, err := rows[0].toQuestion(); err != nil {
		t.Fatalf("toQuestion: %v", err)
	}
}

func TestDocxParagraphsInvalid(t *testing.T) {
	if _, err := docxParagraphs([]byte("bukan zip")); err == nil {
		t.Fatal("harus error untuk bukan zip")
	}
}

func TestImportDocxRouteRegistered(t *testing.T) {
	module := Init(&app.App{Cfg: &config.Config{JWTSecret: "test"}})
	router := chi.NewRouter()
	module.Routes(router)
	found := false
	err := chi.Walk(router, func(method, route string, handler http.Handler, middlewares ...func(http.Handler) http.Handler) error {
		if method == http.MethodPost && route == "/question-sets/import/docx" {
			found = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("POST /question-sets/import/docx tidak terdaftar")
	}
}
