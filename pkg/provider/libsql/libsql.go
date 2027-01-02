package libsql

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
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
	"stratum/pkg/sqlcheck"
)

// Provider implements provider.Provider for libSQL over Hrana v2 (HTTP & WS, zero CGO).
type Provider struct {
	sqliteBase provider.Provider
	httpClient *http.Client
	tlsConfig  *tls.Config
	redactor   *secret.Redactor
	leaseTTL   time.Duration
}

// New returns a new pure-Go libSQL provider.
func New() *Provider {
	return &Provider{
		sqliteBase: sqlite.New(),
		redactor:   secret.NewRedactor(),
		leaseTTL:   defaultLeaseTTL,
	}
}

// NewWithOptions creates a libSQL provider with custom HTTP/TLS/redactor settings (useful for tests).
func NewWithOptions(hc *http.Client, tlsCfg *tls.Config, redactor *secret.Redactor, leaseTTL time.Duration) *Provider {
	if redactor == nil {
		redactor = secret.NewRedactor()
	}
	if leaseTTL <= 0 {
		leaseTTL = defaultLeaseTTL
	}
	return &Provider{
		sqliteBase: sqlite.New(),
		httpClient: hc,
		tlsConfig:  tlsCfg,
		redactor:   redactor,
		leaseTTL:   leaseTTL,
	}
}

func (p *Provider) Name() string                  { return "libsql" }
func (p *Provider) Dialect() string               { return "sqlite" }
func (p *Provider) DiffHooks() provider.DiffHooks { return p.sqliteBase.DiffHooks() }
func (p *Provider) PlanRenderer() provider.PlanRenderer {
	return p.sqliteBase.PlanRenderer()
}

func (p *Provider) Open(ctx context.Context, rawDSN string, opts provider.OpenOptions) (provider.Session, error) {
	dsn, err := ParseDSN(rawDSN)
	if err != nil {
		return nil, err
	}
	token, err := ResolveToken(p.redactor)
	if err != nil {
		return nil, err
	}
	return p.OpenWithDSN(ctx, dsn, token, opts)
}

// OpenWithDSN opens a libSQL Hrana v2 session from a pre-parsed DSN and token.
// Used internally and by the Turso provider to share transport, lock, inspector, and revisions cleanly.
func (p *Provider) OpenWithDSN(ctx context.Context, dsn DSN, token string, opts provider.OpenOptions) (provider.Session, error) {
	var transport hranaTransport
	switch dsn.Transport {
	case TransportWS:
		ws, wErr := DialWS(ctx, dsn.WSURL, token, p.tlsConfig, p.redactor)
		if wErr != nil {
			return nil, wErr
		}
		transport = ws
	default:
		hc := p.httpClient
		if hc == nil {
			timeout := defaultHTTPTimeout
			if opts.StatementTimeout > 0 {
				timeout = opts.StatementTimeout
			}
			hc = &http.Client{
				Timeout:   timeout,
				Transport: defaultHranaHTTPTransport,
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					return http.ErrUseLastResponse
				},
			}
		}
		transport = NewHTTPClient(dsn.HTTPBase, token, hc, p.redactor)
	}

	return &session{
		dsn:       dsn,
		transport: transport,
		ownerID:   generateOwnerID(),
		leaseTTL:  p.leaseTTL,
		redactor:  p.redactor,
		readOnly:  opts.ReadOnly,
		closeCh:   make(chan struct{}),
	}, nil
}

type session struct {
	mu             sync.RWMutex
	opWG           sync.WaitGroup
	closeCh        chan struct{}
	dsn            DSN
	transport      hranaTransport
	ownerID        string
	leaseTTL       time.Duration
	redactor       *secret.Redactor
	cachedIdentity *provider.TargetIdentity
	readOnly       bool
	closed         bool
	foreignKeysOff bool
}

func parseForeignKeysPragma(sqlStmt string) (off bool, ok bool) {
	norm := strings.ToLower(strings.Join(strings.Fields(strings.TrimSuffix(strings.TrimSpace(sqlStmt), ";")), " "))
	switch norm {
	case "pragma foreign_keys = off", "pragma foreign_keys=off", "pragma foreign_keys = 0", "pragma foreign_keys=0":
		return true, true
	case "pragma foreign_keys = on", "pragma foreign_keys=on", "pragma foreign_keys = 1", "pragma foreign_keys=1":
		return false, true
	default:
		return false, false
	}
}

