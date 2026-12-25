package questionsets

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"flowcbt/backend/internal/httpx"
)

const (
	defaultQuestionSetLimit = 200 // kompatibel dengan batas lama untuk consumer tanpa limit
	maxQuestionSetLimit     = 200
)

type questionSetCursor struct {
	UpdatedAt string `json:"ua"`
	ID        string `json:"id"`
	Status    string `json:"status,omitempty"`
	Query     string `json:"q,omitempty"`
	Subject   string `json:"subject,omitempty"`
}

func encodeQuestionSetCursor(updatedAt time.Time, id, status, search, subject string) string {
	raw, _ := json.Marshal(questionSetCursor{
		UpdatedAt: updatedAt.UTC().Format(time.RFC3339Nano),
		ID:        id,
		Status:    status,
		Query:     search,
		Subject:   subject,
	})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeQuestionSetCursor(raw, status, search, subject string) (time.Time, string, error) {
	invalid := func() (time.Time, string, error) {
		return time.Time{}, "", httpx.NewErr(http.StatusBadRequest, "BAD_REQUEST", "Parameter cursor tidak valid untuk filter ini")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return invalid()
	}
	var cursor questionSetCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil ||
		!validMediaUUID(cursor.ID) || cursor.Status != status || cursor.Query != search || cursor.Subject != subject {
		return invalid()
	}
	updatedAt, err := time.Parse(time.RFC3339Nano, cursor.UpdatedAt)
	if err != nil {
		return invalid()
	}
	return updatedAt, cursor.ID, nil
}

func parseQuestionSetLimit(raw string) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return defaultQuestionSetLimit
	}
	if value > maxQuestionSetLimit {
		return maxQuestionSetLimit
	}
	return value
}
