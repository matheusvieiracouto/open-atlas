package envfile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"stratum/pkg/secret"
)

func TestParse_AllSyntaxForms(t *testing.T) {
	input := strings.Join([]string{
		"\uFEFF# leading comment",
		"",
		"PLAIN=hello",
		"export EXPORTED=world",
		"WITH_INLINE=val1 # inline comment",
		"URL_HASH=https://example.com/a#frag",
		"SINGLE='literal $PLAIN # kept'",
		`DOUBLE="hello $PLAIN\nline2 \$escaped"`,
		`EXPAND_DEFAULT=${MISSING_VAR:-fallback_val}`,
		"EMPTY=",
		"MULTILINE='line1",
		"line2'",
	}, "\r\n")

	entries, err := Parse(input, ".env", nil)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	got := make(map[string]string, len(entries))
	for _, e := range entries {
		got[e.Key] = e.Value
	}

	want := map[string]string{
		"PLAIN":          "hello",
		"EXPORTED":       "world",
		"WITH_INLINE":    "val1",
		"URL_HASH":       "https://example.com/a#frag",
		"SINGLE":         "literal $PLAIN # kept",
		"DOUBLE":         "hello hello\nline2 $escaped",
		"EXPAND_DEFAULT": "fallback_val",
		"EMPTY":          "",
		"MULTILINE":      "line1\nline2",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("key %q = %q, want %q", k, got[k], w)
		}
	}
}

func TestParse_RejectsMalformed(t *testing.T) {
	cases := []string{
		"NO_EQUALS_LINE",
		"123BAD=val",
		"UNCLOSED='abc",
		`UNCLOSED_DBL="abc`,
		`TRAILING="abc" extra`,
	}
	for _, tc := range cases {
		if _, err := Parse(tc, ".env", nil); err == nil {
			t.Errorf("expected error for %q, got nil", tc)
		}
	}
}

func TestProfileResolutionAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(".env", "A=base\nB=base\nC=base\nD=base\nE=base\n")
	mustWrite(".env.local", "B=local\nC=local\nD=local\nE=local\n")
	mustWrite(".env.preview", "C=preview\nD=preview\nE=preview\n")
	mustWrite(".env.preview.local", "D=preview_local\nE=preview_local\n")
	explicit := filepath.Join(dir, "custom.env")
	mustWrite("custom.env", "E=explicit\nF=from_explicit\n")

	// Simulate process env (e.g. from mise.local.toml)
	t.Setenv("STRATUM_ENV_TEST_MISE", "from_mise")
	t.Setenv("A", "from_process_env")

	profiles := ResolveProfiles("", func(k string) (string, bool) {
		if k == "MISE_ENV" {
			return "preview", true
		}
		return "", false
	})
	if len(profiles) != 1 || profiles[0] != "preview" {
		t.Fatalf("ResolveProfiles = %v, want [preview]", profiles)
	}

	res, restore, err := LoadAndApply(Options{
		BaseDir:       dir,
		Profiles:      profiles,
		ExplicitFiles: []string{explicit},
	}, nil)
	if err != nil {
		t.Fatalf("LoadAndApply failed: %v", err)
	}
	defer restore()

	// Process env A MUST NOT be overwritten
	if got := os.Getenv("A"); got != "from_process_env" {
		t.Errorf("A = %q, want from_process_env", got)
	}
	checks := map[string]string{
		"B": "local",
		"C": "preview",
		"D": "preview_local",
		"E": "explicit",
		"F": "from_explicit",
	}
	for k, want := range checks {
		if got := os.Getenv(k); got != want {
			t.Errorf("env %s = %q, want %q", k, got, want)
		}
	}
	if len(res.LoadedFiles) != 5 {
		t.Errorf("LoadedFiles = %v, want 5 files", res.LoadedFiles)
	}

	// Verify restore cleans up applied keys
	restore()
	if _, ok := os.LookupEnv("F"); ok {
		t.Errorf("expected F to be unset after restore()")
	}
	if got := os.Getenv("A"); got != "from_process_env" {
		t.Errorf("expected pre-existing A to remain %q after restore()", got)
	}
}

