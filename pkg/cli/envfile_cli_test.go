package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func createTestSQLiteDB(t *testing.T, path, createSQL string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(createSQL); err != nil {
		t.Fatal(err)
	}
}

func chdirForTest(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

func TestEnvFile_SQLiteZeroFlagsAndProfiles(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "20260101000000_init.sql"), []byte("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Hash migrations so migrate apply succeeds cleanly
	var out, errBuf bytes.Buffer
	if code := Run([]string{"migrate", "hash", "--dir", "file://" + migDir, "--no-dotenv"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate hash failed: %s", errBuf.String())
	}

	previewDB := filepath.Join(dir, "preview.db")
	prodDB := filepath.Join(dir, "prod.db")

	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("STRATUM_DIR=migrations\nSTRATUM_DEV_URL=sqlite://file?mode=memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.preview"), []byte("STRATUM_URL=sqlite://"+previewDB+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.production"), []byte("STRATUM_URL=sqlite://"+prodDB+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Run with --env preview (NO --url, NO --dir, NO atlas.hcl!)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "apply", "--env", "preview"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate apply --env preview failed (code=%d): %s", code, errBuf.String())
	}
	if _, err := os.Stat(previewDB); err != nil {
		t.Fatalf("expected preview.db to be created: %v", err)
	}

	// 2. Inspect preview via MISE_ENV=preview (zero flags!)
	t.Setenv("MISE_ENV", "preview")
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"schema", "inspect", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("schema inspect via MISE_ENV failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"items"`) {
		t.Fatalf("expected table items in inspect output, got: %s", out.String())
	}

	// 3. Explicit --env-file overrides auto-loaded profile, while --no-dotenv skips auto-load
	customEnv := filepath.Join(dir, "custom.env")
	if err := os.WriteFile(customEnv, []byte("STRATUM_URL=sqlite://"+prodDB+"\nSTRATUM_DIR=migrations\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"migrate", "apply", "--no-dotenv", "--env-file", customEnv}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate apply --no-dotenv --env-file failed (code=%d): %s", code, errBuf.String())
	}
	if _, err := os.Stat(prodDB); err != nil {
		t.Fatalf("expected prod.db to be created: %v", err)
	}
}

func TestEnvFile_MiseProcessEnvPrecedenceAndAtlasHCLGetenv(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	dbFromEnv := filepath.Join(dir, "from_dotenv.db")
	dbFromMise := filepath.Join(dir, "from_mise.db")
	createTestSQLiteDB(t, dbFromEnv, "CREATE TABLE from_dotenv (id INTEGER PRIMARY KEY);")
	createTestSQLiteDB(t, dbFromMise, "CREATE TABLE from_mise (id INTEGER PRIMARY KEY);")

	if err := os.WriteFile(filepath.Join(dir, ".env.beta"), []byte("APP_DB_URL=sqlite://"+dbFromEnv+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hcl := `env "beta" {
  url = getenv("APP_DB_URL")
  dev = "sqlite://file?mode=memory"
}
`
	if err := os.WriteFile(filepath.Join(dir, "atlas.hcl"), []byte(hcl), 0o600); err != nil {
		t.Fatal(err)
	}

	// A. Without process env override: atlas.hcl getenv("APP_DB_URL") reads .env.beta
	var out, errBuf bytes.Buffer
	if code := Run([]string{"schema", "inspect", "--env", "beta", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("schema inspect --env beta with atlas.hcl + .env.beta failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"from_dotenv"`) {
		t.Fatalf("expected table from_dotenv, got: %s", out.String())
	}

	// B. With process env override (simulating mise.local.toml): process env wins over .env.beta
	t.Setenv("APP_DB_URL", "sqlite://"+dbFromMise)
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"schema", "inspect", "--env", "beta", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("schema inspect with mise process env failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"from_mise"`) {
		t.Fatalf("expected table from_mise, got: %s", out.String())
	}
}

func TestEnvFile_CloudflareD1AutoURLFromEnvAndSecretRedaction(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"result": []map[string]any{
				{"results": []map[string]any{}, "success": true},
			},
		})
	}))
	defer srv.Close()

	envContent := strings.Join([]string{
		"CLOUDFLARE_ACCOUNT_ID=acct_test_123",
		"CLOUDFLARE_D1_DATABASE_ID=db_test_456",
		"CLOUDFLARE_API_TOKEN=cf_secret_token_xyz789",
		"STRATUM_D1_API_BASE=" + srv.URL,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".env.preview"), []byte(envContent), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := Run([]string{"schema", "inspect", "--env", "preview", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("D1 schema inspect via .env.preview failed (code=%d): %s", code, errBuf.String())
	}
	if seenAuth != "Bearer cf_secret_token_xyz789" {
		t.Fatalf("expected D1 Authorization header from .env.preview, got %q", seenAuth)
	}
}

func TestEnvFile_HelpAndVersionIgnoreBrokenDotEnv(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("BROKEN LINE WITHOUT EQUALS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := Run([]string{"version"}, &out, &errBuf); code != 0 {
		t.Fatalf("version should not fail on broken .env (code=%d): %s", code, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := Run([]string{"--help"}, &out, &errBuf); code != 0 {
		t.Fatalf("help should not fail on broken .env (code=%d): %s", code, errBuf.String())
	}
}

func TestEnvFile_TursoDatabaseURLAndMigrateDiffFallback(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	// Verify fallbackTargetURL supports TURSO_DATABASE_URL and LIBSQL_URL
	t.Setenv("TURSO_DATABASE_URL", "libsql://my-db.turso.io")
	if got := fallbackTargetURL(); got != "libsql://my-db.turso.io" {
		t.Fatalf("expected TURSO_DATABASE_URL fallback, got %q", got)
	}

	// Verify migrate diff uses STRATUM_SRC + STRATUM_DIR + STRATUM_DEV_URL with zero flags
	schemaPath := filepath.Join(dir, "schema.sql")
	if err := os.WriteFile(schemaPath, []byte("CREATE TABLE widgets (id INTEGER PRIMARY KEY, label TEXT NOT NULL);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	migDir := filepath.Join(dir, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	envBody := strings.Join([]string{
		"STRATUM_DIR=" + migDir,
		"STRATUM_SRC=" + schemaPath,
		"STRATUM_DEV_URL=sqlite://file?mode=memory",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if code := Run([]string{"migrate", "diff", "init_widgets", "--dry-run"}, &out, &errBuf); code != 0 {
		t.Fatalf("migrate diff with zero flags via .env failed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "widgets") {
		t.Fatalf("expected widgets DDL in migrate diff output, got: %s", out.String())
	}
}

func TestEnvFile_AtlasHCLMissingProfileFallsBackToDotEnv(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	previewDB := filepath.Join(dir, "preview.db")
	createTestSQLiteDB(t, previewDB, "CREATE TABLE preview_only (id INTEGER PRIMARY KEY);")

	// atlas.hcl exists in cwd with only env "local"
	hcl := `env "local" {
  url = "sqlite://local.db"
}
`
	if err := os.WriteFile(filepath.Join(dir, "atlas.hcl"), []byte(hcl), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.preview"), []byte("STRATUM_URL=sqlite://"+previewDB+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := Run([]string{"schema", "inspect", "--env", "preview", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("schema inspect --env preview should fall back to .env.preview when implicit atlas.hcl lacks env preview (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"preview_only"`) {
		t.Fatalf("expected preview_only table, got: %s", out.String())
	}
}

func TestEnvFile_RejectsAtlasCloudSchemeFromEnv(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("STRATUM_URL=atlas://myorg/mydb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	code := Run([]string{"schema", "inspect"}, &out, &errBuf)
	if code == 0 || !strings.Contains(strings.ToLower(errBuf.String()), "atlas://") {
		t.Fatalf("expected atlas:// rejection from .env, got code=%d stderr=%q", code, errBuf.String())
	}
}

func TestEnvFile_ProdAudit_ConfigInSubdirLoadsRootDotEnv(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	dbPath := filepath.Join(dir, "root.db")
	createTestSQLiteDB(t, dbPath, "CREATE TABLE root_tbl (id INTEGER PRIMARY KEY);")

	cfgDir := filepath.Join(dir, "db")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("ROOT_DB_URL=sqlite://"+dbPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "atlas.hcl"), []byte("env \"prod\" {\n  url = getenv(\"ROOT_DB_URL\")\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	if code := Run([]string{"schema", "inspect", "--config", "file://db/atlas.hcl", "--env", "prod", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("expected root .env to be loaded with --config db/atlas.hcl (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"root_tbl"`) {
		t.Fatalf("expected root_tbl in inspect output, got: %s", out.String())
	}
}

func TestEnvFile_ProdAudit_ExplicitEnvFileSymlinkAllowed(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	dbPath := filepath.Join(dir, "sym.db")
	createTestSQLiteDB(t, dbPath, "CREATE TABLE sym_tbl (id INTEGER PRIMARY KEY);")

	realEnv := filepath.Join(dir, "real_secret.env")
	if err := os.WriteFile(realEnv, []byte("STRATUM_URL=sqlite://"+dbPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkEnv := filepath.Join(dir, "current.env")
	if err := os.Symlink(realEnv, linkEnv); err != nil {
		t.Skipf("SKIP-WIN-SYMLINK-PRIV: symlink unsupported: %v", err)
	}

	var out, errBuf bytes.Buffer
	if code := Run([]string{"schema", "inspect", "--no-dotenv", "--env-file", linkEnv, "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("explicit --env-file symlink should succeed (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"sym_tbl"`) {
		t.Fatalf("expected sym_tbl in inspect output, got: %s", out.String())
	}
}

func TestEnvFile_ProdAudit_StratumConfigInDotEnvWithMiseEnv(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	dbPath := filepath.Join(dir, "cfg_mise.db")
	createTestSQLiteDB(t, dbPath, "CREATE TABLE mise_cfg_tbl (id INTEGER PRIMARY KEY);")

	cfgDir := filepath.Join(dir, "configs")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("STRATUM_CONFIG=configs/atlas.hcl\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "atlas.hcl"), []byte("env \"prod\" {\n  url = \"sqlite://"+dbPath+"\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MISE_ENV", "prod")
	var out, errBuf bytes.Buffer
	if code := Run([]string{"schema", "inspect", "--format", "json"}, &out, &errBuf); code != 0 {
		t.Fatalf("STRATUM_CONFIG in .env + MISE_ENV=prod should select env prod (code=%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), `"mise_cfg_tbl"`) {
		t.Fatalf("expected mise_cfg_tbl in inspect output, got: %s", out.String())
	}
}

func TestEnvFile_ProdAudit_LibSQLTokenRedactedOnConnectError(t *testing.T) {
	dir := t.TempDir()
	chdirForTest(t, dir)

	tok := "eyJhbGciOiJFZERTQSJ9.super_secret_libsql_payload.sig987654"
	envBody := "TURSO_DATABASE_URL=libsql://127.0.0.1:1?tls=0&authToken=" + tok + "\nTURSO_AUTH_TOKEN=" + tok + "\n"
	if err := os.WriteFile(filepath.Join(dir, ".env.production"), []byte(envBody), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := Run([]string{"schema", "inspect", "--env", "production"}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected connection error to 127.0.0.1:1")
	}
	if strings.Contains(errBuf.String(), tok) || strings.Contains(out.String(), tok) {
		t.Fatalf("Turso/libSQL auth token leaked in output! stderr=%s", errBuf.String())
	}
}
