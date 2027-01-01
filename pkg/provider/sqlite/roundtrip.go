package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"

	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

type sqlToken struct {
	kind string // "word", "str", "punct"
	val  string // normalized value (lowercased for word/ident, raw for str)
}

// tokenizeSQLite delegates to the single canonical SQLite tokenizer in pkg/sqlcheck (Parte A7).
func tokenizeSQLite(src string) ([]sqlToken, error) {
	toks, err := sqlcheck.Tokenize("sqlite", src)
	if err != nil {
		return nil, err
	}
	out := make([]sqlToken, 0, len(toks))
	for _, tk := range toks {
		switch tk.Kind {
		case sqlcheck.TokString:
			out = append(out, sqlToken{kind: "str", val: tk.Raw})
		case sqlcheck.TokPunct:
			out = append(out, sqlToken{kind: "punct", val: tk.Val})
		default:
			out = append(out, sqlToken{kind: "word", val: strings.ToLower(tk.Val)})
		}
	}
	for len(out) > 0 && out[len(out)-1].kind == "punct" && out[len(out)-1].val == ";" {
		out = out[:len(out)-1]
	}
	return out, nil
}

func normalizeExprTokens(expr string) string {
	toks, err := tokenizeSQLite(expr)
	if err != nil {
		return strings.TrimSpace(expr)
	}
	var b strings.Builder
	for i, tk := range toks {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(tk.val)
	}
	return b.String()
}

func normalizeAction(a string) string {
	u := strings.ToUpper(strings.TrimSpace(a))
	if u == "" || u == "NO ACTION" {
		return ""
	}
	return u
}

func canonicalTableForRoundTrip(t *schema.Table) *schema.Table {
	cp := &schema.Table{
		Name:         strings.ToLower(t.Name),
		WithoutRowID: t.WithoutRowID,
		Strict:       t.Strict,
	}
	for _, c := range t.Columns {
		cc := &schema.Column{
			Name:      strings.ToLower(c.Name),
			Type:      normalizeExprTokens(c.Type),
			Null:      c.Null,
			Default:   normalizeExprTokens(c.Default),
			Collation: strings.ToUpper(c.Collation),
		}
		if c.Identity != nil {
			cc.Identity = &schema.IdentitySpec{Generation: strings.ToUpper(c.Identity.Generation)}
		}
		if c.Generated != nil {
			gt := strings.ToUpper(c.Generated.Type)
			if gt == "" {
				gt = "VIRTUAL"
			}
			cc.Generated = &schema.GeneratedSpec{
				Expr: normalizeExprTokens(c.Generated.Expr),
				Type: gt,
			}
		}
		cp.Columns = append(cp.Columns, cc)
	}
	if t.PrimaryKey != nil && len(t.PrimaryKey.Columns) > 0 {
		pk := &schema.PrimaryKey{Name: strings.ToLower(t.PrimaryKey.Name)}
		for _, col := range t.PrimaryKey.Columns {
			pk.Columns = append(pk.Columns, strings.ToLower(col))
		}
		cp.PrimaryKey = pk
	}
	for _, fk := range t.ForeignKeys {
		cfk := &schema.ForeignKey{
			Name:     strings.ToLower(fk.Name),
			RefTable: strings.ToLower(fk.RefTable),
			OnUpdate: normalizeAction(fk.OnUpdate),
			OnDelete: normalizeAction(fk.OnDelete),
		}
		for _, col := range fk.Columns {
			cfk.Columns = append(cfk.Columns, strings.ToLower(col))
		}
		for _, col := range fk.RefColumns {
			cfk.RefColumns = append(cfk.RefColumns, strings.ToLower(col))
		}
		cp.ForeignKeys = append(cp.ForeignKeys, cfk)
		if def := getFKDeferrable(t, fk); def != "" {
			setFKDeferrable(cp, cfk, strings.ToUpper(strings.TrimSpace(def)))
		}
	}
	for _, chk := range t.Checks {
		cp.Checks = append(cp.Checks, &schema.Check{
			Name: strings.ToLower(chk.Name),
			Expr: normalizeExprTokens(chk.Expr),
		})
	}
	for _, idx := range t.Indexes {
		if !isInlineUniqueConstraint(idx) {
			continue
		}
		cidx := &schema.Index{
			Name:   strings.ToLower(idx.Name),
			Unique: idx.Unique,
		}
		for _, p := range idx.Parts {
			cidx.Parts = append(cidx.Parts, schema.IndexPart{
				Column:  strings.ToLower(p.Column),
				Expr:    normalizeExprTokens(p.Expr),
				Desc:    p.Desc,
				OpClass: strings.ToUpper(p.OpClass),
			})
		}
		cp.Indexes = append(cp.Indexes, cidx)
	}
	return cp
}

// verifyTableTokenRoundTrip verifies in O(tokens) that the parsed *schema.Table
// renders back to SQL that re-parses to the exact same canonical table model (Parte B1 + B6).
func verifyTableTokenRoundTrip(origSQL string, tbl *schema.Table) (string, error) {
	genSQL, err := buildCreateTableSQL(tbl)
	if err != nil {
		return "cannot render SQL from model: " + err.Error(), nil
	}
	reparsed, err := parseSQLiteCreateTable(genSQL, tbl.Schema, tbl.WithoutRowID, tbl.Strict)
	if err != nil {
		return "generated SQL failed re-parse: " + err.Error(), nil
	}
	if !reflect.DeepEqual(canonicalTableForRoundTrip(tbl), canonicalTableForRoundTrip(reparsed)) {
		return fmt.Sprintf("SQLite DDL round-trip mismatch (orig=%q, gen=%q)", origSQL, genSQL), nil
	}
	return "", nil
}