func TestValidateProfileName_BlocksTraversal(t *testing.T) {
	bad := []string{"", ".", "..", "../prod", "a/b", `a\b`, "prod..evil", "bad space"}
	for _, b := range bad {
		if err := ValidateProfileName(b); !errors.Is(err, ErrInvalidProfile) {
			t.Errorf("ValidateProfileName(%q) = %v, want ErrInvalidProfile", b, err)
		}
	}
	good := []string{"preview", "production", "beta", "staging-eu", "v1.2_beta"}
	for _, g := range good {
		if err := ValidateProfileName(g); err != nil {
			t.Errorf("ValidateProfileName(%q) unexpected err: %v", g, err)
		}
	}
}

func TestReadEnvFileSafe_RejectsSymlinkAndMissingExplicit(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.env")
	if err := os.WriteFile(target, []byte("FOO=bar\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Missing explicit file must error
	if _, err := Load(Options{
		BaseDir:         dir,
		DisableAutoLoad: true,
		ExplicitFiles:   []string{filepath.Join(dir, "does-not-exist.env")},
	}); !errors.Is(err, ErrInvalidEnvFile) {
		t.Fatalf("expected ErrInvalidEnvFile for missing explicit file, got: %v", err)
	}

	// Symlink must be rejected on Unix
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, ".env")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(Options{BaseDir: dir}); err == nil {
			t.Fatalf("expected symlink .env to be rejected on unix")
		}
	}
}

func TestRegisterSensitive_RedactsTokensAndURLPasswords(t *testing.T) {
	red := secret.NewRedactor()
	RegisterSensitive(red, "TURSO_AUTH_TOKEN", "tok_super_secret_987")
	RegisterSensitive(red, "STRATUM_URL", "postgres://" + "app:" + "my_pg_pw_456@db.example.com:5432/app?sslmode=require")
	RegisterSensitive(red, "APP_NAME", "stratum")

	msg := red.Redact("failed connecting with tok_super_secret_987 and my_pg_pw_456 for stratum")
	if strings.Contains(msg, "tok_super_secret_987") || strings.Contains(msg, "my_pg_pw_456") {
		t.Fatalf("secret leaked after redaction: %q", msg)
	}
	if !strings.Contains(msg, "stratum") {
		t.Fatalf("non-secret value was over-redacted: %q", msg)
	}
}

