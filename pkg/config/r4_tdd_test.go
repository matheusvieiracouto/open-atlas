package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestR4_LintRuleConflictingSeverityAndError(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "atlas.hcl")
	hcl := `
lint {
  rule "CUST01" {
    match    = "(?i)DROP TABLE"
    severity = "error"
    error    = false
  }
}
env "local" {
  url = "sqlite://test.db"
}
`
	if err := os.WriteFile(cfgPath, []byte(hcl), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := Load(LoadOptions{ConfigPath: cfgPath}); err == nil {
			t.Fatalf("iteration %d: expected error when both severity and error are set in the same lint rule", i)
		}
	}
}
