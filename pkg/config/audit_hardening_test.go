package config

import (
	"testing"
)

func TestAuditConfig_YAMLDecodeNaNInfAndYAML12Escapes(t *testing.T) {
	// Must not panic on unquoted nan/NaN/inf (treated as strings per YAML 1.2 Core Schema).
	val, err := decodeYAMLToCty("a: nan\nb: NaN\nc: inf\nd: \"https:\\/\\/example.com\"\n")
	if err != nil {
		t.Fatalf("decodeYAMLToCty failed: %v", err)
	}
	m := val.AsValueMap()
	if got := m["a"].AsString(); got != "nan" {
		t.Fatalf("expected a='nan', got %q", got)
	}
	if got := m["b"].AsString(); got != "NaN" {
		t.Fatalf("expected b='NaN', got %q", got)
	}
	if got := m["c"].AsString(); got != "inf" {
		t.Fatalf("expected c='inf', got %q", got)
	}
	if got := m["d"].AsString(); got != "https://example.com" {
		t.Fatalf("expected d='https://example.com', got %q", got)
	}
}
