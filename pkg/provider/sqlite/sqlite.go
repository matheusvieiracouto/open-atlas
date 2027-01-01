// Package sqlite implements the SQLite local provider using modernc.org/sqlite (zero CGO):
// open (shared memory safe, ReadOnly/BusyTimeout honored, unsupported OpenOptions rejected),
// detect capabilities with cross-platform fileIdentity (_unix/_windows),
// inspect sqlite_schema + table_list + table_xinfo + index_list + foreign_key_list,
// validate SQL types/expressions via pkg/sqlcheck, OS flock/LockFileEx locking on realpath,
// atomic atlas_schema_revisions with Atlas CE parity and strict row-count/date checks.
package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	moderncsqlite "modernc.org/sqlite"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

var memCounter atomic.Uint64

// Provider implements provider.Provider for local SQLite databases.
type Provider struct{}

func New() *Provider { return &Provider{} }

func (p *Provider) Name() string                  { return "sqlite" }
func (p *Provider) Dialect() string               { return "sqlite" }
func (p *Provider) DiffHooks() provider.DiffHooks { return hooks{} }
func (p *Provider) PlanRenderer() provider.PlanRenderer {
	return renderer{}
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (p *Provider) Open(ctx context.Context, dsn string, opts provider.OpenOptions) (provider.Session, error) {
	// A13: fail closed on unsupported OpenOptions instead of silently ignoring them.
	if opts.RevisionStepsMode != "" && opts.RevisionStepsMode != "sidecar" {
		return nil, fmt.Errorf("sqlite: unsupported RevisionStepsMode %q (only \"sidecar\" is supported on SQLite)", opts.RevisionStepsMode)
	}

	filePath, isMemory, err := parseSQLiteDSN(dsn)
	if err != nil {
		return nil, err
	}
	openDSN := filePath
	readOnly := opts.ReadOnly || strings.Contains(strings.ToLower(filePath), "mode=ro")
	if isMemory && (filePath == ":memory:" || strings.HasPrefix(filePath, "sqlite://") || strings.HasPrefix(filePath, "sqlite3://")) {
		openDSN = fmt.Sprintf("file:stratum_mem_%d?mode=memory&cache=shared", memCounter.Add(1))
	} else if !isMemory && opts.ReadOnly && !strings.Contains(strings.ToLower(openDSN), "mode=ro") {
		if strings.Contains(openDSN, "?") {
			openDSN += "&mode=ro"
		} else {
			openDSN = "file:" + openDSN + "?mode=ro"
		}
	}

	db, err := sql.Open("sqlite", openDSN)
	if err != nil {
		return nil, fmt.Errorf("sqlite: open database: %w", err)
	}
	db.SetMaxOpenConns(2)

	migConn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite: acquire migration-conn: %w", err)
	}
	auxConn, err := db.Conn(ctx)
	if err != nil {
		_ = migConn.Close()
		_ = db.Close()
		return nil, fmt.Errorf("sqlite: acquire aux-conn: %w", err)
	}

	busyMS := int64(5000)
	if opts.BusyTimeout > 0 {
		busyMS = opts.BusyTimeout.Milliseconds()
	} else if opts.LockTimeout > 0 {
		busyMS = opts.LockTimeout.Milliseconds()
	}
	if _, err := migConn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", busyMS)); err != nil {
		_ = migConn.Close()
		_ = auxConn.Close()
		_ = db.Close()
		return nil, fmt.Errorf("sqlite: set busy_timeout on migration-conn: %w", err)
	}
	if _, err := auxConn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", busyMS)); err != nil {
		_ = migConn.Close()
		_ = auxConn.Close()
		_ = db.Close()
		return nil, fmt.Errorf("sqlite: set busy_timeout on aux-conn: %w", err)
	}

	var allowInternalVacuum atomic.Bool
	if !opts.AllowAttach {
		if err := migConn.Raw(func(driverConn any) error {
			reg, ok := driverConn.(moderncsqlite.AuthorizerRegisterer)
			if !ok {
				return fmt.Errorf("sqlite: driver does not implement AuthorizerRegisterer")
			}
			return reg.RegisterAuthorizer(func(action moderncsqlite.AuthorizerActionCode, arg1, arg2, dbName, trig string) moderncsqlite.AuthorizerReturnCode {
				if action == moderncsqlite.AuthAttach {
					if allowInternalVacuum.Load() && arg1 == "" {
						return moderncsqlite.AuthorizerOK
					}
					return moderncsqlite.AuthorizerDeny
				}
				return moderncsqlite.AuthorizerOK
			})
		}); err != nil {
			_ = migConn.Close()
			_ = auxConn.Close()
			_ = db.Close()
			return nil, fmt.Errorf("sqlite: register attach authorizer on migration-conn: %w", err)
		}
	}

	return &session{
		db:                  db,
		migConn:             migConn,
		auxConn:             auxConn,
		filePath:            filePath,
		isMemory:            isMemory,
		readOnly:            readOnly,
		stmtTimeout:         opts.StatementTimeout,
		allowInternalVacuum: &allowInternalVacuum,
	}, nil
}

func parseSQLiteDSN(dsn string) (string, bool, error) {
	if dsn == ":memory:" {
		return ":memory:", true, nil
	}
	if strings.HasPrefix(dsn, "file:") && strings.Contains(strings.ToLower(dsn), "mode=memory") {
		return dsn, true, nil
	}
	if strings.HasPrefix(dsn, "sqlite://") || strings.HasPrefix(dsn, "sqlite3://") {
		for _, pref := range []string{"sqlite://file:", "sqlite3://file:"} {
			if strings.HasPrefix(strings.ToLower(dsn), pref) {
				rest := "file:" + dsn[len(pref):]
				isMem := strings.Contains(strings.ToLower(rest), "mode=memory") || strings.HasPrefix(rest, "file::memory:")
				return rest, isMem, nil
			}
		}
		u, err := url.Parse(dsn)
		if err != nil {
			return "", false, fmt.Errorf("sqlite: parse URL: %w", err)
		}
		path := u.Host + u.Path
		if strings.HasPrefix(dsn, "sqlite:///") {
			path = u.Path
		}
		if strings.Contains(strings.ToLower(u.RawQuery), "mode=memory") {
			return dsn, true, nil
		}
		if path == "" || path == ":memory:" {
			return ":memory:", true, nil
		}
		if u.RawQuery != "" {
			return "file:" + path + "?" + u.RawQuery, false, nil
		}
		return path, false, nil
	}
	return dsn, false, nil
}

func isInlineUniqueConstraint(idx *schema.Index) bool {
	if idx == nil || idx.Extensions == nil {
		return false
	}
	v, _ := idx.Extensions["sqlite.constraint"].(string)
	return v == "unique"
}

func isNonConstantSQLiteDefault(d string) bool {
	s := strings.TrimSpace(d)
	if s == "" {
		return false
	}
	u := strings.ToUpper(s)
	if u == "CURRENT_TIME" || u == "CURRENT_DATE" || u == "CURRENT_TIMESTAMP" {
		return true
	}
	return strings.HasPrefix(s, "(")
}

func exprReferencesColumn(expr, colName string) bool {
	if expr == "" {
		return false
	}
	toks, err := sqlcheck.Tokenize("sqlite", expr)
	if err != nil {
		return true // conservative
	}
	for _, tk := range toks {
		if (tk.Kind == sqlcheck.TokWord || tk.Kind == sqlcheck.TokIdent) && strings.EqualFold(tk.Val, colName) {
			return true
		}
	}
	return false
}

func canNativeAddColumnSQLite(c *schema.Column, to *schema.Table) (bool, string) {
	if c.Identity != nil {
		return false, "add column with AUTOINCREMENT/IDENTITY requires table rebuild"
	}
	if to.PrimaryKey != nil {
		for _, pkc := range to.PrimaryKey.Columns {
			if strings.EqualFold(pkc, c.Name) {
				return false, "add PRIMARY KEY column requires table rebuild"
			}
		}
	}
	for _, idx := range to.Indexes {
		if isInlineUniqueConstraint(idx) {
			for _, p := range idx.Parts {
				if strings.EqualFold(p.Column, c.Name) {
					return false, "add UNIQUE column requires table rebuild"
				}
			}
		}
	}
	if c.Generated != nil && strings.EqualFold(c.Generated.Type, "STORED") {
		return false, "add GENERATED STORED column requires table rebuild"
	}
	if !c.Null {
		if strings.TrimSpace(c.Default) == "" {
			return false, "add NOT NULL column without DEFAULT requires table rebuild"
		}
		if isNonConstantSQLiteDefault(c.Default) {
			return false, "add NOT NULL column with non-constant DEFAULT requires table rebuild"
		}
	} else if isNonConstantSQLiteDefault(c.Default) {
		return false, "add column with non-constant DEFAULT requires table rebuild"
	}
	return true, ""
}

func canNativeDropColumnSQLite(c *schema.Column, from *schema.Table) (bool, string) {
	if len(from.Columns) <= 1 {
		return false, "drop last remaining column requires table rebuild"
	}
	if from.PrimaryKey != nil {
		for _, pkc := range from.PrimaryKey.Columns {
			if strings.EqualFold(pkc, c.Name) {
				return false, "drop PRIMARY KEY column requires table rebuild"
			}
		}
	}
	for _, idx := range from.Indexes {
		for _, p := range idx.Parts {
			if strings.EqualFold(p.Column, c.Name) || exprReferencesColumn(p.Expr, c.Name) {
				return false, "drop indexed/UNIQUE column requires table rebuild"
			}
		}
		if exprReferencesColumn(idx.Where, c.Name) {
			return false, "drop column referenced in partial index WHERE requires table rebuild"
		}
	}
	for _, fk := range from.ForeignKeys {
		for _, fc := range fk.Columns {
			if strings.EqualFold(fc, c.Name) {
				return false, "drop FOREIGN KEY column requires table rebuild"
			}
		}
	}
	for _, chk := range from.Checks {
		if exprReferencesColumn(chk.Expr, c.Name) {
			return false, "drop column referenced in CHECK requires table rebuild"
		}
	}
	for _, other := range from.Columns {
		if !strings.EqualFold(other.Name, c.Name) && other.Generated != nil && exprReferencesColumn(other.Generated.Expr, c.Name) {
			return false, "drop column referenced by GENERATED column requires table rebuild"
		}
	}
	return true, ""
}

