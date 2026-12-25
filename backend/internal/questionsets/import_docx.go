package questionsets

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"flowcbt/backend/internal/ctxinfo"
	"flowcbt/backend/internal/httpx"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// POST /question-sets/import/docx — impor soal dari berkas Word (.docx).
// Format yang dikenali (longgar, ala dokumen guru):
//
//	1. Pertanyaan pertama …
//	   A. opsi A        1) Pertanyaan …
//	   B. opsi B        a) opsi …
//	   C. opsi C        Kunci: B
//	   Kunci: B         Pembahasan: …
//	   Pembahasan: …    Tipe: uraian / Poin: 5
//
// Soal tanpa opsi otomatis menjadi uraian (essay); kunci dengan koma → PG kompleks.

const maxDocxBytes = 20 << 20

var (
	reQ     = regexp.MustCompile(`^(\d{1,3})[.)]\s+(.*)$`)
	reOpt   = regexp.MustCompile(`^([A-Ea-e])[.)]\s+(.*)$`)
	reKunci = regexp.MustCompile(`(?i)^(?:kunci(?:\s+jawaban)?|jawaban|answer)\s*[:\-]?\s*(.+)$`)
	reBahas = regexp.MustCompile(`(?i)^(?:pembahasan|bahasan|explanation)\s*[:\-]?\s*(.*)$`)
	reTipe  = regexp.MustCompile(`(?i)^tipe\s*[:\-]\s*([a-z_]+)\s*$`)
	rePoin  = regexp.MustCompile(`(?i)^poin\s*[:\-]\s*([\d]+(?:[.,]\d+)?)\s*$`)
)

const (
	maxDocxXMLBytes   = 64 << 20
	maxDocxParagraphs = 100000
)

// docxParagraphs mempertahankan helper lama untuk test/pemanggil package.
func docxParagraphs(data []byte) ([]string, error) {
	return docxParagraphsReader(bytes.NewReader(data), int64(len(data)))
}

// docxParagraphsReader memvalidasi seluruh ZIP lalu streaming document.xml.
// Tidak ada io.ReadAll terhadap compressed file maupun XML yang dapat mengembang.
func docxParagraphsReader(reader io.ReaderAt, size int64) ([]string, error) {
	zr, err := httpx.ValidateZip(reader, size, httpx.ZipLimits{MaxCompressedBytes: maxDocxBytes, MaxUncompressedBytes: maxDocxXMLBytes})
	if err != nil {
		return nil, err
	}
	var doc *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			doc = f
			break
		}
	}
	if doc == nil {
		return nil, errors.New("berkas .docx tidak memuat word/document.xml")
	}
	if doc.UncompressedSize64 > maxDocxXMLBytes {
		return nil, httpx.NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "document.xml melebihi batas uncompressed")
	}
	rc, err := doc.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	limited := &io.LimitedReader{R: rc, N: maxDocxXMLBytes + 1}
	dec := xml.NewDecoder(limited)
	paras := make([]string, 0, 128)
	var cur strings.Builder
	inP, inT := false, false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("XML document.xml rusak: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				inP, inT = true, false
				cur.Reset()
			case "t":
				if inP {
					inT = true
				}
			case "tab":
				if inP {
					cur.WriteString("\t")
				}
			case "br", "cr":
				if inP {
					cur.WriteString("\n")
				}
			}
		case xml.CharData:
			if inT {
				cur.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "p":
				if inP {
					if len(paras) >= maxDocxParagraphs {
						return nil, httpx.NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Jumlah paragraf DOCX melebihi batas")
					}
					paras = append(paras, cur.String())
					inP = false
				}
			}
		}
	}
	if limited.N <= 0 {
		return nil, httpx.NewErr(http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "document.xml melebihi batas uncompressed")
	}
	return paras, nil
}

