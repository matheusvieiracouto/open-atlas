package postgres

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"stratum/pkg/provider"
)

// TestG13_R1_RecordAppliedUpdatesMetadataOnConflict verifies that RecordApplied and
// RecordInProgress update metadata columns on version conflict instead of silently
// discarding them (Round 1 adversarial finding).
func TestG13_R1_RecordAppliedUpdatesMetadataOnConflict(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run real PostgreSQL integration test")
	}

	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureStore: %v", err)
	}

	ver := "20261229999901"
	_ = sess.Executor().ExecNonTx(ctx, `DELETE FROM atlas_schema_revisions WHERE version = '`+ver+`'`)
	defer func() {
		_ = sess.Executor().ExecNonTx(ctx, `DELETE FROM atlas_schema_revisions WHERE version = '`+ver+`'`)
	}()

	t1 := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)

	// Initial in-progress row.
	if err := rs.RecordInProgress(ctx, provider.Revision{
		Version:         ver,
		Description:     "initial_desc",
		Type:            2,
		Applied:         1,
		Total:           3,
		ExecutedAt:      t1,
		ExecutionTimeNS: 100,
		ErrorStmt:       "SELECT 1;",
		Hash:            "hash_v1",
		PartialHashes:   []string{"ph1"},
		OperatorVersion: "stratum-0.1",
	}); err != nil {
		t.Fatalf("RecordInProgress(1): %v", err)
	}

	// Second RecordInProgress on same version must update metadata while preserving applied/partial_hashes.
	if err := rs.RecordInProgress(ctx, provider.Revision{
		Version:         ver,
		Description:     "updated_in_progress",
		Type:            2,
		Applied:         0,
		Total:           3,
		ExecutedAt:      t2,
		ExecutionTimeNS: 250,
		ErrorStmt:       "SELECT 2;",
		Hash:            "hash_v2",
		PartialHashes:   nil,
		OperatorVersion: "stratum-0.2",
	}); err != nil {
		t.Fatalf("RecordInProgress(2): %v", err)
	}

	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions(after in_progress): %v", err)
	}
	var found *provider.Revision
	for i := range revs {
		if revs[i].Version == ver {
			found = &revs[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("revision %s not found after RecordInProgress", ver)
	}
	if found.Description != "updated_in_progress" || found.Hash != "hash_v2" || found.OperatorVersion != "stratum-0.2" {
		t.Fatalf("RecordInProgress did not update metadata on conflict: %+v", *found)
	}
	if found.Applied != 1 || len(found.PartialHashes) != 1 || found.PartialHashes[0] != "ph1" || found.ExecutionTimeNS != 100 {
		t.Fatalf("RecordInProgress must preserve applied/partial_hashes/execution_time on conflict: %+v", *found)
	}

	// Parte A6: RecordApplied uses strict INSERT and MUST reject duplicate version.
	if err := rs.RecordApplied(ctx, nil, provider.Revision{
		Version:         ver,
		Description:     "final_desc",
		Type:            4,
		Applied:         3,
		Total:           3,
		ExecutedAt:      t2,
		ExecutionTimeNS: 999,
		Hash:            "hash_final",
		OperatorVersion: "stratum-0.3",
	}); err == nil {
		t.Fatalf("expected duplicate RecordApplied to fail (Parte A6 strict INSERT), got nil")
	}
}

// TestG13_R2_ExecutionTimeAccumulatesAcrossSteps verifies that PostgreSQL execution_time
// accumulates across RecordInProgress + RecordStepApplied steps and is never reset to 0 (Round 2 finding).
func TestG13_R2_ExecutionTimeAccumulatesAcrossSteps(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run real PostgreSQL integration test")
	}

	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	ver := "20261229999904"
	_ = sess.Executor().ExecNonTx(ctx, `DELETE FROM atlas_schema_revisions WHERE version = '`+ver+`'`)
	defer func() {
		_ = sess.Executor().ExecNonTx(ctx, `DELETE FROM atlas_schema_revisions WHERE version = '`+ver+`'`)
	}()

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for step := 1; step <= 3; step++ {
		if err := rs.RecordInProgress(ctx, provider.Revision{
			Version:         ver,
			Description:     "multi_step",
			Type:            provider.RevisionTypeExecute,
			Total:           3,
			ExecutedAt:      now,
			ExecutionTimeNS: 0,
			ErrorStmt:       "SELECT 1;",
			Hash:            "h",
			OperatorVersion: "stratum-test",
		}); err != nil {
			t.Fatalf("RecordInProgress step %d: %v", step, err)
		}
		if err := rs.RecordStepApplied(ctx, ver, step, "step_hash", 100_000_000); err != nil {
			t.Fatalf("RecordStepApplied step %d: %v", step, err)
		}
	}

	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	for _, r := range revs {
		if r.Version == ver {
			if r.ExecutionTimeNS != 300_000_000 {
				t.Fatalf("expected accumulated ExecutionTimeNS=300000000, got %d", r.ExecutionTimeNS)
			}
			return
		}
	}
	t.Fatalf("revision %s not found", ver)
}

