package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func TestHCLFunctions_CFG07(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "schemas")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "02_posts.sql"), []byte("CREATE TABLE posts (id INT);"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "01_users.sql"), []byte("CREATE TABLE users (id INT);"), 0o644); err != nil {
		t.Fatal(err)
	}

	hclSrc := `
locals {
  files    = fileset("schemas", "*.sql")
  escaped  = urlescape("a b/c+d")
  db_url   = urlsetpath("postgres://user@localhost:5432/old_db?sslmode=disable", "new_db")
  decoded  = jsondecode("{\"env\":\"staging\",\"schemas\":[\"public\",\"app\"]}")
  merged   = merge({ a = "1" }, { b = "2" })
  combined = concat(["s1"], ["s2", "s3"])
  parts    = split(",", "x,y,z")
  joined   = join("-", ["alpha", "beta"])
  fmt_str  = format("sqlite://%s/%s.db", "tmp", "app")
  coal     = coalesce(null, "", "fallback_val")
  tried    = try(jsondecode("not-json").x, "safe_default")
}

env "test" {
  url = local.db_url
  dev = local.fmt_str
  src = [
    for f in local.files : "file://schemas/${f}"
  ]
  schemas = concat(local.decoded.schemas, local.combined)
  exclude = [
    local.escaped,
    local.joined,
    local.coal,
    local.tried,
    local.merged.a,
    local.merged.b,
    local.parts[1],
  ]
}
`
	cfgPath := filepath.Join(dir, "atlas.hcl")
	if err := os.WriteFile(cfgPath, []byte(hclSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	proj, err := Load(LoadOptions{ConfigPath: cfgPath})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	env := proj.Envs["test"]
	if env == nil {
		t.Fatal("missing env 'test'")
	}

	if env.URL != "postgres://user@localhost:5432/new_db?sslmode=disable" {
		t.Fatalf("urlsetpath mismatch: got %q", env.URL)
	}
	if env.Dev != "sqlite://tmp/app.db" {
		t.Fatalf("format mismatch: got %q", env.Dev)
	}
	wantSrc := []string{"file://schemas/01_users.sql", "file://schemas/02_posts.sql"}
	if !reflect.DeepEqual(env.Src, wantSrc) {
		t.Fatalf("fileset src mismatch: got %v want %v", env.Src, wantSrc)
	}
	wantSchemas := []string{"public", "app", "s1", "s2", "s3"}
	if !reflect.DeepEqual(env.Schemas, wantSchemas) {
		t.Fatalf("jsondecode+concat schemas mismatch: got %v want %v", env.Schemas, wantSchemas)
	}
	wantExclude := []string{"a+b%2Fc%2Bd", "alpha-beta", "fallback_val", "safe_default", "1", "2", "y"}
	if !reflect.DeepEqual(env.Exclude, wantExclude) {
		t.Fatalf("exclude funcs mismatch: got %v want %v", env.Exclude, wantExclude)
	}
}

func TestHCLFunctions_CFG07_EdgeCases(t *testing.T) {
	tmp := t.TempDir()
	// Recursive fileset with "**" across nested subdirectories
	nestedDir := filepath.Join(tmp, "schemas", "sub", "deep")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"schemas/01_root.sql",
		"schemas/sub/02_mid.sql",
		"schemas/sub/deep/03_leaf.sql",
		"schemas/sub/ignore.txt",
	} {
		if err := os.WriteFile(filepath.Join(tmp, rel), []byte("SELECT 1;\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfgPath := filepath.Join(tmp, "atlas.hcl")
	hclContent := `
locals {
  recursive_files = fileset("schemas", "**/*.sql")
  try_ok          = try("direct_ok", "fallback")
  coalesce_num    = coalesce(null, 42)
}

env "edge" {
  url = "sqlite://test.db"
  src = [
    join(",", local.recursive_files),
    local.try_ok,
    format("%d", local.coalesce_num),
  ]
}
`
	if err := os.WriteFile(cfgPath, []byte(hclContent), 0o600); err != nil {
		t.Fatal(err)
	}
	proj, err := Load(LoadOptions{ConfigPath: cfgPath})
	if err != nil {
		t.Fatalf("Load edge cases failed: %v", err)
	}
	env, ok := proj.Envs["edge"]
	if !ok {
		t.Fatal("env 'edge' not found")
	}
	want := []string{
		"01_root.sql,sub/02_mid.sql,sub/deep/03_leaf.sql",
		"direct_ok",
		"42",
	}
	if len(env.Src) != len(want) {
		t.Fatalf("expected %d src entries, got %d: %#v", len(want), len(env.Src), env.Src)
	}
	for i := range want {
		if env.Src[i] != want[i] {
			t.Fatalf("edge src[%d]: got %q, want %q", i, env.Src[i], want[i])
		}
	}

	// coalesce(null, "") must fail when all arguments are null or empty string
	badCfg := filepath.Join(tmp, "bad_coalesce.hcl")
	if err := os.WriteFile(badCfg, []byte(`
locals {
  bad = coalesce(null, "")
}
env "x" {
  url = local.bad
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(LoadOptions{ConfigPath: badCfg}); err == nil {
		t.Fatal(`expected coalesce(null, "") to return an error`)
	}
}

func TestHCLFunctions_YAMLDecode_CFG07G(t *testing.T) {
	tmp := t.TempDir()
	yamlFile := filepath.Join(tmp, "settings.yaml")
	yamlContent := `---
# Database configuration
database:
  host: localhost
  port: 5432
  ssl: true
  empty_opt: null
schemas:
  - public
  - analytics
tags: [v1, "v2"]
inline_map: {env: prod, retries: 3}
notes: |-
  line one
  line two
`
	if err := os.WriteFile(yamlFile, []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(tmp, "atlas.hcl")
	hclContent := `
locals {
  cfg = yamldecode(file("settings.yaml"))
}

env "yaml_env" {
  url = format("postgres://%s:%d/app?ssl=%t", local.cfg.database.host, local.cfg.database.port, local.cfg.database.ssl)
  src = [
    join(",", local.cfg.schemas),
    join(",", local.cfg.tags),
    format("%s:%d", local.cfg.inline_map.env, local.cfg.inline_map.retries),
    local.cfg.notes,
  ]
}
`
	if err := os.WriteFile(cfgPath, []byte(hclContent), 0o600); err != nil {
		t.Fatal(err)
	}
	proj, err := Load(LoadOptions{ConfigPath: cfgPath})
	if err != nil {
		t.Fatalf("Load with yamldecode failed: %v", err)
	}
	env, ok := proj.Envs["yaml_env"]
	if !ok {
		t.Fatal("env 'yaml_env' not found")
	}
	if env.URL != "postgres://localhost:5432/app?ssl=true" {
		t.Fatalf("unexpected url: %q", env.URL)
	}
	wantSrc := []string{
		"public,analytics",
		"v1,v2",
		"prod:3",
		"line one\nline two",
	}
	for i, w := range wantSrc {
		if env.Src[i] != w {
			t.Fatalf("src[%d]: got %q, want %q", i, env.Src[i], w)
		}
	}

	// Invalid YAML (tabs for indentation) must return an error
	badYAMLFile := filepath.Join(tmp, "bad.yaml")
	if err := os.WriteFile(badYAMLFile, []byte("a:\n\tb: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badCfg := filepath.Join(tmp, "bad_yaml.hcl")
	if err := os.WriteFile(badCfg, []byte(`locals { x = yamldecode(file("bad.yaml")) }
env "e" { url = "sqlite://a.db" }
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(LoadOptions{ConfigPath: badCfg}); err == nil {
		t.Fatal("expected yamldecode to reject tab indentation")
	}
}

func TestHCLFunctions_YAMLDecode_EdgeCases(t *testing.T) {
	// Multiline flow collection, inline comment with closing brace, YAML 1.2 leading-zero string vs 0o/0x, seq-map with >1 space
	v, err := decodeYAMLToCty(`
items: [
  "a",
  "b"
]
inline_comment: [x, y] # comment with } and ]
zip_code: 0123
octal_val: 0o10
hex_val: 0x10
records:
  -  name: first
     count: 2
`)
	if err != nil {
		t.Fatalf("decodeYAMLToCty edge cases failed: %v", err)
	}
	if got := v.GetAttr("zip_code").AsString(); got != "0123" {
		t.Fatalf("YAML 1.2 leading zero must stay string '0123', got %q", got)
	}
	if got, _ := v.GetAttr("octal_val").AsBigFloat().Int64(); got != 8 {
		t.Fatalf("expected 0o10 == 8, got %d", got)
	}
	if got, _ := v.GetAttr("hex_val").AsBigFloat().Int64(); got != 16 {
		t.Fatalf("expected 0x10 == 16, got %d", got)
	}
	recs := v.GetAttr("records")
	if recs.LengthInt() != 1 || recs.Index(cty.NumberIntVal(0)).GetAttr("name").AsString() != "first" {
		t.Fatalf("unexpected seq-map records: %#v", recs)
	}
	if got, _ := recs.Index(cty.NumberIntVal(0)).GetAttr("count").AsBigFloat().Int64(); got != 2 {
		t.Fatalf("unexpected seq-map count: %d", got)
	}

	// Duplicate keys must fail in both block and flow mappings
	if _, err := decodeYAMLToCty("a: 1\na: 2\n"); err == nil {
		t.Fatal("expected error for duplicate key in block mapping")
	}
	if _, err := decodeYAMLToCty("{a: 1, a: 2}"); err == nil {
		t.Fatal("expected error for duplicate key in flow mapping")
	}
}
