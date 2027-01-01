package atlasoracle

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"

	"stratum/pkg/cli"
	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
)

func TestAtlasOracle_PostgresMigrateDiffDir_ValidInAtlasCE(t *testing.T) {
	adminDSN := os.Getenv("STRATUM_TEST_PG_URL")
	if adminDSN == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run PostgreSQL Atlas CE oracle test")
	}

	ctx := context.Background()
	p := postgres.New()
	adminSess, err := p.Open(ctx, adminDSN, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open admin PG: %v", err)
	}
	dbName := fmt.Sprintf("stratum_ora_dev_%d", time.Now().UnixNano()%1_000_000_000)
	if err := adminSess.Executor().ExecNonTx(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, dbName)); err != nil {
		_ = adminSess.Close(ctx)
		t.Fatalf("CREATE DATABASE: %v", err)
	}
	_ = adminSess.Close(ctx)
	t.Cleanup(func() {
		s, err := p.Open(context.Background(), adminDSN, provider.OpenOptions{})
		if err != nil {
			return
		}
		defer s.Close(context.Background())
		_ = s.Executor().ExecNonTx(context.Background(), fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid()`, dbName))
		_ = s.Executor().ExecNonTx(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, dbName))
	})

	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + dbName
	devDSN := u.String()

	tmp := t.TempDir()
	migDir := filepath.Join(tmp, "migrations")
	schemaSQL := filepath.Join(tmp, "schema.sql")
	if err := os.WriteFile(schemaSQL, []byte(`
		CREATE TABLE public.accounts (
			id integer PRIMARY KEY,
			email text NOT NULL,
			balance integer NOT NULL DEFAULT 0 CHECK (balance >= 0)
		);
		CREATE UNIQUE INDEX idx_accounts_email ON public.accounts (email);
	`), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := cli.Run([]string{"migrate", "diff", "pg_init", "--dir", "file://" + migDir, "--to", "file://" + schemaSQL, "--dev-url", devDSN}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("stratum migrate diff (PG) failed (code=%d): %s", code, errBuf.String())
	}

	// Verify generated PG migration directory + atlas.sum with Atlas CE's own migrate.Validate!
	ldir, err := migrate.NewLocalDir(migDir)
	if err != nil {
		t.Fatalf("Atlas CE NewLocalDir: %v", err)
	}
	if err := migrate.Validate(ldir); err != nil {
		t.Fatalf("Atlas CE migrate.Validate rejected Stratum PG migration dir: %v", err)
	}
}
