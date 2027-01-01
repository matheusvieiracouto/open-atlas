package d1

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

func quoteIdentD1(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (s *session) execPreserveSequence(ctx context.Context, op plan.TypedOperation, state *provider.RuntimeState) error {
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
		qr, err := s.client.Query(ctx, "SELECT COUNT(*) AS cnt FROM sqlite_master WHERE type='table' AND name='sqlite_sequence'")
		if err != nil {
			return fmt.Errorf("d1: preserve_sequence check: %w", err)
		}
		if len(qr.Results) == 0 {
			return nil
		}
		exists, err := d1AnyToInt64(qr.Results[0]["cnt"])
		if err != nil {
			return fmt.Errorf("d1: preserve_sequence parse exists: %w", err)
		}
		if exists == 0 {
			return nil
		}
		seqQR, err := s.client.Query(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", tbl)
		if err != nil {
			return fmt.Errorf("d1: preserve_sequence capture %q: %w", tbl, err)
		}
		if len(seqQR.Results) == 0 {
			return nil
		}
		seqVal, err := d1AnyToInt64(seqQR.Results[0]["seq"])
		if err != nil {
			return fmt.Errorf("d1: preserve_sequence parse %q: %w", tbl, err)
		}
		state.Sequences[tbl] = seqVal
		return nil
	case "restore":
		if err := s.ensureWritable(); err != nil {
			return err
		}
		fromTbl := op.Params["from_table"]
		if fromTbl == "" {
			fromTbl = tbl
		}
		seqVal, ok := state.Sequences[fromTbl]
		if !ok || seqVal <= 0 {
			return nil
		}
		qr, err := s.client.Query(ctx, "SELECT COUNT(*) AS cnt FROM sqlite_master WHERE type='table' AND name='sqlite_sequence'")
		if err != nil {
			return fmt.Errorf("d1: preserve_sequence restore check: %w", err)
		}
		if len(qr.Results) == 0 {
			return nil
		}
		exists, err := d1AnyToInt64(qr.Results[0]["cnt"])
		if err != nil {
			return fmt.Errorf("d1: preserve_sequence parse exists: %w", err)
		}
		if exists == 0 {
			return nil
		}
		curQR, err := s.client.Query(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", tbl)
		if err != nil {
			return fmt.Errorf("d1: preserve_sequence read %q: %w", tbl, err)
		}
		if len(curQR.Results) == 0 {
			_, err = s.client.Query(ctx, "INSERT INTO sqlite_sequence(name, seq) VALUES (?, ?)", tbl, seqVal)
			return err
		}
		curSeq, err := d1AnyToInt64(curQR.Results[0]["seq"])
		if err != nil {
			return err
		}
		if seqVal > curSeq {
			_, err = s.client.Query(ctx, "UPDATE sqlite_sequence SET seq = ? WHERE name = ?", seqVal, tbl)
			return err
		}
		return nil
	default:
		return fmt.Errorf("d1: unsupported preserve_sequence phase %q", phase)
	}
}

func (s *session) execVerifyRebuildExpected(ctx context.Context, op plan.TypedOperation) error {
	fromTbl := op.Params["from_table"]
	tmpTbl := op.Params["tmp_table"]
	var cols []string
	if raw := strings.TrimSpace(op.Params["columns"]); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cols); err != nil {
			return fmt.Errorf("d1: decode rebuild columns: %w", err)
		}
	}
	if len(cols) == 0 {
		return nil
	}
	if fromTbl == "" || tmpTbl == "" || strings.ContainsRune(fromTbl, 0) || strings.ContainsRune(tmpTbl, 0) {
		return fmt.Errorf("d1: invalid rebuild table names %q -> %q", fromTbl, tmpTbl)
	}
	for _, c := range cols {
		if c == "" || strings.ContainsRune(c, 0) {
			return fmt.Errorf("d1: invalid rebuild column %q", c)
		}
	}
	allowLossy := strings.EqualFold(op.Params["allow_lossy_cast"], "true")

	fromCount, fromHash, err := s.typedTableHashD1(ctx, fromTbl, cols)
	if err != nil {
		return err
	}
	tmpCount, tmpHash, err := s.typedTableHashD1(ctx, tmpTbl, cols)
	if err != nil {
		return err
	}
	if fromCount != tmpCount {
		return fmt.Errorf("d1: rebuild verification failed for %q -> %q: row count mismatch (%d != %d)", fromTbl, tmpTbl, fromCount, tmpCount)
	}
	if fromHash != tmpHash && !allowLossy {
		return fmt.Errorf("d1: rebuild verification failed for %q -> %q: typed content hash mismatch (lossy type conversion or data alteration detected; set allow_lossy_cast to override)", fromTbl, tmpTbl)
	}
	return nil
}