func equalColsForSQLite(a, b *schema.Column) bool {
	var h hooks
	atype, _ := h.NormalizeType(a.Type)
	btype, _ := h.NormalizeType(b.Type)
	adef, _ := h.NormalizeDefault(a.Default)
	bdef, _ := h.NormalizeDefault(b.Default)
	if !strings.EqualFold(atype, btype) || a.Null != b.Null ||
		(adef != bdef && normalizeExprTokens(adef) != normalizeExprTokens(bdef)) ||
		!strings.EqualFold(a.Collation, b.Collation) {
		return false
	}
	if (a.Identity == nil) != (b.Identity == nil) {
		return false
	}
	if a.Identity != nil && !strings.EqualFold(a.Identity.Generation, b.Identity.Generation) {
		return false
	}
	if (a.Generated == nil) != (b.Generated == nil) {
		return false
	}
	if a.Generated != nil {
		at, bt := strings.ToUpper(a.Generated.Type), strings.ToUpper(b.Generated.Type)
		if at == "" {
			at = "VIRTUAL"
		}
		if bt == "" {
			bt = "VIRTUAL"
		}
		if at != bt || (a.Generated.Expr != b.Generated.Expr && normalizeExprTokens(a.Generated.Expr) != normalizeExprTokens(b.Generated.Expr)) {
			return false
		}
	}
	return true
}

