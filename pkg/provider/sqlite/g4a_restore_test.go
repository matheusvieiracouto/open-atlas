package sqlite_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

// TestSQLite_G4a_OnlineBackupRestore_SQL11 proves RestoreOnlineBackup (NewRestore)
// restores a local SQLite database safely in both WAL and DELETE journal modes
// even while an active reader connection is open, and rejects corrupted/self-target/hardlink/canceled cases.
func TestSQLite_G4a_OnlineBackupRestore_SQL11(t *testing.T) {
	ctx := context.Background()
	p := sqlite.New()

	for _, mode := range []string{"WAL", "DELETE"} {
		t.Run("journal="+mode, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "app.db")
			bakPath := filepath.Join(dir, "app.bak.db")

			sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close(ctx)

			if err := sess.Executor().ExecNonTx(ctx, "PRAGMA journal_mode = "+mode); err != nil {
				t.Fatal(err)
			}
			if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE items (id INTEGER PRIMARY KEY, val TEXT NOT NULL)`); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= 50; i++ {
				if err := sess.Executor().ExecNonTx(ctx, `INSERT INTO items (id, val) VALUES (?, ?)`, i, fmt.Sprintf("v1-row-%03d", i)); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := sqlite.BackupVacuumInto(ctx, sess, bakPath, sqlite.BackupOptions{}); err != nil {
				t.Fatalf("BackupVacuumInto failed: %v", err)
			}

			if err := sess.Executor().ExecNonTx(ctx, `DELETE FROM items WHERE id > 5`); err != nil {
				t.Fatal(err)
			}

			// Active concurrent reader open during Online Backup API restore
			readerDB, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(2000)")
			if err != nil {
				t.Fatal(err)
			}
			defer readerDB.Close()
			var preCount int
			if err := readerDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM items`).Scan(&preCount); err != nil {
				t.Fatal(err)
			}
			if preCount != 5 {
				t.Fatalf("expected 5 rows before restore, got %d", preCount)
			}

			res, err := sqlite.RestoreOnlineBackup(ctx, sess, bakPath)
			if err != nil {
				t.Fatalf("RestoreOnlineBackup failed: %v", err)
			}
			if res.PagesCopied <= 0 {
				t.Fatalf("expected positive PagesCopied, got %+v", res)
			}

			var postCount int
			if err := readerDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM items`).Scan(&postCount); err != nil {
				t.Fatalf("active reader failed after Online Backup API restore: %v", err)
			}
			if postCount != 50 {
				t.Fatalf("expected 50 rows after restore, got %d", postCount)
			}
		})
	}

	t.Run("rejects_corrupted_missing_self_hardlink_and_canceled_ctx", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "target.db")
		bakPath := filepath.Join(dir, "valid.bak.db")
		badPath := filepath.Join(dir, "corrupt.db")
		hardlinkPath := filepath.Join(dir, "target_hardlink.db")
		if err := os.WriteFile(badPath, []byte("not a valid sqlite file"), 0o600); err != nil {
			t.Fatal(err)
		}

		sess, err := p.Open(ctx, dbPath, provider.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close(ctx)
		if err := sess.Executor().ExecNonTx(ctx, `CREATE TABLE ok (id INTEGER PRIMARY KEY)`); err != nil {
			t.Fatal(err)
		}
		if _, err := sqlite.BackupVacuumInto(ctx, sess, bakPath, sqlite.BackupOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(dbPath, hardlinkPath); err != nil {
			t.Fatal(err)
		}

		if _, err := sqlite.RestoreOnlineBackup(ctx, sess, dbPath); err == nil || !strings.Contains(err.Error(), "active target database") {
			t.Fatalf("expected self-restore rejection, got: %v", err)
		}
		if _, err := sqlite.RestoreOnlineBackup(ctx, sess, hardlinkPath); err == nil || !strings.Contains(err.Error(), "active target database") {
			t.Fatalf("expected hardlink self-restore rejection, got: %v", err)
		}
		if _, err := sqlite.RestoreOnlineBackup(ctx, sess, badPath); err == nil || !strings.Contains(err.Error(), "validation failed") {
			t.Fatalf("expected corrupted backup rejection, got: %v", err)
		}
		if _, err := sqlite.RestoreOnlineBackup(ctx, sess, filepath.Join(dir, "missing.db")); err == nil {
			t.Fatalf("expected missing backup rejection")
		}

		// Canceled context must abort restore cleanly
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := sqlite.RestoreOnlineBackup(canceledCtx, sess, bakPath); err == nil {
			t.Fatalf("expected canceled context to abort RestoreOnlineBackup")
		}
	})
}