func (s *session) beginWriteOp() error {
	if err := s.beginOp(); err != nil {
		return err
	}
	if s.readOnly {
		s.endOp()
		return fmt.Errorf("%w: libsql session is read-only", provider.ErrUnsupportedObject)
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

func (s *session) beginOp() error {
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return provider.ErrSessionClosed
	}
	s.opWG.Add(1)
	s.mu.RUnlock()
	return nil
}

func (s *session) endOp() {
	s.opWG.Done()
}

func (s *session) Identity(ctx context.Context) (provider.TargetIdentity, error) {
	if err := s.beginOp(); err != nil {
		return provider.TargetIdentity{}, err
	}
	defer s.endOp()
	s.mu.RLock()
	if s.cachedIdentity != nil {
		cp := *s.cachedIdentity
		s.mu.RUnlock()
		return cp, nil
	}
	s.mu.RUnlock()
	version := "libsql-hrana-v2"
	probed := false
	if res, err := s.transport.Execute(ctx, "SELECT sqlite_version()"); err == nil && res != nil && len(res.Rows) > 0 && len(res.Rows[0]) > 0 {
		if v, gErr := res.Rows[0][0].GoValue(); gErr == nil {
			if vs, ok := v.(string); ok && vs != "" {
				version = "libsql (sqlite " + vs + ")"
				probed = true
			}
		}
	}
	id := provider.TargetIdentity{
		Dialect:       "sqlite",
		Engine:        "libsql",
		EngineVersion: version,
		Transport:     string(s.dsn.Transport),
		DatabaseID:    s.dsn.Host + s.dsn.Path,
		Capabilities: provider.Capabilities{
			TransactionalDDL:        true,
			AutoCommitDDL:           false,
			InteractiveTx:           true,
			AtomicBatch:             true,
			LocalFile:               false,
			SupportsSchemas:         false,
			SupportsForeignKeys:     true,
			SupportsStandardIndexes: true,
			PersistentConnection:    s.dsn.Transport == TransportWS,
			SupportsVacuumInto:      false,
			SupportsLockFile:        false,
			SupportsForeignKeyOff:   true,
			SupportsConcurrentIdx:   false,
			ClusterGlobalObjects:    false,
		},
		Strategy: provider.StrategyProfile{
			Tx:       "interactive-hrana",
			Lock:     "remote-lease",
			Backup:   "external",
			Rebuild:  "12-step",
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
func (s *session) BackupProvider() provider.BackupProvider { return nil } // LIB-06: Turso PITR external
func (s *session) RevisionStore() provider.RevisionStore   { return s }
func (s *session) LockOwnerConnID() string                 { return s.ownerID }

func (s *session) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if s.closeCh != nil {
		close(s.closeCh)
	}
	tr := s.transport
	s.mu.Unlock()
	s.opWG.Wait()
	if tr != nil {
		return tr.Close(ctx)
	}
	return nil
}

// isInternalLibSQLTable filters Stratum/Atlas/libSQL internal tables from user schema inspection.
func isInternalLibSQLTable(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "atlas_schema_revisions" || lower == LockTableName || lower == "libsql_wasm_func_table" {
		return true
	}
	return strings.HasPrefix(lower, "sqlite_")
}

// Inspector implementation (LIB-02A..02D): fetches DDL from remote sqlite_schema
// and parses faithfully through SQLite's isolated in-memory sandbox inspector.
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
	if err := s.beginOp(); err != nil {
		return nil, err
	}
	defer s.endOp()
	if name == "" {
		name = "main"
	}
	// Order: tables first, then indexes, views, triggers so sandbox replay succeeds cleanly.
	res, err := s.transport.Execute(ctx, `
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
		return nil, fmt.Errorf("libsql: inspect sqlite_schema: %w", err)
	}

	var stmts []sqlite.LabeledStmt
	var virtualTables []schema.UnsupportedObject
	idx := 0
	if res == nil {
		return &schema.Schema{Name: name}, nil
	}
	// First pass: collect virtual table names so FTS5/FTS4/R-Tree shadow tables are filtered out.
	vtabNames := make(map[string]bool)
	for _, row := range res.Rows {
		if len(row) < 4 {
			continue
		}
		objTypeVal, _ := row[0].GoValue()
		objNameVal, _ := row[1].GoValue()
		sqlVal, _ := row[3].GoValue()
		objType, _ := objTypeVal.(string)
		objName, _ := objNameVal.(string)
		ddl, _ := sqlVal.(string)
		if strings.EqualFold(objType, "table") && isCreateVirtualTableSQL(ddl) {
			vtabNames[strings.ToLower(objName)] = true
		}
	}
	shadowNames := make(map[string]bool, len(vtabNames)*11)
	for vt := range vtabNames {
		for _, suf := range []string{"_data", "_idx", "_content", "_docsize", "_config", "_node", "_parent", "_rowid", "_stat", "_segdir", "_segments"} {
			shadowNames[vt+suf] = true
		}
	}
	isShadowTable := func(n string) bool {
		return len(shadowNames) > 0 && shadowNames[strings.ToLower(n)]
	}

	for _, row := range res.Rows {
		if len(row) < 4 {
			continue
		}
		objTypeVal, _ := row[0].GoValue()
		objNameVal, _ := row[1].GoValue()
		tblNameVal, _ := row[2].GoValue()
		sqlVal, _ := row[3].GoValue()

		objType, _ := objTypeVal.(string)
		objName, _ := objNameVal.(string)
		tblName, _ := tblNameVal.(string)
		ddl, _ := sqlVal.(string)
		if ddl == "" {
			continue
		}
		if !opts.IncludeSystem && (isInternalLibSQLTable(objName) || isInternalLibSQLTable(tblName) || isShadowTable(objName) || isShadowTable(tblName)) {
			continue
		}
		if strings.EqualFold(objType, "table") && vtabNames[strings.ToLower(objName)] {
			virtualTables = append(virtualTables, schema.UnsupportedObject{
				Kind:   "virtual_table",
				Name:   objName,
				Reason: "libSQL/SQLite virtual table is reported as unsupported for automatic diff",
			})
			continue
		}
		idx++
		stmts = append(stmts, sqlite.LabeledStmt{
			File:  "libsql:" + objName,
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
		return nil, fmt.Errorf("libsql: parse inspected schema: %w", err)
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
	if err := s.beginOp(); err != nil {
		return false, err
	}
	defer s.endOp()
	res, err := s.transport.Execute(ctx, `
		SELECT name FROM sqlite_schema
		WHERE name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		return false, err
	}
	for _, row := range res.Rows {
		if len(row) == 0 {
			continue
		}
		v, _ := row[0].GoValue()
		name, _ := v.(string)
		if !isInternalLibSQLTable(name) {
			return false, nil
		}
	}
	return true, nil
}

// Executor implementation (LIB-03): interactive remote transactions via Hrana stream
// + atomic batch helper ExecBatchAtomic.
func (s *session) BeginAtomic(ctx context.Context) (provider.TxHandle, error) {
	if err := s.beginWriteOp(); err != nil {
		return nil, err
	}
	defer s.endOp()
	s.mu.RLock()
	fkOff := s.foreignKeysOff
	s.mu.RUnlock()
	st, err := s.transport.OpenStream(ctx)
	if err != nil {
		return nil, fmt.Errorf("libsql: open tx stream: %w", err)
	}
	spName := fmt.Sprintf("__stratum_tx_%d", time.Now().UnixNano())
	initStmts := make([]Stmt, 0, 3)
	if fkOff {
		// Apply PRAGMA foreign_keys = OFF on the same Hrana stream before BEGIN IMMEDIATE
		// because HTTP Hrana v2 ExecNonTx runs on a separate ephemeral stream and SQLite
		// ignores PRAGMA foreign_keys changes inside an active transaction.
		initStmts = append(initStmts, Stmt{SQL: "PRAGMA foreign_keys = OFF"})
	}
	initStmts = append(initStmts,
		Stmt{SQL: "BEGIN IMMEDIATE"},
		Stmt{SQL: "SAVEPOINT " + spName},
	)
	if _, err := st.ExecuteBatch(ctx, initStmts); err != nil {
		_ = st.Close(ctx)
		return nil, fmt.Errorf("libsql: begin tx: %w", err)
	}
	return &libsqlTxHandle{sess: s, stream: st, spName: spName}, nil
}

func (s *session) ExecNonTx(ctx context.Context, sqlStmt string, args ...any) error {
	if err := s.beginWriteOp(); err != nil {
		return err
	}
	defer s.endOp()
	_, err := s.transport.Execute(ctx, sqlStmt, args...)
	if err != nil {
		return err
	}
	if off, ok := parseForeignKeysPragma(sqlStmt); ok {
		s.mu.Lock()
		s.foreignKeysOff = off
		s.mu.Unlock()
	}
	return nil
}

// ExecBatchAtomic executes multiple statements atomically in a single Hrana batch
// with chained {"type":"ok","step":i-1} conditions wrapped in BEGIN/COMMIT (LIB-03).
func (s *session) ExecBatchAtomic(ctx context.Context, sqlStmts []string) (*BatchResult, error) {
	if err := s.beginWriteOp(); err != nil {
		return nil, err
	}
	defer s.endOp()
	var nonEmpty []string
	for _, raw := range sqlStmts {
		if strings.TrimSpace(raw) != "" {
			nonEmpty = append(nonEmpty, raw)
		}
	}
	if len(nonEmpty) == 0 {
		return &BatchResult{}, nil
	}
	// Build [optional PRAGMA foreign_keys = OFF, BEGIN IMMEDIATE, stmt1..stmtN, COMMIT, conditional ROLLBACK].
	s.mu.RLock()
	fkOff := s.foreignKeysOff
	s.mu.RUnlock()
	steps := make([]BatchStep, 0, len(nonEmpty)+4)
	beginIdx := uint32(0)
	if fkOff {
		steps = append(steps, BatchStep{Stmt: Stmt{SQL: "PRAGMA foreign_keys = OFF", WantRows: boolPtr(false)}})
		p0 := uint32(0)
		beginIdx = uint32(len(steps))
		steps = append(steps, BatchStep{
			Condition: &BatchCond{Type: "ok", Step: &p0},
			Stmt:      Stmt{SQL: "BEGIN IMMEDIATE", WantRows: boolPtr(false)},
		})
	} else {
		steps = append(steps, BatchStep{Stmt: Stmt{SQL: "BEGIN IMMEDIATE", WantRows: boolPtr(false)}})
	}
	for _, raw := range nonEmpty {
		prev := uint32(len(steps) - 1)
		steps = append(steps, BatchStep{
			Condition: &BatchCond{Type: "ok", Step: &prev},
			Stmt:      Stmt{SQL: raw, WantRows: boolPtr(false)},
		})
	}
	lastStmtIdx := uint32(len(steps) - 1)
	commitIdx := uint32(len(steps))
	steps = append(steps, BatchStep{
		Condition: &BatchCond{Type: "ok", Step: &lastStmtIdx},
		Stmt:      Stmt{SQL: "COMMIT", WantRows: boolPtr(false)},
	})
	steps = append(steps, BatchStep{
		Condition: &BatchCond{
			Type: "and",
			Conds: []BatchCond{
				{Type: "ok", Step: &beginIdx},
				{Type: "not", Cond: &BatchCond{Type: "ok", Step: &commitIdx}},
			},
		},
		Stmt: Stmt{SQL: "ROLLBACK", WantRows: boolPtr(false)},
	})

	b := Batch{Steps: steps}
	if hc, ok := s.transport.(*HTTPClient); ok {
		resp, err := hc.pipeline(ctx, "", PipelineReq{
			Requests: []StreamRequest{
				{Type: "batch", Batch: &b},
				{Type: "close"},
			},
		})
		if err != nil {
			if !errors.Is(err, provider.ErrDefiniteDBReject) {
				return nil, fmt.Errorf("%w: %v", provider.ErrAmbiguousStep, err)
			}
			return nil, err
		}
		if len(resp.Results) == 0 {
			return nil, fmt.Errorf("libsql: empty batch pipeline response")
		}
		r := resp.Results[0]
		if r.Type == "error" || r.Error != nil {
			return nil, hc.redactErr(fmt.Errorf("%w: %s", provider.ErrDefiniteDBReject, hranaErrMsg(r.Error)))
		}
		if r.Response == nil || r.Response.Batch == nil {
			return &BatchResult{}, nil
		}
		for i, se := range r.Response.Batch.StepErrors {
			if se != nil {
				return r.Response.Batch, hc.redactErr(fmt.Errorf("%w: batch step %d: %s", provider.ErrDefiniteDBReject, i, se.Error()))
			}
		}
		return r.Response.Batch, nil
	}
	if ws, ok := s.transport.(*WSClient); ok {
		return ws.ExecuteRawBatch(ctx, b)
	}
	// Fallback for custom hranaTransport implementations.
	stmts := make([]Stmt, 0, len(steps))
	for _, st := range steps[:len(steps)-1] {
		stmts = append(stmts, st.Stmt)
	}
	return s.transport.ExecuteBatch(ctx, stmts)
}

func (s *session) ExecuteTypedOp(ctx context.Context, tx provider.TxHandle, op plan.TypedOperation, state *provider.RuntimeState) error {
	switch op.Kind {
	case plan.OpVerifyFKDelta:
		if err := s.beginOp(); err != nil {
			return err
		}
		defer s.endOp()
		var res *StmtResult
		var err error
		if ltx, ok := tx.(*libsqlTxHandle); ok && ltx.stream != nil {
			res, err = ltx.stream.Execute(ctx, "PRAGMA foreign_key_check")
		} else {
			res, err = s.transport.Execute(ctx, "PRAGMA foreign_key_check")
		}
		if err != nil {
			return fmt.Errorf("libsql: foreign_key_check: %w", err)
		}
		if res != nil && len(res.Rows) > 0 {
			return fmt.Errorf("libsql: foreign_key_check failed (%d violations)", len(res.Rows))
		}
		return nil
	case plan.OpCaptureSetting:
		if err := s.beginOp(); err != nil {
			return err
		}
		defer s.endOp()
		if state == nil {
			return nil
		}
		if state.CapturedSettings == nil {
			state.CapturedSettings = make(map[string]string)
		}
		if strings.EqualFold(op.Target, "foreign_keys") {
			res, err := s.execTypedQuery(ctx, tx, "PRAGMA foreign_keys")
			if err != nil {
				return err
			}
			val := "1"
			if res != nil && len(res.Rows) > 0 && len(res.Rows[0]) > 0 {
				if v, gErr := res.Rows[0][0].GoValue(); gErr == nil {
					val = fmt.Sprint(v)
				}
			}
			state.CapturedSettings["foreign_keys"] = val
		}
		return nil
	case plan.OpRestoreSetting:
		if state == nil || state.CapturedSettings == nil {
			return provider.ErrSettingNotCaptured
		}
		if strings.EqualFold(op.Target, "foreign_keys") {
			v, ok := state.CapturedSettings["foreign_keys"]
			if !ok {
				return provider.ErrSettingNotCaptured
			}
			stmt := "PRAGMA foreign_keys = OFF"
			off := true
			if v == "1" {
				stmt = "PRAGMA foreign_keys = ON"
				off = false
			}
			_ = off
			if tx != nil {
				return fmt.Errorf("%w: PRAGMA foreign_keys cannot be toggled inside an active SQLite/libSQL transaction", provider.ErrDefiniteDBReject)
			}
			return s.ExecNonTx(ctx, stmt)
		}
		return nil
	case plan.OpPreserveSequence:
		return s.execPreserveSequence(ctx, tx, op, state)
	case plan.OpVerifyRebuildExpected:
		return s.execVerifyRebuildExpected(ctx, tx, op)
	default:
		return fmt.Errorf("%w: unsupported typed operation %q on libSQL", provider.ErrUnsupportedObject, op.Kind)
	}
}

func (s *session) DiscardMigrationConn() error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if ws, ok := s.transport.(*WSClient); ok {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return ws.Close(closeCtx)
	}
	return nil
}

type libsqlTxHandle struct {
	mu     sync.Mutex
	sess   *session
	stream hranaStream
	spName string
	done   bool
}

type hranaExecCloser interface {
	ExecuteAndClose(ctx context.Context, sqlStmt string, args ...any) (*StmtResult, error)
}

func (t *libsqlTxHandle) beginSessOp() error {
	if t.sess == nil {
		return nil
	}
	return t.sess.beginOp()
}

func (t *libsqlTxHandle) endSessOp() {
	if t.sess != nil {
		t.sess.endOp()
	}
}

func (t *libsqlTxHandle) Exec(ctx context.Context, sqlStmt string, args ...any) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || t.stream == nil {
		return provider.ErrSessionClosed
	}
	if err := t.beginSessOp(); err != nil {
		return err
	}
	defer t.endSessOp()
	_, err := t.stream.Execute(ctx, sqlStmt, args...)
	return err
}