func equalInlineUniqueConstraints(from, to *schema.Table) bool {
	collect := func(t *schema.Table) []string {
		var out []string
		for _, idx := range t.Indexes {
			if !isInlineUniqueConstraint(idx) {
				continue
			}
			var parts []string
			for _, p := range idx.Parts {
				parts = append(parts, fmt.Sprintf("%s|%s|%v|%s", strings.ToLower(p.Column), normalizeExprTokens(p.Expr), p.Desc, strings.ToUpper(p.OpClass)))
			}
			out = append(out, strings.ToLower(idx.Name)+":"+strings.Join(parts, ","))
		}
		sort.Strings(out)
		return out
	}
	a, b := collect(from), collect(to)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalChecksSQLite(a, b []*schema.Check) bool {
	if len(a) != len(b) {
		return false
	}
	norm := func(cs []*schema.Check) []string {
		out := make([]string, len(cs))
		for i, c := range cs {
			out[i] = strings.ToLower(c.Name) + ":" + normalizeExprTokens(c.Expr)
		}
		sort.Strings(out)
		return out
	}
	na, nb := norm(a), norm(b)
	for i := range na {
		if na[i] != nb[i] {
			return false
		}
	}
	return true
}

func equalFKsSQLite(from, to *schema.Table) bool {
	a, b := from.ForeignKeys, to.ForeignKeys
	if len(a) != len(b) {
		return false
	}
	norm := func(tbl *schema.Table, fks []*schema.ForeignKey) []string {
		out := make([]string, len(fks))
		for i, fk := range fks {
			out[i] = fmt.Sprintf("%s:%s->%s(%s)|%s|%s|%s",
				strings.ToLower(fk.Name),
				strings.ToLower(strings.Join(fk.Columns, ",")),
				strings.ToLower(fk.RefTable),
				strings.ToLower(strings.Join(fk.RefColumns, ",")),
				normalizeAction(fk.OnUpdate),
				normalizeAction(fk.OnDelete),
				strings.ToUpper(strings.TrimSpace(getFKDeferrable(tbl, fk))),
			)
		}
		sort.Strings(out)
		return out
	}
	na, nb := norm(from, a), norm(to, b)
	for i := range na {
		if na[i] != nb[i] {
			return false
		}
	}
	return true
}

func equalPKSQLite(a, b *schema.PrimaryKey) bool {
	if (a == nil || len(a.Columns) == 0) && (b == nil || len(b.Columns) == 0) {
		return true
	}
	if a == nil || b == nil || len(a.Columns) != len(b.Columns) || !strings.EqualFold(a.Name, b.Name) {
		return false
	}
	for i := range a.Columns {
		if !strings.EqualFold(a.Columns[i], b.Columns[i]) {
			return false
		}
	}
	return true
}

type hooks struct{}

func (hooks) CaseInsensitiveIdentifiers() bool { return true }

func (hooks) NormalizeType(raw string) (string, error) {
	u := strings.ToUpper(strings.TrimSpace(raw))
	if u == "" {
		return "BLOB", nil
	}
	// Normalize whitespace inside type names (e.g. "DOUBLE   PRECISION" -> "DOUBLE PRECISION", "DECIMAL(10, 2)" -> "DECIMAL(10,2)")
	u = strings.Join(strings.Fields(u), " ")
	u = strings.ReplaceAll(u, " (", "(")
	u = strings.ReplaceAll(u, ", ", ",")
	// SQLite ignores precision on DATETIME(n), TIMESTAMP(n), TIME(n) (e.g. Rails datetime(6))
	for _, base := range []string{"DATETIME", "TIMESTAMP", "TIME", "CHAR"} {
		if strings.HasPrefix(u, base+"(") && strings.HasSuffix(u, ")") {
			return base, nil
		}
	}
	return u, nil
}

func (hooks) NormalizeDefault(expr string) (string, error) {
	s := strings.TrimSpace(expr)
	// SQLite double-quoted string literal in DEFAULT (e.g. DEFAULT "texto") is equivalent to 'texto'
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		toks, err := sqlcheck.Tokenize("sqlite", s)
		if err == nil && len(toks) == 1 && toks[0].Kind == sqlcheck.TokIdent {
			s = "'" + strings.ReplaceAll(toks[0].Val, "'", "''") + "'"
		}
	}
	// Strip redundant balanced outer parentheses (Atlas strips outer parens on DEFAULT and adds them on CHECK/AS)
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		toks, err := sqlcheck.Tokenize("sqlite", s)
		if err != nil || len(toks) < 2 || toks[0].Kind != sqlcheck.TokPunct || toks[0].Val != "(" {
			break
		}
		closeIdx, mErr := matchParenToken(toks, 0)
		if mErr != nil || closeIdx != len(toks)-1 {
			break
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return normalizeExprTokens(s), nil
}

// NeedsTableRebuild enforces SQLite native ALTER TABLE vs 12-step table rebuild rules (Parte B2).
func (hooks) NeedsTableRebuild(from, to *schema.Table, _ plan.Capabilities) (bool, string) {
	if from.WithoutRowID != to.WithoutRowID || from.Strict != to.Strict {
		return true, "table options changed (WITHOUT ROWID / STRICT)"
	}
	if !equalPKSQLite(from.PrimaryKey, to.PrimaryKey) {
		return true, "PRIMARY KEY changed"
	}
	if !equalFKsSQLite(from, to) {
		return true, "FOREIGN KEY constraints changed"
	}
	if !equalChecksSQLite(from.Checks, to.Checks) {
		return true, "CHECK constraints changed"
	}
	if !equalInlineUniqueConstraints(from, to) {
		return true, "table UNIQUE constraints changed"
	}

	fromCols := make(map[string]*schema.Column, len(from.Columns))
	for _, c := range from.Columns {
		fromCols[strings.ToLower(c.Name)] = c
	}
	toCols := make(map[string]*schema.Column, len(to.Columns))
	for _, c := range to.Columns {
		lk := strings.ToLower(c.Name)
		if _, dup := toCols[lk]; dup {
			return true, "duplicate case-insensitive column " + c.Name
		}
		toCols[lk] = c
	}

	for _, fc := range from.Columns {
		tc, ok := toCols[strings.ToLower(fc.Name)]
		if !ok {
			if okDrop, reason := canNativeDropColumnSQLite(fc, from); !okDrop {
				return true, reason + " (" + fc.Name + ")"
			}
			continue
		}
		if fc.Name != tc.Name {
			return true, "column case changed (" + fc.Name + " -> " + tc.Name + ")"
		}
		if !equalColsForSQLite(fc, tc) {
			return true, "modify column " + fc.Name
		}
	}
	for _, tc := range to.Columns {
		if _, ok := fromCols[strings.ToLower(tc.Name)]; !ok {
			if okAdd, reason := canNativeAddColumnSQLite(tc, to); !okAdd {
				return true, reason + " (" + tc.Name + ")"
			}
		}
	}
	return false, ""
}

type renderer struct{}

func (renderer) RenderGroups(_ context.Context, req plan.PlanRequest) ([]plan.PlanGroup, error) {
	// Pre-order view drops (reverse topological) and view adds (topological via Kahn's algorithm)
	// and reject cyclic view dependencies fail-closed.
	orderedChanges, err := orderSQLiteChangesWithViews(req.Changes)
	if err != nil {
		return nil, err
	}
	var ops []plan.Operation
	for idx, ch := range orderedChanges {
		switch ch.Kind {
		case plan.ChangeAddTable:
			tbl, ok := ch.Payload.(*schema.Table)
			if !ok {
				return nil, fmt.Errorf("sqlite: invalid payload for add_table %q", ch.ObjectName)
			}
			stmt, err := buildCreateTableSQL(tbl)
			if err != nil {
				return nil, err
			}
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_create_%s", idx+1, tbl.Name),
				Description: "CREATE TABLE " + tbl.Name,
				SQL:         stmt,
				DisplaySQL:  stmt,
				ReverseSQL:  fmt.Sprintf(`DROP TABLE IF EXISTS %s;`, quoteIdent(tbl.Name)),
			})
			for iidx, tIdx := range tbl.Indexes {
				if isInlineUniqueConstraint(tIdx) {
					continue
				}
				istmt, err := buildCreateIndexSQL(tbl.Name, tIdx)
				if err != nil {
					return nil, err
				}
				ops = append(ops, plan.Operation{
					ID:          fmt.Sprintf("op_%03d_createidx_%s_%d", idx+1, tbl.Name, iidx+1),
					Description: "CREATE INDEX " + tIdx.Name,
					SQL:         istmt,
					DisplaySQL:  istmt,
					ReverseSQL:  fmt.Sprintf(`DROP INDEX IF EXISTS %s;`, quoteIdent(tIdx.Name)),
				})
			}
			for tidx, trg := range tbl.Triggers {
				tstmt, err := buildCreateTriggerSQL(trg)
				if err != nil {
					return nil, err
				}
				ops = append(ops, plan.Operation{
					ID:          fmt.Sprintf("op_%03d_createtrg_%s_%d", idx+1, tbl.Name, tidx+1),
					Description: "CREATE TRIGGER " + trg.Name,
					SQL:         tstmt,
					DisplaySQL:  tstmt,
					ReverseSQL:  fmt.Sprintf(`DROP TRIGGER IF EXISTS %s;`, quoteIdent(trg.Name)),
				})
			}
		case plan.ChangeDropTable:
			stmt := fmt.Sprintf(`DROP TABLE %s;`, quoteIdent(ch.ObjectName))
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_drop_%s", idx+1, ch.ObjectName),
				Description: "DROP TABLE " + ch.ObjectName,
				SQL:         stmt,
				DisplaySQL:  stmt,
				Destructive: true,
			})
		case plan.ChangeAddColumn:
			col, ok := ch.Payload.(*schema.Column)
			if !ok {
				return nil, fmt.Errorf("sqlite: invalid payload for add_column %q", ch.ObjectName)
			}
			colDef, err := formatColDef(col, false, "")
			if err != nil {
				return nil, err
			}
			stmt := fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s;`, quoteIdent(ch.ParentName), colDef)
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_addcol_%s_%s", idx+1, ch.ParentName, col.Name),
				Description: fmt.Sprintf("ADD COLUMN %s.%s", ch.ParentName, col.Name),
				SQL:         stmt,
				DisplaySQL:  stmt,
			})
		case plan.ChangeDropColumn:
			if !req.Options.AllowDestructive {
				return nil, fmt.Errorf("%w: drop column %s.%s", provider.ErrDestructiveBlocked, ch.ParentName, ch.ObjectName)
			}
			stmt := fmt.Sprintf(`ALTER TABLE %s DROP COLUMN %s;`, quoteIdent(ch.ParentName), quoteIdent(ch.ObjectName))
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_dropcol_%s_%s", idx+1, ch.ParentName, ch.ObjectName),
				Description: fmt.Sprintf("DROP COLUMN %s.%s", ch.ParentName, ch.ObjectName),
				SQL:         stmt,
				DisplaySQL:  stmt,
				Destructive: true,
			})
		case plan.ChangeAddIndex:
			tIdx, ok := ch.Payload.(*schema.Index)
			if !ok {
				return nil, fmt.Errorf("sqlite: invalid payload for add_index %q", ch.ObjectName)
			}
			if isInlineUniqueConstraint(tIdx) {
				continue
			}
			stmt, err := buildCreateIndexSQL(ch.ParentName, tIdx)
			if err != nil {
				return nil, err
			}
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_addidx_%s", idx+1, tIdx.Name),
				Description: fmt.Sprintf("CREATE INDEX %s ON %s", tIdx.Name, ch.ParentName),
				SQL:         stmt,
				DisplaySQL:  stmt,
				ReverseSQL:  fmt.Sprintf(`DROP INDEX IF EXISTS %s;`, quoteIdent(tIdx.Name)),
			})
		case plan.ChangeDropIndex:
			tIdx, _ := ch.Payload.(*schema.Index)
			if tIdx != nil && isInlineUniqueConstraint(tIdx) {
				continue
			}
			stmt := fmt.Sprintf(`DROP INDEX %s;`, quoteIdent(ch.ObjectName))
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_dropidx_%s", idx+1, ch.ObjectName),
				Description: "DROP INDEX " + ch.ObjectName,
				SQL:         stmt,
				DisplaySQL:  stmt,
			})
		case plan.ChangeRebuildTable:
			pair, ok := ch.Payload.([2]*schema.Table)
			if !ok || pair[0] == nil || pair[1] == nil {
				return nil, fmt.Errorf("sqlite: invalid payload for rebuild_table %q", ch.ObjectName)
			}
			if ch.Destructive && !req.Options.AllowDestructive {
				return nil, fmt.Errorf("%w: rebuild table %s drops column(s) (%s)", provider.ErrDestructiveBlocked, ch.ObjectName, ch.Reason)
			}
			rbOps, err := buildRebuildTableOps(idx+1, pair[0], pair[1], ch.Reason, req.Options.AllowLossyCast, req.FromState, req.ToState)
			if err != nil {
				return nil, err
			}
			ops = append(ops, rbOps...)
		case plan.ChangeAddView:
			v, ok := ch.Payload.(*schema.View)
			if !ok || v == nil {
				return nil, fmt.Errorf("sqlite: invalid payload for add_view %q", ch.ObjectName)
			}
			stmt, err := buildCreateViewSQL(v)
			if err != nil {
				return nil, err
			}
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_create_view_%s", idx+1, v.Name),
				Description: fmt.Sprintf("CREATE VIEW %s", v.Name),
				SQL:         stmt,
				DisplaySQL:  stmt,
			})
		case plan.ChangeDropView:
			stmt := buildDropViewSQL(ch.ObjectName)
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_drop_view_%s", idx+1, ch.ObjectName),
				Description: fmt.Sprintf("DROP VIEW %s", ch.ObjectName),
				SQL:         stmt,
				DisplaySQL:  stmt,
				Destructive: true,
			})
		case plan.ChangeAddTrigger:
			trg, ok := ch.Payload.(*schema.Trigger)
			if !ok || trg == nil {
				return nil, fmt.Errorf("sqlite: invalid payload for add_trigger %q", ch.ObjectName)
			}
			stmt, err := buildCreateTriggerSQL(trg)
			if err != nil {
				return nil, err
			}
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_create_trigger_%s", idx+1, trg.Name),
				Description: fmt.Sprintf("CREATE TRIGGER %s", trg.Name),
				SQL:         stmt,
				DisplaySQL:  stmt,
			})
		case plan.ChangeDropTrigger:
			stmt := buildDropTriggerSQL(ch.ObjectName)
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_drop_trigger_%s", idx+1, ch.ObjectName),
				Description: fmt.Sprintf("DROP TRIGGER %s", ch.ObjectName),
				SQL:         stmt,
				DisplaySQL:  stmt,
				Destructive: true,
			})
		default:
			return nil, fmt.Errorf("sqlite renderer: unsupported change kind %q", ch.Kind)
		}
	}
	return []plan.PlanGroup{{
		ID:         "sqlite-atomic-1",
		TxMode:     plan.TxModeAtomicTx,
		Operations: ops,
	}}, nil
}

func buildRebuildTableOps(seq int, from, to *schema.Table, reason string, allowLossyCast bool, fromRealm, toRealm *schema.Realm) ([]plan.Operation, error) {
	realms := []*schema.Realm{fromRealm, toRealm}
	existing := make(map[string]bool)
	for _, r := range realms {
		if r == nil {
			continue
		}
		for _, sc := range r.Schemas {
			for _, tbl := range sc.Tables {
				existing[strings.ToLower(tbl.Name)] = true
			}
		}
	}
	tmpName := "__new_" + to.Name
	for suffix := 1; existing[strings.ToLower(tmpName)]; suffix++ {
		tmpName = fmt.Sprintf("__new_%s_%d", to.Name, suffix)
	}
	tmpTbl := *to
	tmpTbl.Name = tmpName
	createTmp, err := buildCreateTableSQL(&tmpTbl)
	if err != nil {
		return nil, err
	}
	fromCols := make(map[string]*schema.Column, len(from.Columns))
	for _, c := range from.Columns {
		fromCols[strings.ToLower(c.Name)] = c
	}
	var copyCols []string
	var rawCopyCols []string
	for _, c := range to.Columns {
		if c.Generated != nil {
			continue
		}
		if fc, ok := fromCols[strings.ToLower(c.Name)]; ok && fc.Generated == nil {
			copyCols = append(copyCols, quoteIdent(c.Name))
			rawCopyCols = append(rawCopyCols, c.Name)
		}
	}
	dropViews, createViews, err := dependentViewsForRebuild(fromRealm, toRealm, from.Name)
	if err != nil {
		return nil, fmt.Errorf("sqlite: order dependent views for rebuild of %q: %w", from.Name, err)
	}
	extTriggers, err := externalTriggersReferencingTable(fromRealm, toRealm, from.Name)
	if err != nil {
		return nil, err
	}
	var ops []plan.Operation
	ops = append(ops, plan.Operation{
		ID:          fmt.Sprintf("op_%03d_rb_fkoff_%s", seq, to.Name),
		Description: fmt.Sprintf("REBUILD %s (%s): disable foreign keys", to.Name, reason),
		SQL:         "PRAGMA foreign_keys = off;",
		DisplaySQL:  "PRAGMA foreign_keys = off;",
	})
	ops = append(ops, plan.Operation{
		ID:          fmt.Sprintf("op_%03d_rb_create_%s", seq, to.Name),
		Description: fmt.Sprintf("REBUILD %s: create temporary table %s", to.Name, tmpName),
		SQL:         createTmp,
		DisplaySQL:  createTmp,
	})
	if len(copyCols) > 0 {
		colList := strings.Join(copyCols, ", ")
		copySQL := fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM %s;", quoteIdent(tmpName), colList, colList, quoteIdent(from.Name))
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_copy_%s", seq, to.Name),
			Description: fmt.Sprintf("REBUILD %s: copy preserved columns", to.Name),
			SQL:         copySQL,
			DisplaySQL:  copySQL,
		})
	}
	if len(rawCopyCols) > 0 {
		allowLossyStr := "false"
		if allowLossyCast {
			allowLossyStr = "true"
		}
		colsJSON, encErr := encodeColumnListParam(rawCopyCols)
		if encErr != nil {
			return nil, encErr
		}
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_verify_%s", seq, to.Name),
			Description: fmt.Sprintf("REBUILD %s: verify typed content hash before dropping old table", to.Name),
			TypedOp: &plan.TypedOperation{
				Kind:   plan.OpVerifyRebuildExpected,
				Target: to.Name,
				Params: map[string]string{
					"from_table":       from.Name,
					"tmp_table":        tmpName,
					"columns":          colsJSON,
					"allow_lossy_cast": allowLossyStr,
				},
			},
		})
	}
	for vidx, v := range dropViews {
		dstmt := fmt.Sprintf("DROP VIEW IF EXISTS %s;", quoteIdent(v.Name))
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_dropview_%s_%d", seq, to.Name, vidx+1),
			Description: fmt.Sprintf("REBUILD %s: drop dependent view %s", to.Name, v.Name),
			SQL:         dstmt,
			DisplaySQL:  dstmt,
		})
	}
	for tidx, trg := range extTriggers {
		dstmt := fmt.Sprintf("DROP TRIGGER IF EXISTS %s;", quoteIdent(trg.Name))
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_dropexttrg_%s_%d", seq, to.Name, tidx+1),
			Description: fmt.Sprintf("REBUILD %s: drop external trigger %s", to.Name, trg.Name),
			SQL:         dstmt,
			DisplaySQL:  dstmt,
		})
	}
	hasAutoInc := tableHasAutoIncrement(to)
	if hasAutoInc {
		escFrom := strings.ReplaceAll(from.Name, "'", "''")
		capSQL := fmt.Sprintf(
			"CREATE TEMP TABLE IF NOT EXISTS \"__stratum_seq_backup\" (name TEXT PRIMARY KEY, seq INTEGER);\nINSERT OR REPLACE INTO \"__stratum_seq_backup\" (name, seq) SELECT name, seq FROM sqlite_sequence WHERE name = '%s';",
			escFrom,
		)
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_seqcap_%s", seq, to.Name),
			Description: fmt.Sprintf("REBUILD %s: capture sqlite_sequence before drop", to.Name),
			SQL:         capSQL,
			DisplaySQL:  capSQL,
			TypedOp: &plan.TypedOperation{
				Kind:   plan.OpPreserveSequence,
				Target: to.Name,
				Params: map[string]string{"phase": "capture", "table": from.Name},
			},
		})
	}
	dropSQL := fmt.Sprintf("DROP TABLE %s;", quoteIdent(from.Name))
	ops = append(ops, plan.Operation{
		ID:          fmt.Sprintf("op_%03d_rb_drop_%s", seq, to.Name),
		Description: fmt.Sprintf("REBUILD %s: drop old table", to.Name),
		SQL:         dropSQL,
		DisplaySQL:  dropSQL,
		Destructive: true,
	})
	renameSQL := fmt.Sprintf("ALTER TABLE %s RENAME TO %s;", quoteIdent(tmpName), quoteIdent(to.Name))
	ops = append(ops, plan.Operation{
		ID:          fmt.Sprintf("op_%03d_rb_rename_%s", seq, to.Name),
		Description: fmt.Sprintf("REBUILD %s: rename temporary table", to.Name),
		SQL:         renameSQL,
		DisplaySQL:  renameSQL,
	})
	if hasAutoInc {
		escFrom := strings.ReplaceAll(from.Name, "'", "''")
		escTo := strings.ReplaceAll(to.Name, "'", "''")
		resSQL := fmt.Sprintf(
			"DELETE FROM sqlite_sequence WHERE name = '%s' AND EXISTS (SELECT 1 FROM \"__stratum_seq_backup\" WHERE name = '%s' AND seq > COALESCE((SELECT seq FROM sqlite_sequence WHERE name = '%s'), 0));\nINSERT INTO sqlite_sequence (name, seq) SELECT '%s', seq FROM \"__stratum_seq_backup\" WHERE name = '%s' AND NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = '%s');\nDROP TABLE IF EXISTS \"__stratum_seq_backup\";",
			escTo, escFrom, escTo, escTo, escFrom, escTo,
		)
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_seqres_%s", seq, to.Name),
			Description: fmt.Sprintf("REBUILD %s: restore sqlite_sequence after rename", to.Name),
			SQL:         resSQL,
			DisplaySQL:  resSQL,
			TypedOp: &plan.TypedOperation{
				Kind:   plan.OpPreserveSequence,
				Target: to.Name,
				Params: map[string]string{"phase": "restore", "from_table": from.Name, "table": to.Name},
			},
		})
	}
	for iidx, tIdx := range to.Indexes {
		if isInlineUniqueConstraint(tIdx) {
			continue
		}
		istmt, err := buildCreateIndexSQL(to.Name, tIdx)
		if err != nil {
			return nil, err
		}
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_idx_%s_%d", seq, to.Name, iidx+1),
			Description: fmt.Sprintf("REBUILD %s: recreate index %s", to.Name, tIdx.Name),
			SQL:         istmt,
			DisplaySQL:  istmt,
		})
	}
	// Recreate triggers on rebuilt table (SQLite DROP TABLE automatically drops all attached triggers).
	for tidx, trg := range to.Triggers {
		tstmt, err := buildCreateTriggerSQL(trg)
		if err != nil {
			return nil, err
		}
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_trg_%s_%d", seq, to.Name, tidx+1),
			Description: fmt.Sprintf("REBUILD %s: recreate trigger %s", to.Name, trg.Name),
			SQL:         tstmt,
			DisplaySQL:  tstmt,
		})
	}
	// Recreate external triggers on other tables that reference the rebuilt table (SQL-08C).
	for tidx, trg := range extTriggers {
		tstmt, err := buildCreateTriggerSQL(trg)
		if err != nil {
			return nil, err
		}
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_exttrg_%s_%d", seq, to.Name, tidx+1),
			Description: fmt.Sprintf("REBUILD %s: recreate external trigger %s", to.Name, trg.Name),
			SQL:         tstmt,
			DisplaySQL:  tstmt,
		})
	}
	// Recreate dependent views in topological order (SQL-08A).
	for vidx, v := range createViews {
		vstmt, err := buildCreateViewSQL(v)
		if err != nil {
			return nil, err
		}
		ops = append(ops, plan.Operation{
			ID:          fmt.Sprintf("op_%03d_rb_view_%s_%d", seq, to.Name, vidx+1),
			Description: fmt.Sprintf("REBUILD %s: recreate dependent view %s", to.Name, v.Name),
			SQL:         vstmt,
			DisplaySQL:  vstmt,
		})
	}
	ops = append(ops, plan.Operation{
		ID:          fmt.Sprintf("op_%03d_rb_fkcheck_%s", seq, to.Name),
		Description: fmt.Sprintf("REBUILD %s: verify foreign key integrity", to.Name),
		SQL:         "PRAGMA foreign_key_check;",
		DisplaySQL:  "PRAGMA foreign_key_check;",
	})
	ops = append(ops, plan.Operation{
		ID:          fmt.Sprintf("op_%03d_rb_fkon_%s", seq, to.Name),
		Description: fmt.Sprintf("REBUILD %s: re-enable foreign keys", to.Name),
		SQL:         "PRAGMA foreign_keys = on;",
		DisplaySQL:  "PRAGMA foreign_keys = on;",
	})
	return ops, nil
}

func formatIndexPartSQL(p schema.IndexPart) (string, error) {
	var b strings.Builder
	if p.Expr != "" {
		if err := sqlcheck.ValidateExpr("INDEX_PART", p.Expr); err != nil {
			return "", err
		}
		b.WriteString(strings.TrimSpace(p.Expr))
	} else {
		b.WriteString(quoteIdent(p.Column))
	}
	if strings.HasPrefix(strings.ToUpper(p.OpClass), "COLLATE:") {
		coll := strings.TrimSpace(p.OpClass[len("COLLATE:"):])
		if coll != "" {
			if err := sqlcheck.ValidateCollationName(coll); err != nil {
				return "", err
			}
			fmt.Fprintf(&b, " COLLATE %s", coll)
		}
	}
	if p.Desc {
		b.WriteString(" DESC")
	}
	return b.String(), nil
}

func buildCreateIndexSQL(tblName string, idx *schema.Index) (string, error) {
	if strings.ContainsRune(tblName, 0) || (idx != nil && strings.ContainsRune(idx.Name, 0)) {
		return "", fmt.Errorf("%w: index identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	if idx == nil || idx.Name == "" {
		return "", fmt.Errorf("sqlite: index must have a name")
	}
	var parts []string
	for _, p := range idx.Parts {
		ps, err := formatIndexPartSQL(p)
		if err != nil {
			return "", fmt.Errorf("index %q: %w", idx.Name, err)
		}
		parts = append(parts, ps)
	}
	uniq := ""
	if idx.Unique {
		uniq = "UNIQUE "
	}
	whereClause := ""
	if strings.TrimSpace(idx.Where) != "" {
		if err := sqlcheck.ValidateExpr("WHERE", idx.Where); err != nil {
			return "", fmt.Errorf("index %q WHERE: %w", idx.Name, err)
		}
		whereClause = " WHERE " + strings.TrimSpace(idx.Where)
	}
	return fmt.Sprintf(`CREATE %sINDEX %s ON %s (%s)%s;`,
		uniq, quoteIdent(idx.Name), quoteIdent(tblName), strings.Join(parts, ", "), whereClause), nil
}

func hasUnsupportedTableExtensions(ext map[string]any) bool {
	for k := range ext {
		if k == "sqlite.fk_deferrable" {
			continue
		}
		return true
	}
	return false
}

func buildCreateTableSQL(t *schema.Table) (string, error) {
	if strings.ContainsRune(t.Name, 0) {
		return "", fmt.Errorf("%w: table identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}

	if t.Comment != "" || hasUnsupportedTableExtensions(t.Extensions) || t.Partition != nil || t.RLSEnabled || len(t.RLSPolicies) > 0 {
		return "", fmt.Errorf("%w: CREATE TABLE %s has unsupported table attributes", provider.ErrUnsupportedObject, t.Name)
	}

	inlineAutoIncPKCol := ""
	inlineAutoIncPKName := ""
	if t.PrimaryKey != nil && len(t.PrimaryKey.Columns) == 1 {
		for _, c := range t.Columns {
			if strings.EqualFold(c.Name, t.PrimaryKey.Columns[0]) && c.Identity != nil && strings.EqualFold(c.Identity.Generation, "AUTOINCREMENT") {
				inlineAutoIncPKCol = c.Name
				inlineAutoIncPKName = t.PrimaryKey.Name
				break
			}
		}
	}

	parts := make([]string, 0, len(t.Columns)+4)
	for _, c := range t.Columns {
		isInlineAutoInc := inlineAutoIncPKCol != "" && strings.EqualFold(c.Name, inlineAutoIncPKCol)
		pkName := ""
		if isInlineAutoInc {
			pkName = inlineAutoIncPKName
		}
		def, err := formatColDef(c, isInlineAutoInc, pkName)
		if err != nil {
			return "", err
		}
		parts = append(parts, def)
	}

	if t.PrimaryKey != nil && len(t.PrimaryKey.Columns) > 0 && inlineAutoIncPKCol == "" {
		quoted := make([]string, len(t.PrimaryKey.Columns))
		for i, col := range t.PrimaryKey.Columns {
			quoted[i] = quoteIdent(col)
		}
		prefix := ""
		if t.PrimaryKey.Name != "" {
			prefix = fmt.Sprintf("CONSTRAINT %s ", quoteIdent(t.PrimaryKey.Name))
		}
		parts = append(parts, fmt.Sprintf("%sPRIMARY KEY (%s)", prefix, strings.Join(quoted, ", ")))
	}

	for _, idx := range t.Indexes {
		if !isInlineUniqueConstraint(idx) {
			continue
		}
		var uparts []string
		for _, p := range idx.Parts {
			ps, err := formatIndexPartSQL(p)
			if err != nil {
				return "", err
			}
			uparts = append(uparts, ps)
		}
		prefix := ""
		if idx.Name != "" {
			prefix = fmt.Sprintf("CONSTRAINT %s ", quoteIdent(idx.Name))
		}
		parts = append(parts, fmt.Sprintf("%sUNIQUE (%s)", prefix, strings.Join(uparts, ", ")))
	}

	for _, chk := range t.Checks {
		if err := sqlcheck.ValidateExpr("CHECK", chk.Expr); err != nil {
			return "", fmt.Errorf("table %q CHECK: %w", t.Name, err)
		}
		prefix := ""
		if chk.Name != "" {
			prefix = fmt.Sprintf("CONSTRAINT %s ", quoteIdent(chk.Name))
		}
		parts = append(parts, fmt.Sprintf("%sCHECK (%s)", prefix, strings.TrimSpace(chk.Expr)))
	}

	for _, fk := range t.ForeignKeys {
		var cols, refCols []string
		for _, c := range fk.Columns {
			cols = append(cols, quoteIdent(c))
		}
		for _, c := range fk.RefColumns {
			refCols = append(refCols, quoteIdent(c))
		}
		prefix := ""
		if fk.Name != "" {
			prefix = fmt.Sprintf("CONSTRAINT %s ", quoteIdent(fk.Name))
		}
		var fb strings.Builder
		fmt.Fprintf(&fb, "%sFOREIGN KEY (%s) REFERENCES %s", prefix, strings.Join(cols, ", "), quoteIdent(fk.RefTable))
		if len(refCols) > 0 {
			fmt.Fprintf(&fb, " (%s)", strings.Join(refCols, ", "))
		}
		if act := normalizeAction(fk.OnUpdate); act != "" {
			fmt.Fprintf(&fb, " ON UPDATE %s", act)
		}
		if act := normalizeAction(fk.OnDelete); act != "" {
			fmt.Fprintf(&fb, " ON DELETE %s", act)
		}
		if def := getFKDeferrable(t, fk); def != "" {
			fmt.Fprintf(&fb, " %s", def)
		}
		parts = append(parts, fb.String())
	}

	var opts []string
	if t.WithoutRowID {
		opts = append(opts, "WITHOUT ROWID")
	}
	if t.Strict {
		opts = append(opts, "STRICT")
	}
	suffix := ""
	if len(opts) > 0 {
		suffix = " " + strings.Join(opts, ", ")
	}
	return fmt.Sprintf(`CREATE TABLE %s (%s)%s;`, quoteIdent(t.Name), strings.Join(parts, ", "), suffix), nil
}

func formatColDef(c *schema.Column, inlineAutoIncPK bool, inlinePKName string) (string, error) {
	if strings.ContainsRune(c.Name, 0) || strings.ContainsRune(inlinePKName, 0) {
		return "", fmt.Errorf("%w: column/constraint identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	if c.Comment != "" || len(c.Extensions) > 0 {
		return "", fmt.Errorf("%w: column %q metadata not supported in SQLite renderer", provider.ErrUnsupportedObject, c.Name)
	}
	if c.Identity != nil && !inlineAutoIncPK {
		return "", fmt.Errorf("%w: column %q IDENTITY/AUTOINCREMENT requires single-column INTEGER PRIMARY KEY", provider.ErrUnsupportedObject, c.Name)
	}

	if err := sqlcheck.ValidateTypeForDialect("sqlite", c.Type); err != nil {
		return "", fmt.Errorf("column %q: %w", c.Name, err)
	}
	var b strings.Builder
	b.WriteString(quoteIdent(c.Name))
	if trimmedType := strings.TrimSpace(c.Type); trimmedType != "" {
		fmt.Fprintf(&b, " %s", trimmedType)
	}
	if !c.Null {
		b.WriteString(" NOT NULL")
	}
	if inlineAutoIncPK {
		if inlinePKName != "" {
			fmt.Fprintf(&b, " CONSTRAINT %s PRIMARY KEY AUTOINCREMENT", quoteIdent(inlinePKName))
		} else {
			b.WriteString(" PRIMARY KEY AUTOINCREMENT")
		}
	}
	if c.Default != "" {
		rendDef, err := sqlcheck.ValidateDefault("sqlite", c.Default)
		if err != nil {
			// SQLite expressions (e.g. datetime('now'), 1+2) may arrive unwrapped from HCL/normalization;
			// retry wrapped in parentheses per SQLite grammar DEFAULT (<expr>).
			trimmed := strings.TrimSpace(c.Default)
			if trimmed != "" && !strings.HasPrefix(trimmed, "(") {
				if wrapped, wErr := sqlcheck.ValidateDefault("sqlite", "("+trimmed+")"); wErr == nil {
					rendDef = wrapped
					err = nil
				}
			}
			if err != nil {
				return "", fmt.Errorf("column %q: %w", c.Name, err)
			}
		}
		fmt.Fprintf(&b, " DEFAULT %s", rendDef)
	}
	if c.Collation != "" {
		coll := strings.ToUpper(strings.TrimSpace(c.Collation))
		if err := sqlcheck.ValidateCollationName(coll); err != nil {
			return "", fmt.Errorf("column %q: %w", c.Name, err)
		}
		fmt.Fprintf(&b, " COLLATE %s", coll)
	}
	if c.Generated != nil {
		if err := sqlcheck.ValidateExpr("GENERATED", c.Generated.Expr); err != nil {
			return "", fmt.Errorf("column %q: %w", c.Name, err)
		}
		gt := strings.ToUpper(strings.TrimSpace(c.Generated.Type))
		if gt == "" {
			gt = "VIRTUAL"
		}
		if gt != "VIRTUAL" && gt != "STORED" {
			return "", fmt.Errorf("column %q: invalid generated type %q", c.Name, c.Generated.Type)
		}
		fmt.Fprintf(&b, " GENERATED ALWAYS AS (%s) %s", strings.TrimSpace(c.Generated.Expr), gt)
	}
	return b.String(), nil
}

type session struct {
	mu                  sync.RWMutex
	lockMu              sync.Mutex
	closed              bool
	db                  *sql.DB
	migConn             *sql.Conn
	auxConn             *sql.Conn
	filePath            string
	isMemory            bool
	readOnly            bool
	stmtTimeout         time.Duration
	allowInternalVacuum *atomic.Bool
}

func (s *session) withStmtTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.stmtTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, s.stmtTimeout)
}

// checkNoHardlinksLocked refuses write operations when the SQLite database file has nlink > 1 (Parte A6).
func decodeSQLiteFileURIPath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, '?'); idx >= 0 {
		s = s[:idx]
	}
	if strings.HasPrefix(strings.ToLower(s), "file:") {
		rest := s[len("file:"):]
		if strings.HasPrefix(rest, "//") {
			rest = rest[2:]
			if strings.HasPrefix(strings.ToLower(rest), "localhost/") {
				rest = rest[len("localhost"):]
			}
		}
		unesc, err := url.PathUnescape(rest)
		if err != nil {
			return "", fmt.Errorf("sqlite: invalid percent-encoding in URI %q: %w", raw, err)
		}
		return unesc, nil
	}
	return s, nil
}

func (s *session) checkNoHardlinksLocked() (string, error) {
	cleanPath, err := decodeSQLiteFileURIPath(s.filePath)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(cleanPath)
	if err != nil {
		return "", fmt.Errorf("sqlite: resolve abs path %q: %w", cleanPath, err)
	}
	realPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if parentEval, pErr := filepath.EvalSymlinks(filepath.Dir(abs)); pErr == nil {
			realPath = filepath.Join(parentEval, filepath.Base(abs))
		} else {
			realPath = abs
		}
	}
	nlink, err := fileLinkCount(realPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("sqlite: stat hardlink count for %q: %w", realPath, err)
		}
	} else if nlink > 1 {
		return "", fmt.Errorf("sqlite: refusing write operation on hardlinked database %q (nlink=%d > 1)", realPath, nlink)
	}
	return realPath, nil
}

// resolveLockPathLocked places the lockfile directly next to the realpath DB (<db>.stratum.lock)
// so processes with different TMPDIR share the exact same lockfile, and refuses hardlinked DBs (Parte A6).
func (s *session) resolveLockPathLocked() (string, error) {
	realPath, err := s.checkNoHardlinksLocked()
	if err != nil {
		return "", err
	}
	return realPath + ".stratum.lock", nil
}

func (s *session) Identity(ctx context.Context) (plan.TargetIdentity, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.auxConn == nil {
		return plan.TargetIdentity{}, provider.ErrSessionClosed
	}

	var ver, journalMode string
	if err := s.auxConn.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver); err != nil {
		return plan.TargetIdentity{}, fmt.Errorf("sqlite: query version: %w", err)
	}
	if err := s.auxConn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		return plan.TargetIdentity{}, fmt.Errorf("sqlite: query journal_mode: %w", err)
	}

	dbID := ":memory:"
	if !s.isMemory {
		cleanPath, err := decodeSQLiteFileURIPath(s.filePath)
		if err != nil {
			return plan.TargetIdentity{}, fmt.Errorf("sqlite: decode file path %q: %w", s.filePath, err)
		}
		abs, err := filepath.Abs(cleanPath)
		if err != nil {
			return plan.TargetIdentity{}, fmt.Errorf("sqlite: resolve absolute path %q: %w", s.filePath, err)
		}
		realPath, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return plan.TargetIdentity{}, fmt.Errorf("sqlite: eval symlinks %q: %w", abs, err)
		}
		idStr, err := fileIdentity(realPath)
		if err != nil {
			return plan.TargetIdentity{}, err
		}
		dbID = idStr
	}

	return plan.TargetIdentity{
		Dialect:       "sqlite",
		Engine:        "sqlite",
		EngineVersion: ver,
		Transport:     "local-file",
		DatabaseID:    dbID,
		Capabilities: plan.Capabilities{
			TransactionalDDL:        true,
			AutoCommitDDL:           false,
			InteractiveTx:           true,
			AtomicBatch:             false,
			LocalFile:               !s.isMemory,
			SupportsSchemas:         false,
			SupportsForeignKeys:     true,
			SupportsStandardIndexes: true,
			PersistentConnection:    true,
			SupportsVacuumInto:      !s.isMemory,
			SupportsLockFile:        !s.isMemory,
			SupportsForeignKeyOff:   true,
			SupportsConcurrentIdx:   false,
			ClusterGlobalObjects:    false,
		},
		Strategy: plan.StrategyProfile{
			Tx:       "interactive-tx",
			Lock:     "os-flock-and-begin-immediate",
			Backup:   "vacuum-into-online-api",
			Rebuild:  "sqlite-12-step",
			Recovery: "online-backup-restore",
		},
		Metadata: map[string]string{
			"journal_mode": journalMode,
		},
	}, nil
}

func (s *session) Inspector() provider.Inspector           { return s }
func (s *session) Executor() provider.Executor             { return s }
func (s *session) Locker() provider.Locker                 { return s }
func (s *session) BackupProvider() provider.BackupProvider { return nil }
func (s *session) RevisionStore() provider.RevisionStore   { return s }
func (s *session) LockOwnerConnID() string                 { return "os-flock" }

func (s *session) Close(_ context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	var firstErr error
	if s.migConn != nil {
		if err := s.migConn.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.migConn = nil
	}
	if s.auxConn != nil {
		if err := s.auxConn.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.auxConn = nil
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		s.db = nil
	}
	return firstErr
}

func (s *session) InspectRealm(ctx context.Context, opts provider.InspectOptions) (*schema.Realm, error) {
	sc, err := s.InspectSchema(ctx, "main", opts)
	if err != nil {
		return nil, err
	}
	return &schema.Realm{
		Schemas:            []*schema.Schema{sc},
		UnsupportedObjects: sc.UnsupportedObjects,
	}, nil
}

func (s *session) InspectSchema(ctx context.Context, name string, _ provider.InspectOptions) (*schema.Schema, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.auxConn == nil {
		return nil, provider.ErrSessionClosed
	}
	return inspectSchemaOnConn(ctx, s.auxConn, name)
}

func inspectSchemaOnConn(ctx context.Context, conn *sql.Conn, name string) (*schema.Schema, error) {
	// A4: read authoritative wr (WITHOUT ROWID) and strict flags from PRAGMA table_list.
	type tblFlags struct {
		withoutRowID bool
		strict       bool
		isShadow     bool
	}
	flagsMap := make(map[string]tblFlags)
	tlRows, err := conn.QueryContext(ctx, `PRAGMA table_list`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: PRAGMA table_list failed: %w", err)
	}
	for tlRows.Next() {
		var schemaName, tblName, tblType string
		var ncol, wr, strict int
		if err := tlRows.Scan(&schemaName, &tblName, &tblType, &ncol, &wr, &strict); err != nil {
			_ = tlRows.Close()
			return nil, fmt.Errorf("sqlite: PRAGMA table_list scan failed: %w", err)
		}
		if strings.EqualFold(schemaName, name) {
			flagsMap[tblName] = tblFlags{withoutRowID: wr != 0, strict: strict != 0, isShadow: tblType == "shadow"}
		}
	}
	if err := tlRows.Err(); err != nil {
		_ = tlRows.Close()
		return nil, fmt.Errorf("sqlite: PRAGMA table_list rows failed: %w", err)
	}
	_ = tlRows.Close()

	// A3: scan ALL objects in sqlite_schema (tables, indexes, views, triggers).
	rows, err := conn.QueryContext(ctx, `
		SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_schema
		WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\'
		  AND name != 'atlas_schema_revisions'
		  AND tbl_name != 'atlas_schema_revisions'
		ORDER BY type, name`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: inspect sqlite_schema: %w", err)
	}
	defer rows.Close()

	type objMeta struct {
		objType string
		name    string
		tblName string
		sql     string
	}
	var objs []objMeta
	for rows.Next() {
		var om objMeta
		if err := rows.Scan(&om.objType, &om.name, &om.tblName, &om.sql); err != nil {
			return nil, err
		}
		objs = append(objs, om)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sc := &schema.Schema{Name: name}
	tableByName := make(map[string]*schema.Table, len(objs))
	var indexObjs []objMeta
	var viewObjs []objMeta
	var triggerObjs []objMeta

	// Collect FTS5 virtual table names so their shadow tables (_data/_idx/_content/_docsize/_config) are always excluded (SQL-09A).
	fts5Parents := make(map[string]bool)
	for _, om := range objs {
		if om.objType == "table" {
			if isFTS5VirtualTableDDL(om.sql) {
				fts5Parents[strings.ToLower(om.name)] = true
			}
		}
	}

	// Pass 1 (O(N), zero per-table PRAGMAs — Parte B1 + B6): parse tables, collect indexes/views/triggers, flag virtual tables.
	for _, om := range objs {
		switch om.objType {
		case "view":
			if om.sql != "" {
				viewObjs = append(viewObjs, om)
			}
		case "trigger":
			if om.sql != "" {
				triggerObjs = append(triggerObjs, om)
			}
		case "index":
			if om.sql != "" {
				indexObjs = append(indexObjs, om)
			}
		case "table":
			if isVirtualTableDDL(om.sql) {
				sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
					Kind:   "virtual_table",
					Schema: name,
					Name:   om.name,
					Reason: "SQLite virtual tables are not supported until G3",
				})
				continue
			}
			fl := flagsMap[om.name]
			if fl.isShadow || isFTS5ShadowTable(om.name, fts5Parents) {
				// Internal shadow table owned by a virtual table (e.g. FTS5 _data/_idx/_content/_docsize/_config); excluded from diff.
				continue
			}
			tbl, pErr := parseSQLiteCreateTable(om.sql, name, fl.withoutRowID, fl.strict)
			if pErr != nil {
				sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
					Kind:   "table_unmodeled_ddl",
					Schema: name,
					Name:   om.name,
					Reason: pErr.Error(),
				})
				continue
			}
			if reason, rErr := verifyTableTokenRoundTrip(om.sql, tbl); rErr != nil {
				return nil, rErr
			} else if reason != "" {
				sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
					Kind:   "table_unmodeled_ddl",
					Schema: name,
					Name:   om.name,
					Reason: reason,
				})
				continue
			}
			sc.Tables = append(sc.Tables, tbl)
			tableByName[strings.ToLower(tbl.Name)] = tbl
		}
	}

	// Pass 2: parse explicit secondary indexes and attach to their owning tables.
	for _, om := range indexObjs {
		tblName, idx, pErr := parseSQLiteCreateIndex(om.sql)
		if pErr != nil {
			sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
				Kind:   "index_unmodeled_ddl",
				Schema: name,
				Name:   om.name,
				Reason: pErr.Error(),
			})
			continue
		}
		if reason, rErr := verifyIndexTokenRoundTrip(om.sql, tblName, idx); rErr != nil {
			return nil, rErr
		} else if reason != "" {
			sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
				Kind:   "index_unmodeled_ddl",
				Schema: name,
				Name:   om.name,
				Reason: reason,
			})
			continue
		}
		if tbl, ok := tableByName[strings.ToLower(tblName)]; ok {
			tbl.Indexes = append(tbl.Indexes, idx)
		}
	}

	// Pass 3: parse views (topological ordering is applied during plan rendering).
	for _, om := range viewObjs {
		v, pErr := parseSQLiteCreateView(name, om.name, om.sql)
		if pErr != nil {
			sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
				Kind:   "view_unmodeled_ddl",
				Schema: name,
				Name:   om.name,
				Reason: pErr.Error(),
			})
			continue
		}
		sc.Views = append(sc.Views, v)
	}

	// Pass 4: parse triggers and attach to their owning tables.
	for _, om := range triggerObjs {
		trg, pErr := parseSQLiteCreateTrigger(name, om.name, om.tblName, om.sql)
		if pErr != nil {
			sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
				Kind:   "trigger_unmodeled_ddl",
				Schema: name,
				Name:   om.name,
				Reason: pErr.Error(),
			})
			continue
		}
		if tbl, ok := tableByName[strings.ToLower(trg.Table)]; ok {
			tbl.Triggers = append(tbl.Triggers, trg)
		} else {
			sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
				Kind:   "trigger_on_non_table",
				Schema: name,
				Name:   om.name,
				Reason: fmt.Sprintf("trigger %q targets non-table %q (INSTEAD OF view triggers not yet modeled in schema.Table)", om.name, trg.Table),
			})
		}
	}

	return sc, nil
}

func (s *session) IsEmptyForDev(ctx context.Context) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.auxConn == nil {
		return false, provider.ErrSessionClosed
	}
	var cnt int
	err := s.auxConn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_schema
		WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\'`).Scan(&cnt)
	if err != nil {
		return false, err
	}
	return cnt == 0, nil
}