// TestG13_R3_PostgresNormalizeTypePreservesQuotedCase verifies that PostgreSQL NormalizeType
// folds unquoted identifiers to lowercase while preserving case inside double-quoted identifiers
// (Round 3 finding).
func TestG13_R3_PostgresNormalizeTypePreservesQuotedCase(t *testing.T) {
	var h hooks
	got, err := h.NormalizeType(`public."MyType"`)
	if err != nil {
		t.Fatalf("NormalizeType: %v", err)
	}
	if got != `public."MyType"` {
		t.Fatalf("expected quoted identifier case preserved: got %q, want %q", got, `public."MyType"`)
	}
	got2, err := h.NormalizeType(`PUBLIC."MyType"`)
	if err != nil {
		t.Fatalf("NormalizeType: %v", err)
	}
	if got2 != `public."MyType"` {
		t.Fatalf("expected unquoted schema folded and quoted type preserved: got %q", got2)
	}
	got3, err := h.NormalizeType(`INTEGER`)
	if err != nil {
		t.Fatalf("NormalizeType: %v", err)
	}
	if got3 != `integer` {
		t.Fatalf("expected unquoted type folded to lowercase: got %q", got3)
	}
}

// TestG13_R5_PostgresCustomNamedNotNullUnsupported verifies that on PostgreSQL 18+,
// a custom-named NOT NULL constraint is flagged as UnsupportedObject rather than silently
// losing its constraint name (Round 5 finding).
func TestG13_R5_PostgresCustomNamedNotNullUnsupported(t *testing.T) {
	dsn := os.Getenv("STRATUM_TEST_PG_URL")
	if dsn == "" {
		t.Skip("SKIP-PG-UNAVAILABLE: set STRATUM_TEST_PG_URL to run real PostgreSQL integration test")
	}
	ctx := context.Background()
	p := New()
	sess, err := p.Open(ctx, dsn, provider.OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close(ctx)

	id, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	// Custom-named NOT NULL constraints (pg_constraint.contype='n') exist in PG 18+.
	if !strings.HasPrefix(id.EngineVersion, "18.") && !strings.HasPrefix(id.EngineVersion, "19.") {
		return
	}

	scName := "g13_r5_named_nn"
	_ = sess.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS `+scName+` CASCADE; CREATE SCHEMA `+scName+`;`)
	defer func() {
		_ = sess.Executor().ExecNonTx(ctx, `DROP SCHEMA IF EXISTS `+scName+` CASCADE;`)
	}()

	// PG-12B: standard validated/inheritable named NOT NULL is modeled in col.Extensions["pg_not_null_name"],
	// while NO INHERIT NOT NULL remains fail-closed in UnsupportedObjects.
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE `+scName+`.users (id integer PRIMARY KEY, email text CONSTRAINT email_nn NOT NULL, bio text CONSTRAINT bio_nn NOT NULL NO INHERIT);`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	sc, err := sess.Inspector().InspectSchema(ctx, scName, provider.InspectOptions{})
	if err != nil {
		t.Fatalf("InspectSchema: %v", err)
	}
	foundModeled := false
	for _, tbl := range sc.Tables {
		for _, col := range tbl.Columns {
			if col.Name == "email" && col.Extensions != nil && col.Extensions["pg_not_null_name"] == "email_nn" {
				foundModeled = true
			}
		}
	}
	if !foundModeled {
		t.Fatalf("expected modeled named NOT NULL constraint 'email_nn' in col.Extensions, got %+v", sc.Tables)
	}
	foundUnsup := false
	for _, u := range sc.UnsupportedObjects {
		if u.Kind == "not_null_constraint_custom" && u.Name == "bio_nn" {
			foundUnsup = true
			break
		}
	}
	if !foundUnsup {
		t.Fatalf("expected NO INHERIT NOT NULL constraint 'bio_nn' in UnsupportedObjects, got %+v", sc.UnsupportedObjects)
	}
}