func (t *libsqlTxHandle) QueryRow(ctx context.Context, sqlStmt string, args ...any) provider.RowScanner {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || t.stream == nil {
		return &hranaRowScanner{err: provider.ErrSessionClosed}
	}
	if err := t.beginSessOp(); err != nil {
		return &hranaRowScanner{err: err}
	}
	defer t.endSessOp()
	res, err := t.stream.Execute(ctx, sqlStmt, args...)
	if err != nil {
		return &hranaRowScanner{err: err}
	}
	if res == nil || len(res.Rows) == 0 {
		return &hranaRowScanner{err: sql.ErrNoRows}
	}
	return &hranaRowScanner{row: res.Rows[0]}
}

func (t *libsqlTxHandle) Commit(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || t.stream == nil {
		return provider.ErrSessionClosed
	}
	if err := t.beginSessOp(); err != nil {
		return err
	}
	defer t.endSessOp()
	t.done = true
	st := t.stream
	t.stream = nil
	if ec, ok := st.(hranaExecCloser); ok {
		_, err := ec.ExecuteAndClose(ctx, "COMMIT")
		return err
	}
	_, err := st.Execute(ctx, "COMMIT")
	closeErr := st.Close(ctx)
	if err != nil {
		return err
	}
	return closeErr
}