// Acquire takes a cross-process OS flock/LockFileEx on the realpath lockfile (A7).
// ReadOnly sessions explicitly fail with ErrLockUnsupported.
// Timeout and context cancellation are strictly honored; lockfile is never unlinked.
func (s *session) Acquire(ctx context.Context, _ string, timeout time.Duration) (provider.UnlockFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return nil, provider.ErrSessionClosed
	}
	isMem := s.isMemory
	ro := s.readOnly
	var lockPath string
	var lockPathErr error
	if !isMem && !ro {
		lockPath, lockPathErr = s.resolveLockPathLocked()
	}
	s.mu.RUnlock()

	if ro {
		return nil, fmt.Errorf("%w: cannot acquire exclusive lock on ReadOnly SQLite database", provider.ErrLockUnsupported)
	}
	if lockPathErr != nil {
		return nil, lockPathErr
	}
	if !s.lockMu.TryLock() {
		return nil, fmt.Errorf("sqlite: lock already held in this session")
	}

	var osLock *osFileLock
	if !isMem {
		var err error
		osLock, err = acquireOSLock(ctx, lockPath, timeout)
		if err != nil {
			s.lockMu.Unlock()
			return nil, err
		}
	}

	var once sync.Once
	return func(_ context.Context) error {
		var rerr error
		once.Do(func() {
			if osLock != nil {
				rerr = osLock.Release()
			}
			s.lockMu.Unlock()
		})
		return rerr
	}, nil
}

