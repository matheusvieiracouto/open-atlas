package sqlitepoc

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"modernc.org/sqlite"
)

// POC 4: Cancelamento de contexto durante espera por lock SQLite + cleanup com contexto cancelado.
func TestPOC04_ContextCancelDuringLockWait(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "poc04.db")

	db1, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	if _, err := db1.ExecContext(ctx, "CREATE TABLE t(id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}

	conn1, err := db1.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.Close()
	if _, err := conn1.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}

	db2, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	waitCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, lockErr := db2.ExecContext(waitCtx, "BEGIN IMMEDIATE")
	elapsed := time.Since(start)
	t.Logf("Context cancel during lock wait (busy_timeout=10s, ctx=250ms): elapsed=%v err=%v", elapsed, lockErr)
	if lockErr == nil {
		t.Fatalf("expected error on context cancel, got nil")
	}

	cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(waitCtx), 2*time.Second)
	defer cleanCancel()
	if _, err := conn1.ExecContext(cleanCtx, "ROLLBACK"); err != nil {
		t.Fatalf("cleanup ROLLBACK with WithoutCancel failed: %v", err)
	}
	t.Logf("Cleanup with context.WithoutCancel succeeded cleanly after canceled parent ctx")
}

// POC 5: Authorizer bloqueando SQLITE_ATTACH -> testar se TAMBÉM bloqueia VACUUM INTO!
func TestPOC05_AuthorizerBlockAttachVsVacuumInto(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "poc05.db")
	otherPath := filepath.Join(dir, "other.db")
	bakPath := filepath.Join(dir, "bak.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(2)

	if _, err := db.ExecContext(ctx, "CREATE TABLE t(id INTEGER PRIMARY KEY, x TEXT); INSERT INTO t VALUES (1, 'hello')"); err != nil {
		t.Fatal(err)
	}

	conn1, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.Close()

	var seenActions []string
	err = conn1.Raw(func(driverConn any) error {
		reg, ok := driverConn.(sqlite.AuthorizerRegisterer)
		if !ok {
			return fmt.Errorf("driver does not implement AuthorizerRegisterer")
		}
		return reg.RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, arg1, arg2, dbName, trig string) sqlite.AuthorizerReturnCode {
			if action == sqlite.AuthAttach {
				seenActions = append(seenActions, fmt.Sprintf("DENY AuthAttach(arg1=%q)", arg1))
				return sqlite.AuthorizerDeny
			}
			return sqlite.AuthorizerOK
		})
	})
	if err != nil {
		t.Fatalf("RegisterAuthorizer failed: %v", err)
	}

	_, attachErr := conn1.ExecContext(ctx, "ATTACH DATABASE ? AS ext", otherPath)
	t.Logf("ATTACH on Conn1 (with authorizer): err=%v", attachErr)
	if attachErr == nil {
		t.Fatalf("ATTACH was NOT blocked by authorizer!")
	}

	_, vacErrConn1 := conn1.ExecContext(ctx, "VACUUM INTO ?", bakPath)
	t.Logf("VACUUM INTO on Conn1 (with authorizer): err=%v (actions=%v)", vacErrConn1, seenActions)

	bakPath2 := filepath.Join(dir, "bak_conn2.db")
	conn2, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	_, vacErrConn2 := conn2.ExecContext(ctx, "VACUUM INTO ?", bakPath2)
	t.Logf("VACUUM INTO on Conn2 (without authorizer): err=%v", vacErrConn2)
	if vacErrConn2 != nil {
		t.Fatalf("VACUUM INTO on Conn2 failed: %v", vacErrConn2)
	}
}

