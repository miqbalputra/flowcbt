package students

import (
	"testing"
)

func TestStudentCursorRoundTripAndFilterBinding(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	raw := encodeStudentCursor("Budi Santoso", id, "c1", "budi", "false")
	name, gotID, err := decodeStudentCursor(raw, "c1", "budi", "false")
	if err != nil {
		t.Fatalf("decode valid cursor: %v", err)
	}
	if name != "Budi Santoso" || gotID != id {
		t.Fatalf("unexpected cursor data: %q %q", name, gotID)
	}
	for _, tc := range []struct {
		classID, search, guest string
	}{
		{"c2", "budi", "false"},
		{"c1", "siti", "false"},
		{"c1", "budi", "true"},
	} {
		if _, _, err := decodeStudentCursor(raw, tc.classID, tc.search, tc.guest); err == nil {
			t.Fatalf("cursor filter mismatch harus ditolak: %+v", tc)
		}
	}
	for _, invalid := range []string{"bukan-base64", "e30", encodeStudentCursor("Budi", "bukan-uuid", "", "", "")} {
		if _, _, err := decodeStudentCursor(invalid, "", "", ""); err == nil {
			t.Fatalf("cursor invalid harus ditolak: %q", invalid)
		}
	}
}

func TestDedupeStudentIDsPreservesOrderAndNormalizes(t *testing.T) {
	got := dedupeStudentIDs([]string{" A ", "b", "a", "", "B", "c"})
	want := []string{"a", "b", "c"}
	if len(got) != len(want) {
		t.Fatalf("panjang tidak sama: %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("index %d: got %q want %q", i, got[i], want[i])
		}
	}
}
