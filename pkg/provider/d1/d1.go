package d1

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
	"stratum/pkg/secret"
)

// Provider implements provider.Provider for Cloudflare D1 over REST API v4.
type Provider struct {
	sqliteBase provider.Provider
	apiBase    string
	httpClient *http.Client
	redactor   *secret.Redactor
}

// New returns a new Cloudflare D1 provider.
func New() *Provider {
	return &Provider{
		sqliteBase: sqlite.New(),
		redactor:   secret.NewRedactor(),
	}
}

// NewWithOptions creates a D1 provider with custom API base / HTTP client / redactor (for tests).
func NewWithOptions(apiBase string, hc *http.Client, redactor *secret.Redactor) *Provider {
	if redactor == nil {
		redactor = secret.NewRedactor()
	}
	return &Provider{
		sqliteBase: sqlite.New(),
		apiBase:    apiBase,
		httpClient: hc,
		redactor:   redactor,
	}
}

func (p *Provider) Name() string                  { return "d1" }
func (p *Provider) Dialect() string               { return "sqlite" }
func (p *Provider) DiffHooks() provider.DiffHooks { return p.sqliteBase.DiffHooks() }
func (p *Provider) PlanRenderer() provider.PlanRenderer {
	return &d1Renderer{base: p.sqliteBase.PlanRenderer()}
}

func (p *Provider) Open(ctx context.Context, rawDSN string, opts provider.OpenOptions) (provider.Session, error) {
	if err := ValidateTimeout(opts.StatementTimeout); err != nil {
		return nil, err
	}
	dsn, err := ParseDSN(rawDSN)
	if err != nil {
		return nil, err
	}
	tok, err := ResolveToken(p.redactor)
	if err != nil {
		return nil, err
	}
	hc := p.httpClient
	if hc == nil {
		to := MaxQueryTimeout
		if opts.StatementTimeout > 0 && opts.StatementTimeout < to {
			to = opts.StatementTimeout
		}
		hc = &http.Client{
			Timeout:   to,
			Transport: defaultD1HTTPTransport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	client, err := NewClient(Config{
		AccountID:  dsn.AccountID,
		DatabaseID: dsn.DatabaseID,
		APIBase:    p.apiBase,
		HTTPClient: hc,
		Redactor:   p.redactor,
		Token:      tok,
	})
	if err != nil {
		return nil, err
	}
	return &session{
		dsn:      dsn,
		client:   client,
		readOnly: opts.ReadOnly,
	}, nil
}

// d1Renderer wraps SQLite's PlanRenderer with D1-02 (FK cascade rebuild block),
// D1-03 (100 cols / 100 KB static limits), D1-90 (no interactive tx), and batch-atomic mode.
type d1Renderer struct {
	base provider.PlanRenderer
}

func (r *d1Renderer) RenderGroups(ctx context.Context, req plan.PlanRequest) ([]plan.PlanGroup, error) {
	// Pre-validate D1-02 (FK cascade rebuild) and D1-03 (table column count <= 100).
	for _, ch := range req.Changes {
		switch ch.Kind {
		case plan.ChangeAddTable:
			if tbl := findTableInRealm(req.ToState, ch.Schema, ch.ObjectName); tbl != nil {
				if err := ValidateTableLimits(tbl); err != nil {
					return nil, err
				}
			}
		case plan.ChangeRebuildTable:
			if tbl := findTableInRealm(req.ToState, ch.Schema, ch.ObjectName); tbl != nil {
				if err := ValidateTableLimits(tbl); err != nil {
					return nil, err
				}
			}
			if err := CheckRebuildSafe(req.FromState, req.ToState, ch.ObjectName); err != nil {
				return nil, err
			}
		case plan.ChangeAddColumn, plan.ChangeModifyTable:
			tblName := ch.ParentName
			if tblName == "" {
				tblName = ch.ObjectName
			}
			if tbl := findTableInRealm(req.ToState, ch.Schema, tblName); tbl != nil {
				if err := ValidateTableLimits(tbl); err != nil {
					return nil, err
				}
			}
		}
	}

	groups, err := r.base.RenderGroups(ctx, req)
	if err != nil {
		return nil, err
	}

	out := make([]plan.PlanGroup, 0, len(groups))
	for i, g := range groups {
		var ops []plan.Operation
		for _, op := range g.Operations {
			sqlTrim := strings.TrimSpace(op.SQL)
			upper := strings.ToUpper(sqlTrim)
			// Strip PRAGMA foreign_keys = OFF/ON in D1 batches (not persistent in D1).
			if strings.HasPrefix(upper, "PRAGMA FOREIGN_KEYS") {
				continue
			}
			if sqlTrim != "" {
				if err := ValidateStatementLimits(sqlTrim, 0); err != nil {
					return nil, err
				}
			}
			ops = append(ops, op)
		}
		if len(ops) > 1 {
			partSQLs := make([]string, len(ops))
			for j, op := range ops {
				partSQLs[j] = op.SQL
			}
			if combinedLen := combinedBatchSQLSize(partSQLs); combinedLen > MaxStatementBytes {
				return nil, fmt.Errorf("%w: combined D1 batch group %d SQL size %d bytes exceeds %d bytes (100 KB)", ErrLimitExceeded, i+1, combinedLen, MaxStatementBytes)
			}
		}
		g.ID = fmt.Sprintf("d1-batch-%d", i+1)
		g.TxMode = plan.TxModeBatchAtomic
		g.Operations = ops
		out = append(out, g)
	}
	return out, nil
}

func findTableInRealm(realm *schema.Realm, schemaName, tableName string) *schema.Table {
	if realm == nil {
		return nil
	}
	for _, sc := range realm.Schemas {
		if schemaName != "" && !strings.EqualFold(sc.Name, schemaName) {
			continue
		}
		for _, t := range sc.Tables {
			if strings.EqualFold(t.Name, tableName) {
				return t
			}
		}
	}
	return nil
}

type session struct {
	mu             sync.RWMutex
	dsn            DSN
	client         *Client
	lastBookmark   *TimeTravelBookmark
	cachedIdentity *provider.TargetIdentity
	readOnly       bool
	closed         bool
}

func (s *session) ensureWritable() error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if s.readOnly {
		return fmt.Errorf("%w: d1 session is read-only", provider.ErrUnsupportedObject)
	}
	return nil
}

func (s *session) ensureOpen() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return provider.ErrSessionClosed
	}
	return nil
}