func (s *session) ProbeActiveLock(_ context.Context, _ int64) (bool, provider.UnlockFunc, error) {
	return false, nil, provider.ErrLockUnsupported
}

func (s *session) BeginAtomic(ctx context.Context) (provider.TxHandle, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.migConn == nil {
		return nil, provider.ErrSessionClosed
	}
	if !s.isMemory && !s.readOnly {
		if _, err := s.checkNoHardlinksLocked(); err != nil {
			return nil, err
		}
	}
	// G1.3 Item 5: real BEGIN IMMEDIATE acquires SQLite RESERVED write lock immediately,
	// blocking any external OS process writer from interleaving during migration.
	cctx, cancel := s.withStmtTimeout(ctx)
	defer cancel()
	if _, err := s.migConn.ExecContext(cctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, err
	}
	spName := fmt.Sprintf("__stratum_tx_%d", sqliteTxNonce.Add(1))
	if _, err := s.migConn.ExecContext(cctx, "SAVEPOINT "+spName); err != nil {
		_, _ = s.migConn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		return nil, fmt.Errorf("sqlite: create transaction identity savepoint: %w", err)
	}
	return &immediateTxHandle{sess: s, conn: s.migConn, stmtTimeout: s.stmtTimeout, spName: spName}, nil
}

func isPlainVacuumStmt(query string) bool {
	q := strings.ToUpper(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";")))
	return q == "VACUUM"
}

