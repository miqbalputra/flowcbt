package httpx

import "strings"

// SpreadsheetSafe menetralkan formula/DDE injection pada CSV dan XLSX tanpa
// mengubah nilai biasa. Pemeriksaan dilakukan setelah leading whitespace karena
// beberapa spreadsheet menafsirkan "  =..." sebagai formula juga.
func SpreadsheetSafe(value string) string {
	if value == "" {
		return value
	}
	trimmed := strings.TrimLeft(value, " \t\r\n")
	if trimmed == "" {
		return value
	}
	dangerous := strings.ContainsRune("=+-@", rune(trimmed[0]))
	controlPrefix := value[0] == '\t' || value[0] == '\r' || value[0] == '\n'
	if dangerous || controlPrefix {
		return "'" + value
	}
	return value
}