// LastBookmark returns the most recently captured Time Travel bookmark (D1-06).
func (s *session) LastBookmark() *TimeTravelBookmark {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lastBookmark == nil {
		return nil
	}
	cp := *s.lastBookmark
	return &cp
}

func (s *session) recordBookmarkFromMeta(meta QueryMeta) {
	if strings.TrimSpace(meta.Bookmark) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastBookmark = &TimeTravelBookmark{
		DatabaseID: s.dsn.DatabaseID,
		Bookmark:   meta.Bookmark,
		CapturedAt: time.Now().UTC(),
		Source:     "meta.bookmark",
		Warning:    TimeTravelWarning,
	}
}

// CaptureTimeTravelBookmark queries the D1 Time Travel endpoint and stores the bookmark (D1-06).
func (s *session) CaptureTimeTravelBookmark(ctx context.Context) (TimeTravelBookmark, error) {
	if err := s.ensureOpen(); err != nil {
		return TimeTravelBookmark{}, err
	}
	bm, err := s.client.GetTimeTravelBookmark(ctx)
	if err != nil {
		return TimeTravelBookmark{}, err
	}
	s.mu.Lock()
	s.lastBookmark = &bm
	s.mu.Unlock()
	return bm, nil
}

func (s *session) Identity(ctx context.Context) (provider.TargetIdentity, error) {
	if err := s.ensureOpen(); err != nil {
		return provider.TargetIdentity{}, err
	}
	s.mu.RLock()
	if s.cachedIdentity != nil {
		cp := *s.cachedIdentity
		s.mu.RUnlock()
		return cp, nil
	}
	s.mu.RUnlock()
	version := "cloudflare-d1-rest-v4"
	probed := false
	if qr, err := s.client.Query(ctx, "SELECT sqlite_version() AS v"); err == nil && len(qr.Results) > 0 {
		if v, ok := qr.Results[0]["v"]; ok && v != nil {
			version = "cloudflare-d1 (sqlite " + fmt.Sprint(v) + ")"
			probed = true
		}
	}
	id := provider.TargetIdentity{
		Dialect:       "sqlite",
		Engine:        "cloudflare-d1",
		EngineVersion: version,
		Transport:     "d1-http-rest",
		DatabaseID:    s.dsn.DatabaseID,
		Capabilities: provider.Capabilities{
			TransactionalDDL:        false,
			AutoCommitDDL:           false,
			InteractiveTx:           false,
			AtomicBatch:             true,
			LocalFile:               false,
			SupportsSchemas:         false,
			SupportsForeignKeys:     true,
			SupportsStandardIndexes: true,
			PersistentConnection:    false,
			SupportsVacuumInto:      false,
			SupportsLockFile:        false,
			SupportsForeignKeyOff:   false,
			SupportsConcurrentIdx:   false,
			ClusterGlobalObjects:    false,
		},
		Strategy: provider.StrategyProfile{
			Tx:       "batch-atomic",
			Lock:     "none",
			Backup:   "external",
			Rebuild:  "blocked-if-fk-cascade",
			Recovery: "pitr-manual",
		},
	}
	if probed {
		s.mu.Lock()
		cp := id
		s.cachedIdentity = &cp
		s.mu.Unlock()
	}
	return id, nil
}