// verifyIndexTokenRoundTrip verifies in O(tokens) that the parsed *schema.Index
// renders back to SQL that re-parses identically (Parte B1 + B6).
func verifyIndexTokenRoundTrip(origSQL, tblName string, idx *schema.Index) (string, error) {
	genSQL, err := buildCreateIndexSQL(tblName, idx)
	if err != nil {
		return "cannot render CREATE INDEX from model: " + err.Error(), nil
	}
	rtbl, ridx, err := parseSQLiteCreateIndex(genSQL)
	if err != nil {
		return "generated CREATE INDEX failed re-parse: " + err.Error(), nil
	}
	if !strings.EqualFold(rtbl, tblName) || !strings.EqualFold(ridx.Name, idx.Name) ||
		ridx.Unique != idx.Unique || normalizeExprTokens(ridx.Where) != normalizeExprTokens(idx.Where) ||
		len(ridx.Parts) != len(idx.Parts) {
		return fmt.Sprintf("SQLite index round-trip mismatch (orig=%q, gen=%q)", origSQL, genSQL), nil
	}
	for i := range idx.Parts {
		a, b := idx.Parts[i], ridx.Parts[i]
		if !strings.EqualFold(a.Column, b.Column) || normalizeExprTokens(a.Expr) != normalizeExprTokens(b.Expr) ||
			a.Desc != b.Desc || !strings.EqualFold(a.OpClass, b.OpClass) {
			return fmt.Sprintf("SQLite index part %d round-trip mismatch (orig=%q, gen=%q)", i, origSQL, genSQL), nil
		}
	}
	return "", nil
}

// verifySQLiteTableRoundTrip is retained for in-memory catalog equivalence checks in tests.
func verifySQLiteTableRoundTrip(ctx context.Context, memDB *sql.DB, origSQL string, tbl *schema.Table) (string, error) {
	if reason, err := verifyTableTokenRoundTrip(origSQL, tbl); err != nil || reason != "" {
		return reason, err
	}
	if memDB == nil {
		return "", nil
	}
	genSQL, err := buildCreateTableSQL(tbl)
	if err != nil {
		return "cannot render SQL from model: " + err.Error(), nil
	}
	conn, err := memDB.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "DROP TABLE IF EXISTS "+quoteIdent(tbl.Name)); err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, origSQL); err != nil {
		return "orig SQL failed in :memory:: " + err.Error(), nil
	}
	origSig, err := captureSQLiteTableSig(ctx, conn, tbl.Name)
	if err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, "DROP TABLE IF EXISTS "+quoteIdent(tbl.Name)); err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, genSQL); err != nil {
		return "generated SQL failed in :memory:: " + err.Error(), nil
	}
	genSig, err := captureSQLiteTableSig(ctx, conn, tbl.Name)
	if err != nil {
		return "", err
	}
	_, _ = conn.ExecContext(ctx, "DROP TABLE IF EXISTS "+quoteIdent(tbl.Name))
	if origSig != genSig {
		return fmt.Sprintf("SQLite :memory: catalog mismatch:\norig=%s\ngen=%s", origSig, genSig), nil
	}
	return "", nil
}

func captureSQLiteTableSig(ctx context.Context, conn *sql.Conn, tableName string) (string, error) {
	var b strings.Builder
	rows, err := conn.QueryContext(ctx, "PRAGMA table_list")
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var sc, nm, tp string
		var ncol, wr, st int
		if err := rows.Scan(&sc, &nm, &tp, &ncol, &wr, &st); err != nil {
			_ = rows.Close()
			return "", err
		}
		if nm == tableName {
			fmt.Fprintf(&b, "TL:%s|%d|%d|%d;", tp, ncol, wr, st)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", err
	}
	_ = rows.Close()

	rows, err = conn.QueryContext(ctx, fmt.Sprintf("PRAGMA table_xinfo(%s)", quoteIdent(tableName)))
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var cid, notnull, pk, hidden int
		var nm, tp string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &nm, &tp, &notnull, &dflt, &pk, &hidden); err != nil {
			_ = rows.Close()
			return "", err
		}
		fmt.Fprintf(&b, "COL:%d|%s|%s|%d|%v|%s|%d|%d;", cid, strings.ToLower(nm), strings.ToUpper(tp), notnull, dflt.Valid, dflt.String, pk, hidden)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", err
	}
	_ = rows.Close()

	rows, err = conn.QueryContext(ctx, fmt.Sprintf("PRAGMA foreign_key_list(%s)", quoteIdent(tableName)))
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var id, seq int
		var refTbl, fromCol, onUpd, onDel, match string
		var toCol sql.NullString
		if err := rows.Scan(&id, &seq, &refTbl, &fromCol, &toCol, &onUpd, &onDel, &match); err != nil {
			_ = rows.Close()
			return "", err
		}
		fmt.Fprintf(&b, "FK:%d|%d|%s|%s|%s|%s|%s|%s;", id, seq, strings.ToLower(refTbl), strings.ToLower(fromCol), strings.ToLower(toCol.String), onUpd, onDel, match)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", err
	}
	_ = rows.Close()
	return b.String(), nil
}
