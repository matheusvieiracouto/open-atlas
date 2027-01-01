package libsql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"stratum/pkg/provider"
	"stratum/pkg/secret"
)

func TestLibSQL_QueryRow_ReturnsSQLErrNoRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req PipelineReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		baton := "b1"
		results := make([]StreamResult, 0, len(req.Requests))
		for _, sr := range req.Requests {
			switch sr.Type {
			case "execute":
				results = append(results, StreamResult{
					Type: "ok",
					Response: &StreamResponse{
						Type:   "execute",
						Result: &StmtResult{Cols: []Col{}, Rows: [][]Value{}},
					},
				})
			case "batch":
				var stepRes []*StmtResult
				if sr.Batch != nil {
					stepRes = make([]*StmtResult, len(sr.Batch.Steps))
					for i := range sr.Batch.Steps {
						stepRes[i] = &StmtResult{}
					}
				}
				results = append(results, StreamResult{
					Type:     "ok",
					Response: &StreamResponse{Type: "batch", Batch: &BatchResult{StepResults: stepRes}},
				})
			case "close":
				baton = ""
				results = append(results, StreamResult{Type: "ok", Response: &StreamResponse{Type: "close"}})
			}
		}
		var bPtr *string
		if baton != "" {
			bPtr = &baton
		}
		_ = json.NewEncoder(w).Encode(PipelineResp{Baton: bPtr, Results: results})
	}))
	defer srv.Close()

	p := New()
	dsn, err := ParseDSN("libsql://" + strings.TrimPrefix(srv.URL, "http://") + "?tls=0")
	if err != nil {
		t.Fatalf("ParseDSN: %v", err)
	}
	sess, err := p.OpenWithDSN(context.Background(), dsn, "", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWithDSN: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	tx, err := sess.Executor().BeginAtomic(context.Background())
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var tbl, parent string
	var rowid, fkid any
	scanErr := tx.QueryRow(context.Background(), "PRAGMA foreign_key_check;").Scan(&tbl, &rowid, &parent, &fkid)
	if !errors.Is(scanErr, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows for empty PRAGMA foreign_key_check, got: %v", scanErr)
	}
}

