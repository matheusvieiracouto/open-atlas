package secret

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRedactError_PreservesErrorsIsWithoutLeakingViaUnwrap(t *testing.T) {
	sentinel := errors.New("definite db reject")
	r := NewRedactor()
	tok := "cf_live_super_secret_token_987654321"
	r.Register(tok)

	rawErr := fmt.Errorf("%w: API rejected token %s", sentinel, tok)
	redacted := r.RedactError(rawErr)
	if redacted == nil {
		t.Fatal("expected non-nil error")
	}
	if strings.Contains(redacted.Error(), tok) {
		t.Fatalf("secret leaked in Error(): %s", redacted.Error())
	}
	if strings.Contains(fmt.Sprintf("%#v", redacted), tok) {
		t.Fatalf("secret leaked in %%#v: %#v", redacted)
	}
	if strings.Contains(fmt.Sprintf("%+v", redacted), tok) {
		t.Fatalf("secret leaked in %%+v: %+v", redacted)
	}
	if !errors.Is(redacted, sentinel) {
		t.Fatalf("expected errors.Is(redacted, sentinel) == true; got false")
	}
	if errors.Unwrap(redacted) != nil {
		t.Fatalf("expected errors.Unwrap(redacted) == nil so raw secret cannot be recovered")
	}
}