func (s *session) Inspector() provider.Inspector           { return s }
func (s *session) Executor() provider.Executor             { return s }
func (s *session) Locker() provider.Locker                 { return s }
func (s *session) BackupProvider() provider.BackupProvider { return nil }
func (s *session) RevisionStore() provider.RevisionStore   { return s }
func (s *session) LockOwnerConnID() string                 { return "" }

func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

// Locker (D1 REST API has no persistent connection for advisory/file locks).
func (s *session) Acquire(ctx context.Context, name string, timeout time.Duration) (provider.UnlockFunc, error) {
	if timeout < 0 {
		return nil, fmt.Errorf("d1: lock timeout must be >= 0 (got %s)", timeout)
	}
	return nil, provider.ErrLockUnsupported
}

func (s *session) ProbeActiveLock(ctx context.Context, key int64) (bool, provider.UnlockFunc, error) {
	return false, nil, provider.ErrLockUnsupported
}

// Inspector (D1-04A: exclude _cf_KV, D1-04B: exclude d1_migrations).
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

func (s *session) InspectSchema(ctx context.Context, name string, opts provider.InspectOptions) (*schema.Schema, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	if name == "" {
		name = "main"
	}
	qr, err := s.client.Query(ctx, `
		SELECT type, name, tbl_name, sql
		FROM sqlite_schema
		WHERE sql IS NOT NULL
		  AND name NOT LIKE 'sqlite\_%' ESCAPE '\'
		ORDER BY CASE type
			WHEN 'table' THEN 1
			WHEN 'index' THEN 2
			WHEN 'view' THEN 3
			WHEN 'trigger' THEN 4
			ELSE 5
		END, rowid ASC`)
	if err != nil {
		return nil, fmt.Errorf("d1: inspect sqlite_schema: %w", err)
	}

	// First pass: collect virtual table names so their FTS5 shadow tables are filtered out.
	vtabNames := make(map[string]bool)
	for _, row := range qr.Results {
		objType := strField(row, "type")
		objName := strField(row, "name")
		ddl := strField(row, "sql")
		if strings.EqualFold(objType, "table") && containsCreateVirtualTableSQL(ddl) {
			vtabNames[strings.ToLower(objName)] = true
		}
	}
	shadowNames := make(map[string]bool, len(vtabNames)*5)
	for vt := range vtabNames {
		for _, suf := range []string{"_data", "_idx", "_content", "_docsize", "_config"} {
			shadowNames[vt+suf] = true
		}
	}
	isShadowTable := func(n string) bool {
		return len(shadowNames) > 0 && shadowNames[strings.ToLower(n)]
	}

	var stmts []sqlite.LabeledStmt
	var virtualTables []schema.UnsupportedObject
	idx := 0
	for _, row := range qr.Results {
		objType := strField(row, "type")
		objName := strField(row, "name")
		tblName := strField(row, "tbl_name")
		ddl := strField(row, "sql")
		if ddl == "" {
			continue
		}
		if !opts.IncludeSystem && (IsInternalTable(objName) || IsInternalTable(tblName) || isShadowTable(objName) || isShadowTable(tblName)) {
			continue
		}
		if strings.EqualFold(objType, "table") && vtabNames[strings.ToLower(objName)] {
			virtualTables = append(virtualTables, schema.UnsupportedObject{
				Kind:   "virtual_table",
				Name:   objName,
				Reason: "Cloudflare D1 virtual table is reported as unsupported for automatic diff",
			})
			continue
		}
		idx++
		stmts = append(stmts, sqlite.LabeledStmt{
			File:  "d1:" + objName,
			Index: idx,
			SQL:   ddl,
		})
	}

	if len(stmts) == 0 {
		return &schema.Schema{
			Name:               name,
			UnsupportedObjects: virtualTables,
		}, nil
	}

	realm, err := sqlite.EvalSQLStatementsSandboxed(ctx, ":memory:", stmts)
	if err != nil {
		return nil, fmt.Errorf("d1: parse inspected schema: %w", err)
	}
	if len(realm.Schemas) == 0 {
		return &schema.Schema{Name: name, UnsupportedObjects: virtualTables}, nil
	}
	sc := realm.Schemas[0]
	sc.Name = name
	sc.UnsupportedObjects = append(sc.UnsupportedObjects, virtualTables...)
	return sc, nil
}

