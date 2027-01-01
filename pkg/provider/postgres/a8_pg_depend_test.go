package postgres_test

import (
	"context"
	"os"
	"testing"

	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
)

func TestA8_PGDependAndUnmodeledProperties(t *testing.T) {
	pgURL := os.Getenv("STRATUM_TEST_PG_URL")
	if pgURL == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: STRATUM_TEST_PG_URL not set")
	}
	ctx := context.Background()
	prov := postgres.New()
	sess, err := prov.Open(ctx, pgURL, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sess.Close(ctx)

	runCase := func(name string, setupSQL []string, expectUnsupported bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			scName := "a8_" + name
			_ = sess.Executor().ExecNonTx(ctx, `DROP PUBLICATION IF EXISTS pub_`+scName)
			_ = sess.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS `+scName+` CASCADE`)
			if err := sess.Executor().ExecNonTx(ctx, `CREATE SCHEMA `+scName); err != nil {
				t.Fatalf("create schema: %v", err)
			}
			defer func() {
				_ = sess.Executor().ExecNonTx(ctx, `DROP PUBLICATION IF EXISTS pub_`+scName)
				_ = sess.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS `+scName+` CASCADE`)
			}()
			for _, q := range setupSQL {
				if err := sess.Executor().ExecNonTx(ctx, q); err != nil {
					t.Fatalf("setup %q: %v", q, err)
				}
			}
			sc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
			if err != nil {
				t.Fatalf("InspectSchema: %v", err)
			}
			if expectUnsupported && len(sc.UnsupportedObjects) == 0 {
				t.Fatalf("case %s: expected UnsupportedObjects > 0, got 0 (tables=%d)", name, len(sc.Tables))
			}
			if !expectUnsupported && len(sc.UnsupportedObjects) != 0 {
				t.Fatalf("case %s: expected 0 UnsupportedObjects for clean table, got %+v", name, sc.UnsupportedObjects)
			}
		})
	}

	runCase("clean_control", []string{
		`CREATE TABLE a8_clean_control.t (id INT PRIMARY KEY, name TEXT NOT NULL DEFAULT 'ok')`,
	}, false)

	runCase("extended_stats", []string{
		`CREATE TABLE a8_extended_stats.t (id INT PRIMARY KEY, a INT, b INT)`,
		`CREATE STATISTICS a8_extended_stats.st_ab ON a, b FROM a8_extended_stats.t`,
	}, true)

	runCase("attstattarget", []string{
		`CREATE TABLE a8_attstattarget.t (id INT PRIMARY KEY, a INT)`,
		`ALTER TABLE a8_attstattarget.t ALTER COLUMN a SET STATISTICS 500`,
	}, true)

	runCase("indisclustered", []string{
		`CREATE TABLE a8_indisclustered.t (id INT PRIMARY KEY, a INT)`,
		`CLUSTER a8_indisclustered.t USING t_pkey`,
	}, true)

	runCase("publication_rel", []string{
		`CREATE TABLE a8_publication_rel.t (id INT PRIMARY KEY, a INT)`,
		`CREATE PUBLICATION pub_a8_publication_rel FOR TABLE a8_publication_rel.t`,
	}, true)

	runCase("schema_comment", []string{
		`CREATE TABLE a8_schema_comment.t (id INT PRIMARY KEY)`,
		`COMMENT ON SCHEMA a8_schema_comment IS 'documented schema'`,
	}, true)

	runCase("custom_domain_type", []string{
		`CREATE DOMAIN a8_custom_domain_type.posint AS int CHECK (VALUE > 0)`,
	}, true)
}
