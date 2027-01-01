package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestB3_AtlasHCL_FullFeatures(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "db_name.txt")
	if err := os.WriteFile(secretFile, []byte("app.db"), 0o644); err != nil {
		t.Fatal(err)
	}

	hcl := `
variable "env_tag" {
  type    = string
  default = "local"
}

locals {
  db_file = file("db_name.txt")
  mode    = getenv("STRATUM_TEST_MODE", "rw")
}

data "external_schema" "app" {
  program = ["sh", "-c", "printf 'CREATE TABLE ext_t (id INTEGER PRIMARY KEY);'"]
  timeout = "5s"
}

env "local" {
  src = data.external_schema.app.url
  url = "sqlite://${local.db_file}?mode=${local.mode}&tag=${var.env_tag}"
  dev = "sqlite://file?mode=memory"
  schemas = ["main"]
  exclude = ["sqlite_*"]
  migration {
    dir = "file://migrations"
    format = "atlas"
  }
  format {
    schema {
      inspect = "sql"
    }
  }
  diff {
    skip {
      drop_column = true
    }
  }
  lint {
    latest = 1
    destructive {
      error = true
    }
  }
}
`
	cfgPath := filepath.Join(dir, "atlas.hcl")
	if err := os.WriteFile(cfgPath, []byte(hcl), 0o644); err != nil {
		t.Fatal(err)
	}

	proj, err := Load(LoadOptions{
		ConfigPath: "file://" + cfgPath,
		Vars:       map[string]string{"env_tag": "ci"},
		EnvLookup: func(k string) (string, bool) {
			if k == "STRATUM_TEST_MODE" {
				return "ro", true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	env, err := proj.GetEnv("local")
	if err != nil {
		t.Fatalf("GetEnv: %v", err)
	}
	if env.URL != "sqlite://app.db?mode=ro&tag=ci" {
		t.Fatalf("unexpected env.URL: %q", env.URL)
	}
	if len(env.Src) != 1 || env.Src[0] != "external://app" {
		t.Fatalf("unexpected env.Src: %+v", env.Src)
	}
	if env.Format.SchemaInspect != "sql" || !env.Diff.SkipDropColumn || !env.Lint.DestructiveError {
		t.Fatalf("REQ-CFG blocks not parsed: %+v", env)
	}

	ext := proj.ExternalSchemas["app"]
	if ext == nil || ext.DisplayCommand == "" {
		t.Fatalf("external_schema missing DisplayCommand")
	}
	out, err := ext.Run(context.Background())
	if err != nil {
		t.Fatalf("external_schema.Run: %v", err)
	}
	if !strings.Contains(string(out), "CREATE TABLE ext_t") {
		t.Fatalf("unexpected external_schema stdout: %q", string(out))
	}
}

func TestB3_AtlasHCL_RejectsCloudUnknownAndShellString(t *testing.T) {
	cases := []struct {
		name    string
		hcl     string
		wantErr error
	}{
		{
			name:    "cloud_block",
			hcl:     `cloud { token = "abc" }`,
			wantErr: ErrCloudUnsupported,
		},
		{
			name:    "data_remote_dir",
			hcl:     `data "remote_dir" "x" { name = "app" }`,
			wantErr: ErrCloudUnsupported,
		},
		{
			name:    "unknown_top_block",
			hcl:     `unknown_block "x" {}`,
			wantErr: ErrUnknownField,
		},
		{
			name:    "unknown_env_field",
			hcl:     `env "local" { bogus = "123" }`,
			wantErr: ErrUnknownField,
		},
		{
			name:    "external_schema_string_program",
			hcl:     `data "external_schema" "bad" { program = "echo hi" }`,
			wantErr: ErrExternalSchema,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.hcl), "atlas.hcl", LoadOptions{})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("case %s: want %v, got %v", tc.name, tc.wantErr, err)
			}
		})
	}
}

func TestB3_ExternalSchema_TimeoutEnforced(t *testing.T) {
	hcl := `
data "external_schema" "slow" {
  program = ["sleep", "5"]
  timeout = "50ms"
}
`
	proj, err := Parse([]byte(hcl), "atlas.hcl", LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = proj.ExternalSchemas["slow"].Run(context.Background())
	if !errors.Is(err, ErrExternalSchema) || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}