func (s *session) typedTableHashD1(ctx context.Context, tableName string, cols []string) (int64, string, error) {
	selectExprs := make([]string, len(cols))
	orderBy := make([]string, len(cols))
	typeKeys := make([]string, len(cols))
	valKeys := make([]string, len(cols))
	for i, c := range cols {
		qc := quoteIdentD1(c)
		typeKeys[i] = fmt.Sprintf("__t_%d", i)
		valKeys[i] = fmt.Sprintf("__v_%d", i)
		// Include typeof() so D1 JSON number decoding still distinguishes INTEGER vs REAL vs TEXT vs BLOB.
		selectExprs[i] = fmt.Sprintf("typeof(%s) AS %s, %s AS %s",
			qc, quoteIdentD1(typeKeys[i]),
			qc, quoteIdentD1(valKeys[i]),
		)
		orderBy[i] = qc + " COLLATE BINARY"
	}
	q := fmt.Sprintf("SELECT %s FROM %s ORDER BY %s",
		strings.Join(selectExprs, ", "),
		quoteIdentD1(tableName),
		strings.Join(orderBy, ", "),
	)
	qr, err := s.client.Query(ctx, q)
	if err != nil {
		return 0, "", fmt.Errorf("d1: typedTableHash query on %q: %w", tableName, err)
	}
	h := sha256.New()
	var buf [8]byte
	var tag [1]byte
	var count int64
	for _, row := range qr.Results {
		binary.LittleEndian.PutUint32(buf[:4], uint32(len(cols)))
		_, _ = h.Write(buf[:4])
		for i := range cols {
			typStr := fmt.Sprint(row[typeKeys[i]])
			val := row[valKeys[i]]
			binary.LittleEndian.PutUint64(buf[:], uint64(len(typStr)))
			_, _ = h.Write(buf[:])
			_, _ = io.WriteString(h, typStr)
			switch x := val.(type) {
			case nil:
				tag[0] = 0
				_, _ = h.Write(tag[:])
			case json.Number:
				if typStr == "integer" {
					if n, nErr := x.Int64(); nErr == nil {
						tag[0] = 2
						_, _ = h.Write(tag[:])
						binary.LittleEndian.PutUint64(buf[:], uint64(n))
						_, _ = h.Write(buf[:])
						break
					}
				}
				if f, fErr := x.Float64(); fErr == nil {
					tag[0] = 1
					_, _ = h.Write(tag[:])
					binary.LittleEndian.PutUint64(buf[:], math.Float64bits(f))
					_, _ = h.Write(buf[:])
				} else {
					raw := x.String()
					tag[0] = 3
					_, _ = h.Write(tag[:])
					binary.LittleEndian.PutUint64(buf[:], uint64(len(raw)))
					_, _ = h.Write(buf[:])
					_, _ = io.WriteString(h, raw)
				}
			case float64:
				tag[0] = 1
				_, _ = h.Write(tag[:])
				binary.LittleEndian.PutUint64(buf[:], math.Float64bits(x))
				_, _ = h.Write(buf[:])
			case int64:
				tag[0] = 2
				_, _ = h.Write(tag[:])
				binary.LittleEndian.PutUint64(buf[:], uint64(x))
				_, _ = h.Write(buf[:])
			case string:
				tag[0] = 3
				_, _ = h.Write(tag[:])
				binary.LittleEndian.PutUint64(buf[:], uint64(len(x)))
				_, _ = h.Write(buf[:])
				_, _ = io.WriteString(h, x)
			default:
				raw, _ := json.Marshal(x)
				tag[0] = 4
				_, _ = h.Write(tag[:])
				binary.LittleEndian.PutUint64(buf[:], uint64(len(raw)))
				_, _ = h.Write(buf[:])
				_, _ = h.Write(raw)
			}
		}
		count++
	}
	return count, hex.EncodeToString(h.Sum(nil)), nil
}

func d1AnyToInt64(v any) (int64, error) {
	switch x := v.(type) {
	case nil:
		return 0, nil
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case float64:
		return int64(x), nil
	case json.Number:
		return x.Int64()
	case string:
		return strconv.ParseInt(strings.TrimSpace(x), 10, 64)
	default:
		return 0, fmt.Errorf("unexpected integer type %T", v)
	}
}