func TestLibSQL_BeginAtomic_AppliesForeignKeysOffOnSameStream(t *testing.T) {
	var mu sync.Mutex
	var streamSeq [][]string
	var curBaton int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req PipelineReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		var idx int
		if req.Baton == nil {
			curBaton++
			idx = curBaton - 1
			streamSeq = append(streamSeq, nil)
		} else {
			_, _ = fmt.Sscanf(*req.Baton, "b%d", &idx)
			idx--
		}
		var results []StreamResult
		closed := false
		for _, sr := range req.Requests {
			switch sr.Type {
			case "execute":
				if sr.Stmt != nil {
					streamSeq[idx] = append(streamSeq[idx], sr.Stmt.SQL)
				}
				results = append(results, StreamResult{
					Type:     "ok",
					Response: &StreamResponse{Type: "execute", Result: &StmtResult{}},
				})
			case "batch":
				var stepRes []*StmtResult
				if sr.Batch != nil {
					stepRes = make([]*StmtResult, len(sr.Batch.Steps))
					for i, step := range sr.Batch.Steps {
						streamSeq[idx] = append(streamSeq[idx], step.Stmt.SQL)
						stepRes[i] = &StmtResult{}
					}
				}
				results = append(results, StreamResult{
					Type:     "ok",
					Response: &StreamResponse{Type: "batch", Batch: &BatchResult{StepResults: stepRes}},
				})
			case "close":
				closed = true
				results = append(results, StreamResult{Type: "ok", Response: &StreamResponse{Type: "close"}})
			}
		}
		var bPtr *string
		if !closed {
			b := fmt.Sprintf("b%d", idx+1)
			bPtr = &b
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(PipelineResp{Baton: bPtr, Results: results})
	}))
	defer srv.Close()

	p := New()
	dsn, err := ParseDSN("libsql://" + strings.TrimPrefix(srv.URL, "http://") + "?tls=0")
	if err != nil {
		t.Fatalf("ParseDSN: %v", err)
	}
	sess, err := p.OpenWithDSN(context.Background(), dsn, "", provider.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWithDSN: %v", err)
	}
	defer func() { _ = sess.Close(context.Background()) }()

	if err := sess.Executor().ExecNonTx(context.Background(), "PRAGMA foreign_keys = OFF;"); err != nil {
		t.Fatalf("ExecNonTx OFF: %v", err)
	}
	tx, err := sess.Executor().BeginAtomic(context.Background())
	if err != nil {
		t.Fatalf("BeginAtomic: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	if err := sess.Executor().ExecNonTx(context.Background(), "PRAGMA foreign_keys = ON;"); err != nil {
		t.Fatalf("ExecNonTx ON: %v", err)
	}
	tx2, err := sess.Executor().BeginAtomic(context.Background())
	if err != nil {
		t.Fatalf("BeginAtomic 2: %v", err)
	}
	if err := tx2.Commit(context.Background()); err != nil {
		t.Fatalf("Commit 2: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(streamSeq) < 4 {
		t.Fatalf("expected at least 4 streams, got %v", streamSeq)
	}
	// Stream 1 (index 1) is the first BeginAtomic stream: must run PRAGMA foreign_keys = OFF BEFORE BEGIN IMMEDIATE.
	tx1Stmts := streamSeq[1]
	if len(tx1Stmts) < 2 || tx1Stmts[0] != "PRAGMA foreign_keys = OFF" || tx1Stmts[1] != "BEGIN IMMEDIATE" {
		t.Fatalf("expected [PRAGMA foreign_keys = OFF, BEGIN IMMEDIATE, ...] on tx1 stream, got %v", tx1Stmts)
	}
	// Stream 3 (index 3) is the second BeginAtomic stream after PRAGMA foreign_keys = ON: must start directly with BEGIN IMMEDIATE.
	tx2Stmts := streamSeq[3]
	if len(tx2Stmts) < 1 || tx2Stmts[0] != "BEGIN IMMEDIATE" {
		t.Fatalf("expected [BEGIN IMMEDIATE, ...] on tx2 stream, got %v", tx2Stmts)
	}
}

func TestLibSQL_HTTPStream_BatonInvalid_RedactsToken(t *testing.T) {
	const secretTok = "sk_libsql_baton_secret_987654"
	red := secret.NewRedactor()
	red.Register(secretTok)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(PipelineResp{
			Results: []StreamResult{
				{
					Type: "error",
					Error: &HranaError{
						Code:    "BATON_INVALID",
						Message: "invalid baton for token=" + secretTok,
					},
				},
			},
		})
	}))
	defer srv.Close()

	hc := NewHTTPClient(srv.URL, secretTok, srv.Client(), red)
	st, err := hc.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}

	_, execErr := st.Execute(context.Background(), "SELECT 1")
	if !errors.Is(execErr, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep on BATON_INVALID Execute, got: %v", execErr)
	}
	if strings.Contains(execErr.Error(), secretTok) || strings.Contains(fmt.Sprintf("%#v", execErr), secretTok) {
		t.Fatalf("token leaked in BATON_INVALID Execute error: err=%q go=%#v", execErr.Error(), execErr)
	}

	_, batchErr := st.ExecuteBatch(context.Background(), []Stmt{{SQL: "SELECT 1"}})
	if !errors.Is(batchErr, provider.ErrAmbiguousStep) {
		t.Fatalf("expected ErrAmbiguousStep on BATON_INVALID ExecuteBatch, got: %v", batchErr)
	}
	if strings.Contains(batchErr.Error(), secretTok) || strings.Contains(fmt.Sprintf("%#v", batchErr), secretTok) {
		t.Fatalf("token leaked in BATON_INVALID ExecuteBatch error: err=%q go=%#v", batchErr.Error(), batchErr)
	}
}