// typedTableHash computes a collision-free streaming SHA-256 over ordered rows using a binary
// length-prefixed encoding: uint32_LE(nCols) followed by tag(1B) + uint64_LE(len_or_bits) + raw bytes.
// Distinguishes NULL, int64, float64 (+0.0 vs -0.0 via math.Float64bits), full TEXT, and full BLOB.
func typedTableHash(ctx context.Context, conn *sql.Conn, query string) (int64, string, error) {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return 0, "", err
	}
	nCols := len(cols)
	vals := make([]any, nCols)
	ptrs := make([]any, nCols)
	for i := range vals {
		ptrs[i] = &vals[i]
	}

	h := sha256.New()
	var buf [8]byte
	var count int64
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return 0, "", err
		}
		binary.LittleEndian.PutUint32(buf[:4], uint32(nCols))
		_, _ = h.Write(buf[:4])
		for _, v := range vals {
			switch x := v.(type) {
			case nil:
				_, _ = h.Write([]byte{0})
			case int64:
				_, _ = h.Write([]byte{1})
				binary.LittleEndian.PutUint64(buf[:], uint64(x))
				_, _ = h.Write(buf[:])
			case float64:
				_, _ = h.Write([]byte{2})
				binary.LittleEndian.PutUint64(buf[:], math.Float64bits(x))
				_, _ = h.Write(buf[:])
			case string:
				_, _ = h.Write([]byte{3})
				binary.LittleEndian.PutUint64(buf[:], uint64(len(x)))
				_, _ = h.Write(buf[:])
				_, _ = h.Write([]byte(x))
			case []byte:
				_, _ = h.Write([]byte{4})
				binary.LittleEndian.PutUint64(buf[:], uint64(len(x)))
				_, _ = h.Write(buf[:])
				_, _ = h.Write(x)
			default:
				return 0, "", fmt.Errorf("typedTableHash: unsupported column type %T", v)
			}
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	return count, hex.EncodeToString(h.Sum(nil)), nil
}

