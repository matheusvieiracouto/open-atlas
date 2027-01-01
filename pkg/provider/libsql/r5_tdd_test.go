package libsql

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"stratum/pkg/provider"
)

func TestR5_LibSQL_RecordStepAppliedTxMultiStepAndInProgress(t *testing.T) {
	m := newMockHranaServer(t, "jwt1")
	sess := openTestLibSQLSession(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}

	// Step 1 of 2
	tx1, err := sess.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic 1: %v", err)
	}
	if err := tx1.Exec(ctx, `CREATE TABLE r5_lt1 (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("tx1.Exec: %v", err)
	}
	rev1 := provider.Revision{
		Version:         "20270101000601",
		Description:     "multi-step",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 100,
		Hash:            "h_all",
		OperatorVersion: "stratum",
	}
	if err := sess.RecordStepAppliedTx(ctx, tx1, rev1, "s1"); err != nil {
		t.Fatalf("RecordStepAppliedTx step 1: %v", err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("tx1.Commit: %v", err)
	}

	revs, err := sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions 1: %v", err)
	}
	if len(revs) != 1 || revs[0].Error != "stratum:in_progress" || revs[0].Applied != 1 {
		t.Fatalf("expected stratum:in_progress after step 1, got %+v", revs)
	}
	if len(revs[0].PartialHashes) != 1 || revs[0].PartialHashes[0] != "s1" {
		t.Fatalf("expected partial_hashes=[s1], got %+v", revs[0].PartialHashes)
	}

	// Step 2 of 2 (must UPSERT, not fail UNIQUE)
	tx2, err := sess.BeginAtomic(ctx)
	if err != nil {
		t.Fatalf("BeginAtomic 2: %v", err)
	}
	if err := tx2.Exec(ctx, `CREATE TABLE r5_lt2 (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("tx2.Exec: %v", err)
	}
	rev2 := rev1
	rev2.Applied = 2
	rev2.ExecutionTimeNS = 250
	if err := sess.RecordStepAppliedTx(ctx, tx2, rev2, "s2"); err != nil {
		t.Fatalf("RecordStepAppliedTx step 2: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("tx2.Commit: %v", err)
	}

	revs, err = sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions 2: %v", err)
	}
	if len(revs) != 1 || revs[0].Error != "" || revs[0].Applied != 2 || len(revs[0].PartialHashes) != 0 || revs[0].ExecutionTimeNS != 350 {
		t.Fatalf("unexpected rev after step 2: %+v", revs)
	}
}

func TestR5_LibSQL_RecordStepAppliedHandlesNonArrayPartialHashes(t *testing.T) {
	m := newMockHranaServer(t, "jwt1")
	sess := openTestLibSQLSession(t, m)
	ctx := context.Background()

	if err := sess.EnsureTable(ctx, nil); err != nil {
		t.Fatalf("EnsureTable: %v", err)
	}
	if _, err := sess.transport.Execute(ctx, `
		INSERT INTO atlas_schema_revisions (version, description, type, applied, total, executed_at, execution_time, error, hash, partial_hashes, operator_version)
		VALUES ('20270101000602', 'corrupt', 2, 0, 2, '2027-01-01T00:00:00Z', 0, 'stratum:in_progress', 'h', '{}', 'stratum')`); err != nil {
		t.Fatalf("seed row: %v", err)
	}
	if err := sess.RecordStepApplied(ctx, "20270101000602", 1, "s1", 50); err != nil {
		t.Fatalf("RecordStepApplied should recover from '{}', got %v", err)
	}
	revs, err := sess.ListRevisions(ctx)
	if err != nil {
		t.Fatalf("ListRevisions: %v", err)
	}
	if len(revs) != 1 || len(revs[0].PartialHashes) != 1 || revs[0].PartialHashes[0] != "s1" {
		t.Fatalf("unexpected partial_hashes: %+v", revs)
	}
}

func TestR5_LibSQL_HTTPStreamExecuteBatchFirstReq5xxIsAmbiguous(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("upstream timeout"))
	}))
	defer srv.Close()

	cli := NewHTTPClient(srv.URL, "jwt", nil, nil)
	st, err := cli.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	_, err = st.ExecuteBatch(context.Background(), []Stmt{
		{SQL: "BEGIN IMMEDIATE"},
		{SQL: "SAVEPOINT sp1"},
	})
	if err == nil {
		t.Fatal("expected error on 503")
	}
	if !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep on first-request ExecuteBatch 503, got %v", err)
	}
}

type countingRT struct {
	base http.RoundTripper
	hits int
}

func (c *countingRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.hits++
	return c.base.RoundTrip(r)
}

func TestR5_LibSQL_IdentityCached(t *testing.T) {
	m := newMockHranaServer(t, "jwt1")
	rt := &countingRT{base: http.DefaultTransport}
	hc := &http.Client{Transport: rt}
	tr := NewHTTPClient(m.httpSrv.URL, m.expectedJWT, hc, nil)
	sess := &session{transport: tr}
	ctx := context.Background()

	id1, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity 1: %v", err)
	}
	hitsAfterFirst := rt.hits
	id2, err := sess.Identity(ctx)
	if err != nil {
		t.Fatalf("Identity 2: %v", err)
	}
	if rt.hits != hitsAfterFirst {
		t.Fatalf("expected cached Identity() (0 extra hits), got %d extra", rt.hits-hitsAfterFirst)
	}
	if id1.EngineVersion != id2.EngineVersion {
		t.Fatalf("identity mismatch: %q vs %q", id1.EngineVersion, id2.EngineVersion)
	}
}
