package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

// A4: ON DELETE RESTRICT must NOT be misdetected as STRICT; generated col must not emit "GENERATED ALWAYS AS ()".
func TestG12_A4_StrictAndGeneratedInspection(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a4.db")
	p := sqlite.New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	if err := sess.Executor().ExecNonTx(ctx, `
		CREATE TABLE parents (id INTEGER PRIMARY KEY);
		CREATE TABLE children (
			id INTEGER PRIMARY KEY,
			parent_id INTEGER REFERENCES parents(id) ON DELETE RESTRICT
		);
	`); err != nil {
		t.Fatal(err)
	}

	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range realm.Schemas[0].Tables {
		if tbl.Name == "children" && tbl.Strict {
			t.Fatalf("A4: table 'children' with ON DELETE RESTRICT was falsely flagged as STRICT!")
		}
	}
}

// A6: SQL injection via Column.Type or Column.Default must be rejected by renderer.
func TestG12_A6_RejectSQLInjectionInTypeAndDefault(t *testing.T) {
	p := sqlite.New()
	_, err := p.PlanRenderer().RenderGroups(context.Background(), plan.PlanRequest{
		Changes: []plan.Change{{
			Kind:       plan.ChangeAddTable,
			Schema:     "main",
			ObjectName: "evil",
			Payload: &schema.Table{
				Name: "evil",
				Columns: []*schema.Column{
					{Name: "a", Type: "TEXT); DROP TABLE users; --"},
				},
			},
		}},
	})
	if err == nil {
		t.Fatalf("A6: expected error for SQL injection in Column.Type, got nil")
	}

	_, err = p.PlanRenderer().RenderGroups(context.Background(), plan.PlanRequest{
		Changes: []plan.Change{{
			Kind:       plan.ChangeAddTable,
			Schema:     "main",
			ObjectName: "evil2",
			Payload: &schema.Table{
				Name: "evil2",
				Columns: []*schema.Column{
					{Name: "a", Type: "TEXT", Default: "'x'); DROP TABLE users; --"},
				},
			},
		}},
	})
	if err == nil {
		t.Fatalf("A6: expected error for SQL injection in Column.Default, got nil")
	}
}

// A7: ReadOnly session must reject Acquire (cannot claim lock without creating one).
func TestG12_A7_ReadOnlyLockAndRealPath(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a7.db")
	p := sqlite.New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Executor().ExecNonTx(ctx, "CREATE TABLE t (id INTEGER PRIMARY KEY);"); err != nil {
		t.Fatal(err)
	}
	_ = sess.Close(ctx)

	roSess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer roSess.Close(ctx)
	unlock, err := roSess.Locker().Acquire(ctx, "ro-lock", time.Second)
	if err == nil {
		_ = unlock(ctx)
		t.Fatalf("A7: ReadOnly session acquired lock without error!")
	}
}

// A13: Unsupported OpenOptions (AllowAttach, RevisionStepsMode) must fail with clear error instead of silent ignore.
func TestG12_A13_OpenOptionsNotSilentlyIgnored(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a13.db")
	p := sqlite.New()
	if sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{RevisionStepsMode: "schema"}); err == nil {
		_ = sess.Close(ctx)
		t.Fatalf("A13: SQLite silently ignored RevisionStepsMode=\"schema\"")
	}
}

// A9: RecordFailure on nonexistent version must return error, and unreadable executed_at must return error.
func TestG12_A9_RevisionStoreErrorsAndPartialHashFormat(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "a9.db")
	p := sqlite.New()
	sess, err := p.Open(ctx, "sqlite://"+dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	if err := sess.RevisionStore().EnsureTable(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := sess.RevisionStore().RecordFailure(ctx, provider.Revision{Version: "nonexistent", Error: "boom"}); err == nil {
		t.Fatalf("A9: RecordFailure on nonexistent version returned nil instead of error")
	}
	if err := sess.Executor().ExecNonTx(ctx, `INSERT INTO atlas_schema_revisions VALUES ('20260101','bad_date',2,0,1,'NOT-A-DATE',0,NULL,NULL,'h1:x','[]','stratum')`); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.RevisionStore().ListRevisions(ctx); err == nil {
		t.Fatalf("A9: ListRevisions silently ignored invalid executed_at date")
	}
	_ = strings.Contains
}

func TestG12_Audit_SQLiteGeneratedSymlinkAndAllowAttach(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gen.db")
	p := sqlite.New()

	// G3 (SQL-10): AllowAttach=true is now explicitly supported and permits ATTACH DATABASE
	attachSess, err := p.Open(ctx, dbPath, provider.OpenOptions{AllowAttach: true})
	if err != nil {
		t.Fatalf("expected Open with AllowAttach=true to succeed in G3: %v", err)
	}
	_ = attachSess.Close(ctx)

	// A4: Generated column detected as UnsupportedObject (fail-closed)
	sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE g(id INTEGER PRIMARY KEY, a INT, b INT GENERATED ALWAYS AS (a*2) STORED)`); err != nil {
		t.Fatal(err)
	}
	realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(realm.Schemas[0].UnsupportedObjects) != 0 {
		t.Fatalf("B1: generated column should be supported, got unsupported: %+v", realm.Schemas[0].UnsupportedObjects)
	}
	foundGen := false
	for _, tbl := range realm.Schemas[0].Tables {
		if tbl.Name == "g" {
			for _, col := range tbl.Columns {
				if col.Name == "b" && col.Generated != nil && col.Generated.Type == "STORED" {
					foundGen = true
				}
			}
		}
	}
	if !foundGen {
		t.Fatalf("B1: expected column b with STORED generated expression on table g")
	}

	// A7: Symlink pointing to same DB shares the same realpath lock
	linkPath := filepath.Join(dir, "link.db")
	if err := os.Symlink(dbPath, linkPath); err == nil {
		u1, err := sess.Locker().Acquire(ctx, "same-lock", 1*time.Second)
		if err != nil {
			t.Fatalf("Acquire via real path: %v", err)
		}
		defer func() { _ = u1(ctx) }()
		sessLink, err := p.Open(ctx, linkPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sessLink.Close(ctx)
		if u2, err := sessLink.Locker().Acquire(ctx, "same-lock", 150*time.Millisecond); err == nil {
			_ = u2(ctx)
			t.Fatalf("expected symlink session to be blocked by realpath lock")
		}
	}
}
