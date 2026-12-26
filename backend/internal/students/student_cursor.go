package students

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"flowcbt/backend/internal/httpx"
)

// studentCursor adalah cursor keyset (name, id) yang terikat ke filter aktif.
// Filter yang berubah membuat cursor ditolak sehingga halaman lama tidak
// tercampur dengan hasil filter baru.
type studentCursor struct {
	Name    string `json:"n"`
	ID      string `json:"id"`
	ClassID string `json:"class_id,omitempty"`
	Query   string `json:"q,omitempty"`
	Guest   string `json:"guest,omitempty"`
}

func encodeStudentCursor(name, id, classID, search, guest string) string {
	raw, _ := json.Marshal(studentCursor{
		Name: name, ID: id, ClassID: classID, Query: search, Guest: guest,
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeStudentCursor(raw, classID, search, guest string) (string, string, error) {
	invalid := httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Parameter cursor tidak valid untuk filter ini")
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return "", "", invalid
	}
	var cursor studentCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil ||
		!isUUID(cursor.ID) || strings.TrimSpace(cursor.Name) == "" ||
		cursor.ClassID != classID || cursor.Query != search || cursor.Guest != guest {
		return "", "", invalid
	}
	return cursor.Name, cursor.ID, nil
}
