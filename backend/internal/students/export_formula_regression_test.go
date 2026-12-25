package students

import (
	"encoding/csv"
	"strings"
	"testing"

	"flowcbt/backend/internal/httpx"
)

func TestSpreadsheetFormulaInjectionNeutralized(t *testing.T) {
	for input, want := range map[string]string{
		"=1+1":     "'=1+1",
		"  +cmd":   "'  +cmd",
		"-2+3":     "'-2+3",
		"@SUM(A1)": "'@SUM(A1)",
		"\t=1+1":   "'\t=1+1",
		"Budi":     "Budi",
		"123":      "123",
	} {
		if got := httpx.SpreadsheetSafe(input); got != want {
			t.Errorf("SpreadsheetSafe(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestCSVBytesNeutralizesFormulaCells(t *testing.T) {
	body, err := csvBytes([]string{"Nama", "NIS"}, [][]string{{"=1+1", "123"}})
	if err != nil {
		t.Fatal(err)
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(body), "\xEF\xBB\xBF")))
	reader.Comma = ';'
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if rows[1][0] != "'=1+1" || rows[1][1] != "123" {
		t.Fatalf("formula tidak dinetralkan: %+v", rows[1])
	}
	if got := studentStreamRow([]string{"@cmd"})[0]; got != "'@cmd" {
		t.Fatalf("stream XLSX formula tidak dinetralkan: %#v", got)
	}
}

func TestClassAccessAllowlistSemantics(t *testing.T) {
	const allowedID = "11111111-1111-1111-1111-111111111111"
	access := classAccess{restricted: true, allowed: map[string]struct{}{allowedID: {}}, ids: []string{allowedID}}
	if !access.allows(allowedID) || access.allows("") || access.allows("22222222-2222-2222-2222-222222222222") {
		t.Fatal("class allowlist tidak ditegakkan")
	}
	if err := access.require("22222222-2222-2222-2222-222222222222"); err == nil {
		t.Fatal("kelas di luar allowlist harus ditolak")
	}
	if !(classAccess{}).allows("") {
		t.Fatal("owner/legacy unrestricted harus tetap kompatibel")
	}
}
