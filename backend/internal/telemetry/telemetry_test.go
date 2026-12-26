package telemetry

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitizePropsAllowlistAndNoPII(t *testing.T) {
	raw := json.RawMessage(`{
		"count": 3, "page": "/dashboard", "code": "VALIDATION",
		"name": "Budi Santoso", "answer": "A", "token": "RAHASIA",
		"email": "guru@sekolah.id", "nested": {"x": 1},
		"long": "` + strings.Repeat("x", 200) + `"
	}`)
	props := sanitizeProps(raw)
	if props["count"] != float64(3) {
		t.Fatalf("count hilang: %#v", props)
	}
	if props["page"] != "/dashboard" || props["code"] != "VALIDATION" {
		t.Fatalf("nilai aman hilang: %#v", props)
	}
	for _, banned := range []string{"name", "answer", "token", "email", "nested", "long"} {
		if _, exists := props[banned]; exists {
			t.Fatalf("key terlarang lolos: %s (%#v)", banned, props)
		}
	}
	if len(sanitizeProps(json.RawMessage(`{"page":"bad page with spaces!"}`))) != 0 {
		t.Fatal("page dengan karakter tidak aman harus ditolak")
	}
}

func TestValidEventAllowlistAndBounds(t *testing.T) {
	if !validEvent(eventInput{Event: "web_vital.lcp", DurationMS: intPtr(1200)}) {
		t.Fatal("event web vital valid harus diterima")
	}
	for _, bad := range []eventInput{
		{Event: "answer.text"},
		{Event: "funnel.exam_published", Outcome: "unknown"},
		{Event: "funnel.exam_published", ErrorCode: "bad code!"},
		{Event: "web_vital.lcp", DurationMS: intPtr(-1)},
		{Event: "web_vital.lcp", DurationMS: intPtr(86_400_001)},
		{Event: "sync.batch_sent", DeviceClass: "watch"},
	} {
		if validEvent(bad) {
			t.Fatalf("event invalid harus ditolak: %+v", bad)
		}
	}
}

func TestPseudonymStableAndNoRawIdentity(t *testing.T) {
	a := pseudonym("secret", "tenant-1", "user-123", "staff")
	b := pseudonym("secret", "tenant-1", "user-123", "staff")
	c := pseudonym("secret", "tenant-1", "user-124", "staff")
	if a != b {
		t.Fatal("pseudonym harus stabil untuk aktor yang sama")
	}
	if a == c {
		t.Fatal("pseudonym berbeda untuk aktor berbeda")
	}
	if len(a) != 32 || strings.Contains(a, "user-123") {
		t.Fatalf("pseudonym tidak valid: %q", a)
	}
}

func intPtr(v int) *int { return &v }
