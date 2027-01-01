package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"

	"stratum/pkg/provider"
	"stratum/pkg/sqlcheck"
)

// typedTableHash computes a collision-free streaming SHA-256 over ordered rows using a binary
// length-prefixed encoding: uint32_LE(nCols) followed by tag(1B) + uint64_LE(len_or_bits) + raw bytes.
// Distinguishes NULL, int64, float64 (+0.0 vs -0.0 via math.Float64bits), full TEXT, and full BLOB.
// Because SQLite storage classes map directly to these Go types, any lossy conversion during a
// 12-step table rebuild (e.g. TEXT -> INTEGER or REAL -> INTEGER truncation) produces a different hash.
func typedTableHash(ctx context.Context, conn *sql.Conn, tableName string, cols []string) (int64, string, error) {
	if len(cols) == 0 {
		return 0, "", fmt.Errorf("sqlite: typedTableHash requires at least one column")
	}
	quotedCols := make([]string, len(cols))
	orderBy := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = quoteIdent(c)
		orderBy[i] = quoteIdent(c) + " COLLATE BINARY"
	}
	q := fmt.Sprintf("SELECT %s FROM %s ORDER BY %s",
		strings.Join(quotedCols, ", "),
		quoteIdent(tableName),
		strings.Join(orderBy, ", "),
	)
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return 0, "", fmt.Errorf("sqlite: typedTableHash query on %q: %w", tableName, err)
	}
	defer func() { _ = rows.Close() }()

	nCols := len(cols)
	vals := make([]any, nCols)
	ptrs := make([]any, nCols)
	for i := range vals {
		ptrs[i] = &vals[i]
	}

	h := sha256.New()
	var buf [8]byte
	var tag [1]byte
	var count int64
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return 0, "", fmt.Errorf("sqlite: typedTableHash scan on %q: %w", tableName, err)
		}
		binary.LittleEndian.PutUint32(buf[:4], uint32(nCols))
		_, _ = h.Write(buf[:4])
		for _, v := range vals {
			switch x := v.(type) {
			case nil:
				tag[0] = 0
				_, _ = h.Write(tag[:])
			case int64:
				tag[0] = 1
				_, _ = h.Write(tag[:])
				binary.LittleEndian.PutUint64(buf[:], uint64(x))
				_, _ = h.Write(buf[:])
			case float64:
				tag[0] = 2
				_, _ = h.Write(tag[:])
				binary.LittleEndian.PutUint64(buf[:], math.Float64bits(x))
				_, _ = h.Write(buf[:])
			case string:
				tag[0] = 3
				_, _ = h.Write(tag[:])
				binary.LittleEndian.PutUint64(buf[:], uint64(len(x)))
				_, _ = h.Write(buf[:])
				_, _ = io.WriteString(h, x)
			case []byte:
				tag[0] = 4
				_, _ = h.Write(tag[:])
				binary.LittleEndian.PutUint64(buf[:], uint64(len(x)))
				_, _ = h.Write(buf[:])
				_, _ = h.Write(x)
			default:
				return 0, "", fmt.Errorf("sqlite: typedTableHash unsupported column type %T", v)
			}
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, "", fmt.Errorf("sqlite: typedTableHash rows on %q: %w", tableName, err)
	}
	return count, hex.EncodeToString(h.Sum(nil)), nil
}

// verifyRebuildExpected compares row count and typed SHA-256 content hash between fromTable
// and tmpTable for the preserved columns before DROP TABLE fromTable executes (SQL-05).
func verifyRebuildExpected(ctx context.Context, conn *sql.Conn, fromTable, tmpTable string, cols []string, allowLossyCast bool) error {
	if len(cols) == 0 {
		return nil
	}
	fromCount, fromHash, err := typedTableHash(ctx, conn, fromTable, cols)
	if err != nil {
		return err
	}
	tmpCount, tmpHash, err := typedTableHash(ctx, conn, tmpTable, cols)
	if err != nil {
		return err
	}
	if fromCount != tmpCount {
		return fmt.Errorf("sqlite: rebuild verification failed for %q -> %q: row count mismatch (%d != %d)", fromTable, tmpTable, fromCount, tmpCount)
	}
	if fromHash != tmpHash && !allowLossyCast {
		return fmt.Errorf("sqlite: rebuild verification failed for %q -> %q: typed content hash mismatch (lossy type conversion or data alteration detected; set allow_lossy_cast to override)", fromTable, tmpTable)
	}
	return nil
}

