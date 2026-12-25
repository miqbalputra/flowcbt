package questionsets

import (
	"errors"
	"testing"
	"time"

	"flowcbt/backend/internal/httpx"
)

const cursorTestID = "123e4567-e89b-42d3-a456-426614174000"

func TestQuestionSetCursorRoundTripAndFilterScope(t *testing.T) {
	updatedAt := time.Date(2026, 2, 3, 4, 5, 6, 123456789, time.FixedZone("WIB", 7*60*60))
	encoded := encodeQuestionSetCursor(updatedAt, cursorTestID, "published", "AKM", "Matematika")
	gotTime, gotID, err := decodeQuestionSetCursor(encoded, "published", "AKM", "Matematika")
	if err != nil {
		t.Fatal(err)
	}
	if gotID != cursorTestID || !gotTime.Equal(updatedAt) {
		t.Fatalf("cursor round-trip = %s %s, want %s %s", gotTime, gotID, updatedAt, cursorTestID)
	}
	if _, _, err := decodeQuestionSetCursor(encoded, "draft", "AKM", "Matematika"); err == nil {
		t.Fatal("cursor lintas status harus ditolak")
	}
	_, _, filterErr := decodeQuestionSetCursor(encoded, "published", "lain", "Matematika")
	if filterErr == nil {
		t.Fatal("cursor lintas query harus ditolak")
	}
	var apiErr *httpx.APIError
	if !errors.As(filterErr, &apiErr) || apiErr.Status != 400 {
		t.Fatalf("error filter = %#v, want HTTP 400", filterErr)
	}
}

func TestQuestionSetCursorRejectsMalformedAndKeepsIDTiebreaker(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	first := encodeQuestionSetCursor(at, cursorTestID, "", "", "")
	second := encodeQuestionSetCursor(at, "123e4567-e89b-42d3-a456-426614174001", "", "", "")
	if first == second {
		t.Fatal("ID harus menjadi tiebreaker untuk updated_at yang sama")
	}
	for _, raw := range []string{"bukan-cursor", "", "e30"} {
		if _, _, err := decodeQuestionSetCursor(raw, "", "", ""); err == nil {
			t.Fatalf("cursor malformed %q harus ditolak", raw)
		}
	}
}

func TestParseQuestionSetLimit(t *testing.T) {
	for input, want := range map[string]int{
		"":      defaultQuestionSetLimit,
		"abc":   defaultQuestionSetLimit,
		"0":     defaultQuestionSetLimit,
		"-2":    defaultQuestionSetLimit,
		"1":     1,
		"50":    50,
		"200":   200,
		"20000": maxQuestionSetLimit,
	} {
		if got := parseQuestionSetLimit(input); got != want {
			t.Errorf("limit %q = %d, want %d", input, got, want)
		}
	}
}
