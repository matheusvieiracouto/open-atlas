package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"stratum/pkg/provider"
)

type captureTx struct {
	queries []string
	args    [][]any
}

func (c *captureTx) Exec(_ context.Context, q string, args ...any) error {
	c.queries = append(c.queries, q)
	c.args = append(c.args, args)
	return nil
}
func (c *captureTx) QueryRow(context.Context, string, ...any) provider.RowScanner { return nil }
func (c *captureTx) Commit(context.Context) error                                 { return nil }
func (c *captureTx) Rollback(context.Context) error                               { return nil }
func (c *captureTx) VerifySameTx(context.Context) error                           { return nil }

func TestR5_PG_RecordStepAppliedTxPreservesInProgressSQL(t *testing.T) {
	s := &session{revSchema: "public"}
	tx := &captureTx{}
	rev := provider.Revision{
		Version:         "20270101000801",
		Description:     "step 1 of 2",
		Type:            provider.RevisionTypeExecute,
		Applied:         1,
		Total:           2,
		ExecutedAt:      time.Now().UTC(),
		ExecutionTimeNS: 42,
		Hash:            "h_all",
		OperatorVersion: "stratum",
	}
	if err := s.RecordStepAppliedTx(context.Background(), tx, rev, "s1"); err != nil {
		t.Fatalf("RecordStepAppliedTx: %v", err)
	}
	if len(tx.queries) != 1 {
		t.Fatalf("expected 1 query, got %d", len(tx.queries))
	}
	q := tx.queries[0]
	if !strings.Contains(q, "'stratum:in_progress'") {
		t.Fatalf("expected RecordStepAppliedTx SQL to preserve 'stratum:in_progress' when applied < total, got:\n%s", q)
	}
	// Verify initial error arg is "stratum:in_progress"
	foundInProgressArg := false
	for _, a := range tx.args[0] {
		if sv, ok := a.(string); ok && sv == "stratum:in_progress" {
			foundInProgressArg = true
			break
		}
	}
	if !foundInProgressArg {
		t.Fatalf("expected 'stratum:in_progress' initial error arg when Applied < Total, got args=%#v", tx.args[0])
	}
}

func TestR5_PG_QueryRowDefersExecutionUntilLockedScan(t *testing.T) {
	// Passing nil tx proves QueryRow does NOT call t.tx.QueryRow outside the lock.
	h := &pgTxHandle{sess: &session{}, tx: nil}
	scanner := h.QueryRow(context.Background(), "SELECT 1")
	if scanner == nil {
		t.Fatal("expected non-nil RowScanner")
	}
	if _, ok := scanner.(*lockedPGRowScanner); !ok {
		t.Fatalf("expected *lockedPGRowScanner, got %T", scanner)
	}
}

func TestR5_PG_TriggerEnabledAnnotation(t *testing.T) {
	gotOrigin := formatPGTriggerDefWithEnabled("CREATE TRIGGER t BEFORE INSERT ON u FOR EACH ROW EXECUTE FUNCTION f()", "O")
	if strings.Contains(gotOrigin, "tgenabled") {
		t.Fatalf("origin trigger should not have extra suffix, got %q", gotOrigin)
	}
	gotDisabled := formatPGTriggerDefWithEnabled("CREATE TRIGGER t BEFORE INSERT ON u FOR EACH ROW EXECUTE FUNCTION f()", "D")
	if !strings.Contains(gotDisabled, "DISABLE TRIGGER") {
		t.Fatalf("disabled trigger should be distinguishable from enabled trigger, got %q", gotDisabled)
	}
}