func (s *session) ExecNonTx(ctx context.Context, query string, args ...any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if isPlainVacuumStmt(query) && s.allowInternalVacuum != nil {
		s.allowInternalVacuum.Store(true)
		defer s.allowInternalVacuum.Store(false)
	}
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	if !s.isMemory && !s.readOnly {
		if _, err := s.checkNoHardlinksLocked(); err != nil {
			return err
		}
	}
	cctx, cancel := s.withStmtTimeout(ctx)
	defer cancel()
	_, err := s.migConn.ExecContext(cctx, query, args...)
	if err != nil {
		return err
	}
	if isPragmaForeignKeysOff(query) {
		var got string
		if qErr := s.migConn.QueryRowContext(cctx, "PRAGMA foreign_keys").Scan(&got); qErr != nil {
			return fmt.Errorf("sqlite: re-read PRAGMA foreign_keys after OFF failed: %w", qErr)
		}
		if strings.TrimSpace(got) != "0" {
			return fmt.Errorf("sqlite: PRAGMA foreign_keys = OFF verification failed (re-read %q != 0; SQLite ignores PRAGMA foreign_keys inside an active transaction)", got)
		}
	}
	return nil
}

func isPragmaForeignKeysOff(query string) bool {
	toks, err := sqlcheck.Tokenize("sqlite", query)
	if err != nil {
		return false
	}
	for i := 0; i < len(toks); i++ {
		if !tokIsWord(toks[i], "PRAGMA") {
			continue
		}
		j := i + 1
		// Optional schema prefix: PRAGMA main.foreign_keys ...
		if j+2 < len(toks) && toks[j+1].Kind == sqlcheck.TokPunct && toks[j+1].Val == "." {
			j += 2
		}
		if j >= len(toks) || !tokIsWord(toks[j], "FOREIGN_KEYS") {
			continue
		}
		j++
		if j+1 >= len(toks) {
			continue
		}
		var valTok sqlcheck.Token
		if toks[j].Kind == sqlcheck.TokPunct && toks[j].Val == "=" {
			valTok = toks[j+1]
		} else if toks[j].Kind == sqlcheck.TokPunct && toks[j].Val == "(" {
			valTok = toks[j+1]
		} else {
			continue
		}
		val := strings.ToUpper(strings.TrimSpace(valTok.Val))
		if val == "OFF" || val == "0" || val == "FALSE" || val == "NO" {
			return true
		}
	}
	return false
}

