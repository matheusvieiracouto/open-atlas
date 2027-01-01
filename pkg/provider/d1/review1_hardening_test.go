package d1

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

func TestReview1_D1_AmbiguousStepOnPostNetworkAndDecodeFailure(t *testing.T) {
	ctx := context.Background()

	// 1. Server hijacks and closes connection mid-response (network drop after POST sent).
	srvDrop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
				return
			}
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srvDrop.Close()

	cDrop, err := NewClient(Config{
		AccountID:  "acc1",
		DatabaseID: "db1",
		APIBase:    srvDrop.URL,
		Token:      "tok-drop",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cDrop.Query(ctx, "CREATE TABLE t (id INT)"); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("Query network drop expected ErrAmbiguousStep, got %v", err)
	}
	if _, err := cDrop.Batch(ctx, []QueryRequest{{SQL: "CREATE TABLE t1 (id INT)"}, {SQL: "CREATE TABLE t2 (id INT)"}}); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("Batch network drop expected ErrAmbiguousStep, got %v", err)
	}

	// 2. Server returns HTTP 200 with truncated JSON.
	srvTrunc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true,"result":[`))
	}))
	defer srvTrunc.Close()

	cTrunc, err := NewClient(Config{
		AccountID:  "acc1",
		DatabaseID: "db1",
		APIBase:    srvTrunc.URL,
		Token:      "tok-trunc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cTrunc.Query(ctx, "CREATE TABLE t (id INT)"); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("Query truncated 200 JSON expected ErrAmbiguousStep, got %v", err)
	}
	if _, err := cTrunc.Batch(ctx, []QueryRequest{{SQL: "CREATE TABLE t1 (id INT)"}, {SQL: "CREATE TABLE t2 (id INT)"}}); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("Batch truncated 200 JSON expected ErrAmbiguousStep, got %v", err)
	}
}

func TestReview1_D1_APIBaseValidation(t *testing.T) {
	badBases := []string{
		"http://api.example.com",
		"https://" + "u" + ":" + "p" + "@api.cloudflare.com",
		"https://api.cloudflare.com?x=1",
		"https://api.cloudflare.com#frag",
		"ftp://api.cloudflare.com",
	}
	for _, b := range badBases {
		if _, err := NewClient(Config{AccountID: "acc", DatabaseID: "db", APIBase: b}); err == nil {
			t.Errorf("expected error for invalid APIBase %q", b)
		}
	}
	goodBases := []string{
		"https://api.cloudflare.com",
		"http://127.0.0.1:8787",
		"http://localhost:8787",
	}
	for _, b := range goodBases {
		if _, err := NewClient(Config{AccountID: "acc", DatabaseID: "db", APIBase: b}); err != nil {
			t.Errorf("unexpected error for valid APIBase %q: %v", b, err)
		}
	}
}

func TestReview1_D1_ReadOnlyAndCorruptPartialHashes(t *testing.T) {
	t.Setenv(EnvAPIToken, "cf-review1-tok")
	ctx := context.Background()

	// Mock server returning corrupt partial_hashes JSON on SELECT.
	var updateCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"result":[{"success":true,"results":[{"partial_hashes":"{corrupt"}]}]}`))
		if r.Method == http.MethodPost {
			updateCalls++
		}
	}))
	defer srv.Close()

	p := NewWithOptions(srv.URL, nil, nil)
	sRO, err := p.Open(ctx, "d1://acc1/db1", provider.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sRO.Close(ctx)

	if _, err := sRO.Executor().BeginAtomic(ctx); err == nil {
		t.Fatal("expected error from BeginAtomic on read-only D1 session")
	}
	if err := sRO.Executor().ExecNonTx(ctx, "CREATE TABLE x (id INT)"); err == nil {
		t.Fatal("expected error from ExecNonTx on read-only D1 session")
	}
	if err := sRO.RevisionStore().RecordStepApplied(ctx, "20260101", 1, "h1", 10); err == nil {
		t.Fatal("expected error from RecordStepApplied on read-only D1 session")
	}

	sRW, err := p.Open(ctx, "d1://acc1/db1", provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sRW.Close(ctx)
	updateCalls = 0
	if err := sRW.RevisionStore().RecordStepApplied(ctx, "20260101", 1, "h1", 10); err == nil {
		t.Fatal("expected error for corrupt partial_hashes JSON")
	}
	if updateCalls != 1 {
		t.Fatalf("expected only SELECT (1 call) and no UPDATE after corrupt partial_hashes, got %d calls", updateCalls)
	}
}

func TestReview2_D1_ReadOnlyRevisionsClosedTypedOpAndStatusMapping(t *testing.T) {
	t.Setenv(EnvAPIToken, "cf-review2-tok")
	ctx := context.Background()

	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"result":[{"success":true,"results":[]}]}`))
	}))
	defer srvOK.Close()

	p := NewWithOptions(srvOK.URL, nil, nil)
	sRO, err := p.Open(ctx, "d1://acc1/db1", provider.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	rs := sRO.RevisionStore()
	if err := rs.EnsureTable(ctx, nil); err == nil {
		t.Fatal("expected EnsureTable error on read-only D1 session")
	}
	if err := rs.RecordApplied(ctx, nil, provider.Revision{Version: "20260101"}); err == nil {
		t.Fatal("expected RecordApplied error on read-only D1 session")
	}
	if err := rs.RecordInProgress(ctx, provider.Revision{Version: "20260101"}); err == nil {
		t.Fatal("expected RecordInProgress error on read-only D1 session")
	}
	if err := rs.RecordFailure(ctx, provider.Revision{Version: "20260101", Error: "e"}); err == nil {
		t.Fatal("expected RecordFailure error on read-only D1 session")
	}
	_ = sRO.Close(ctx)
	if err := sRO.Executor().ExecuteTypedOp(ctx, nil, plan.TypedOperation{Kind: plan.OpCaptureSetting}, &provider.RuntimeState{}); !errors.Is(err, provider.ErrSessionClosed) {
		t.Fatalf("expected ErrSessionClosed on ExecuteTypedOp after Close, got %v", err)
	}

	// Non-idempotent HTTP 500 -> ErrAmbiguousStep.
	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":500,"message":"internal"}]}`))
	}))
	defer srv500.Close()
	c500, err := NewClient(Config{
		AccountID:  "acc1",
		DatabaseID: "db1",
		APIBase:    srv500.URL,
		Token:      "tok",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c500.Query(ctx, "CREATE TABLE x (id INT)"); !errors.Is(err, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep on non-idempotent HTTP 500, got %v", err)
	}

	// Exhausted HTTP 429 -> ErrDefiniteDBReject.
	srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":429,"message":"rate limited"}]}`))
	}))
	defer srv429.Close()
	c429, err := NewClient(Config{
		AccountID:  "acc1",
		DatabaseID: "db1",
		APIBase:    srv429.URL,
		Token:      "tok",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c429.Query(ctx, "CREATE TABLE x (id INT)"); !errors.Is(err, provider.ErrDefiniteDBReject) {
		t.Fatalf("expected ErrDefiniteDBReject on exhausted HTTP 429, got %v", err)
	}
}

func TestReview4_D1_AddColumn101ColumnsBlocked(t *testing.T) {
	ctx := context.Background()
	cols := make([]*schema.Column, 0, 101)
	for i := 0; i < 101; i++ {
		cols = append(cols, &schema.Column{Name: fmt.Sprintf("c%d", i), Type: "INTEGER"})
	}
	from := &schema.Realm{Schemas: []*schema.Schema{{
		Name:   "main",
		Tables: []*schema.Table{{Name: "wide", Columns: cols[:100]}},
	}}}
	to := &schema.Realm{Schemas: []*schema.Schema{{
		Name:   "main",
		Tables: []*schema.Table{{Name: "wide", Columns: cols}},
	}}}
	p := New()
	_, err := p.PlanRenderer().RenderGroups(ctx, plan.PlanRequest{
		FromState: from,
		ToState:   to,
		Changes: []plan.Change{{
			Kind:       plan.ChangeAddColumn,
			Schema:     "main",
			ParentName: "wide",
			ObjectName: "c100",
			Payload:    cols[100],
		}},
	})
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("expected ErrLimitExceeded for 101st column via ChangeAddColumn, got %v", err)
	}
}