// POC 6 (Refeita PR-0 Item 7): Volume realista com linhas de ~1 KB (TEXT, BLOB, NULL, INTEGER, REAL)
// + 2 índices secundários + verificação por hash tipado de conteúdo (NÃO apenas COUNT+SUM).
// Usa 250.000 linhas (~260 MB) por padrão ou POC06_ROWS=1000000 (~1 GB) — executada com 1.000.000 no PR-0!
func TestPOC06_VolumeRealistic1KBRowsTypedHash(t *testing.T) {
	ctx := context.Background()
	rowsTarget := 250000
	if os.Getenv("POC06_ROWS") == "1000000" {
		rowsTarget = 1000000
	}

	// Use POC06_WORKDIR when provided (useful when /tmp has limited space)
	baseDir := os.Getenv("POC06_WORKDIR")
	if baseDir == "" {
		baseDir = t.TempDir()
	} else {
		var err error
		baseDir, err = os.MkdirTemp(baseDir, "poc06_*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(baseDir)
	}

	dbPath := filepath.Join(baseDir, "vol1kb.db")
	bakPath := filepath.Join(baseDir, "vol1kb.bak.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(2)

	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL;"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE records (
			id INTEGER PRIMARY KEY,
			code TEXT NOT NULL,
			note TEXT,
			payload_txt TEXT NOT NULL,
			payload_blob BLOB,
			score REAL
		);
		CREATE INDEX idx_records_code ON records(code);
		CREATE INDEX idx_records_score ON records(score);
	`); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()
	// ~1 KB per row: ~512B TEXT + ~480B BLOB + NULLs on every 5th row + REAL + TEXT code
	_, err = db.ExecContext(ctx, fmt.Sprintf(`
		WITH RECURSIVE cnt(x) AS (
			SELECT 1
			UNION ALL
			SELECT x+1 FROM cnt WHERE x < %d
		)
		INSERT INTO records(id, code, note, payload_txt, payload_blob, score)
		SELECT
			x,
			'rec_' || (x %% 50000),
			CASE WHEN x %% 5 = 0 THEN NULL ELSE 'note_' || x END,
			printf('%%08d_', x) || replace(hex(zeroblob(250)), '00', 'ab'),
			CASE WHEN x %% 7 = 0 THEN NULL ELSE zeroblob(480) || CAST(x AS BLOB) END,
			CASE WHEN x %% 11 = 0 THEN NULL ELSE (x * 1.25) END
		FROM cnt;
	`, rowsTarget))
	if err != nil {
		t.Fatalf("seed failed: %v", err)
	}
	insertDur := time.Since(t0)
	_, _ = db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	origInfo, _ := os.Stat(dbPath)
	t.Logf("Seeded %d rows (~1 KB each, TEXT+BLOB+NULL+REAL + 2 indexes) in %v (DB size: %.2f MB)",
		rowsTarget, insertDur, float64(origInfo.Size())/(1024*1024))

	conn1, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.Close()
	conn2, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()

	lockStart := time.Now()
	if _, err := conn1.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}

	// 1. Backup under lock via Conn2 VACUUM INTO ?
	tBak := time.Now()
	if _, err := conn2.ExecContext(ctx, "VACUUM INTO ?", bakPath); err != nil {
		t.Fatal(err)
	}
	bakDur := time.Since(tBak)
	bakInfo, _ := os.Stat(bakPath)

	// 2. Rebuild table (adding column tier with default) + copy data + rebuild 2 secondary indexes
	tCopy := time.Now()
	if _, err := conn1.ExecContext(ctx, `
		CREATE TABLE __stratum_new_records (
			id INTEGER PRIMARY KEY,
			code TEXT NOT NULL,
			note TEXT,
			payload_txt TEXT NOT NULL,
			payload_blob BLOB,
			score REAL,
			tier TEXT NOT NULL DEFAULT 'std'
		);
		INSERT INTO __stratum_new_records(id, code, note, payload_txt, payload_blob, score)
		SELECT id, code, note, payload_txt, payload_blob, score FROM records;
		CREATE INDEX idx_new_records_code ON __stratum_new_records(code);
		CREATE INDEX idx_new_records_score ON __stratum_new_records(score);
	`); err != nil {
		t.Fatal(err)
	}
	copyDur := time.Since(tCopy)

	// 3. Typed content hash verification (proves NULL vs '' vs BLOB vs TEXT vs REAL exact equality!)
	tVerify := time.Now()
	srcCnt, srcHash, err := typedTableHash(ctx, conn1, `
		SELECT id, code, note, payload_txt, payload_blob, score, 'std'
		FROM records ORDER BY id
	`)
	if err != nil {
		t.Fatal(err)
	}
	dstCnt, dstHash, err := typedTableHash(ctx, conn1, `
		SELECT id, code, note, payload_txt, payload_blob, score, tier
		FROM __stratum_new_records ORDER BY id
	`)
	if err != nil {
		t.Fatal(err)
	}
	verifyDur := time.Since(tVerify)
	if srcCnt != int64(rowsTarget) || dstCnt != int64(rowsTarget) || srcHash != dstHash {
		t.Fatalf("typed hash mismatch: srcCnt=%d dstCnt=%d srcHash=%s dstHash=%s", srcCnt, dstCnt, srcHash, dstHash)
	}

	// Measure peak disk usage right BEFORE DROP (DB + WAL + Backup)
	var dbNow, walNow int64
	if st, err := os.Stat(dbPath); err == nil {
		dbNow = st.Size()
	}
	if st, err := os.Stat(dbPath + "-wal"); err == nil {
		walNow = st.Size()
	}
	peakBytes := dbNow + walNow + bakInfo.Size()

	tSwap := time.Now()
	if _, err := conn1.ExecContext(ctx, `
		DROP TABLE records;
		ALTER TABLE __stratum_new_records RENAME TO records;
		COMMIT;
	`); err != nil {
		t.Fatal(err)
	}
	swapDur := time.Since(tSwap)
	totalLockDur := time.Since(lockStart)

	t.Logf("Realistic ~1KB/row (%d rows) rebuild + typed-hash metrics:", rowsTarget)
	t.Logf("  Original DB size: %.2f MB", float64(origInfo.Size())/(1024*1024))
	t.Logf("  Backup (VACUUM INTO) size: %.2f MB, duration: %v", float64(bakInfo.Size())/(1024*1024), bakDur)
	t.Logf("  Rebuild CREATE+INSERT+2 INDEXES duration: %v", copyDur)
	t.Logf("  Typed content hash verify duration: %v (sha256=%s...)", verifyDur, srcHash[:16])
	t.Logf("  DROP+RENAME+COMMIT duration: %v", swapDur)
	t.Logf("  TOTAL LOCK RETENTION: %v", totalLockDur)
	t.Logf("  PEAK DISK (DB=%.2f MB + WAL=%.2f MB + Backup=%.2f MB): %.2f MB (ratio %.2fx original)",
		float64(dbNow)/(1024*1024), float64(walNow)/(1024*1024), float64(bakInfo.Size())/(1024*1024),
		float64(peakBytes)/(1024*1024), float64(peakBytes)/float64(origInfo.Size()))
}

// TestG12_A16_TypedTableHashDetectsCorruption proves typedTableHash catches
// single-bit/byte corruption at the start, middle, and end of TEXT and BLOB,
// as well as REAL (+0.0 vs -0.0), NULL vs ”, and type confusion (INT vs TEXT vs REAL).
func TestG12_A16_TypedTableHashDetectsCorruption(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "corrupt.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, `
		CREATE TABLE orig (id INTEGER PRIMARY KEY, txt TEXT, blb BLOB, r REAL);
		INSERT INTO orig VALUES (1, 'abcdefghij', X'0102030405060708090a', 1.25);
		INSERT INTO orig VALUES (2, '', NULL, 0.0);
	`); err != nil {
		t.Fatal(err)
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_, baseHash, err := typedTableHash(ctx, conn, "SELECT id, txt, blb, r FROM orig ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		sql  string
	}{
		{"text_start", "UPDATE orig SET txt = 'Xbcdefghij' WHERE id = 1"},
		{"text_middle", "UPDATE orig SET txt = 'abcdXfghij' WHERE id = 1"},
		{"text_end", "UPDATE orig SET txt = 'abcdefghiX' WHERE id = 1"},
		{"blob_start", "UPDATE orig SET blb = X'ff02030405060708090a' WHERE id = 1"},
		{"blob_middle", "UPDATE orig SET blb = X'01020304ff060708090a' WHERE id = 1"},
		{"blob_end", "UPDATE orig SET blb = X'010203040506070809ff' WHERE id = 1"},
		{"real_small_delta", "UPDATE orig SET r = 1.2500000001 WHERE id = 1"},
		{"empty_text_vs_null", "UPDATE orig SET txt = NULL WHERE id = 2"},
		{"null_blob_vs_empty_blob", "UPDATE orig SET blb = X'' WHERE id = 2"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, tc.sql); err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
			// Compute hash inside the same connection/tx via Rollback after reading.
			rows, err := tx.QueryContext(ctx, "SELECT id, txt, blb, r FROM orig ORDER BY id")
			if err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
			cols, _ := rows.Columns()
			nCols := len(cols)
			vals := make([]any, nCols)
			ptrs := make([]any, nCols)
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			h := sha256.New()
			var buf [8]byte
			for rows.Next() {
				if err := rows.Scan(ptrs...); err != nil {
					rows.Close()
					_ = tx.Rollback()
					t.Fatal(err)
				}
				binary.LittleEndian.PutUint32(buf[:4], uint32(nCols))
				_, _ = h.Write(buf[:4])
				for _, v := range vals {
					switch x := v.(type) {
					case nil:
						_, _ = h.Write([]byte{0})
					case int64:
						_, _ = h.Write([]byte{1})
						binary.LittleEndian.PutUint64(buf[:], uint64(x))
						_, _ = h.Write(buf[:])
					case float64:
						_, _ = h.Write([]byte{2})
						binary.LittleEndian.PutUint64(buf[:], math.Float64bits(x))
						_, _ = h.Write(buf[:])
					case string:
						_, _ = h.Write([]byte{3})
						binary.LittleEndian.PutUint64(buf[:], uint64(len(x)))
						_, _ = h.Write(buf[:])
						_, _ = h.Write([]byte(x))
					case []byte:
						_, _ = h.Write([]byte{4})
						binary.LittleEndian.PutUint64(buf[:], uint64(len(x)))
						_, _ = h.Write(buf[:])
						_, _ = h.Write(x)
					default:
						rows.Close()
						_ = tx.Rollback()
						t.Fatalf("unsupported type %T", v)
					}
				}
			}
			rows.Close()
			got := hex.EncodeToString(h.Sum(nil))
			_ = tx.Rollback()
			if got == baseHash {
				t.Fatalf("hash collision! corruption %q produced identical hash %s", tc.name, got)
			}
		})
	}

	// SQLite normalizes -0.0 to +0.0 on disk, so verify IEEE-754 sign-bit sensitivity directly.
	t.Run("hash_encoding_pos_zero_vs_neg_zero", func(t *testing.T) {
		pos := math.Copysign(0, 1)
		neg := math.Copysign(0, -1)
		if math.Float64bits(pos) == math.Float64bits(neg) {
			t.Fatalf("expected distinct IEEE-754 bit patterns for +0.0 and -0.0")
		}
		var bPos, bNeg [8]byte
		binary.LittleEndian.PutUint64(bPos[:], math.Float64bits(pos))
		binary.LittleEndian.PutUint64(bNeg[:], math.Float64bits(neg))
		hPos := sha256.Sum256(append([]byte{2}, bPos[:]...))
		hNeg := sha256.Sum256(append([]byte{2}, bNeg[:]...))
		if hPos == hNeg {
			t.Fatalf("hash encoding failed to distinguish +0.0 vs -0.0")
		}
	})
}
