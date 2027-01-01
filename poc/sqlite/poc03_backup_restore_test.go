package sqlitepoc

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

type backuper interface {
	NewBackup(dstUri string) (*sqlite.Backup, error)
	NewRestore(srcUri string) (*sqlite.Backup, error)
}

// Helper invoked as subprocess for SIGKILL crash simulation in POC 3.
func TestPOC03_SubprocessHelper(t *testing.T) {
	stage := os.Getenv("POC03_KILL_STAGE")
	if stage == "" {
		return
	}
	dbPath := os.Getenv("POC03_DB")
	bakPath := os.Getenv("POC03_BAK")
	mode := os.Getenv("POC03_MODE")

	ctx := context.Background()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open err: %v\n", err)
		os.Exit(2)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		os.Exit(2)
	}

	switch stage {
	case "during_backup":
		// Hold BEGIN IMMEDIATE and start VACUUM INTO in conn2, then pause so parent SIGKILLs us
		_, _ = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		conn2, _ := db.Conn(ctx)
		go func() {
			_, _ = conn2.ExecContext(ctx, "VACUUM INTO ?", bakPath)
		}()
		fmt.Println("READY_TO_KILL")
		time.Sleep(10 * time.Second)

	case "during_rebuild":
		_, _ = conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		_, _ = conn.ExecContext(ctx, "CREATE TABLE __stratum_new_items (id INTEGER PRIMARY KEY, val TEXT)")
		_, _ = conn.ExecContext(ctx, "INSERT INTO __stratum_new_items SELECT id, val || '_v2' FROM items")
		fmt.Println("READY_TO_KILL")
		time.Sleep(10 * time.Second)

	case "during_restore_api":
		// Start Online Backup API restore (step 1 page only) and pause for SIGKILL
		err = conn.Raw(func(driverConn any) error {
			b, err := driverConn.(backuper).NewRestore(bakPath)
			if err != nil {
				return err
			}
			_, err = b.Step(1) // copy only 1 page, do NOT finish
			if err != nil {
				return err
			}
			fmt.Printf("READY_TO_KILL mode=%s remaining=%d\n", mode, b.Remaining())
			time.Sleep(10 * time.Second)
			return b.Finish()
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "restore api err: %v\n", err)
			os.Exit(3)
		}
	}
}

