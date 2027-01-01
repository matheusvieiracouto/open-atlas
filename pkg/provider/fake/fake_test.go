package fake

import (
	"context"
	"errors"
	"testing"

	"stratum/pkg/diff"
	"stratum/pkg/executor"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/conformance"
	"stratum/pkg/schema"
)

func TestContract_FakeProvider4Axes_G1(t *testing.T) {
	p := NewRestrictedBatchProvider()
	conformance.RunSuite(t, p, "fake-d1://test", provider.OpenOptions{})

	ctx := context.Background()
	sess, err := p.Open(ctx, "fake-d1://test", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	id, _ := sess.Identity(ctx)
	if id.Capabilities.InteractiveTx || id.Capabilities.LocalFile || id.Capabilities.SupportsLockFile || id.Capabilities.SupportsForeignKeyOff {
		t.Fatalf("RestrictedBatchProvider must not claim interactive tx/local file/lockfile/fk_off: %+v", id.Capabilities)
	}
	if sess.BackupProvider() != nil {
		t.Fatalf("RestrictedBatchProvider must return nil BackupProvider")
	}

	// Verify batch atomic commit (ignoring cleanup statements recorded by conformance.RunSuite)
	beforeBatches := len(p.AppliedBatches())
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = tx.Exec(ctx, "CREATE TABLE t1 (id INT)")
	_ = tx.Exec(ctx, "CREATE INDEX idx_t1 ON t1(id)")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	gotBatches := p.AppliedBatches()[beforeBatches:]
	if len(gotBatches) != 1 || len(gotBatches[0]) != 2 {
		t.Fatalf("expected 1 atomic batch of 2 stmts, got %+v", gotBatches)
	}

	// Verify rebuild blocked when FK ON DELETE CASCADE exists and SupportsForeignKeyOff == false
	eng := diff.NewEngine()
	from := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{Name: "users", Columns: []*schema.Column{{Name: "id", Type: "INTEGER"}}},
				{
					Name: "orders",
					Columns: []*schema.Column{
						{Name: "id", Type: "INTEGER"},
						{Name: "user_id", Type: "INTEGER"},
					},
					ForeignKeys: []*schema.ForeignKey{
						{Columns: []string{"user_id"}, RefTable: "users", RefColumns: []string{"id"}, OnDelete: "CASCADE"},
					},
				},
			},
		}},
	}
	to := &schema.Realm{
		Schemas: []*schema.Schema{{
			Name: "main",
			Tables: []*schema.Table{
				{
					Name: "users",
					Columns: []*schema.Column{
						{Name: "id", Type: "INTEGER"},
						{Name: "email", Type: "TEXT"},
					},
				},
				from.Schemas[0].Tables[1],
			},
		}},
	}
	_, err = eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    "0.1.0-dev",
		TargetIdentity: id,
		FromState:      from,
		ToState:        to,
	}, p.DiffHooks(), p.PlanRenderer())
	if !errors.Is(err, provider.ErrRebuildBlockedByCascade) {
		t.Fatalf("expected ErrRebuildBlockedByCascade, got %v", err)
	}
}

func TestExecutor_AutoCommitDDLMidFailureAndDBOnlyResume(t *testing.T) {
	conformance.RunSuite(t, NewAutoCommitDDLProvider(), "fake-mysql://conformance", provider.OpenOptions{})
	p := NewAutoCommitDDLProvider()

	ctx := context.Background()
	stmts := []string{
		"CREATE TABLE step1_users (id INT PRIMARY KEY);",
		"CREATE TABLE step2_orders (id INT PRIMARY KEY);",
		"CREATE TABLE step3_items (id INT PRIMARY KEY);",
	}

	// Inject failure on statement 2 during Machine A's run
	p.InjectFaultOnce("step2_orders")

	sessA, err := p.Open(ctx, "fake-mysql://test", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	err = executor.ApplyNonTxWithResume(ctx, sessA, "202612290001", "init_tables", stmts, nil)
	if err == nil {
		t.Fatalf("expected simulated failure on step 2")
	}
	_ = sessA.Close(ctx)

	// Verify DB state after mid-failure: step 1 committed, revision records applied=1 and error_stmt=step2
	if len(p.ExecutedDDL()) != 1 || p.ExecutedDDL()[0] != stmts[0] {
		t.Fatalf("expected only stmt 1 executed before failure, got %v", p.ExecutedDDL())
	}

	// Machine B opens a brand-new session with ZERO local files and resumes strictly from DB revisions!
	sessB, err := p.Open(ctx, "fake-mysql://test", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sessB.Close(ctx)

	revs, err := sessB.RevisionStore().ListRevisions(ctx)
	if err != nil || len(revs) != 1 || revs[0].Applied != 1 || revs[0].ErrorStmt != stmts[1] {
		t.Fatalf("unexpected DB revision state before resume: %+v, err=%v", revs, err)
	}

	if err := executor.ApplyNonTxWithResume(ctx, sessB, "202612290001", "init_tables", stmts, nil); err != nil {
		t.Fatalf("DB-only resume on Machine B failed: %v", err)
	}

	// Verify step 1 was NOT re-executed; total executed DDL is exactly [step1, step2, step3]
	got := p.ExecutedDDL()
	if len(got) != 3 || got[0] != stmts[0] || got[1] != stmts[1] || got[2] != stmts[2] {
		t.Fatalf("expected exact 3 statements without re-running step 1, got %v", got)
	}
	revs, _ = sessB.RevisionStore().ListRevisions(ctx)
	if revs[0].Applied != 3 || revs[0].Error != "" || revs[0].ErrorStmt != "" {
		t.Fatalf("expected clean completed revision after resume, got %+v", revs[0])
	}
}
