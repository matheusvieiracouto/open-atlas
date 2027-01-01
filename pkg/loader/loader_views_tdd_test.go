package loader_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/loader"
)

func TestLoadMulti_RejectsDuplicateViews(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "a.hcl")
	f2 := filepath.Join(dir, "b.hcl")
	_ = os.WriteFile(f1, []byte(`
schema "main" {}
view "v_active" {
  schema = schema.main
  as     = "SELECT 1"
}
`), 0o600)
	_ = os.WriteFile(f2, []byte(`
schema "main" {}
view "v_active" {
  schema = schema.main
  as     = "SELECT 2"
}
`), 0o600)

	_, err := loader.LoadMulti(context.Background(), "sqlite", []string{"file://" + f1, "file://" + f2}, loader.Options{})
	if err == nil {
		t.Fatal("expected error when two HCL sources define the same view name")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "view") {
		t.Fatalf("expected error mentioning duplicate view, got: %v", err)
	}
}