func isFTS5ShadowTable(name string, fts5Parents map[string]bool) bool {
	if len(fts5Parents) == 0 {
		return false
	}
	low := strings.ToLower(name)
	for _, suf := range []string{"_data", "_idx", "_content", "_docsize", "_config"} {
		if strings.HasSuffix(low, suf) {
			base := strings.TrimSuffix(low, suf)
			if fts5Parents[base] {
				return true
			}
		}
	}
	return false
}

func (s *session) ExecuteTypedOp(ctx context.Context, _ provider.TxHandle, op plan.TypedOperation, state *provider.RuntimeState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	if state == nil {
		return fmt.Errorf("sqlite: nil RuntimeState")
	}
	if state.CapturedSettings == nil {
		state.CapturedSettings = map[string]string{}
	}
	switch op.Kind {
	case plan.OpCaptureSetting:
		if op.Target == "foreign_keys" {
			var v string
			if err := s.migConn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&v); err != nil {
				return err
			}
			state.CapturedSettings["foreign_keys"] = v
			return nil
		}
	case plan.OpRestoreSetting:
		if op.Target == "foreign_keys" {
			v, ok := state.CapturedSettings["foreign_keys"]
			if !ok || (v != "0" && v != "1") {
				return fmt.Errorf("%w: foreign_keys (got %q)", provider.ErrSettingNotCaptured, v)
			}
			cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, err := s.migConn.ExecContext(cleanCtx, "PRAGMA foreign_keys = "+v); err != nil {
				return err
			}
			var got string
			if err := s.migConn.QueryRowContext(cleanCtx, "PRAGMA foreign_keys").Scan(&got); err != nil {
				return err
			}
			if got != v {
				return fmt.Errorf("sqlite: failed to restore foreign_keys to %s (got %s)", v, got)
			}
			return nil
		}
	case plan.OpPreserveSequence:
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
			var exists int
			if err := s.migConn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='sqlite_sequence'").Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				return nil
			}
			var seqVal int64
			err := s.migConn.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", tbl).Scan(&seqVal)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			state.Sequences[tbl] = seqVal
			return nil
		case "restore":
			fromTbl := op.Params["from_table"]
			if fromTbl == "" {
				fromTbl = tbl
			}
			seqVal, ok := state.Sequences[fromTbl]
			if !ok || seqVal <= 0 {
				return nil
			}
			var exists int
			if err := s.migConn.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='sqlite_sequence'").Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				return nil
			}
			var curSeq int64
			err := s.migConn.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name = ?", tbl).Scan(&curSeq)
			if errors.Is(err, sql.ErrNoRows) {
				_, err = s.migConn.ExecContext(ctx, "INSERT INTO sqlite_sequence(name, seq) VALUES (?, ?)", tbl, seqVal)
				return err
			}
			if err != nil {
				return err
			}
			if seqVal > curSeq {
				_, err = s.migConn.ExecContext(ctx, "UPDATE sqlite_sequence SET seq = ? WHERE name = ?", seqVal, tbl)
				return err
			}
			return nil
		default:
			return fmt.Errorf("sqlite: unsupported preserve_sequence phase %q", phase)
		}
	case plan.OpVerifyRebuildExpected:
		fromTbl := op.Params["from_table"]
		tmpTbl := op.Params["tmp_table"]
		cols, err := decodeColumnListParam(op.Params["columns"])
		if err != nil {
			return err
		}
		allowLossy := strings.EqualFold(op.Params["allow_lossy_cast"], "true")
		return verifyRebuildExpected(ctx, s.migConn, fromTbl, tmpTbl, cols, allowLossy)
	}
	return fmt.Errorf("sqlite: unsupported typed op %s/%s", op.Kind, op.Target)
}

func (s *session) DiscardMigrationConn() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.migConn != nil {
		err := s.migConn.Close()
		s.migConn = nil
		return err
	}
	return nil
}

// RevisionStore (12 native Atlas columns — REQ-MIG-004).
// Type: 1=baseline, 2=execute (Atlas CE parity).
const createRevisionsSQL = `
CREATE TABLE IF NOT EXISTS atlas_schema_revisions (
	version TEXT NOT NULL PRIMARY KEY,
	description TEXT NOT NULL,
	type INTEGER NOT NULL DEFAULT 2,
	applied INTEGER NOT NULL DEFAULT 0,
	total INTEGER NOT NULL DEFAULT 0,
	executed_at DATETIME NOT NULL,
	execution_time INTEGER NOT NULL,
	error TEXT NULL,
	error_stmt TEXT NULL,
	hash TEXT NOT NULL,
	partial_hashes JSON NULL,
	operator_version TEXT NOT NULL
);`