func (s *session) IsEmptyForDev(ctx context.Context) (bool, error) {
	if err := s.ensureOpen(); err != nil {
		return false, err
	}
	qr, err := s.client.Query(ctx, `SELECT name FROM sqlite_schema WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		return false, err
	}
	for _, row := range qr.Results {
		name := strField(row, "name")
		if !IsInternalTable(name) {
			return false, nil
		}
	}
	return true, nil
}

// Executor (D1-01A, D1-01B, D1-03, D1-90).
func (s *session) BeginAtomic(ctx context.Context) (provider.TxHandle, error) {
	if err := s.ensureWritable(); err != nil {
		return nil, err
	}
	return &batchTxHandle{session: s}, nil
}

func (s *session) ExecNonTx(ctx context.Context, sqlStmt string, args ...any) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	qr, err := s.client.Query(ctx, sqlStmt, args...)
	if err != nil {
		return err
	}
	s.recordBookmarkFromMeta(qr.Meta)
	return nil
}

func (s *session) ExecuteTypedOp(ctx context.Context, tx provider.TxHandle, op plan.TypedOperation, state *provider.RuntimeState) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if btx, ok := tx.(*batchTxHandle); ok && btx != nil {
		if err := btx.flushPending(ctx); err != nil {
			return err
		}
	}
	switch op.Kind {
	case plan.OpVerifyFKDelta:
		qr, err := s.client.Query(ctx, "PRAGMA foreign_key_check")
		if err != nil {
			return err
		}
		if len(qr.Results) > 0 {
			return fmt.Errorf("d1: foreign_key_check failed (%d violations)", len(qr.Results))
		}
		return nil
	case plan.OpPreserveSequence:
		return s.execPreserveSequence(ctx, op, state)
	case plan.OpVerifyRebuildExpected:
		return s.execVerifyRebuildExpected(ctx, op)
	default:
		return fmt.Errorf("%w: unsupported typed operation %q on Cloudflare D1", provider.ErrUnsupportedObject, op.Kind)
	}
}

func (s *session) DiscardMigrationConn() error {
	return nil
}

// batchTxHandle buffers statements and flushes them as a single atomic HTTP batch on Commit (D1-01B).
type batchTxHandle struct {
	mu      sync.Mutex
	session *session
	stmts   []QueryRequest
	done    bool
}

func (b *batchTxHandle) Exec(ctx context.Context, sqlStmt string, args ...any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return provider.ErrSessionClosed
	}
	if err := ValidateStatementLimits(sqlStmt, len(args)); err != nil {
		return err
	}
	if len(b.stmts) > 0 {
		if len(args) > 0 || len(b.stmts[0].Params) > 0 {
			return fmt.Errorf("d1 batch: Cloudflare D1 multi-statement HTTP batch does not support bound parameters mixed across concatenated statements")
		}
	}
	b.stmts = append(b.stmts, QueryRequest{SQL: sqlStmt, Params: args})
	return nil
}

func (b *batchTxHandle) QueryRow(ctx context.Context, sqlStmt string, args ...any) provider.RowScanner {
	return &d1ErrRowScanner{
		err: fmt.Errorf("%w: interactive QueryRow inside a D1 batch transaction is unsupported (D1-90)", provider.ErrManualTxForbidden),
	}
}

func (b *batchTxHandle) flushPending(ctx context.Context) error {
	b.mu.Lock()
	if b.done {
		b.mu.Unlock()
		return provider.ErrSessionClosed
	}
	stmts := b.stmts
	b.stmts = nil
	b.mu.Unlock()

	if len(stmts) == 0 {
		return nil
	}
	results, err := b.session.client.Batch(ctx, stmts)
	if err != nil {
		b.mu.Lock()
		b.done = true
		b.mu.Unlock()
		return err
	}
	for _, qr := range results {
		b.session.recordBookmarkFromMeta(qr.Meta)
	}
	return nil
}

func (b *batchTxHandle) Commit(ctx context.Context) error {
	b.mu.Lock()
	if b.done {
		b.mu.Unlock()
		return provider.ErrSessionClosed
	}
	b.done = true
	stmts := b.stmts
	b.stmts = nil
	b.mu.Unlock()

	if len(stmts) == 0 {
		return nil
	}
	results, err := b.session.client.Batch(ctx, stmts)
	if err != nil {
		return err
	}
	for _, qr := range results {
		b.session.recordBookmarkFromMeta(qr.Meta)
	}
	return nil
}

func (b *batchTxHandle) Rollback(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.done = true
	b.stmts = nil
	return nil
}

func (b *batchTxHandle) VerifySameTx(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return provider.ErrSessionClosed
	}
	return nil
}

type d1ErrRowScanner struct{ err error }

func (d *d1ErrRowScanner) Scan(dest ...any) error { return d.err }

// RevisionStore (12 Atlas-compatible columns over Cloudflare D1 REST API v4).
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
	if err := s.ensureWritable(); err != nil {
		return err
	}
	if tx != nil {
		return tx.Exec(ctx, createRevisionsSQL)
	}
	return s.ExecNonTx(ctx, createRevisionsSQL)
}

func (s *session) ListRevisions(ctx context.Context) ([]provider.Revision, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	qr, err := s.client.Query(ctx, `
		SELECT version, description, type, applied, total, executed_at, execution_time,
		       COALESCE(error, '') AS error, COALESCE(error_stmt, '') AS error_stmt,
		       hash, COALESCE(partial_hashes, '[]') AS partial_hashes, operator_version
		FROM atlas_schema_revisions
		ORDER BY version ASC`)
	if err != nil {
		return nil, err
	}
	out := make([]provider.Revision, 0, len(qr.Results))
	for _, row := range qr.Results {
		var rev provider.Revision
		rev.Version = strField(row, "version")
		rev.Description = strField(row, "description")
		rev.Type = int(int64Field(row, "type"))
		rev.Applied = int(int64Field(row, "applied"))
		rev.Total = int(int64Field(row, "total"))
		if ts := strField(row, "executed_at"); ts != "" {
			if p, pErr := time.Parse(time.RFC3339Nano, ts); pErr == nil {
				rev.ExecutedAt = p
			} else if p, pErr := time.Parse(time.RFC3339, ts); pErr == nil {
				rev.ExecutedAt = p
			} else {
				return nil, fmt.Errorf("d1: parse executed_at %q for version %q: %w", ts, rev.Version, pErr)
			}
		}
		rev.ExecutionTimeNS = int64Field(row, "execution_time")
		rev.Error = strField(row, "error")
		rev.ErrorStmt = strField(row, "error_stmt")
		rev.Hash = strField(row, "hash")
		if ph := strField(row, "partial_hashes"); ph != "" {
			if err := json.Unmarshal([]byte(ph), &rev.PartialHashes); err != nil {
				return nil, fmt.Errorf("d1: decode partial_hashes for version %q: %w", rev.Version, err)
			}
		}
		rev.OperatorVersion = strField(row, "operator_version")
		out = append(out, rev)
	}
	return out, nil
}

func (s *session) ListRevisionsTx(ctx context.Context, tx provider.TxHandle) ([]provider.Revision, error) {
	return s.ListRevisions(ctx)
}

func d1SQLStringLiteral(v string) (string, error) {
	if strings.IndexByte(v, 0) >= 0 {
		return "", fmt.Errorf("d1: SQL string literal contains NUL byte")
	}
	return "'" + strings.ReplaceAll(v, "'", "''") + "'", nil
}

func (s *session) RecordApplied(ctx context.Context, tx provider.TxHandle, rev provider.Revision) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	if rev.Type == 0 {
		rev.Type = provider.RevisionTypeExecute
	}
	if rev.ExecutedAt.IsZero() {
		rev.ExecutedAt = time.Now().UTC()
	}
	phLit := "NULL"
	var phArg any
	if len(rev.PartialHashes) > 0 && rev.Applied < rev.Total {
		phJSON, err := json.Marshal(rev.PartialHashes)
		if err != nil {
			return fmt.Errorf("d1: encode partial_hashes for version %q: %w", rev.Version, err)
		}
		phArg = string(phJSON)
		phLit, err = d1SQLStringLiteral(string(phJSON))
		if err != nil {
			return err
		}
	}
	execAtStr := rev.ExecutedAt.UTC().Format(time.RFC3339Nano)
	if tx != nil {
		// D1 multi-statement HTTP batches cannot mix bound parameters across concatenated statements.
		// Render safely-escaped SQLite literals so DDL + revision INSERT execute atomically in 1 batch.
		verLit, err := d1SQLStringLiteral(rev.Version)
		if err != nil {
			return err
		}
		descLit, err := d1SQLStringLiteral(rev.Description)
		if err != nil {
			return err
		}
		execAtLit, err := d1SQLStringLiteral(execAtStr)
		if err != nil {
			return err
		}
		hashLit, err := d1SQLStringLiteral(rev.Hash)
		if err != nil {
			return err
		}
		opLit, err := d1SQLStringLiteral(rev.OperatorVersion)
		if err != nil {
			return err
		}
		inlineSQL := fmt.Sprintf(
			`INSERT INTO atlas_schema_revisions (version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version) VALUES (%s, %s, %d, %d, %d, %s, %d, NULL, NULL, %s, %s, %s)`,
			verLit, descLit, rev.Type, rev.Applied, rev.Total,
			execAtLit, rev.ExecutionTimeNS, hashLit, phLit, opLit,
		)
		return tx.Exec(ctx, inlineSQL)
	}
	q := `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?)`
	return s.ExecNonTx(ctx, q,
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		execAtStr, rev.ExecutionTimeNS,
		rev.Hash, phArg, rev.OperatorVersion,
	)
}

func (s *session) RecordInProgress(ctx context.Context, rev provider.Revision) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	if rev.Type == 0 {
		rev.Type = provider.RevisionTypeExecute
	}
	if rev.ExecutedAt.IsZero() {
		rev.ExecutedAt = time.Now().UTC()
	}
	phJSON, err := json.Marshal(rev.PartialHashes)
	if err != nil {
		return fmt.Errorf("d1: encode partial_hashes for version %q: %w", rev.Version, err)
	}
	return s.ExecNonTx(ctx, `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET
			applied=excluded.applied,
			total=excluded.total,
			executed_at=excluded.executed_at,
			execution_time=excluded.execution_time,
			error=excluded.error,
			error_stmt=excluded.error_stmt,
			partial_hashes=excluded.partial_hashes`,
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS,
		rev.Error, rev.ErrorStmt, rev.Hash, string(phJSON), rev.OperatorVersion,
	)
}

func (s *session) RecordStepApplied(ctx context.Context, version string, applied int, stmtHash string, elapsedNS int64) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	qr, err := s.client.Query(ctx, `
		UPDATE atlas_schema_revisions
		SET applied = ?,
		    execution_time = execution_time + ?,
		    partial_hashes = CASE
		        WHEN ? >= total THEN NULL
		        WHEN ? != '' THEN json_insert(CASE WHEN partial_hashes IS NOT NULL AND json_valid(partial_hashes) AND json_type(partial_hashes) = 'array' THEN partial_hashes ELSE '[]' END, '$[#]', ?)
		        ELSE partial_hashes
		    END,
		    error = CASE WHEN ? >= total THEN NULL ELSE 'stratum:in_progress' END,
		    error_stmt = NULL
		WHERE version = ?`,
		applied, elapsedNS, applied, stmtHash, stmtHash, applied, version,
	)
	if err != nil {
		return err
	}
	s.recordBookmarkFromMeta(qr.Meta)
	if qr.Meta.Changes == 0 {
		return fmt.Errorf("d1: RecordStepApplied updated 0 rows for version %q", version)
	}
	return nil
}

func (s *session) RecordStepAppliedTx(ctx context.Context, tx provider.TxHandle, rev provider.Revision, stmtHash string) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	if rev.Type == 0 {
		rev.Type = provider.RevisionTypeExecute
	}
	if rev.ExecutedAt.IsZero() {
		rev.ExecutedAt = time.Now().UTC()
	}
	var phVal any
	var errVal any
	phLit := "NULL"
	errLit := "NULL"
	if rev.Applied < rev.Total {
		errVal = "stratum:in_progress"
		errLit = "'stratum:in_progress'"
		if stmtHash != "" {
			b, err := json.Marshal([]string{stmtHash})
			if err != nil {
				return fmt.Errorf("d1: encode partial_hashes for version %q: %w", rev.Version, err)
			}
			phVal = string(b)
			phLit, err = d1SQLStringLiteral(string(b))
			if err != nil {
				return err
			}
		}
	}
	execAtStr := rev.ExecutedAt.UTC().Format(time.RFC3339Nano)
	if tx != nil {
		verLit, err := d1SQLStringLiteral(rev.Version)
		if err != nil {
			return err
		}
		descLit, err := d1SQLStringLiteral(rev.Description)
		if err != nil {
			return err
		}
		execAtLit, err := d1SQLStringLiteral(execAtStr)
		if err != nil {
			return err
		}
		hashLit, err := d1SQLStringLiteral(rev.Hash)
		if err != nil {
			return err
		}
		opLit, err := d1SQLStringLiteral(rev.OperatorVersion)
		if err != nil {
			return err
		}
		stmtHashLit, err := d1SQLStringLiteral(stmtHash)
		if err != nil {
			return err
		}
		inlineSQL := fmt.Sprintf(`
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (%s, %s, %d, %d, %d, %s, %d, %s, NULL, %s, %s, %s)
		ON CONFLICT(version) DO UPDATE SET
			applied = excluded.applied,
			total = excluded.total,
			hash = CASE WHEN excluded.hash != '' THEN excluded.hash ELSE atlas_schema_revisions.hash END,
			execution_time = atlas_schema_revisions.execution_time + excluded.execution_time,
			partial_hashes = CASE
				WHEN excluded.applied >= excluded.total THEN NULL
				WHEN %s != '' THEN json_insert(CASE WHEN atlas_schema_revisions.partial_hashes IS NOT NULL AND json_valid(atlas_schema_revisions.partial_hashes) AND json_type(atlas_schema_revisions.partial_hashes) = 'array' THEN atlas_schema_revisions.partial_hashes ELSE '[]' END, '$[#]', %s)
				ELSE atlas_schema_revisions.partial_hashes
			END,
			error = CASE WHEN excluded.applied >= excluded.total THEN NULL ELSE 'stratum:in_progress' END,
			error_stmt = NULL`,
			verLit, descLit, rev.Type, rev.Applied, rev.Total,
			execAtLit, rev.ExecutionTimeNS, errLit, hashLit, phLit, opLit,
			stmtHashLit, stmtHashLit,
		)
		return tx.Exec(ctx, inlineSQL)
	}
	return s.ExecNonTx(ctx, `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET
			applied = excluded.applied,
			total = excluded.total,
			hash = CASE WHEN excluded.hash != '' THEN excluded.hash ELSE atlas_schema_revisions.hash END,
			execution_time = atlas_schema_revisions.execution_time + excluded.execution_time,
			partial_hashes = CASE
				WHEN excluded.applied >= excluded.total THEN NULL
				WHEN ? != '' THEN json_insert(CASE WHEN atlas_schema_revisions.partial_hashes IS NOT NULL AND json_valid(atlas_schema_revisions.partial_hashes) AND json_type(atlas_schema_revisions.partial_hashes) = 'array' THEN atlas_schema_revisions.partial_hashes ELSE '[]' END, '$[#]', ?)
				ELSE atlas_schema_revisions.partial_hashes
			END,
			error = CASE WHEN excluded.applied >= excluded.total THEN NULL ELSE 'stratum:in_progress' END,
			error_stmt = NULL`,
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		execAtStr, rev.ExecutionTimeNS, errVal, rev.Hash, phVal, rev.OperatorVersion,
		stmtHash, stmtHash,
	)
}

func (s *session) RecordFailure(ctx context.Context, rev provider.Revision) error {
	if err := s.ensureWritable(); err != nil {
		return err
	}
	if rev.Type == 0 {
		rev.Type = provider.RevisionTypeExecute
	}
	if rev.ExecutedAt.IsZero() {
		rev.ExecutedAt = time.Now().UTC()
	}
	phJSON, err := json.Marshal(rev.PartialHashes)
	if err != nil {
		return fmt.Errorf("d1: encode partial_hashes for version %q: %w", rev.Version, err)
	}
	return s.ExecNonTx(ctx, `
		INSERT INTO atlas_schema_revisions
			(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(version) DO UPDATE SET
			applied=CASE WHEN excluded.applied > 0 THEN excluded.applied ELSE atlas_schema_revisions.applied END,
			execution_time=atlas_schema_revisions.execution_time + excluded.execution_time,
			error=excluded.error,
			error_stmt=excluded.error_stmt,
			partial_hashes=CASE WHEN excluded.partial_hashes IS NOT NULL AND excluded.partial_hashes != 'null' AND excluded.partial_hashes != '[]' THEN excluded.partial_hashes ELSE atlas_schema_revisions.partial_hashes END`,
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC().Format(time.RFC3339Nano), rev.ExecutionTimeNS,
		rev.Error, rev.ErrorStmt, rev.Hash, string(phJSON), rev.OperatorVersion,
	)
}

func strField(row map[string]any, key string) string {
	v, ok := row[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func int64Field(row map[string]any, key string) int64 {
	v, ok := row[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case json.Number:
		n, _ := x.Int64()
		return n
	case int64:
		return x
	case float64:
		return int64(x)
	case int:
		return int64(x)
	default:
		return 0
	}
}

