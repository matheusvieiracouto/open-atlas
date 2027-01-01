package postgres_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
)

func createTempPGDBForSecTest(t *testing.T, adminDSN, prefix string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatalf("pg connect admin: %v", err)
	}
	dbName := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano()%1_000_000_000)
	if _, err := conn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, dbName)); err != nil {
		_ = conn.Close(ctx)
		t.Fatalf("CREATE DATABASE %s: %v", dbName, err)
	}
	_ = conn.Close(ctx)
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), adminDSN)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid()`, dbName))
		_, _ = c.Exec(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, dbName))
	})
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatalf("parse adminDSN: %v", err)
	}
	u.Path = "/" + dbName
	return u.String()
}

func TestEvalSQLStatementsDev_RejectsTxControlCommit(t *testing.T) {
	adminDSN := os.Getenv("STRATUM_TEST_PG_URL")
	if adminDSN == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run live PostgreSQL tests")
	}
	ctx := context.Background()
	devDSN := createTempPGDBForSecTest(t, adminDSN, "stratum_sec_txctl")

	_, err := postgres.EvalSQLStatementsDev(ctx, devDSN, []postgres.LabeledStmt{
		{Index: 1, SQL: "CREATE TABLE public.t1 (id integer PRIMARY KEY);"},
		{Index: 2, SQL: "COMMIT;"},
		{Index: 3, SQL: "CREATE TABLE public.t2 (id integer PRIMARY KEY);"},
	})
	if err == nil {
		t.Fatal("expected error when COMMIT; appears in dev-DB evaluation")
	}

	p := postgres.New()
	sess, err := p.Open(ctx, devDSN, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open dev db: %v", err)
	}
	defer sess.Close(ctx)
	empty, err := sess.Inspector().IsEmptyForDev(ctx)
	if err != nil {
		t.Fatalf("IsEmptyForDev: %v", err)
	}
	if !empty {
		t.Fatalf("dev DB was permanently mutated after COMMIT; injection!")
	}
}

func TestCheckSessionPinning_PreservesCustomApplicationName(t *testing.T) {
	adminDSN := os.Getenv("STRATUM_TEST_PG_URL")
	if adminDSN == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run live PostgreSQL tests")
	}
	ctx := context.Background()
	u, err := url.Parse(adminDSN)
	if err != nil {
		t.Fatalf("parse adminDSN: %v", err)
	}
	q := u.Query()
	q.Set("application_name", "stratum_custom_app")
	u.RawQuery = q.Encode()

	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)

	if err := postgres.CheckSessionPinning(ctx, conn); err != nil {
		t.Fatalf("CheckSessionPinning: %v", err)
	}
	var got string
	if err := conn.QueryRow(ctx, "SELECT current_setting('application_name')").Scan(&got); err != nil {
		t.Fatalf("query application_name: %v", err)
	}
	if got != "stratum_custom_app" {
		t.Fatalf("expected application_name to be preserved as %q, got %q", "stratum_custom_app", got)
	}
}
