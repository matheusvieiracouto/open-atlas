package libsql

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"stratum/pkg/provider"
)

func TestReview1_LibSQL_ExecuteBatchBatonAndNetworkAmbiguous(t *testing.T) {
	ctx := context.Background()

	// 1. Server returns BATON_INVALID on batch.
	srvBaton := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"baton":null,"results":[{"type":"error","error":{"code":"BATON_INVALID","message":"stream expired"}}]}`))
	}))
	defer srvBaton.Close()

	c := NewHTTPClient(srvBaton.URL, "tok", nil, nil)
	stRaw, err := c.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st := stRaw.(*httpStream)
	b := "b1"
	st.baton = &b
	if _, err := st.ExecuteBatch(ctx, []Stmt{{SQL: "CREATE TABLE t (id INT)"}}); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("ExecuteBatch BATON_INVALID expected ErrAmbiguousStep, got %v", err)
	}
	if st.baton != nil {
		t.Fatalf("expected baton cleared after BATON_INVALID, got %v", *st.baton)
	}

	// 2. Network drop with active baton returns ErrAmbiguousStep and clears baton.
	srvDrop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
				return
			}
		}
	}))
	defer srvDrop.Close()

	c2 := NewHTTPClient(srvDrop.URL, "tok", nil, nil)
	st2Raw, err := c2.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st2 := st2Raw.(*httpStream)
	b2 := "b2"
	st2.baton = &b2
	if _, err := st2.ExecuteBatch(ctx, []Stmt{{SQL: "CREATE TABLE t (id INT)"}}); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("ExecuteBatch network drop with baton expected ErrAmbiguousStep, got %v", err)
	}
	if st2.baton != nil {
		t.Fatalf("expected baton cleared after network drop, got %v", *st2.baton)
	}
}

func TestReview1_LibSQL_BaseURLRejectsQueryAndFragment(t *testing.T) {
	if _, err := validateBaseURLOverride("https://db.turso.io", "https://db.turso.io?a=1"); err == nil {
		t.Fatal("expected error for base_url with query")
	}
	if _, err := validateBaseURLOverride("https://db.turso.io", "https://db.turso.io#frag"); err == nil {
		t.Fatal("expected error for base_url with fragment")
	}
}

func TestReview1_LibSQL_ReadOnlyBlocksWrites(t *testing.T) {
	mock := newMockHranaServer(t, "")
	host := strings.TrimPrefix(mock.httpSrv.URL, "http://")
	ctx := context.Background()

	p := New()
	sess, err := p.Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if _, err := sess.Executor().BeginAtomic(ctx); err == nil {
		t.Fatal("expected BeginAtomic error on read-only libsql session")
	}
	if err := sess.Executor().ExecNonTx(ctx, "CREATE TABLE t (id INT)"); err == nil {
		t.Fatal("expected ExecNonTx error on read-only libsql session")
	}
	if _, err := sess.Locker().Acquire(ctx, "mig", 0); err == nil {
		t.Fatal("expected Acquire error on read-only libsql session")
	}
	if ls, ok := sess.(*session); ok {
		if _, err := ls.ExecBatchAtomic(ctx, []string{"CREATE TABLE t (id INT)"}); err == nil {
			t.Fatal("expected ExecBatchAtomic error on read-only libsql session")
		}
	}
}

func TestReview2_LibSQL_ReadOnlyBlocksRevisionWritesAndBatchDropAmbiguous(t *testing.T) {
	mock := newMockHranaServer(t, "")
	host := strings.TrimPrefix(mock.httpSrv.URL, "http://")
	ctx := context.Background()

	p := New()
	sess, err := p.Open(ctx, "libsql://"+host+"?tls=0", provider.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	rs := sess.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err == nil {
		t.Fatal("expected EnsureTable error on read-only libsql session")
	}
	if err := rs.RecordApplied(ctx, nil, provider.Revision{Version: "20260101"}); err == nil {
		t.Fatal("expected RecordApplied error on read-only libsql session")
	}
	if err := rs.RecordInProgress(ctx, provider.Revision{Version: "20260101"}); err == nil {
		t.Fatal("expected RecordInProgress error on read-only libsql session")
	}
	if err := rs.RecordStepApplied(ctx, "20260101", 1, "h1", 10); err == nil {
		t.Fatal("expected RecordStepApplied error on read-only libsql session")
	}
	if err := rs.RecordFailure(ctx, provider.Revision{Version: "20260101", Error: "e"}); err == nil {
		t.Fatal("expected RecordFailure error on read-only libsql session")
	}

	// HTTP transport drop during ExecBatchAtomic must return ErrAmbiguousStep.
	dropSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("ResponseWriter does not support Hijacker")
			return
		}
		conn, _, err := hj.Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer dropSrv.Close()
	dropHost := strings.TrimPrefix(dropSrv.URL, "http://")
	sessRW, err := p.Open(ctx, "libsql://"+dropHost+"?tls=0", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sessRW.Close(ctx)
	if ls, ok := sessRW.(*session); ok {
		if _, err := ls.ExecBatchAtomic(ctx, []string{"CREATE TABLE t (id INT)"}); !errors.Is(err, provider.ErrAmbiguousStep) {
			t.Fatalf("expected ErrAmbiguousStep on ExecBatchAtomic HTTP drop, got %v", err)
		}
	}
}