// docxToTemplateRows menerjemahkan paragraf dokumen menjadi baris template.
func docxToTemplateRows(lines []string) (rows []templateRow, errs []map[string]string) {
	var cur *templateRow
	mode := "" // "" = pertanyaan, "bahas" = pembahasan
	flush := func() {
		if cur != nil {
			rows = append(rows, *cur)
			cur = nil
		}
	}
	for i, raw := range lines {
		line := strings.TrimRight(raw, " \t\r")
		lineNo := i + 1
		if strings.TrimSpace(line) == "" {
			continue
		}
		if m := reTipe.FindStringSubmatch(line); m != nil {
			t := strings.ToLower(m[1])
			if cur != nil {
				if mapped, ok := typeFromTemplate[t]; ok {
					cur.Type = mapped
				} else {
					errs = appendLineErr(errs, lineNo, "tipe tidak dikenal: "+m[1])
				}
			}
			continue
		}
		if m := rePoin.FindStringSubmatch(line); m != nil {
			if cur != nil {
				cur.Points, _ = strconv.ParseFloat(strings.Replace(m[1], ",", ".", 1), 64)
			}
			continue
		}
		if m := reKunci.FindStringSubmatch(line); m != nil {
			if cur != nil {
				cur.Kunci = strings.TrimSpace(m[1])
			}
			continue
		}
		if m := reBahas.FindStringSubmatch(line); m != nil {
			mode = "bahas"
			if cur != nil {
				cur.Pembahasan = strings.TrimSpace(m[1])
			}
			continue
		}
		if m := reQ.FindStringSubmatch(line); m != nil {
			flush()
			cur = &templateRow{Line: lineNo, Type: "mcq", Pertanyaan: m[2], Opts: map[string]string{}, Points: 1}
			mode = ""
			continue
		}
		if m := reOpt.FindStringSubmatch(line); m != nil && cur != nil {
			cur.Opts[strings.ToUpper(m[1])] = m[2]
			continue
		}
		// baris lanjutan
		if cur != nil {
			if mode == "bahas" {
				cur.Pembahasan = strings.TrimSpace(cur.Pembahasan + "\n" + line)
			} else {
				cur.Pertanyaan = strings.TrimSpace(cur.Pertanyaan + "\n" + line)
			}
		}
	}
	flush()
	// soal tanpa opsi → uraian; kunci dengan koma → PG kompleks
	for i := range rows {
		r := &rows[i]
		if len(r.Opts) == 0 {
			if r.Type == "mcq" || r.Type == "mcq_complex" {
				r.Type = "essay"
			}
		} else if r.Type == "mcq" && strings.Contains(r.Kunci, ",") {
			r.Type = "mcq_complex"
		}
		if r.Points <= 0 {
			r.Points = 1
		}
	}
	return rows, errs
}