// POC 3: Backup sob lock (Conn1 BEGIN IMMEDIATE + Conn2 VACUUM INTO ?) e restauração
// em WAL e DELETE, com escritas concorrentes, comparando file-swap vs SQLite Online Backup API
// (NewRestore) e SIGKILL em cada etapa.
func TestPOC03_BackupUnderLockAndRestoreComparison(t *testing.T) {
	for _, journalMode := range []string{"WAL", "DELETE"} {
		t.Run("journal="+journalMode, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "app.db")
			bakPath := filepath.Join(dir, "app.bak.db")

			db, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(4)

			if _, err := db.ExecContext(ctx, fmt.Sprintf("PRAGMA journal_mode=%s", journalMode)); err != nil {
				t.Fatal(err)
			}
			var actualMode string
			_ = db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&actualMode)
			if _, err := db.ExecContext(ctx, "CREATE TABLE items (id INTEGER PRIMARY KEY, val TEXT)"); err != nil {
				t.Fatal(err)
			}
			// Insert enough rows to span multiple pages for Online Backup API step test
			tx, _ := db.BeginTx(ctx, nil)
			for i := 1; i <= 500; i++ {
				if _, err := tx.ExecContext(ctx, "INSERT INTO items(id, val) VALUES (?, ?)", i, fmt.Sprintf("original-payload-%04d-padding-padding-padding", i)); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}

			// Step 1: Conn1 acquires BEGIN IMMEDIATE (blocks all writers)
			conn1, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn1.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
				t.Fatalf("conn1 BEGIN IMMEDIATE failed: %v", err)
			}

			// Concurrent writer attempt while Conn1 holds BEGIN IMMEDIATE MUST fail with SQLITE_BUSY (timeout=100ms)
			var writerBlocked atomic.Bool
			writerDB, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(100)")
			if err != nil {
				t.Fatal(err)
			}
			_, wErr := writerDB.ExecContext(ctx, "INSERT INTO items(id, val) VALUES (9999, 'concurrent')")
			writerDB.Close()
			if wErr != nil {
				writerBlocked.Store(true)
			}
			t.Logf("[%s] Concurrent writer while Conn1 holds BEGIN IMMEDIATE: blocked=%v err=%v", actualMode, writerBlocked.Load(), wErr)
			if !writerBlocked.Load() {
				t.Fatalf("concurrent writer was NOT blocked!")
			}

			// Step 2: Conn2 executes parameterized VACUUM INTO ? (NOT string-interpolated!)
			conn2, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn2.ExecContext(ctx, "VACUUM INTO ?", bakPath); err != nil {
				t.Fatalf("[%s] Conn2 VACUUM INTO ? failed while Conn1 holds BEGIN IMMEDIATE: %v", actualMode, err)
			}
			conn2.Close()
			t.Logf("[%s] Conn2 parameterized 'VACUUM INTO ?' succeeded under Conn1 BEGIN IMMEDIATE!", actualMode)

			// Step 3: Conn1 commits destructive change (simulating bad migration)
			if _, err := conn1.ExecContext(ctx, "DELETE FROM items WHERE id > 10"); err != nil {
				t.Fatal(err)
			}
			if _, err := conn1.ExecContext(ctx, "COMMIT"); err != nil {
				t.Fatal(err)
			}
			conn1.Close()

			// Verify backup integrity before restore
			bakDB, err := sql.Open("sqlite", bakPath)
			if err != nil {
				t.Fatal(err)
			}
			var bakCheck string
			var bakCount int
			_ = bakDB.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&bakCheck)
			_ = bakDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&bakCount)
			bakDB.Close()
			if bakCheck != "ok" || bakCount != 500 {
				t.Fatalf("backup invalid: integrity=%s count=%d", bakCheck, bakCount)
			}

			// Step 4: Compare Restore via SQLite Online Backup API (NewRestore) WITH an active reader open!
			readerDB, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(2000)")
			if err != nil {
				t.Fatal(err)
			}
			defer readerDB.Close()
			var preRestoreCount int
			_ = readerDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&preRestoreCount)
			t.Logf("[%s] Active reader before Online Backup API restore sees %d rows", actualMode, preRestoreCount)

			restoreConn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var pagesCopied int
			err = restoreConn.Raw(func(driverConn any) error {
				b, err := driverConn.(backuper).NewRestore(bakPath)
				if err != nil {
					return err
				}
				for {
					more, err := b.Step(50)
					if err != nil {
						_ = b.Finish()
						return err
					}
					if !more {
						pagesCopied = b.PageCount()
						break
					}
				}
				return b.Finish()
			})
			restoreConn.Close()
			if err != nil {
				t.Fatalf("[%s] Online Backup API restore failed: %v", actualMode, err)
			}

			var postRestoreCount int
			var postIntegrity string
			if err := readerDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&postRestoreCount); err != nil {
				t.Fatalf("reader after Online Backup API restore failed: %v", err)
			}
			if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&postIntegrity); err != nil {
				t.Fatal(err)
			}
			t.Logf("[%s] Online Backup API restore OK (pages=%d): reader sees %d rows, integrity=%s", actualMode, pagesCopied, postRestoreCount, postIntegrity)
			if postRestoreCount != 500 || postIntegrity != "ok" {
				t.Fatalf("Online Backup API restore mismatch: count=%d integrity=%s", postRestoreCount, postIntegrity)
			}

			// Step 5: Demonstrate file-swap hazard in WAL mode (replacing app.db while stale -wal exists)
			if journalMode == "WAL" {
				// Write new data into WAL without checkpointing
				if _, err := db.ExecContext(ctx, "PRAGMA wal_autocheckpoint=0"); err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, "DELETE FROM items WHERE id > 5"); err != nil {
					t.Fatal(err)
				}
				// Naive file-swap: copy bakPath over dbPath WITHOUT removing -wal/-shm
				bakBytes, _ := os.ReadFile(bakPath)
				_ = os.WriteFile(dbPath, bakBytes, 0600)
				checkDB, err := sql.Open("sqlite", dbPath)
				if err == nil {
					var ic string
					var cnt int
					err1 := checkDB.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&ic)
					err2 := checkDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&cnt)
					checkDB.Close()
					t.Logf("[WAL file-swap hazard] Replacing .db with stale -wal present -> integrity=%q (err=%v), count=%d (err=%v)", ic, err1, cnt, err2)
				}
				// Clean up for SIGKILL tests
				_ = os.Remove(dbPath + "-wal")
				_ = os.Remove(dbPath + "-shm")
				_ = os.WriteFile(dbPath, bakBytes, 0600)
			}

			// Step 6: SIGKILL at each stage (during_backup, during_rebuild, during_restore_api)
			for _, stage := range []string{"during_backup", "during_rebuild", "during_restore_api"} {
				stageDir := t.TempDir()
				stageDB := filepath.Join(stageDir, "kill.db")
				stageBak := filepath.Join(stageDir, "kill.bak.db")
				raw, _ := os.ReadFile(bakPath)
				_ = os.WriteFile(stageDB, raw, 0600)
				if stage == "during_restore_api" {
					_ = os.WriteFile(stageBak, raw, 0600)
				}
				// Ensure journal mode on stageDB
				sdb, _ := sql.Open("sqlite", stageDB)
				_, _ = sdb.ExecContext(ctx, fmt.Sprintf("PRAGMA journal_mode=%s", journalMode))
				sdb.Close()

				cmd := exec.Command(os.Args[0], "-test.run=TestPOC03_SubprocessHelper")
				cmd.Env = append(os.Environ(),
					"POC03_KILL_STAGE="+stage,
					"POC03_DB="+stageDB,
					"POC03_BAK="+stageBak,
					"POC03_MODE="+journalMode,
				)
				stdout, _ := cmd.StdoutPipe()
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				buf := make([]byte, 256)
				done := make(chan struct{})
				go func() {
					_, _ = stdout.Read(buf)
					close(done)
				}()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
				}
				// Send SIGKILL!
				_ = cmd.Process.Kill()
				_ = cmd.Wait()

				// Inspect stageDB after SIGKILL
				verifyDB, err := sql.Open("sqlite", stageDB)
				if err != nil {
					t.Fatal(err)
				}
				var ic string
				var cnt int
				errIC := verifyDB.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&ic)
				errCnt := verifyDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM items").Scan(&cnt)
				verifyDB.Close()
				t.Logf("[%s] SIGKILL stage=%s -> integrity=%q (err=%v), items=%d (err=%v)", actualMode, stage, ic, errIC, cnt, errCnt)
				if errors.Is(errIC, sql.ErrNoRows) || ic != "ok" || cnt != 500 {
					t.Fatalf("[%s] DB corrupted after SIGKILL in stage=%s: ic=%q cnt=%d", actualMode, stage, ic, cnt)
				}
			}
		})
	}
}