func TestAuditFixes_ExpansionPrecedenceProcessWinsOverSameFile(t *testing.T) {
	dir := t.TempDir()
	// Process env (mise.local.toml) sets HOST=prod.db; .env defines HOST=local.db and URL using ${HOST}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("HOST=local.db\nURL=https://${HOST}/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Load(Options{
		BaseDir: dir,
		LookupEnv: func(k string) (string, bool) {
			if k == "HOST" {
				return "prod.db", true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got := res.Vars["URL"]; got != "https://prod.db/app" {
		t.Fatalf("process env must win over same-file localVars during expansion; got %q", got)
	}
}

func TestAuditFixes_InlineCommentAfterEqualsAndPOSIXDefaults(t *testing.T) {
	src := `
EMPTY_WITH_COMMENT= # this is a comment, not a value
HASH_LITERAL=#notacomment
EMPTY_SET=
DEFAULT_COLON=${EMPTY_SET:-fallback}
DEFAULT_DASH=${EMPTY_SET-fallback}
UNSET_DASH=${NEVER_SET-fallback}
COLON_IN_DEFAULT=${FOO-a:-b}
NESTED=${NEVER_SET:-${EMPTY_SET:-deep}}
`
	entries, err := Parse(src, ".env", nil)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	got := make(map[string]string, len(entries))
	for _, e := range entries {
		got[e.Key] = e.Value
	}
	if got["EMPTY_WITH_COMMENT"] != "" {
		t.Fatalf("EMPTY_WITH_COMMENT: expected empty string, got %q", got["EMPTY_WITH_COMMENT"])
	}
	if got["HASH_LITERAL"] != "#notacomment" {
		t.Fatalf("HASH_LITERAL: expected #notacomment, got %q", got["HASH_LITERAL"])
	}
	if got["DEFAULT_COLON"] != "fallback" {
		t.Fatalf("DEFAULT_COLON: expected fallback, got %q", got["DEFAULT_COLON"])
	}
	if got["DEFAULT_DASH"] != "" {
		t.Fatalf("DEFAULT_DASH (${EMPTY_SET-fallback} when set to empty): expected empty string, got %q", got["DEFAULT_DASH"])
	}
	if got["UNSET_DASH"] != "fallback" {
		t.Fatalf("UNSET_DASH: expected fallback, got %q", got["UNSET_DASH"])
	}
	if got["COLON_IN_DEFAULT"] != "a:-b" {
		t.Fatalf("COLON_IN_DEFAULT: expected a:-b, got %q", got["COLON_IN_DEFAULT"])
	}
	if got["NESTED"] != "deep" {
		t.Fatalf("NESTED: expected deep, got %q", got["NESTED"])
	}
}

func TestAuditFixes_ProfileLeadingTrailingDotRejected(t *testing.T) {
	for _, bad := range []string{".staging", "staging.", "..", ".local."} {
		if err := ValidateProfileName(bad); !errors.Is(err, ErrInvalidProfile) {
			t.Fatalf("ValidateProfileName(%q): expected ErrInvalidProfile, got %v", bad, err)
		}
	}
}

func TestAuditFixes_SecretRedactionEncodedURLAndKVDSNAndCaseInsensitiveQuery(t *testing.T) {
	r := secret.NewRedactor()
	// 1. Percent-encoded password in URL
	RegisterSensitive(r, "DATABASE_URL", "postgres://" + "admin:" + "p%40ss%2Fword@db.example.com/app?AUTHTOKEN=tok%2B123")
	out := r.Redact("err raw: postgres://" + "admin:" + "p%40ss%2Fword@db.example.com/app?AUTHTOKEN=tok%2B123 decoded: p@ss/word tok+123")
	for _, leak := range []string{"p%40ss%2Fword", "p@ss/word", "tok%2B123", "tok+123"} {
		if strings.Contains(out, leak) {
			t.Fatalf("secret %q leaked in redacted output: %s", leak, out)
		}
	}

	// 2. Keyword/value PostgreSQL DSN
	r2 := secret.NewRedactor()
	RegisterSensitive(r2, "DATABASE_URL", "host=db.internal user=app password=kv_super_secret dbname=prod")
	if strings.Contains(r2.Redact("failed: password=kv_super_secret"), "kv_super_secret") {
		t.Fatalf("keyword/value DSN password leaked")
	}

	// 3. Explicit --env-file missing wraps os.ErrNotExist
	_, err := Load(Options{ExplicitFiles: []string{filepath.Join(t.TempDir(), "missing.env")}, DisableAutoLoad: true})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected wrapped os.ErrNotExist for missing --env-file, got %v", err)
	}
}

func TestAuditFixes_LoadAndApplyRedactsPreExistingCustomSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MY_CUSTOM_API_SECRET", "from_mise_secret_999")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MY_CUSTOM_API_SECRET=fallback_secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := secret.NewRedactor()
	_, restore, err := LoadAndApply(Options{BaseDir: dir}, r)
	if err != nil {
		t.Fatalf("LoadAndApply failed: %v", err)
	}
	defer restore()
	if strings.Contains(r.Redact("leak: from_mise_secret_999"), "from_mise_secret_999") {
		t.Fatalf("pre-existing custom secret from process env was not registered in redactor")
	}
}
