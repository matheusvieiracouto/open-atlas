package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestR5_Config_LintRuleDialectAliases(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "atlas.hcl")
	hcl := `
env "local" {
  lint {
    rule "R_PG" {
      match   = "(?i)DROP TABLE"
      dialect = "pg"
      message = "no drop"
    }
    rule "R_POSTGRESQL" {
      match   = "(?i)TRUNCATE"
      dialect = "postgresql"
      message = "no truncate"
    }
    rule "R_SQLITE3" {
      match   = "(?i)VACUUM"
      dialect = "sqlite3"
      message = "no vacuum"
    }
  }
}
`
	if err := os.WriteFile(cfgPath, []byte(hcl), 0o644); err != nil {
		t.Fatalf("write atlas.hcl: %v", err)
	}
	proj, err := Load(LoadOptions{ConfigPath: cfgPath})
	if err != nil {
		t.Fatalf("Load failed for dialect aliases: %v", err)
	}
	env := proj.Envs["local"]
	if env == nil || len(env.Lint.Rules) != 3 {
		t.Fatalf("expected 3 lint rules, got %+v", env)
	}
	want := map[string]string{
		"R_PG":         "postgres",
		"R_POSTGRESQL": "postgres",
		"R_SQLITE3":    "sqlite",
	}
	for _, r := range env.Lint.Rules {
		if w := want[r.Code]; r.Dialect != w {
			t.Errorf("rule %s: got dialect %q, want %q", r.Code, r.Dialect, w)
		}
	}
}