func (t *libsqlTxHandle) Rollback(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || t.stream == nil {
		return nil
	}
	if err := t.beginSessOp(); err != nil {
		t.done = true
		t.stream = nil
		return nil
	}
	defer t.endSessOp()
	t.done = true
	st := t.stream
	t.stream = nil
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if ec, ok := st.(hranaExecCloser); ok {
		_, rbErr := ec.ExecuteAndClose(rbCtx, "ROLLBACK")
		return rbErr
	}
	_, rbErr := st.Execute(rbCtx, "ROLLBACK")
	closeErr := st.Close(rbCtx)
	if rbErr != nil {
		return rbErr
	}
	return closeErr
}

func (t *libsqlTxHandle) VerifySameTx(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done || t.stream == nil || t.spName == "" {
		return fmt.Errorf("%w: libsql transaction is already closed", provider.ErrAmbiguousStep)
	}
	if err := t.beginSessOp(); err != nil {
		return err
	}
	defer t.endSessOp()
	if _, err := t.stream.ExecuteBatch(ctx, []Stmt{
		{SQL: "RELEASE SAVEPOINT " + t.spName},
		{SQL: "SAVEPOINT " + t.spName},
	}); err != nil {
		return fmt.Errorf("%w: libsql transaction identity lost: %v", provider.ErrAmbiguousStep, err)
	}
	return nil
}

