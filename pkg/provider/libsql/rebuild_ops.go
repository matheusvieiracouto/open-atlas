package libsql

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
)

func quoteIdentLibSQL(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (s *session) execTypedQuery(ctx context.Context, tx provider.TxHandle, sqlStmt string, args ...any) (*StmtResult, error) {
	if ltx, ok := tx.(*libsqlTxHandle); ok && ltx.stream != nil {
		return ltx.stream.Execute(ctx, sqlStmt, args...)
	}
	return s.transport.Execute(ctx, sqlStmt, args...)
}

func (s *session) execPreserveSequence(ctx context.Context, tx provider.TxHandle, op plan.TypedOperation, state *provider.RuntimeState) error {
	if err := s.beginOp(); err != nil {
		return err
	}
	defer s.endOp()
	if state == nil {
		return nil
	}
	if state.Sequences == nil {
		state.Sequences = map[string]int64{}
	}
	phase := op.Params["phase"]
	tbl := op.Params["table"]
	if tbl == "" {
		tbl = op.Target
	}
	switch phase {
	case "capture":
		res, err := s.execTypedQuery(ctx, tx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='sqlite_sequence'")
		if err != nil {
			return fmt.Errorf("libsql: preserve_sequence check: %w", err)
		}
		if res == nil || len(res.Rows) == 0 || len(res.Rows[0]) == 0 {
			return nil
		}
		exists, err := hranaValueToInt64(res.Rows[0][0])
		if err != nil {
			return fmt.Errorf("libsql: preserve_sequence parse exists: %w", err)
		}
		if exists == 0 {
			return nil
		}
		seqRes, err := s.execTypedQuery(ctx, tx, "SELECT seq FROM sqlite_sequence WHERE name = ?", tbl)
		if err != nil {
			return fmt.Errorf("libsql: preserve_sequence capture %q: %w", tbl, err)
		}
		if seqRes == nil || len(seqRes.Rows) == 0 || len(seqRes.Rows[0]) == 0 {
			return nil
		}
		seqVal, err := hranaValueToInt64(seqRes.Rows[0][0])
		if err != nil {
			return fmt.Errorf("libsql: preserve_sequence parse %q: %w", tbl, err)
		}
		state.Sequences[tbl] = seqVal
		return nil
	case "restore":
		if s.readOnly {
			return fmt.Errorf("%w: cannot restore sqlite_sequence in read-only session", provider.ErrUnsupportedObject)
		}
		fromTbl := op.Params["from_table"]
		if fromTbl == "" {
			fromTbl = tbl
		}
		seqVal, ok := state.Sequences[fromTbl]
		if !ok || seqVal <= 0 {
			return nil
		}
		res, err := s.execTypedQuery(ctx, tx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='sqlite_sequence'")
		if err != nil {
			return fmt.Errorf("libsql: preserve_sequence restore check: %w", err)
		}
		if res == nil || len(res.Rows) == 0 || len(res.Rows[0]) == 0 {
			return nil
		}
		exists, err := hranaValueToInt64(res.Rows[0][0])
		if err != nil {
			return fmt.Errorf("libsql: preserve_sequence parse exists: %w", err)
		}
		if exists == 0 {
			return nil
		}
		curRes, err := s.execTypedQuery(ctx, tx, "SELECT seq FROM sqlite_sequence WHERE name = ?", tbl)
		if err != nil {
			return fmt.Errorf("libsql: preserve_sequence read %q: %w", tbl, err)
		}
		if curRes == nil || len(curRes.Rows) == 0 || len(curRes.Rows[0]) == 0 {
			_, err = s.execTypedQuery(ctx, tx, "INSERT INTO sqlite_sequence(name, seq) VALUES (?, ?)", tbl, seqVal)
			return err
		}
		curSeq, err := hranaValueToInt64(curRes.Rows[0][0])
		if err != nil {
			return err
		}
		if seqVal > curSeq {
			_, err = s.execTypedQuery(ctx, tx, "UPDATE sqlite_sequence SET seq = ? WHERE name = ?", seqVal, tbl)
			return err
		}
		return nil
	default:
		return fmt.Errorf("libsql: unsupported preserve_sequence phase %q", phase)
	}
}

func (s *session) execVerifyRebuildExpected(ctx context.Context, tx provider.TxHandle, op plan.TypedOperation) error {
	if err := s.beginOp(); err != nil {
		return err
	}
	defer s.endOp()
	fromTbl := op.Params["from_table"]
	tmpTbl := op.Params["tmp_table"]
	var cols []string
	if raw := strings.TrimSpace(op.Params["columns"]); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cols); err != nil {
			return fmt.Errorf("libsql: decode rebuild columns: %w", err)
		}
	}
	if len(cols) == 0 {
		return nil
	}
	if fromTbl == "" || tmpTbl == "" || strings.ContainsRune(fromTbl, 0) || strings.ContainsRune(tmpTbl, 0) {
		return fmt.Errorf("libsql: invalid rebuild table names %q -> %q", fromTbl, tmpTbl)
	}
	for _, c := range cols {
		if c == "" || strings.ContainsRune(c, 0) {
			return fmt.Errorf("libsql: invalid rebuild column %q", c)
		}
	}
	allowLossy := strings.EqualFold(op.Params["allow_lossy_cast"], "true")

	fromCount, fromHash, err := s.typedTableHashLibSQL(ctx, tx, fromTbl, cols)
	if err != nil {
		return err
	}
	tmpCount, tmpHash, err := s.typedTableHashLibSQL(ctx, tx, tmpTbl, cols)
	if err != nil {
		return err
	}
	if fromCount != tmpCount {
		return fmt.Errorf("libsql: rebuild verification failed for %q -> %q: row count mismatch (%d != %d)", fromTbl, tmpTbl, fromCount, tmpCount)
	}
	if fromHash != tmpHash && !allowLossy {
		return fmt.Errorf("libsql: rebuild verification failed for %q -> %q: typed content hash mismatch (lossy type conversion or data alteration detected; set allow_lossy_cast to override)", fromTbl, tmpTbl)
	}
	return nil
}

func (s *session) typedTableHashLibSQL(ctx context.Context, tx provider.TxHandle, tableName string, cols []string) (int64, string, error) {
	quotedCols := make([]string, len(cols))
	orderBy := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = quoteIdentLibSQL(c)
		orderBy[i] = quoteIdentLibSQL(c) + " COLLATE BINARY"
	}
	q := fmt.Sprintf("SELECT %s FROM %s ORDER BY %s",
		strings.Join(quotedCols, ", "),
		quoteIdentLibSQL(tableName),
		strings.Join(orderBy, ", "),
	)
	res, err := s.execTypedQuery(ctx, tx, q)
	if err != nil {
		return 0, "", fmt.Errorf("libsql: typedTableHash query on %q: %w", tableName, err)
	}
	h := sha256.New()
	var buf [8]byte
	var tag [1]byte
	var count int64
	if res != nil {
		for _, row := range res.Rows {
			binary.LittleEndian.PutUint32(buf[:4], uint32(len(cols)))
			_, _ = h.Write(buf[:4])
			for _, cell := range row {
				v, err := cell.GoValue()
				if err != nil {
					return 0, "", fmt.Errorf("libsql: typedTableHash value on %q: %w", tableName, err)
				}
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
					return 0, "", fmt.Errorf("libsql: typedTableHash unsupported column type %T", v)
				}
			}
			count++
		}
	}
	return count, hex.EncodeToString(h.Sum(nil)), nil
}

func hranaValueToInt64(v Value) (int64, error) {
	gv, err := v.GoValue()
	if err != nil {
		return 0, err
	}
	switch x := gv.(type) {
	case int64:
		return x, nil
	case float64:
		return int64(x), nil
	case string:
		return strconv.ParseInt(strings.TrimSpace(x), 10, 64)
	case nil:
		return 0, nil
	default:
		return 0, fmt.Errorf("unexpected integer value type %T", gv)
	}
}
