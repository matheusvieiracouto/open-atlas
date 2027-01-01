package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"stratum/pkg/cli"
	"stratum/pkg/provider/postgres"
)

func TestCLI_MigrateGroupHelpListsSubcommands(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "--help"}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("migrate --help failed (code=%d): %s", code, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{"stratum migrate", "diff", "hash", "validate"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in `stratum migrate --help`, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "schema inspect") {
		t.Fatalf("`stratum migrate --help` should not fall back to root help:\n%s", got)
	}
}

func TestCLI_VersionFlags(t *testing.T) {
	for _, arg := range []string{"--version", "-v"} {
		var out, errBuf bytes.Buffer
		code := cli.Run([]string{arg}, &out, &errBuf)
		if code != cli.ExitOK || !strings.Contains(out.String(), cli.Version) {
			t.Fatalf("arg=%s: code=%d out=%q err=%q", arg, code, out.String(), errBuf.String())
		}
	}
}

func TestCLI_HelpTakesPrecedenceOverAtlasSchemeInNonURIArg(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"--help", "--format", "atlas://"}, &out, &errBuf)
	if code != cli.ExitOK {
		t.Fatalf("expected ExitOK for --help with non-URI atlas:// arg, got code=%d err=%q", code, errBuf.String())
	}
}

func TestPostgresNormalizeType_CanonicalAliases(t *testing.T) {
	h := postgres.New().DiffHooks()
	cases := [][2]string{
		{"INT", "integer"},
		{"int4", "integer"},
		{"int8", "bigint"},
		{"int2", "smallint"},
		{"bool", "boolean"},
		{"varchar(255)", "character varying(255)"},
		{"timestamptz", "timestamp with time zone"},
		{"timestamptz(3)", "timestamp(3) with time zone"},
		{"timetz(6)", "time(6) with time zone"},
		{"timestamptz(3)[]", "timestamp(3) with time zone[]"},
		{"float8", "double precision"},
		{"int[]", "integer[]"},
	}
	for _, tc := range cases {
		a, err1 := h.NormalizeType(tc[0])
		b, err2 := h.NormalizeType(tc[1])
		if err1 != nil || err2 != nil {
			t.Fatalf("NormalizeType(%q/%q) error: %v / %v", tc[0], tc[1], err1, err2)
		}
		if a != b {
			t.Fatalf("NormalizeType(%q)=%q != NormalizeType(%q)=%q", tc[0], a, tc[1], b)
		}
	}
}
