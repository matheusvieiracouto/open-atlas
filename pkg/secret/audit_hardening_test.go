package secret

import "testing"

func TestAuditSecret_NilRedactorDoesNotPanic(t *testing.T) {
	var r *Redactor
	in := "sample-sensitive-value"
	if got := r.Redact(in); got != in {
		t.Fatalf("expected nil Redactor.Redact to return input unchanged, got %q", got)
	}
}
