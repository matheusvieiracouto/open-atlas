package postgres

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func TestAuditPG_DrainReadyFKsWaitsForFutureUniqueIndex(t *testing.T) {
	req := plan.PlanRequest{
		TargetIdentity: plan.TargetIdentity{EngineVersion: "19.0"},
		Changes: []plan.Change{
			{
				Kind:       plan.ChangeAddForeignKey,
				Schema:     "public",
				ParentName: "orders",
				ObjectName: "fk_orders_user_email",
				Payload: &schema.ForeignKey{
					Name:       "fk_orders_user_email",
					Columns:    []string{"user_email"},
					RefSchema:  "public",
					RefTable:   "users",
					RefColumns: []string{"email"},
				},
			},
			{
				Kind:       plan.ChangeAddIndex,
				Schema:     "public",
				ParentName: "users",
				ObjectName: "uq_users_email",
				Payload: &schema.Index{
					Name:   "uq_users_email",
					Unique: true,
					Parts:  []schema.IndexPart{{Column: "email"}},
				},
			},
		},
	}
	// concurrentIdx=true forces a TxModeNone group for ChangeAddIndex, triggering drainReadyFKs(idx) before it.
	groups, err := renderGroupsExpanded(context.Background(), req, true)
	if err != nil {
		t.Fatalf("renderGroupsExpanded failed: %v", err)
	}
	fkPos, idxPos := -1, -1
	pos := 0
	for _, g := range groups {
		for _, op := range g.Operations {
			if strings.Contains(op.SQL, `ADD CONSTRAINT "fk_orders_user_email" FOREIGN KEY`) {
				fkPos = pos
			}
			if strings.Contains(op.SQL, `CREATE UNIQUE INDEX CONCURRENTLY "uq_users_email"`) {
				idxPos = pos
			}
			pos++
		}
	}
	if idxPos < 0 || fkPos < 0 {
		t.Fatalf("expected both unique index (%d) and FK (%d) ops", idxPos, fkPos)
	}
	if fkPos < idxPos {
		t.Fatalf("deferred FK drained prematurely before future UNIQUE INDEX: fkPos=%d idxPos=%d", fkPos, idxPos)
	}
}

func TestAuditPG_BuildCreateIndexMultilineExprAndWhere(t *testing.T) {
	ix := &schema.Index{
		Name: "ix_ev_multiline",
		Parts: []schema.IndexPart{
			{Expr: "lower(\n  email\n)"},
		},
		Where: "status = 'open'\n  AND deleted_at IS NULL",
	}
	sqlStr, err := buildCreateIndexSQL("public", "events", ix, false)
	if err != nil {
		t.Fatalf("expected multiline index expr and WHERE to succeed, got: %v", err)
	}
	if !strings.Contains(sqlStr, `CREATE INDEX "ix_ev_multiline"`) {
		t.Fatalf("unexpected SQL: %s", sqlStr)
	}
}

func TestAuditPG_SCRAMSecretFileSizeLimit(t *testing.T) {
	bigPath := filepath.Join(t.TempDir(), "huge.secret")
	if err := os.WriteFile(bigPath, make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveSecretRefToSCRAM(plan.SecretRef{Source: "file", Key: bigPath})
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("expected oversized secret file to be rejected, got: %v", err)
	}
}

func TestAuditPG_Live_MigMuRace_TimeoutRestore_And_PartitionInheritance(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: STRATUM_TEST_PG_URL not set")
	}
	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{StatementTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	exec := sess.Executor()
	revs := sess.RevisionStore()

	// 1. Concurrent ExecNonTx calls under -race must not race on migConn.
	if err := revs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := exec.ExecNonTx(ctx, "SELECT 1"); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent migConn op failed: %v", e)
	}

	// 2. SET statement_timeout = 0 + RESET statement_timeout must restore opts.StatementTimeout (5s).
	if err := exec.ExecNonTx(ctx, "SET statement_timeout = 0;"); err != nil {
		t.Fatalf("SET statement_timeout=0: %v", err)
	}
	if err := exec.ExecNonTx(ctx, "RESET statement_timeout;"); err != nil {
		t.Fatalf("RESET statement_timeout: %v", err)
	}
	tx, err := exec.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	var st string
	if err := tx.QueryRow(ctx, "SHOW statement_timeout").Scan(&st); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("SHOW statement_timeout: %v", err)
	}
	_ = tx.Rollback(ctx)
	if st != "5s" {
		t.Fatalf("expected statement_timeout to be restored to 5s, got %q", st)
	}

	// 3. Partitioned table with child partition must NOT produce false-positive UnsupportedObject{Kind: "inheritance"}.
	scName := "audit_part_inh_test"
	_ = exec.ExecNonTx(ctx, `DROP SCHEMA IF EXISTS `+quoteIdent(scName)+` CASCADE`)
	if err := exec.ExecNonTx(ctx, `CREATE SCHEMA `+quoteIdent(scName)); err != nil {
		t.Fatalf("CREATE SCHEMA: %v", err)
	}
	defer func() {
		_ = exec.ExecNonTx(context.Background(), `DROP SCHEMA IF EXISTS `+quoteIdent(scName)+` CASCADE`)
	}()
	if err := exec.ExecNonTx(ctx, `CREATE TABLE `+quoteIdent(scName)+`.logs (id INT, created_at INT) PARTITION BY RANGE (created_at)`); err != nil {
		t.Fatalf("CREATE TABLE partitioned: %v", err)
	}
	if err := exec.ExecNonTx(ctx, `CREATE TABLE `+quoteIdent(scName)+`.logs_2026 PARTITION OF `+quoteIdent(scName)+`.logs FOR VALUES FROM (2026) TO (2027)`); err != nil {
		t.Fatalf("CREATE TABLE child partition: %v", err)
	}
	sc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema: %v", err)
	}
	for _, u := range sc.UnsupportedObjects {
		if u.Kind == "inheritance" {
			t.Fatalf("unexpected false-positive inheritance UnsupportedObject on partitioned table: %+v", u)
		}
	}
}