func encodeColumnListParam(cols []string) (string, error) {
	b, err := json.Marshal(cols)
	if err != nil {
		return "", fmt.Errorf("sqlite: encode columns param: %w", err)
	}
	return string(b), nil
}

func decodeColumnListParam(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var cols []string
	if err := json.Unmarshal([]byte(raw), &cols); err != nil {
		return nil, fmt.Errorf("sqlite: invalid columns param in OpVerifyRebuildExpected: %w", err)
	}
	return cols, nil
}

// isFTS5VirtualTableDDL verifies via tokenizer that ddl is `CREATE VIRTUAL TABLE ... USING fts5(...)`.
func isFTS5VirtualTableDDL(ddl string) bool {
	toks, err := sqlcheck.Tokenize("sqlite", ddl)
	if err != nil || len(toks) < 6 {
		return false
	}
	i := 0
	if !tokIsWord(toks[i], "CREATE") {
		return false
	}
	i++
	if i < len(toks) && (tokIsWord(toks[i], "TEMP") || tokIsWord(toks[i], "TEMPORARY")) {
		i++
	}
	if i+1 >= len(toks) || !tokIsWord(toks[i], "VIRTUAL") || !tokIsWord(toks[i+1], "TABLE") {
		return false
	}
	i += 2
	if i+2 < len(toks) && tokIsWord(toks[i], "IF") && tokIsWord(toks[i+1], "NOT") && tokIsWord(toks[i+2], "EXISTS") {
		i += 3
	}
	// Skip [schema.]table_name
	if i >= len(toks) {
		return false
	}
	i++
	if i+1 < len(toks) && toks[i].Kind == sqlcheck.TokPunct && toks[i].Val == "." {
		i += 2
	}
	return i+1 < len(toks) && tokIsWord(toks[i], "USING") && tokIsWord(toks[i+1], "FTS5")
}

// RebuildFTS5Index safely rebuilds an FTS5 virtual table's full-text index using
// SQLite's native `INSERT INTO <fts>(<fts>) VALUES('rebuild');` command (SQL-09B).
// Verifies via sqlite_schema + SQL tokenizer that the target is actually an FTS5 virtual table.
func RebuildFTS5Index(ctx context.Context, sess provider.Session, tableName string) error {
	s, ok := sess.(*session)
	if !ok {
		return fmt.Errorf("sqlite: RebuildFTS5Index requires a local sqlite session")
	}
	if strings.TrimSpace(tableName) == "" {
		return fmt.Errorf("sqlite: FTS5 table name is required")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	var ddl string
	err := s.migConn.QueryRowContext(ctx,
		`SELECT COALESCE(sql, '') FROM sqlite_schema WHERE type = 'table' AND name = ?`,
		tableName,
	).Scan(&ddl)
	if err != nil {
		return fmt.Errorf("sqlite: FTS5 table %q not found: %w", tableName, err)
	}
	if !isFTS5VirtualTableDDL(ddl) {
		return fmt.Errorf("sqlite: table %q is not an FTS5 virtual table", tableName)
	}
	qName := quoteIdent(tableName)
	stmt := fmt.Sprintf("INSERT INTO %s(%s) VALUES('rebuild');", qName, qName)
	if _, err := s.migConn.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("sqlite: FTS5 rebuild failed for %q: %w", tableName, err)
	}
	return nil
}
