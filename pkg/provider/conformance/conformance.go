// Package conformance provides a reusable contract conformance test suite
// that validates any Provider implementation against REQ-PRV-001.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

// RunSuite validates core provider lifecycle, identity, inspector, locker
// (including mutual exclusion across two sessions), executor (including
// rejecting unsupported typed ops), revision store crash/resume round-trip
// (with cleanup of synthetic test revisions), and canceled-context close behavior.
// Returns via t.Fatal on any contract violation.
func RunSuite(t *testing.T, p provider.Provider, dsn string, opts provider.OpenOptions) {
	t.Helper()
	if err := Check(p, dsn, opts); err != nil {
		t.Fatalf("conformance failed for %s: %v", p.Name(), err)
	}
}

// Check runs all contract assertions and returns the first violation as an error.
// Exposed separately so negative tests can verify defective providers are rejected.
func Check(p provider.Provider, dsn string, opts provider.OpenOptions) error {
	ctx := context.Background()

	if p == nil {
		return errors.New("Provider must be non-nil")
	}
	if p.Name() == "" {
		return errors.New("Provider.Name() must be non-empty")
	}
	if p.Dialect() == "" {
		return errors.New("Provider.Dialect() must be non-empty")
	}
	if p.DiffHooks() == nil {
		return errors.New("Provider.DiffHooks() must be non-nil")
	}
	if p.PlanRenderer() == nil {
		return errors.New("Provider.PlanRenderer() must be non-nil")
	}

	sess, err := p.Open(ctx, dsn, opts)
	if err != nil {
		return errors.New("Provider.Open failed: " + err.Error())
	}
	closed := false
	defer func() {
		if !closed {
			_ = sess.Close(ctx)
		}
	}()

	id, err := sess.Identity(ctx)
	if err != nil {
		return errors.New("Session.Identity failed: " + err.Error())
	}
	if id.Dialect == "" || id.Engine == "" || id.DatabaseID == "" {
		return errors.New("TargetIdentity missing required fields (dialect, engine, database_id)")
	}
	if !id.Capabilities.LocalFile && sess.BackupProvider() != nil && id.Strategy.Backup == "vacuum-into-online-api" {
		return errors.New("non-local provider cannot claim local vacuum-into backup strategy")
	}

	if sess.Inspector() == nil {
		return errors.New("Session.Inspector() must be non-nil")
	}
	if sess.Executor() == nil {
		return errors.New("Session.Executor() must be non-nil")
	}
	if sess.Locker() == nil {
		return errors.New("Session.Locker() must be non-nil")
	}
	if sess.RevisionStore() == nil {
		return errors.New("Session.RevisionStore() must be non-nil")
	}

	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		return errors.New("Inspector.InspectRealm failed: " + err.Error())
	}
	if realm == nil {
		return errors.New("Inspector.InspectRealm returned nil realm")
	}
	emptyBefore, err := sess.Inspector().IsEmptyForDev(ctx)
	if err != nil {
		return errors.New("Inspector.IsEmptyForDev failed: " + err.Error())
	}
	// If realm already has user tables, IsEmptyForDev must NOT falsely report empty.
	for _, sc := range realm.Schemas {
		if len(sc.Tables) > 0 && emptyBefore {
			return fmt.Errorf("Inspector.IsEmptyForDev returned true while schema %q has %d table(s)", sc.Name, len(sc.Tables))
		}
	}

	// ExecuteTypedOp MUST reject unknown/unsupported typed operations instead of silently succeeding (noop).
	if err := sess.Executor().ExecuteTypedOp(ctx, nil, plan.TypedOperation{
		Kind: plan.TypedOpKind("__stratum_conformance_invalid_op__"),
	}, nil); err == nil {
		return errors.New("Executor.ExecuteTypedOp must return error for unsupported operation (noop Executor rejected)")
	}

	// Locker MUST either acquire+unlock or explicitly return ErrLockUnsupported.
	// While holding lock:
	// 1. A second session MUST NOT be able to acquire the same lock immediately (rejects fake lock).
	// 2. BeginAtomic MUST work if InteractiveTx is supported.
	unlock, err := sess.Locker().Acquire(ctx, "conformance-lock", 2*time.Second)
	if err != nil && !errors.Is(err, provider.ErrLockUnsupported) {
		return errors.New("Locker.Acquire unexpected error: " + err.Error())
	}
	if unlock != nil {
		sess2, err2 := p.Open(ctx, dsn, opts)
		if err2 != nil {
			_ = unlock(ctx)
			return errors.New("second Provider.Open for lock mutual-exclusion check failed: " + err2.Error())
		}
		unlock2, acqErr2 := sess2.Locker().Acquire(ctx, "conformance-lock", 200*time.Millisecond)
		if acqErr2 == nil && unlock2 != nil {
			_ = unlock2(ctx)
			_ = sess2.Close(ctx)
			_ = unlock(ctx)
			return errors.New("Locker failed mutual exclusion: second session acquired lock while first session held it (fake lock rejected)")
		}
		// G1.3 Item 5/8: timeout==0 must return error immediately (never hang or acquire held lock).
		t0Done := make(chan error, 1)
		go func() {
			u0, e0 := sess2.Locker().Acquire(ctx, "conformance-lock", 0)
			if e0 == nil && u0 != nil {
				_ = u0(ctx)
			}
			t0Done <- e0
		}()
		select {
		case e0 := <-t0Done:
			if e0 == nil {
				_ = sess2.Close(ctx)
				_ = unlock(ctx)
				return errors.New("Locker failed timeout==0 contract: acquired already-held lock")
			}
		case <-time.After(1 * time.Second):
			_ = sess2.Close(ctx)
			_ = unlock(ctx)
			return errors.New("Locker failed timeout==0 contract: hung instead of returning immediately")
		}
		_ = sess2.Close(ctx)

		if id.Capabilities.InteractiveTx {
			tx, txErr := sess.Executor().BeginAtomic(ctx)
			if txErr != nil {
				_ = unlock(ctx)
				return errors.New("Executor.BeginAtomic failed while lock held: " + txErr.Error())
			}
			if rbErr := tx.Rollback(ctx); rbErr != nil {
				_ = unlock(ctx)
				return errors.New("TxHandle.Rollback failed: " + rbErr.Error())
			}
		}
		if err := unlock(ctx); err != nil {
			return errors.New("Locker unlock failed: " + err.Error())
		}
	}

	// RevisionStore crash/resume round-trip:
	// EnsureTable -> RecordInProgress -> RecordStepApplied -> RecordFailure -> ListRevisions
	// -> RecordApplied -> ListRevisions (clears Error/PartialHashes).
	// Uses a unique synthetic version and cleans it up best-effort so no stray row remains.
	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err != nil {
		return errors.New("RevisionStore.EnsureTable failed: " + err.Error())
	}
	testVer := fmt.Sprintf("conformance_%d", time.Now().UTC().UnixNano())
	defer func() {
		// Best-effort cleanup of synthetic conformance revision rows (non-tx and atomic).
		cleanCtx := context.WithoutCancel(ctx)
		_ = sess.Executor().ExecNonTx(cleanCtx, "DELETE FROM atlas_schema_revisions WHERE version IN ('"+testVer+"', '"+testVer+"_atomic')")
	}()

	if err := rs.RecordInProgress(ctx, provider.Revision{
		Version:         testVer,
		Description:     "conformance_check",
		Type:            provider.RevisionTypeExecute,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		Hash:            "h1:conformance",
		OperatorVersion: "stratum-conformance",
	}); err != nil {
		return errors.New("RevisionStore.RecordInProgress failed: " + err.Error())
	}
	if err := rs.RecordStepApplied(ctx, testVer, 1, "h1:step1", 10); err != nil {
		return errors.New("RevisionStore.RecordStepApplied failed: " + err.Error())
	}
	if err := rs.RecordFailure(ctx, provider.Revision{
		Version: testVer,
		Error:   "conformance simulated crash",
		Applied: 1,
		Total:   2,
	}); err != nil {
		return errors.New("RevisionStore.RecordFailure failed: " + err.Error())
	}
	revsFail, err := rs.ListRevisions(ctx)
	if err != nil {
		return errors.New("RevisionStore.ListRevisions after failure failed: " + err.Error())
	}
	foundFail := false
	for _, r := range revsFail {
		if r.Version == testVer {
			foundFail = true
			if r.Applied != 1 {
				return fmt.Errorf("RevisionStore expected Applied=1 after RecordStepApplied/RecordFailure, got %d", r.Applied)
			}
			if r.Error == "" {
				return errors.New("RevisionStore did not persist Error on RecordFailure")
			}
			break
		}
	}
	if !foundFail {
		return errors.New("RevisionStore did not persist in-progress/failed revision (noop RevisionStore rejected)")
	}

	// Finish step 2 of testVer via RecordStepApplied so Error is cleared.
	if err := rs.RecordStepApplied(ctx, testVer, 2, "h1:step2", 90); err != nil {
		return errors.New("RevisionStore.RecordStepApplied step 2 failed: " + err.Error())
	}
	// Parte A6: RecordApplied uses strict INSERT on a new version and MUST reject duplicates.
	atomicVer := testVer + "_atomic"
	atomicRev := provider.Revision{
		Version:         atomicVer,
		Description:     "conformance_atomic",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           1,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 100,
		Hash:            "h1:conformance",
		OperatorVersion: "stratum-conformance",
	}
	if err := rs.RecordApplied(ctx, nil, atomicRev); err != nil {
		return errors.New("RevisionStore.RecordApplied failed: " + err.Error())
	}
	if err := rs.RecordApplied(ctx, nil, atomicRev); err == nil {
		return errors.New("RevisionStore.RecordApplied MUST reject duplicate version (Parte A6)")
	}
	revsOK, err := rs.ListRevisions(ctx)
	if err != nil {
		return errors.New("RevisionStore.ListRevisions after apply failed: " + err.Error())
	}
	foundOK := false
	for _, r := range revsOK {
		if r.Version == testVer {
			foundOK = true
			if r.Applied != 2 {
				return fmt.Errorf("RevisionStore expected Applied=2 after RecordApplied, got %d", r.Applied)
			}
			if r.Error != "" {
				return fmt.Errorf("RevisionStore must clear Error after RecordApplied, got %q", r.Error)
			}
			break
		}
	}
	if !foundOK {
		return errors.New("RevisionStore did not persist recorded revision (noop RevisionStore rejected)")
	}

	// G1.3 Item 8: schema round-trip + hidden-object detection for real SQL providers.
	if id.Capabilities.InteractiveTx && (id.Dialect == "sqlite" || id.Dialect == "postgres") {
		rtTbl := fmt.Sprintf("stratum_conf_rt_%d", time.Now().UTC().UnixNano()%1000000)
		rtView := fmt.Sprintf("stratum_conf_v_%d", time.Now().UTC().UnixNano()%1000000)
		if err := sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`CREATE TABLE %s (id INTEGER PRIMARY KEY, val TEXT NOT NULL);`, rtTbl)); err == nil {
			r2, iErr := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %s;`, rtTbl))
			if iErr != nil {
				return errors.New("conformance round-trip InspectRealm failed: " + iErr.Error())
			}
			foundTbl := false
			for _, sc := range r2.Schemas {
				for _, tbl := range sc.Tables {
					if tbl.Name == rtTbl {
						foundTbl = true
						if tbl.PrimaryKey == nil || len(tbl.PrimaryKey.Columns) != 1 || tbl.PrimaryKey.Columns[0] != "id" {
							return fmt.Errorf("conformance round-trip: PrimaryKey dropped for %s (got %+v)", rtTbl, tbl.PrimaryKey)
						}
					}
				}
			}
			if !foundTbl {
				return fmt.Errorf("conformance round-trip: created table %s hidden by Inspector", rtTbl)
			}
		}
		if err := sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`CREATE VIEW %s AS SELECT 1 AS x;`, rtView)); err == nil {
			r3, iErr := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
			_ = sess.Executor().ExecNonTx(ctx, fmt.Sprintf(`DROP VIEW IF EXISTS %s;`, rtView))
			if iErr != nil {
				return errors.New("conformance hidden-view InspectRealm failed: " + iErr.Error())
			}
			foundView := false
			for _, sc := range r3.Schemas {
				for _, v := range sc.Views {
					if v.Name == rtView {
						foundView = true
						break
					}
				}
			}
			for _, u := range r3.UnsupportedObjects {
				if u.Name == rtView {
					foundView = true
					break
				}
			}
			if !foundView {
				return fmt.Errorf("conformance hidden-object check: view %s was silently hidden (not in Views or UnsupportedObjects)", rtView)
			}
		}
	}

	// Close MUST succeed even when caller context is already canceled (REQ-EXE-004).
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	closed = true
	if err := sess.Close(canceledCtx); err != nil {
		return errors.New("Session.Close with canceled context must succeed via WithoutCancel: " + err.Error())
	}
	return nil
}