type hranaRowScanner struct {
	row []Value
	err error
}

func (r *hranaRowScanner) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.row) {
		return fmt.Errorf("libsql: scan expected %d columns, got %d", len(dest), len(r.row))
	}
	for i, d := range dest {
		val, err := r.row[i].GoValue()
		if err != nil {
			return err
		}
		if err := assignScanValue(d, val); err != nil {
			return err
		}
	}
	return nil
}

func assignScanValue(dest any, val any) error {
	switch d := dest.(type) {
	case *string:
		if val == nil {
			*d = ""
		} else {
			*d = fmt.Sprint(val)
		}
	case *int:
		*d = int(asInt64(val))
	case *int64:
		*d = asInt64(val)
	case *float64:
		if f, ok := val.(float64); ok {
			*d = f
		}
	case *[]byte:
		if b, ok := val.([]byte); ok {
			*d = b
		} else if s, ok := val.(string); ok {
			*d = []byte(s)
		}
	case *any:
		*d = val
	default:
		return fmt.Errorf("libsql: unsupported scan destination %T", dest)
	}
	return nil
}

func isCreateVirtualTableSQL(ddl string) bool {
	toks, err := sqlcheck.Tokenize("sqlite", ddl)
	if err != nil {
		return false
	}
	var words []string
	for _, tk := range toks {
		if tk.Kind == sqlcheck.TokWord {
			words = append(words, strings.ToUpper(tk.Val))
			if len(words) >= 4 {
				break
			}
		}
	}
	if len(words) >= 3 && words[0] == "CREATE" && words[1] == "VIRTUAL" && words[2] == "TABLE" {
		return true
	}
	if len(words) >= 4 && words[0] == "CREATE" && (words[1] == "TEMP" || words[1] == "TEMPORARY") && words[2] == "VIRTUAL" && words[3] == "TABLE" {
		return true
	}
	return false
}