// importDocx: POST /question-sets/import/docx (multipart file .docx + subject_name, title, exam_code?).
func (m *Module) importDocx(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := m.tenant(w, r)
	if !ok {
		return
	}
	maxBytes := int64(maxDocxBytes)
	if configured := m.a.Cfg.UploadMaxBytes; configured > 0 && configured < maxBytes {
		maxBytes = configured
	}
	maxMemory := m.a.Cfg.UploadMultipartMemoryBytes
	if maxMemory <= 0 {
		maxMemory = 1 << 20
	}
	defer httpx.CleanupMultipart(r)
	if err := httpx.ParseMultipartForm(w, r, maxBytes, maxMemory); err != nil {
		httpx.Error(w, err)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Berkas 'file' tidak ada"))
		return
	}
	defer file.Close()
	if !strings.HasSuffix(strings.ToLower(header.Filename), ".docx") {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Berkas harus .docx (Word)"))
		return
	}
	var req struct {
		SubjectName string `validate:"required,min=2"`
		Title       string `validate:"required,min=3"`
		ExamCode    string `validate:"omitempty,max=40"`
	}
	req.SubjectName = strings.TrimSpace(r.FormValue("subject_name"))
	req.Title = strings.TrimSpace(r.FormValue("title"))
	req.ExamCode = strings.TrimSpace(r.FormValue("exam_code"))
	if err := m.a.V.Struct(req); err != nil {
		httpx.Error(w, &httpx.APIError{Status: http.StatusBadRequest, Code: "VALIDATION",
			Message: "subject_name & title wajib diisi", Details: validationDetails(err)})
		return
	}
	tmp, err := httpx.SpoolUpload(file, maxBytes, "flowcbt-docx-*.zip")
	if err != nil {
		httpx.Error(w, err)
		return
	}
	defer httpx.CleanupTempFile(tmp)
	stat, err := tmp.Stat()
	if err != nil {
		httpx.Error(w, err)
		return
	}
	paras, err := docxParagraphsReader(tmp, stat.Size())
	if err != nil {
		var apiErr *httpx.APIError
		if errors.As(err, &apiErr) {
			httpx.Error(w, err)
		} else {
			httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "DOCX_INVALID", err.Error()))
		}
		return
	}
	parsed, lineErrs := docxToTemplateRows(paras)
	maxRows := m.a.Cfg.ImportMaxRows
	if maxRows <= 0 || maxRows > 1000 {
		maxRows = 1000
	}
	if len(parsed) > maxRows {
		httpx.Error(w, httpx.NewErr(http.StatusBadRequest, "VALIDATION", "Jumlah soal import melebihi batas "+strconv.Itoa(maxRows)))
		return
	}
	valid := []templateRow{}
	for _, tr := range parsed {
		if _, _, _, _, _, _, verr := tr.toQuestion(); verr != nil {
			lineErrs = appendLineErr(lineErrs, tr.Line, verr.Error())
			continue
		}
		valid = append(valid, tr)
	}
	if len(valid) == 0 {
		httpx.Error(w, &httpx.APIError{Status: http.StatusBadRequest, Code: "VALIDATION",
			Message: "Tidak ada soal yang terbaca dari dokumen (butuh pola '1. pertanyaan' + opsi 'A. …')",
			Details: map[string]any{"errors_per_line": lineErrs}})
		return
	}

	c := ctxinfo.Claims(r.Context())
	var setID, code string
	created := 0
	err = m.a.DB.WithTenant(r.Context(), tenantID, func(tx pgx.Tx) error {
		if req.ExamCode != "" {
			var dupe int
			if err := tx.QueryRow(r.Context(),
				`SELECT COUNT(1) FROM question_sets WHERE tenant_id=$1 AND exam_code=$2`,
				tenantID, req.ExamCode).Scan(&dupe); err != nil {
				return err
			}
			if dupe > 0 {
				return httpx.NewErr(http.StatusConflict, "EXAM_CODE_TAKEN", "Kode ujian sudah dipakai paket lain")
			}
		}
		var lastErr error
		for attempt := 0; attempt < 8; attempt++ {
			if req.ExamCode == "" {
				tok, gerr := generateExamCode()
				if gerr != nil {
					return gerr
				}
				code = tok
			} else {
				code = req.ExamCode
			}
			err := tx.QueryRow(r.Context(), `
				INSERT INTO question_sets(tenant_id, subject_name, title, exam_code, status, created_by)
				VALUES ($1,$2,$3,$4,'draft',$5) RETURNING id::text`,
				tenantID, req.SubjectName, req.Title, code, c.UserID).Scan(&setID)
			if err == nil {
				break
			}
			var pgErr *pgconn.PgError
			if req.ExamCode != "" || !errors.As(err, &pgErr) || pgErr.Code != "23505" {
				return err
			}
			lastErr = err
		}
		if lastErr != nil {
			return lastErr
		}
		for i, tr := range valid {
			typ, optionsRaw, keyRaw, points, scoringMode, stimTitle, verr := tr.toQuestion()
			if verr != nil {
				lineErrs = appendLineErr(lineErrs, tr.Line, verr.Error())
				continue
			}
			var stimulusID *string
			if stimTitle != "" {
				var sid string
				if err := tx.QueryRow(r.Context(), `
					INSERT INTO stimuli(tenant_id, question_set_id, title)
					VALUES ($1,$2,$3) ON CONFLICT DO NOTHING RETURNING id::text`,
					tenantID, setID, stimTitle).Scan(&sid); err == nil && sid != "" {
					stimulusID = &sid
				} else if err != nil {
					if err2 := tx.QueryRow(r.Context(),
						`SELECT id::text FROM stimuli WHERE question_set_id=$1 AND lower(title)=lower($2)`,
						setID, stimTitle).Scan(&sid); err2 == nil {
						stimulusID = &sid
					}
				}
			}
			if _, err := tx.Exec(r.Context(), `
				INSERT INTO questions(tenant_id, question_set_id, order_no, type, stimulus_id, body,
					options, answer_key, points, scoring_mode, explanation, shuffle_options)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,false)`,
				tenantID, setID, i+1, typ, stimulusID, sanitizeVar(tr.Pertanyaan),
				optionsRaw, keyRaw, points, scoringMode,
				sanitizeVar(tr.Pembahasan)); err != nil {
				return err
			}
			created++
		}
		return nil
	})
	if err != nil {
		httpx.Error(w, err)
		return
	}
	httpx.Created(w, map[string]any{"data": map[string]any{
		"set_id": setID, "exam_code": code, "questions_created": created,
		"file": header.Filename, "errors_per_line": lineErrs}})
}