func (s *session) EnsureTable(ctx context.Context, tx provider.TxHandle) error {
	if tx != nil {
		return tx.Exec(ctx, createRevisionsSQL)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	_, err := s.migConn.ExecContext(ctx, createRevisionsSQL)
	return err
}

func (s *session) ListRevisions(ctx context.Context) ([]provider.Revision, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.auxConn == nil {
		return nil, provider.ErrSessionClosed
	}
	rows, err := s.auxConn.QueryContext(ctx, `
		SELECT version, description, type, applied, total, executed_at, execution_time,
		       COALESCE(error, ''), COALESCE(error_stmt, ''), hash, COALESCE(partial_hashes, '[]'), operator_version
		FROM atlas_schema_revisions ORDER BY version ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []provider.Revision
	for rows.Next() {
		var r provider.Revision
		var execAtStr, partialJSON string
		if err := rows.Scan(&r.Version, &r.Description, &r.Type, &r.Applied, &r.Total,
			&execAtStr, &r.ExecutionTimeNS, &r.Error, &r.ErrorStmt, &r.Hash, &partialJSON, &r.OperatorVersion); err != nil {
			return nil, err
		}
		// A9: unreadable executed_at is an error, never silently zeroed.
		t, err := time.Parse(time.RFC3339Nano, execAtStr)
		if err != nil {
			t2, err2 := time.Parse("2006-01-02 15:04:05.999999999-07:00", execAtStr)
			if err2 != nil {
				return nil, fmt.Errorf("sqlite: invalid executed_at %q for revision %q: %w", execAtStr, r.Version, err)
			}
			t = t2
		}
		r.ExecutedAt = t
		if partialJSON != "" {
			if err := json.Unmarshal([]byte(partialJSON), &r.PartialHashes); err != nil {
				return nil, fmt.Errorf("sqlite: decode partial_hashes for %q: %w", r.Version, err)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListRevisionsTx reads revisions INSIDE the active transaction under the write lock (Parte A6).
func (s *session) ListRevisionsTx(ctx context.Context, tx provider.TxHandle) ([]provider.Revision, error) {
	im, ok := tx.(*immediateTxHandle)
	if !ok || im == nil || im.conn == nil {
		return s.ListRevisions(ctx)
	}
	rows, err := im.conn.QueryContext(ctx, `
		SELECT version, description, type, applied, total, executed_at, execution_time,
		       COALESCE(error, ''), COALESCE(error_stmt, ''), hash, COALESCE(partial_hashes, '[]'), operator_version
		FROM atlas_schema_revisions ORDER BY version ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []provider.Revision
	for rows.Next() {
		var r provider.Revision
		var execAt, partialJSON string
		if err := rows.Scan(&r.Version, &r.Description, &r.Type, &r.Applied, &r.Total,
			&execAt, &r.ExecutionTimeNS, &r.Error, &r.ErrorStmt, &r.Hash, &partialJSON, &r.OperatorVersion); err != nil {
			return nil, err
		}
		t, perr := time.Parse(time.RFC3339Nano, execAt)
		if perr != nil {
			t2, perr2 := time.Parse("2006-01-02 15:04:05.999999999-07:00", execAt)
			if perr2 != nil {
				return nil, fmt.Errorf("sqlite: invalid executed_at %q for revision %q: %w", execAt, r.Version, perr)
			}
			t = t2
		}
		r.ExecutedAt = t
		if partialJSON != "" && partialJSON != "null" {
			if err := json.Unmarshal([]byte(partialJSON), &r.PartialHashes); err != nil {
				return nil, fmt.Errorf("sqlite: invalid partial_hashes JSON for version %q: %w", r.Version, err)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *session) RecordApplied(ctx context.Context, tx provider.TxHandle, rev provider.Revision) error {
	// A9: clear partial_hashes when revision completes cleanly.
	ph := "null"
	if len(rev.PartialHashes) > 0 && rev.Applied < rev.Total {
		b, err := json.Marshal(rev.PartialHashes)
		if err != nil {
			return err
		}
		ph = string(b)
	}
	// Parte A6: strict INSERT (never OR REPLACE) so concurrent duplicate version fails atomically.
	q := `INSERT INTO atlas_schema_revisions
		(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?)`
	args := []any{rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS, rev.Hash, ph, rev.OperatorVersion}
	if tx != nil {
		return tx.Exec(ctx, q, args...)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	_, err := s.migConn.ExecContext(ctx, q, args...)
	return err
}

func (s *session) RecordInProgress(ctx context.Context, rev provider.Revision) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	ph, err := json.Marshal(rev.PartialHashes)
	if err != nil {
		return err
	}
	_, err = s.migConn.ExecContext(ctx, `
		INSERT INTO atlas_schema_revisions
		(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'stratum:in_progress', ?, ?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET
			description=excluded.description,
			type=excluded.type,
			total=excluded.total,
			executed_at=excluded.executed_at,
			error='stratum:in_progress',
			error_stmt=excluded.error_stmt,
			hash=excluded.hash,
			operator_version=excluded.operator_version`,
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS, rev.ErrorStmt, rev.Hash, string(ph), rev.OperatorVersion)
	return err
}

func (s *session) RecordStepApplied(ctx context.Context, version string, applied int, stmtHash string, elapsedNS int64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	var total int
	var partialJSON string
	err := s.migConn.QueryRowContext(ctx,
		`SELECT total, COALESCE(partial_hashes, '[]') FROM atlas_schema_revisions WHERE version = ?`,
		version,
	).Scan(&total, &partialJSON)
	if err != nil {
		return fmt.Errorf("sqlite: revision %q lookup failed: %w", version, err)
	}
	var partials []string
	if partialJSON != "" && partialJSON != "null" {
		if err := json.Unmarshal([]byte(partialJSON), &partials); err != nil {
			return err
		}
	}
	partials = append(partials, stmtHash)
	if applied >= total {
		// A9: clear partial_hashes on completion (Atlas CE parity).
		res, err := s.migConn.ExecContext(ctx, `
			UPDATE atlas_schema_revisions
			SET applied = ?, partial_hashes = NULL, execution_time = execution_time + ?, error = NULL, error_stmt = NULL
			WHERE version = ?`, applied, elapsedNS, version)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("sqlite: RecordStepApplied updated 0 rows for version %q", version)
		}
		return nil
	}
	ph, err := json.Marshal(partials)
	if err != nil {
		return err
	}
	res, err := s.migConn.ExecContext(ctx, `
		UPDATE atlas_schema_revisions
		SET applied = ?, partial_hashes = ?, execution_time = execution_time + ?, error = 'stratum:in_progress', error_stmt = NULL
		WHERE version = ?`, applied, string(ph), elapsedNS, version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sqlite: RecordStepApplied updated 0 rows for version %q", version)
	}
	return nil
}

// RecordStepAppliedTx atomically records a single statement checkpoint inside tx (Parte A4).
func (s *session) RecordStepAppliedTx(ctx context.Context, tx provider.TxHandle, rev provider.Revision, stmtHash string) error {
	if tx == nil {
		return fmt.Errorf("sqlite: RecordStepAppliedTx requires non-nil tx")
	}
	var existingTotal int
	var partialJSON string
	err := tx.QueryRow(ctx,
		`SELECT total, COALESCE(partial_hashes, '[]') FROM atlas_schema_revisions WHERE version = ?`,
		rev.Version,
	).Scan(&existingTotal, &partialJSON)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("sqlite: RecordStepAppliedTx lookup failed: %w", err)
		}
		var phVal any
		var errVal any
		if rev.Applied < rev.Total {
			b, mErr := json.Marshal([]string{stmtHash})
			if mErr != nil {
				return mErr
			}
			phVal = string(b)
			errVal = "stratum:in_progress"
		}
		return tx.Exec(ctx, `
			INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)`,
			rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
			rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS, errVal, rev.Hash, phVal, rev.OperatorVersion)
	}
	var partials []string
	if partialJSON != "" && partialJSON != "null" {
		if err := json.Unmarshal([]byte(partialJSON), &partials); err != nil {
			return err
		}
	}
	partials = append(partials, stmtHash)
	if rev.Applied >= rev.Total {
		return tx.Exec(ctx, `
			UPDATE atlas_schema_revisions
			SET applied = ?, partial_hashes = NULL, execution_time = execution_time + ?, error = NULL, error_stmt = NULL
			WHERE version = ?`, rev.Applied, rev.ExecutionTimeNS, rev.Version)
	}
	b, err := json.Marshal(partials)
	if err != nil {
		return err
	}
	return tx.Exec(ctx, `
		UPDATE atlas_schema_revisions
		SET applied = ?, partial_hashes = ?, execution_time = execution_time + ?, error = 'stratum:in_progress', error_stmt = NULL
		WHERE version = ?`, rev.Applied, string(b), rev.ExecutionTimeNS, rev.Version)
}

func (s *session) RecordFailure(ctx context.Context, rev provider.Revision) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	res, err := s.migConn.ExecContext(ctx, `
		UPDATE atlas_schema_revisions
		SET error = ?, error_stmt = ?, execution_time = execution_time + ?
		WHERE version = ?`, rev.Error, rev.ErrorStmt, rev.ExecutionTimeNS, rev.Version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sqlite: RecordFailure updated 0 rows for version %q", rev.Version)
	}
	return nil
}

var sqliteTxNonce atomic.Uint64

type immediateTxHandle struct {
	sess        *session
	conn        *sql.Conn
	stmtTimeout time.Duration
	spName      string
	done        bool
}

// VerifySameTx confirms the SQLite connection is still inside the exact same transaction
// opened by BeginAtomic by releasing and re-creating our unique internal savepoint (Parte A3).
// If a statement ran COMMIT or ROLLBACK (even followed by a new BEGIN), the savepoint is gone.
func (t *immediateTxHandle) VerifySameTx(ctx context.Context) error {
	if t.done || t.spName == "" {
		return fmt.Errorf("%w: sqlite transaction is already closed", provider.ErrAmbiguousStep)
	}
	if _, err := t.conn.ExecContext(ctx, "RELEASE SAVEPOINT "+t.spName); err != nil {
		return fmt.Errorf("%w: sqlite transaction identity lost (tx was committed or rolled back): %v", provider.ErrAmbiguousStep, err)
	}
	if _, err := t.conn.ExecContext(ctx, "SAVEPOINT "+t.spName); err != nil {
		return fmt.Errorf("%w: sqlite failed to re-establish transaction identity savepoint: %v", provider.ErrAmbiguousStep, err)
	}
	return nil
}

func (t *immediateTxHandle) Exec(ctx context.Context, query string, args ...any) error {
	if t.done {
		return sql.ErrTxDone
	}
	if t.stmtTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.stmtTimeout)
		defer cancel()
	}
	_, err := t.conn.ExecContext(ctx, query, args...)
	return err
}

func (t *immediateTxHandle) QueryRow(ctx context.Context, query string, args ...any) provider.RowScanner {
	return t.conn.QueryRowContext(ctx, query, args...)
}

func isUnknownSQLiteCommitOutcome(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, driver.ErrBadConn) {
		return true
	}
	return false
}

// ensureNotInTx verifies the SQLite connection has left any open transaction.
// If verification fails, the migration connection is discarded so no future command
// can run inside a leaked transaction (Parte A2).
func (t *immediateTxHandle) forceRollbackAndVerify(ctx context.Context) error {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, rbErr := t.conn.ExecContext(cleanCtx, "ROLLBACK")
	if rbErr != nil && !strings.Contains(strings.ToLower(rbErr.Error()), "no transaction is active") {
		if t.sess != nil {
			_ = t.sess.DiscardMigrationConn()
		}
		return rbErr
	}
	// Confirm the connection is truly outside a transaction: BEGIN fails if still inside one.
	if _, bErr := t.conn.ExecContext(cleanCtx, "BEGIN"); bErr != nil {
		if t.sess != nil {
			_ = t.sess.DiscardMigrationConn()
		}
		return fmt.Errorf("sqlite: failed to verify clean transaction state after rollback: %w", bErr)
	}
	if _, rb2Err := t.conn.ExecContext(cleanCtx, "ROLLBACK"); rb2Err != nil {
		if t.sess != nil {
			_ = t.sess.DiscardMigrationConn()
		}
		return fmt.Errorf("sqlite: failed to close verification probe tx: %w", rb2Err)
	}
	return nil
}

func (t *immediateTxHandle) Commit(ctx context.Context) error {
	if t.done {
		return sql.ErrTxDone
	}
	_, err := t.conn.ExecContext(ctx, "COMMIT")
	if err == nil {
		t.done = true
		return nil
	}
	if isUnknownSQLiteCommitOutcome(err) {
		t.done = true
		if t.sess != nil {
			_ = t.sess.DiscardMigrationConn()
		}
		return fmt.Errorf("%w: sqlite commit outcome unknown: %v", provider.ErrAmbiguousStep, err)
	}
	// Definite SQLite COMMIT failure (e.g., SQLITE_BUSY in journal_mode=delete or deferred FK):
	// SQLite keeps the transaction open, so we MUST roll back and verify clean state (Parte A2).
	_ = t.forceRollbackAndVerify(ctx)
	t.done = true
	return err
}

func (t *immediateTxHandle) Rollback(ctx context.Context) error {
	if t.done {
		return sql.ErrTxDone
	}
	err := t.forceRollbackAndVerify(ctx)
	t.done = true
	return err
}

func tableHasAutoIncrement(t *schema.Table) bool {
	if t == nil {
		return false
	}
	for _, c := range t.Columns {
		if c.Identity != nil {
			return true
		}
	}
	return false
}

func isVirtualTableDDL(ddl string) bool {
	toks, err := sqlcheck.Tokenize("sqlite", ddl)
	if err != nil {
		return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(ddl)), "CREATE VIRTUAL TABLE")
	}
	i := 0
	if i >= len(toks) || toks[i].Kind != sqlcheck.TokWord || !strings.EqualFold(toks[i].Val, "CREATE") {
		return false
	}
	i++
	if i < len(toks) && toks[i].Kind == sqlcheck.TokWord && (strings.EqualFold(toks[i].Val, "TEMP") || strings.EqualFold(toks[i].Val, "TEMPORARY")) {
		i++
	}
	if i+1 >= len(toks) {
		return false
	}
	return toks[i].Kind == sqlcheck.TokWord && strings.EqualFold(toks[i].Val, "VIRTUAL") &&
		toks[i+1].Kind == sqlcheck.TokWord && strings.EqualFold(toks[i+1].Val, "TABLE")
}
