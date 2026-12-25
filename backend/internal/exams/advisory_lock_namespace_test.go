package exams

import "testing"

func TestAdvisoryLockNamespacePrintableAndUnambiguous(t *testing.T) {
	if got, want := advisoryLockNamespace("x", "A"), "2:78|2:41|"; got != want {
		t.Fatalf("length-prefix namespace=%q, want %q", got, want)
	}
	namespaces := []string{
		advisoryLockNamespace("exam-create", "key-with-unicode-✓"),
		advisoryLockNamespace("student-start", followupExamID, followupStudentID),
		advisoryLockNamespace("exam-create", "nul\x00-and-separator|"),
	}
	for _, namespace := range namespaces {
		for i := 0; i < len(namespace); i++ {
			if namespace[i] < 0x21 || namespace[i] > 0x7e {
				t.Fatalf("namespace harus ASCII printable tanpa NUL: %q byte %d=%x", namespace, i, namespace[i])
			}
		}
	}
	if advisoryLockNamespace("x", "ab", "c") == advisoryLockNamespace("x", "a", "bc") {
		t.Fatal("length-prefix mengizinkan pergeseran batas komponen")
	}
	if advisoryLockNamespace("exam-create", "same") == advisoryLockNamespace("student-start", "same") {
		t.Fatal("domain lock harus terisolasi")
	}
}
