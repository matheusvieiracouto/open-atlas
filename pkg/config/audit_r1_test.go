package config

import (
	"errors"
	"testing"
)

func TestAuditR1_TypeMismatchReturnsErrorNotPanic(t *testing.T) {
	cases := []struct {
		name string
		hcl  string
	}{
		{"env.url int", "env \"local\" {\n  url = 123\n}\n"},
		{"env.dev bool", "env \"local\" {\n  dev = true\n}\n"},
		{"env.schemas int", "env \"local\" {\n  schemas = 42\n}\n"},
		{"env.exclude list with int", "env \"local\" {\n  exclude = [1, 2]\n}\n"},
		{"env.src bool", "env \"local\" {\n  src = false\n}\n"},
		{"migration.dir int", "env \"local\" {\n  migration {\n    dir = 10\n  }\n}\n"},
		{"format.schema.inspect bool", "env \"local\" {\n  format {\n    schema {\n      inspect = true\n    }\n  }\n}\n"},
		{"diff.skip.drop_table string", "env \"local\" {\n  diff {\n    skip {\n      drop_table = \"yes\"\n    }\n  }\n}\n"},
		{"lint.latest string", "env \"local\" {\n  lint {\n    latest = \"five\"\n  }\n}\n"},
		{"lint.destructive.error int", "env \"local\" {\n  lint {\n    destructive {\n      error = 1\n    }\n  }\n}\n"},
		{"external_schema.working_dir int", "data \"external_schema\" \"x\" {\n  program = [\"echo\"]\n  working_dir = 99\n}\n"},
		{"external_schema.timeout bool", "data \"external_schema\" \"x\" {\n  program = [\"echo\"]\n  timeout = true\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.hcl), "atlas.hcl", LoadOptions{})
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestAuditR1_UnknownAttrsAndBlocksRejectedInNestedBlocks(t *testing.T) {
	cases := []struct {
		name string
		hcl  string
	}{
		{"format direct attr", "env \"local\" {\n  format {\n    unknown = \"x\"\n  }\n}\n"},
		{"diff direct attr", "env \"local\" {\n  diff {\n    unknown = true\n  }\n}\n"},
		{"concurrent_index unknown attr", "env \"local\" {\n  diff {\n    concurrent_index {\n      bogus = true\n    }\n  }\n}\n"},
		{"concurrent_index nested block", "env \"local\" {\n  diff {\n    concurrent_index {\n      nested {}\n    }\n  }\n}\n"},
		{"format.schema nested block", "env \"local\" {\n  format {\n    schema {\n      nested {}\n    }\n  }\n}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.hcl), "atlas.hcl", LoadOptions{})
			if !errors.Is(err, ErrUnknownField) {
				t.Fatalf("expected ErrUnknownField for %s, got %v", tc.name, err)
			}
		})
	}

	validHCL := "env \"local\" {\n  diff {\n    concurrent_index {\n      create = true\n      drop = false\n    }\n  }\n}\n"
	p, err := Parse([]byte(validHCL), "atlas.hcl", LoadOptions{})
	if err != nil {
		t.Fatalf("valid concurrent_index failed: %v", err)
	}
	if !p.Envs["local"].Diff.ConcurrentIdx {
		t.Fatalf("expected ConcurrentIdx=true")
	}
}
