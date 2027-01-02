// Package postgres implements the PostgreSQL (15..19) provider using pgx/v5 (zero CGO):
// open (MigrationConn + AuxConn honoring OpenOptions, rejecting unsupported options),
// detect capabilities (including ClusterID), single-query pg_catalog inspection across
// all non-system schemas with format_type, attgenerated, attidentity, full IsEmptyForDev,
// safe sqlcheck-validated DDL plans, timeout-aware advisory lock, and Atlas-parity RevisionStore.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

// Provider implements provider.Provider for PostgreSQL 15-19.
type Provider struct {
	ConcurrentIndex bool
}

func New() *Provider { return &Provider{} }

// NewWithConcurrentIndex returns a PostgreSQL provider configured to emit
// CREATE/DROP INDEX CONCURRENTLY in TxModeNone groups (PG-05).
func NewWithConcurrentIndex(concurrent bool) *Provider {
	return &Provider{ConcurrentIndex: concurrent}
}

func (p *Provider) Name() string                  { return "postgres" }
func (p *Provider) Dialect() string               { return "postgres" }
func (p *Provider) DiffHooks() provider.DiffHooks { return hooks{} }
func (p *Provider) PlanRenderer() provider.PlanRenderer {
	return renderer{concurrentIndex: p.ConcurrentIndex}
}

func parsePGMajorVersion(ver string) int {
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return 0
	}
	var digits strings.Builder
	for i := 0; i < len(ver); i++ {
		if ver[i] >= '0' && ver[i] <= '9' {
			digits.WriteByte(ver[i])
		} else {
			break
		}
	}
	if digits.Len() == 0 {
		return 0
	}
	n := 0
	for i := 0; i < digits.Len(); i++ {
		n = n*10 + int(digits.String()[i]-'0')
	}
	return n
}

func checkPGColumnVersionSupport(pgMajor int, c *schema.Column) error {
	if pgMajor <= 0 || c == nil {
		return nil
	}
	if c.Generated != nil {
		gt := strings.ToUpper(strings.TrimSpace(c.Generated.Type))
		if gt == "" || gt == "VIRTUAL" {
			if pgMajor < 18 {
				return fmt.Errorf("%w: column %q GENERATED VIRTUAL requires PostgreSQL 18+ (target is %d)", provider.ErrUnsupportedObject, c.Name, pgMajor)
			}
		}
	}
	if nn, err := colNotNullConstraintName(c); err == nil && nn != "" && pgMajor < 18 {
		return fmt.Errorf("%w: column %q named NOT NULL constraint %q requires PostgreSQL 18+ (target is %d)", provider.ErrUnsupportedObject, c.Name, nn, pgMajor)
	}
	return nil
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (p *Provider) Open(ctx context.Context, dsn string, opts provider.OpenOptions) (provider.Session, error) {
	// A13: fail closed on unsupported OpenOptions.
	if opts.AllowAttach {
		return nil, fmt.Errorf("postgres: AllowAttach is SQLite-only and unsupported on PostgreSQL")
	}
	if opts.RevisionStepsMode != "" && opts.RevisionStepsMode != "sidecar" {
		return nil, fmt.Errorf("postgres: unsupported RevisionStepsMode %q in G1.2 (only \"sidecar\" implemented)", opts.RevisionStepsMode)
	}

	cfg1, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse dsn: %w", err)
	}
	if cfg1.RuntimeParams == nil {
		cfg1.RuntimeParams = make(map[string]string)
	}
	if opts.ReadOnly {
		cfg1.RuntimeParams["default_transaction_read_only"] = "on"
	}
	if opts.StatementTimeout > 0 {
		cfg1.RuntimeParams["statement_timeout"] = strconv.FormatInt(opts.StatementTimeout.Milliseconds(), 10)
	}
	if opts.LockTimeout > 0 {
		cfg1.RuntimeParams["lock_timeout"] = strconv.FormatInt(opts.LockTimeout.Milliseconds(), 10)
	}
	cfg2 := cfg1.Copy()

	// Connect migration-conn and aux-conn in parallel (halving connection handshake latency).
	var migConn, auxConn *pgx.Conn
	var migErr, auxErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		migConn, migErr = pgx.ConnectConfig(ctx, cfg1)
	}()
	go func() {
		defer wg.Done()
		auxConn, auxErr = pgx.ConnectConfig(ctx, cfg2)
	}()
	wg.Wait()
	if migErr != nil {
		if auxConn != nil {
			_ = auxConn.Close(context.Background())
		}
		return nil, fmt.Errorf("postgres: connect migration-conn: %w", migErr)
	}
	if auxErr != nil {
		_ = migConn.Close(context.Background())
		return nil, fmt.Errorf("postgres: connect aux-conn: %w", auxErr)
	}
	verStr, err := pgServerVersionFromConn(ctx, auxConn)
	if err != nil {
		_ = migConn.Close(context.Background())
		_ = auxConn.Close(context.Background())
		return nil, fmt.Errorf("postgres: query server_version: %w", err)
	}
	revSchema := resolvePGRevisionsSchema(dsn, opts.RevisionsSchema)
	return &session{
		readOnly:         opts.ReadOnly,
		revSchema:        revSchema,
		serverMajor:      parsePGMajorVersion(verStr),
		statementTimeout: opts.StatementTimeout,
		migConn:          migConn,
		auxConn:          auxConn,
	}, nil
}

var pgTypeAliases = map[string]string{
	"int":         "integer",
	"int4":        "integer",
	"int8":        "bigint",
	"int2":        "smallint",
	"bool":        "boolean",
	"varchar":     "character varying",
	"char":        "character",
	"float4":      "real",
	"float8":      "double precision",
	"decimal":     "numeric",
	"timestamptz": "timestamp with time zone",
	"timetz":      "time with time zone",
	"serial4":     "integer",
	"serial":      "integer",
	"serial8":     "bigint",
	"bigserial":   "bigint",
	"serial2":     "smallint",
	"smallserial": "smallint",
}

type hooks struct{}

func (hooks) NormalizeType(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	var stackBuf [64]byte
	var buf []byte
	if len(s) <= len(stackBuf) {
		buf = stackBuf[:0]
	} else {
		buf = make([]byte, 0, len(s))
	}
	inQuote := false
	prevSpace := false
	parenIdx := -1
	changed := len(s) != len(raw)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			inQuote = !inQuote
			prevSpace = false
			buf = append(buf, c)
			continue
		}
		if inQuote {
			buf = append(buf, c)
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' {
			if !prevSpace && len(buf) > 0 {
				buf = append(buf, ' ')
				prevSpace = true
				if c != ' ' {
					changed = true
				}
			} else {
				changed = true
			}
			continue
		}
		prevSpace = false
		if c == '(' && parenIdx < 0 {
			parenIdx = len(buf)
		}
		if c >= 'A' && c <= 'Z' {
			buf = append(buf, c+('a'-'A'))
			changed = true
		} else {
			buf = append(buf, c)
		}
	}
	for len(buf) > 0 && buf[len(buf)-1] == ' ' {
		buf = buf[:len(buf)-1]
		changed = true
	}
	// Preserve trailing array brackets []
	arrCount := 0
	for len(buf) >= 2 && buf[len(buf)-2] == '[' && buf[len(buf)-1] == ']' {
		arrCount++
		buf = buf[:len(buf)-2]
		for len(buf) > 0 && buf[len(buf)-1] == ' ' {
			buf = buf[:len(buf)-1]
		}
	}
	arrSuffix := ""
	switch arrCount {
	case 0:
	case 1:
		arrSuffix = "[]"
	case 2:
		arrSuffix = "[][]"
	default:
		arrSuffix = strings.Repeat("[]", arrCount)
	}
	// Preserve typmod (...) — only match '(' outside double-quoted identifiers
	baseBytes := buf
	var typmodBytes []byte
	if parenIdx > 0 && parenIdx < len(buf) {
		baseEnd := parenIdx
		for baseEnd > 0 && buf[baseEnd-1] == ' ' {
			baseEnd--
		}
		baseBytes = buf[:baseEnd]
		tmStart := parenIdx
		for tmStart < len(buf) && buf[tmStart] == ' ' {
			tmStart++
		}
		typmodBytes = buf[tmStart:]
	}
	if canon, ok := pgTypeAliases[string(baseBytes)]; ok {
		if len(typmodBytes) == 0 && arrCount == 0 {
			return canon, nil
		}
		if len(typmodBytes) > 0 {
			if strings.HasSuffix(canon, " with time zone") {
				prefix := canon[:len(canon)-len(" with time zone")]
				return prefix + string(typmodBytes) + " with time zone" + arrSuffix, nil
			}
			if strings.HasSuffix(canon, " without time zone") {
				prefix := canon[:len(canon)-len(" without time zone")]
				return prefix + string(typmodBytes) + " without time zone" + arrSuffix, nil
			}
			return canon + string(typmodBytes) + arrSuffix, nil
		}
		return canon + arrSuffix, nil
	}
	if len(typmodBytes) == 0 && arrCount == 0 {
		if !changed {
			return s, nil
		}
		return string(baseBytes), nil
	}
	if len(typmodBytes) > 0 {
		base := string(baseBytes)
		if strings.HasSuffix(base, " with time zone") {
			prefix := base[:len(base)-len(" with time zone")]
			return prefix + string(typmodBytes) + " with time zone" + arrSuffix, nil
		}
		if strings.HasSuffix(base, " without time zone") {
			prefix := base[:len(base)-len(" without time zone")]
			return prefix + string(typmodBytes) + " without time zone" + arrSuffix, nil
		}
		return base + string(typmodBytes) + arrSuffix, nil
	}
	return string(baseBytes) + arrSuffix, nil
}
func (hooks) NormalizeDefault(expr string) (string, error) { return strings.TrimSpace(expr), nil }
func (hooks) NeedsTableRebuild(_, _ *schema.Table, _ plan.Capabilities) (bool, string) {
	return false, ""
}

type renderer struct {
	concurrentIndex bool
}

func (r renderer) RenderGroups(ctx context.Context, req plan.PlanRequest) ([]plan.PlanGroup, error) {
	return renderGroupsExpanded(ctx, req, r.concurrentIndex)
}

func buildCreateTableSQL(sc string, t *schema.Table) (string, error) {
	if strings.ContainsRune(sc, 0) || strings.ContainsRune(t.Name, 0) {
		return "", fmt.Errorf("%w: identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	// Fail closed on unmodeled table attributes (RLS is rendered as follow-up statements).
	if t.Comment != "" || len(t.Extensions) > 0 {
		return "", fmt.Errorf("%w: CREATE TABLE %s.%s has unsupported table attributes in postgres renderer", provider.ErrUnsupportedObject, sc, t.Name)
	}

	parts := make([]string, 0, len(t.Columns)+1+len(t.ForeignKeys)+len(t.Checks))
	for _, c := range t.Columns {
		def, err := formatColDef(c)
		if err != nil {
			return "", err
		}
		parts = append(parts, def)
	}
	if t.PrimaryKey != nil && len(t.PrimaryKey.Columns) > 0 {
		quoted := make([]string, len(t.PrimaryKey.Columns))
		for i, col := range t.PrimaryKey.Columns {
			quoted[i] = quoteIdent(col)
		}
		if t.PrimaryKey.Name != "" {
			parts = append(parts, fmt.Sprintf("CONSTRAINT %s PRIMARY KEY (%s)", quoteIdent(t.PrimaryKey.Name), strings.Join(quoted, ", ")))
		} else {
			parts = append(parts, fmt.Sprintf("PRIMARY KEY (%s)", strings.Join(quoted, ", ")))
		}
	}
	for _, fk := range t.ForeignKeys {
		fkClause, err := formatFKConstraint(sc, fk)
		if err != nil {
			return "", err
		}
		parts = append(parts, fkClause)
	}
	for _, chk := range t.Checks {
		chkClause, err := formatCheckConstraint(chk)
		if err != nil {
			return "", err
		}
		parts = append(parts, chkClause)
	}
	partClause, err := formatPartitionClause(t.Partition)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`CREATE TABLE %s.%s (%s)%s;`, quoteIdent(sc), quoteIdent(t.Name), strings.Join(parts, ", "), partClause), nil
}

func formatColDef(c *schema.Column) (string, error) {
	if strings.ContainsRune(c.Name, 0) {
		return "", fmt.Errorf("%w: column identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	// A5: fail closed on unsupported column metadata.
	if c.Collation != "" {
		return "", fmt.Errorf("%w: column %q COLLATE not supported in G1.2 renderer", provider.ErrUnsupportedObject, c.Name)
	}
	if c.Identity != nil {
		return "", fmt.Errorf("%w: column %q IDENTITY not supported in G1.2 renderer", provider.ErrUnsupportedObject, c.Name)
	}
	if c.Comment != "" {
		return "", fmt.Errorf("%w: column %q comment not supported in postgres renderer", provider.ErrUnsupportedObject, c.Name)
	}
	nnName, err := colNotNullConstraintName(c)
	if err != nil {
		return "", err
	}
	if c.Generated != nil && c.Default != "" {
		return "", fmt.Errorf("column %q: cannot specify both DEFAULT and GENERATED", c.Name)
	}

	// G1.3 Item 4: strict PostgreSQL type allowlist and DEFAULT validation.
	if err := sqlcheck.ValidateTypeForDialect("postgres", c.Type); err != nil {
		return "", fmt.Errorf("column %q: %w", c.Name, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, `%s %s`, quoteIdent(c.Name), strings.TrimSpace(c.Type))
	if c.Generated != nil {
		genClause, err := formatGeneratedClause(c.Name, c.Generated)
		if err != nil {
			return "", err
		}
		b.WriteString(genClause)
	}
	if !c.Null {
		if nnName != "" {
			fmt.Fprintf(&b, " CONSTRAINT %s NOT NULL", quoteIdent(nnName))
		} else {
			b.WriteString(" NOT NULL")
		}
	}
	if c.Default != "" {
		rendDef, err := sqlcheck.ValidateDefault("postgres", c.Default)
		if err != nil {
			return "", fmt.Errorf("column %q: %w", c.Name, err)
		}
		fmt.Fprintf(&b, " DEFAULT %s", rendDef)
	}
	return b.String(), nil
}

// colNotNullConstraintName extracts the PG 18+ named NOT NULL constraint from c.Extensions["pg_not_null_name"].
// Any other unknown key in c.Extensions fails closed with ErrUnsupportedObject.
func colNotNullConstraintName(c *schema.Column) (string, error) {
	if len(c.Extensions) == 0 {
		return "", nil
	}
	var nnName string
	for k, v := range c.Extensions {
		if k != "pg_not_null_name" {
			return "", fmt.Errorf("%w: column %q extension %q not supported in postgres renderer", provider.ErrUnsupportedObject, c.Name, k)
		}
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return "", fmt.Errorf("column %q: pg_not_null_name must be a non-empty string", c.Name)
		}
		if err := validateNoNul("not null constraint", s); err != nil {
			return "", err
		}
		nnName = strings.TrimSpace(s)
	}
	if nnName != "" && c.Null {
		return "", fmt.Errorf("column %q: pg_not_null_name %q cannot be set on nullable column", c.Name, nnName)
	}
	return nnName, nil
}

func formatGeneratedClause(colName string, g *schema.GeneratedSpec) (string, error) {
	expr := strings.TrimSpace(g.Expr)
	if expr == "" {
		return "", fmt.Errorf("column %q: GENERATED expression must not be empty", colName)
	}
	if err := validateNoNul("generated expr", expr); err != nil {
		return "", err
	}
	if err := sqlcheck.ValidateExpr("GENERATED", expr); err != nil {
		return "", fmt.Errorf("column %q generated expr: %w", colName, err)
	}
	gt := strings.ToUpper(strings.TrimSpace(g.Type))
	if gt == "" {
		gt = "VIRTUAL"
	}
	switch gt {
	case "VIRTUAL", "STORED":
	default:
		return "", fmt.Errorf("%w: column %q unsupported GENERATED type %q (allowed: VIRTUAL, STORED)", provider.ErrUnsupportedObject, colName, g.Type)
	}
	return fmt.Sprintf(" GENERATED ALWAYS AS (%s) %s", expr, gt), nil
}

// resolvePGRevisionsSchema follows Atlas CE default schema rules (Parte A5):
//  1. Explicit OpenOptions.RevisionsSchema if set.
//  2. First schema in URL search_path query parameter if the URL fixes a schema.
//  3. Default "atlas_schema_revisions" schema otherwise.
func resolvePGRevisionsSchema(dsn, override string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if u, err := url.Parse(dsn); err == nil {
		if sp := strings.TrimSpace(u.Query().Get("search_path")); sp != "" {
			first := strings.TrimSpace(strings.Split(sp, ",")[0])
			first = strings.Trim(first, `"`)
			if first != "" && first != "$user" {
				return first
			}
		}
	}
	return "atlas_schema_revisions"
}

type session struct {
	readOnly         bool
	revSchema        string
	serverMajor      int
	statementTimeout time.Duration
	mu               sync.RWMutex
	auxMu            sync.Mutex
	migMu            sync.Mutex
	closed           bool
	migConn          *pgx.Conn
	auxConn          *pgx.Conn
	cachedIdentity   *plan.TargetIdentity
}

func (s *session) revTableSQL() string {
	sc := s.revSchema
	if sc == "" {
		sc = "atlas_schema_revisions"
	}
	return quoteIdent(sc) + "." + quoteIdent("atlas_schema_revisions")
}

func (s *session) Identity(ctx context.Context) (plan.TargetIdentity, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.auxMu.Lock()
	defer s.auxMu.Unlock()
	if s.closed || s.auxConn == nil {
		return plan.TargetIdentity{}, provider.ErrSessionClosed
	}
	if s.cachedIdentity != nil {
		return cloneTargetIdentity(*s.cachedIdentity), nil
	}

	var ver, dbOID, searchPath, pwEnc, clusterID string
	if err := s.auxConn.QueryRow(ctx,
		`SELECT current_setting('server_version'),
		        (SELECT oid::text FROM pg_database WHERE datname = current_database()),
		        current_setting('search_path'),
		        current_setting('password_encryption')`,
	).Scan(&ver, &dbOID, &searchPath, &pwEnc); err != nil {
		return plan.TargetIdentity{}, fmt.Errorf("postgres: query server identity: %w", err)
	}
	meta := map[string]string{
		"search_path":         searchPath,
		"password_encryption": pwEnc,
	}
	maj := parsePGMajorVersion(ver)
	if maj >= 18 {
		meta["scram_passthrough_supported"] = "true"
		meta["not_enforced_supported"] = "true"
	}
	if maj >= 19 {
		meta["repack_concurrently_supported"] = "true"
	}
	if err := s.auxConn.QueryRow(ctx, "SELECT system_identifier::text FROM pg_control_system()").Scan(&clusterID); err != nil {
		meta["cluster_id_status"] = "unavailable:" + err.Error()
	}

	dbID := "pg:unverified-cluster:oid:" + dbOID
	if clusterID != "" {
		dbID = "pg:" + clusterID + ":oid:" + dbOID
	}

	id := plan.TargetIdentity{
		Dialect:       "postgres",
		Engine:        "postgres",
		EngineVersion: ver,
		Transport:     "tcp",
		ClusterID:     clusterID,
		DatabaseID:    dbID,
		Capabilities: plan.Capabilities{
			TransactionalDDL:        true,
			AutoCommitDDL:           false,
			InteractiveTx:           true,
			AtomicBatch:             false,
			LocalFile:               false,
			SupportsSchemas:         true,
			SupportsForeignKeys:     true,
			SupportsStandardIndexes: true,
			PersistentConnection:    true,
			SupportsVacuumInto:      false,
			SupportsLockFile:        false,
			SupportsForeignKeyOff:   false,
			SupportsConcurrentIdx:   true,
			ClusterGlobalObjects:    true,
		},
		Strategy: plan.StrategyProfile{
			Tx:       "interactive-tx",
			Lock:     "pg-advisory",
			Backup:   "external",
			Rebuild:  "native-alter",
			Recovery: "pg-reconcile-and-drop-invalid",
		},
		Metadata: meta,
	}
	if clusterID != "" {
		s.cachedIdentity = &id
	}
	return cloneTargetIdentity(id), nil
}

func cloneTargetIdentity(in plan.TargetIdentity) plan.TargetIdentity {
	if in.Metadata != nil {
		m := make(map[string]string, len(in.Metadata))
		for k, v := range in.Metadata {
			m[k] = v
		}
		in.Metadata = m
	}
	return in
}

func (s *session) Inspector() provider.Inspector           { return s }
func (s *session) Executor() provider.Executor             { return s }
func (s *session) Locker() provider.Locker                 { return s }
func (s *session) BackupProvider() provider.BackupProvider { return nil }
func (s *session) RevisionStore() provider.RevisionStore   { return s }
func (s *session) LockOwnerConnID() string                 { return "aux-conn" }

func (s *session) Close(ctx context.Context) error {
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.auxMu.Lock()
	defer s.auxMu.Unlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	s.closed = true
	var firstErr error
	if s.migConn != nil {
		if err := s.migConn.Close(cleanCtx); err != nil && firstErr == nil {
			firstErr = err
		}
		s.migConn = nil
	}
	if s.auxConn != nil {
		if err := s.auxConn.Close(cleanCtx); err != nil && firstErr == nil {
			firstErr = err
		}
		s.auxConn = nil
	}
	return firstErr
}

// InspectRealm reads ALL requested schemas (or ALL non-system schemas when unspecified — A3).
func (s *session) InspectRealm(ctx context.Context, opts provider.InspectOptions) (*schema.Realm, error) {
	schemas := opts.Schemas
	if len(schemas) == 0 {
		s.mu.RLock()
		s.auxMu.Lock()
		if s.closed || s.auxConn == nil {
			s.auxMu.Unlock()
			s.mu.RUnlock()
			return nil, provider.ErrSessionClosed
		}
		excludeRev := s.revSchema
		if excludeRev == "" || excludeRev == "public" {
			excludeRev = "atlas_schema_revisions"
		}
		rows, err := s.auxConn.Query(ctx, `
			SELECT nspname FROM pg_catalog.pg_namespace
			WHERE nspname NOT IN ('pg_catalog', 'information_schema', 'atlas_schema_revisions', $1)
			  AND nspname NOT LIKE 'pg_toast%'
			  AND nspname NOT LIKE 'pg_temp%'
			ORDER BY nspname`, excludeRev)
		if err != nil {
			s.auxMu.Unlock()
			s.mu.RUnlock()
			return nil, fmt.Errorf("postgres: list schemas: %w", err)
		}
		for rows.Next() {
			var ns string
			if err := rows.Scan(&ns); err != nil {
				rows.Close()
				s.auxMu.Unlock()
				s.mu.RUnlock()
				return nil, err
			}
			schemas = append(schemas, ns)
		}
		rows.Close()
		rowErr := rows.Err()
		s.auxMu.Unlock()
		s.mu.RUnlock()
		if rowErr != nil {
			return nil, rowErr
		}
	}

	realm := &schema.Realm{}
	for _, sname := range schemas {
		sc, err := s.InspectSchema(ctx, sname, opts)
		if err != nil {
			return nil, err
		}
		realm.Schemas = append(realm.Schemas, sc)
		realm.UnsupportedObjects = append(realm.UnsupportedObjects, sc.UnsupportedObjects...)
	}
	return realm, nil
}

// InspectSchema uses an allowlist over pg_catalog (G1.3 Item 3):
// reads PrimaryKey into the model and accepts a table ONLY if every unmodeled property in
// pg_class, pg_attribute, pg_constraint (all contype), pg_index, pg_inherits, pg_rewrite,
// pg_policy, pg_trigger, pg_description, and ACLs is at its exact default value.
// Any unknown or future-version catalog value (including PG 18/19 attgenerated='v') is
// reported as UnsupportedObject rather than silently accepted or misread as DEFAULT.
func (s *session) InspectSchema(ctx context.Context, name string, _ provider.InspectOptions) (*schema.Schema, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.auxMu.Lock()
	defer s.auxMu.Unlock()
	if s.closed || s.auxConn == nil {
		return nil, provider.ErrSessionClosed
	}

	// 1. Read ordinary and partitioned tables + full pg_class & pg_attribute allowlist fields.
	rows, err := s.auxConn.Query(ctx, `
		SELECT
			c.relname,
			c.relkind::text,
			c.relpersistence::text,
			c.relispartition,
			c.relhassubclass,
			c.relrowsecurity,
			c.relforcerowsecurity,
			c.relhasrules,
			c.reloptions IS NOT NULL,
			c.relacl IS NOT NULL,
			c.reloftype != 0,
			c.relreplident::text,
			c.reltablespace != 0,
			c.relpartbound IS NOT NULL,
			COALESCE(am.amname, ''),
			a.attname,
			CASE
				WHEN t.typtype = 'e' THEN pg_catalog.quote_ident(tn.nspname) || '.' || pg_catalog.quote_ident(t.typname)
				WHEN t.typtype = 'b' AND t.typcategory = 'A' AND elem.typtype = 'e' THEN pg_catalog.quote_ident(en.nspname) || '.' || pg_catalog.quote_ident(elem.typname) || '[]'
				ELSE format_type(a.atttypid, a.atttypmod)
			END,
			NOT a.attnotnull,
			pg_get_expr(ad.adbin, ad.adrelid),
			a.attgenerated::text,
			a.attidentity::text,
			(a.attcollation IS NOT NULL AND a.attcollation != 0 AND a.attcollation != COALESCE(t.typcollation, 0)),
			(a.attacl IS NOT NULL),
			EXISTS (SELECT 1 FROM unnest(COALESCE(a.attoptions, ARRAY[]::text[])) opt WHERE opt NOT LIKE 'pg_attver=%'),
			(a.attfdwoptions IS NOT NULL),
			COALESCE(a.attcompression::text, ''),
			(a.attstorage IS NOT NULL AND t.typstorage IS NOT NULL AND a.attstorage != t.typstorage)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_catalog.pg_am am ON am.oid = c.relam
		LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		LEFT JOIN pg_catalog.pg_type t ON t.oid = a.atttypid
		LEFT JOIN pg_catalog.pg_namespace tn ON tn.oid = t.typnamespace
		LEFT JOIN pg_catalog.pg_type elem ON elem.oid = t.typelem AND t.typelem != 0
		LEFT JOIN pg_catalog.pg_namespace en ON en.oid = elem.typnamespace
		LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = c.oid AND ad.adnum = a.attnum
		WHERE n.nspname = $1
		  AND c.relkind IN ('r', 'p')
		  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
		ORDER BY c.relname, a.attnum`, name, s.revSchema)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect schema %q: %w", name, err)
	}
	defer rows.Close()

	sc := &schema.Schema{Name: name}
	tblMap := make(map[string]*schema.Table)
	seenTblClass := make(map[string]bool)

	addUnsup := func(kind, objName, reason string) {
		sc.UnsupportedObjects = append(sc.UnsupportedObjects, schema.UnsupportedObject{
			Kind:   kind,
			Schema: name,
			Name:   objName,
			Reason: reason,
		})
	}

	for rows.Next() {
		var relName, relKind, relPersistence, relReplIdent, amName string
		var relIsPart, relHasSub, relRLS, relForceRLS, relHasRules bool
		var hasRelOpts, hasRelACL, isTypedTbl, hasCustomTS, hasPartBound bool
		var colName, colType, colDefault, attGen, attIdent, attComp *string
		var isNull, hasCustomCollation, hasColACL, hasColOpts, hasColFDW, hasCustomStorage *bool

		if err := rows.Scan(
			&relName, &relKind, &relPersistence, &relIsPart, &relHasSub,
			&relRLS, &relForceRLS, &relHasRules,
			&hasRelOpts, &hasRelACL, &isTypedTbl, &relReplIdent,
			&hasCustomTS, &hasPartBound, &amName,
			&colName, &colType, &isNull, &colDefault, &attGen, &attIdent,
			&hasCustomCollation, &hasColACL, &hasColOpts, &hasColFDW,
			&attComp, &hasCustomStorage,
		); err != nil {
			return nil, err
		}

		tbl, ok := tblMap[relName]
		if !ok {
			tbl = &schema.Table{Name: relName, Schema: name}
			tblMap[relName] = tbl
			sc.Tables = append(sc.Tables, tbl)
		}

		// Allowlist check on pg_class (once per table)
		if !seenTblClass[relName] {
			seenTblClass[relName] = true
			if relKind != "r" && relKind != "p" {
				addUnsup("partitioned_table", relName, fmt.Sprintf("pg_class.relkind=%q is not supported (only 'r' or 'p')", relKind))
			}
			if relPersistence != "p" {
				addUnsup("table_persistence", relName, fmt.Sprintf("pg_class.relpersistence=%q is not supported (only 'p' permanent)", relPersistence))
			}
			if relIsPart || hasPartBound {
				addUnsup("partition", relName, "table is a partition (relispartition/relpartbound)")
			}
			if relKind != "p" && relHasSub {
				addUnsup("inheritance", relName, "table has child tables (relhassubclass=true)")
			}
			tbl.RLSEnabled = relRLS
			if relForceRLS {
				addUnsup("rls_force", relName, "FORCE ROW LEVEL SECURITY (relforcerowsecurity=true) is not supported")
			}
			if relHasRules {
				addUnsup("rule", relName, "table has rewrite rules (relhasrules=true)")
			}
			// PG-09C: non-internal triggers are modeled in tbl.Triggers by inspectG6SchemaObjects.
			if hasRelOpts {
				addUnsup("table_options", relName, "table has non-default reloptions (e.g. fillfactor/autovacuum)")
			}
			if hasRelACL {
				addUnsup("table_permissions", relName, "table has explicit ACL/permissions (relacl IS NOT NULL)")
			}
			if isTypedTbl {
				addUnsup("typed_table", relName, "typed table (reloftype != 0) is not supported")
			}
			if relReplIdent != "d" {
				addUnsup("replica_identity", relName, fmt.Sprintf("non-default replica identity relreplident=%q", relReplIdent))
			}
			if hasCustomTS {
				addUnsup("tablespace", relName, "non-default tablespace (reltablespace != 0)")
			}
			if relKind == "r" && amName != "heap" {
				addUnsup("access_method", relName, fmt.Sprintf("non-heap table access method %q", amName))
			}
		}

		if colName != nil && colType != nil && isNull != nil {
			col := &schema.Column{
				Name: *colName,
				Type: *colType,
				Null: *isNull,
			}
			genVal := ""
			if attGen != nil {
				genVal = strings.TrimSpace(*attGen)
			}
			// Allowlist for attgenerated: ONLY '' (empty) is a normal column.
			// 's' (STORED), 'v' (VIRTUAL in PG 18/19), or ANY future non-empty value is NEVER read as DEFAULT!
			if genVal != "" {
				expr := ""
				if colDefault != nil {
					expr = *colDefault
				}
				gType := "UNKNOWN:" + genVal
				switch genVal {
				case "s":
					gType = "STORED"
				case "v":
					gType = "VIRTUAL"
				}
				col.Generated = &schema.GeneratedSpec{Expr: expr, Type: gType}
				if genVal != "s" && genVal != "v" {
					addUnsup("generated_column", relName+"."+*colName, fmt.Sprintf("generated column (attgenerated=%q, %s) is not supported", genVal, gType))
				}
			} else if colDefault != nil {
				def := *colDefault
				if dot := strings.IndexByte(col.Type, '.'); dot > 0 {
					baseEnum := strings.TrimSuffix(col.Type[dot+1:], "[]")
					qualEnum := strings.TrimSuffix(col.Type, "[]")
					suffix := "::" + baseEnum
					if strings.HasSuffix(def, suffix) && !strings.HasSuffix(def, "."+baseEnum) {
						def = strings.TrimSuffix(def, suffix) + "::" + qualEnum
					}
				}
				col.Default = def
			}

			identVal := ""
			if attIdent != nil {
				identVal = strings.TrimSpace(*attIdent)
			}
			if identVal != "" {
				g := "UNKNOWN:" + identVal
				switch identVal {
				case "a":
					g = "ALWAYS"
				case "d":
					g = "BY DEFAULT"
				}
				col.Identity = &schema.IdentitySpec{Generation: g}
				addUnsup("identity_column", relName+"."+*colName, fmt.Sprintf("identity column (attidentity=%q) is not supported", identVal))
			}

			if hasCustomCollation != nil && *hasCustomCollation {
				addUnsup("collation", relName+"."+*colName, "column has non-default collation (attcollation != typcollation)")
			}
			if hasColACL != nil && *hasColACL {
				addUnsup("column_permissions", relName+"."+*colName, "column has explicit ACL (attacl IS NOT NULL)")
			}
			if hasColOpts != nil && *hasColOpts {
				addUnsup("column_options", relName+"."+*colName, "column has non-default attoptions")
			}
			if hasColFDW != nil && *hasColFDW {
				addUnsup("column_fdw_options", relName+"."+*colName, "column has attfdwoptions")
			}
			if attComp != nil && strings.TrimSpace(*attComp) != "" {
				addUnsup("column_compression", relName+"."+*colName, fmt.Sprintf("column has non-default compression %q", *attComp))
			}
			if hasCustomStorage != nil && *hasCustomStorage {
				addUnsup("column_storage", relName+"."+*colName, "column has non-default attstorage")
			}

			tbl.Columns = append(tbl.Columns, col)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 2. Read PRIMARY KEY constraints into tbl.PrimaryKey (and check default PK flags).
	pkRows, err := s.auxConn.Query(ctx, `
		SELECT
			c.relname,
			con.conname,
			ARRAY(
				SELECT a.attname
				FROM unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)
				JOIN pg_catalog.pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
				ORDER BY k.ord
			),
			con.condeferrable,
			con.condeferred,
			con.convalidated
		FROM pg_catalog.pg_constraint con
		JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND con.contype = 'p'
		  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
		ORDER BY c.relname`, name, s.revSchema)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect primary keys in %q: %w", name, err)
	}
	defer pkRows.Close()
	for pkRows.Next() {
		var relName, conName string
		var cols []string
		var deferrable, deferred, validated bool
		if err := pkRows.Scan(&relName, &conName, &cols, &deferrable, &deferred, &validated); err != nil {
			return nil, err
		}
		if tbl, ok := tblMap[relName]; ok {
			tbl.PrimaryKey = &schema.PrimaryKey{
				Name:    conName,
				Columns: cols,
			}
			if deferrable || deferred || !validated {
				addUnsup("primary_key_options", relName+"."+conName, "non-default PK flags (deferrable/deferred/not-validated)")
			}
		}
	}
	if err := pkRows.Err(); err != nil {
		return nil, err
	}

	// 2b. Read FOREIGN KEY constraints (contype = 'f') into tbl.ForeignKeys (including PG 18+/19 conenforced — PG-13B).
	enfSelect := "true"
	if s.serverMajor >= 18 {
		enfSelect = "con.conenforced"
	}
	fkRows, err := s.auxConn.Query(ctx, fmt.Sprintf(`
		SELECT
			c.relname,
			con.conname,
			ARRAY(
				SELECT a.attname
				FROM unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)
				JOIN pg_catalog.pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
				ORDER BY k.ord
			),
			rn.nspname,
			rc.relname,
			ARRAY(
				SELECT a.attname
				FROM unnest(con.confkey) WITH ORDINALITY AS k(attnum, ord)
				JOIN pg_catalog.pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = k.attnum
				ORDER BY k.ord
			),
			con.confdeltype::text,
			con.confupdtype::text,
			con.confmatchtype::text,
			con.condeferrable,
			con.condeferred,
			con.convalidated,
			%s
		FROM pg_catalog.pg_constraint con
		JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_class rc ON rc.oid = con.confrelid
		JOIN pg_catalog.pg_namespace rn ON rn.oid = rc.relnamespace
		WHERE n.nspname = $1
		  AND con.contype = 'f'
		  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
		ORDER BY c.relname, con.conname`, enfSelect), name, s.revSchema)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect foreign keys in %q: %w", name, err)
	}
	defer fkRows.Close()
	for fkRows.Next() {
		var relName, conName, refSchema, refTable, delType, updType, matchType string
		var cols, refCols []string
		var deferrable, deferred, validated, enforced bool
		if err := fkRows.Scan(&relName, &conName, &cols, &refSchema, &refTable, &refCols, &delType, &updType, &matchType, &deferrable, &deferred, &validated, &enforced); err != nil {
			return nil, err
		}
		if tbl, ok := tblMap[relName]; ok {
			fk := &schema.ForeignKey{
				Name:       conName,
				Columns:    cols,
				RefSchema:  refSchema,
				RefTable:   refTable,
				RefColumns: refCols,
				OnDelete:   normalizePGAction(delType),
				OnUpdate:   normalizePGAction(updType),
				NotEnforce: !enforced,
			}
			tbl.ForeignKeys = append(tbl.ForeignKeys, fk)
			// Note: in PG 18+/19, NOT ENFORCED sets convalidated=false automatically; only flag ENFORCED NOT VALID.
			if deferrable || deferred || (enforced && !validated) || (matchType != "s" && matchType != "") {
				addUnsup("foreign_key_options", relName+"."+conName, "non-default FK options (deferrable/deferred/not-validated/match-type)")
			}
		}
	}
	if err := fkRows.Err(); err != nil {
		return nil, err
	}

	// 2c. Read CHECK constraints (contype = 'c') into tbl.Checks (including PG 18+/19 conenforced — PG-13B).
	chkRows, err := s.auxConn.Query(ctx, fmt.Sprintf(`
		SELECT
			c.relname,
			con.conname,
			pg_get_constraintdef(con.oid),
			con.convalidated,
			con.connoinherit,
			%s
		FROM pg_catalog.pg_constraint con
		JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND con.contype = 'c'
		  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
		ORDER BY c.relname, con.conname`, enfSelect), name, s.revSchema)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect checks in %q: %w", name, err)
	}
	defer chkRows.Close()
	for chkRows.Next() {
		var relName, conName, conDef string
		var validated, noInherit, enforced bool
		if err := chkRows.Scan(&relName, &conName, &conDef, &validated, &noInherit, &enforced); err != nil {
			return nil, err
		}
		if tbl, ok := tblMap[relName]; ok {
			expr := strings.TrimSpace(conDef)
			for changed := true; changed; {
				changed = false
				for _, suf := range []string{" NOT ENFORCED", " NOT VALID", " NO INHERIT"} {
					if len(expr) > len(suf) && strings.EqualFold(expr[len(expr)-len(suf):], suf) {
						expr = strings.TrimSpace(expr[:len(expr)-len(suf)])
						changed = true
					}
				}
			}
			if strings.HasPrefix(strings.ToUpper(expr), "CHECK (") && strings.HasSuffix(expr, ")") {
				expr = strings.TrimSpace(expr[len("CHECK (") : len(expr)-1])
			} else if strings.HasPrefix(strings.ToUpper(expr), "CHECK(") && strings.HasSuffix(expr, ")") {
				expr = strings.TrimSpace(expr[len("CHECK(") : len(expr)-1])
			}
			// Strip extra outer parens PG adds around single check expressions like ((x > 0))
			for strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
				inner := expr[1 : len(expr)-1]
				if !balancedParens(inner) {
					break
				}
				expr = strings.TrimSpace(inner)
			}
			tbl.Checks = append(tbl.Checks, &schema.Check{
				Name:       conName,
				Expr:       expr,
				NotEnforce: !enforced,
			})
			if (enforced && !validated) || noInherit {
				addUnsup("check_constraint_options", relName+"."+conName, "non-default CHECK options (NOT VALID or NO INHERIT)")
			}
		}
	}
	if err := chkRows.Err(); err != nil {
		return nil, err
	}

	// 2c-nn. Read PG 18+ custom-named validated/inheritable NOT NULL constraints (PG-12B) into col.Extensions["pg_not_null_name"].
	nnRows, err := s.auxConn.Query(ctx, `
		SELECT c.relname, a.attname, con.conname
		FROM pg_catalog.pg_constraint con
		JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = con.conkey[1]
		WHERE n.nspname = $1
		  AND con.contype = 'n'
		  AND con.convalidated
		  AND NOT con.connoinherit
		  AND NOT con.condeferrable
		  AND NOT con.condeferred
		  AND con.conname != c.relname || '_' || a.attname || '_not_null'
		  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
		ORDER BY c.relname, a.attname`, name, s.revSchema)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect named not null constraints in %q: %w", name, err)
	}
	defer nnRows.Close()
	for nnRows.Next() {
		var relName, attName, conName string
		if err := nnRows.Scan(&relName, &attName, &conName); err != nil {
			return nil, err
		}
		if tbl, ok := tblMap[relName]; ok {
			for _, col := range tbl.Columns {
				if col.Name == attName {
					if col.Extensions == nil {
						col.Extensions = map[string]any{}
					}
					col.Extensions["pg_not_null_name"] = conName
					break
				}
			}
		}
	}
	if err := nnRows.Err(); err != nil {
		return nil, err
	}

	// 2c-g6. Read PostgreSQL G6 first-class schema objects (Enums, Views, Materialized Views, Functions).
	if err := s.inspectG6SchemaObjects(ctx, name, sc, tblMap); err != nil {
		return nil, err
	}
	mvMap := make(map[string]*schema.MaterializedView, len(sc.MaterializedViews))
	for _, mv := range sc.MaterializedViews {
		mvMap[mv.Name] = mv
	}

	// 2d. Read non-PK indexes into tbl.Indexes / mv.Indexes (PG-06: invalid/unready indexes are flagged explicitly as UnsupportedObject).
	idxRows, err := s.auxConn.Query(ctx, `
		SELECT
			tc.relname,
			ic.relname,
			idx.indisunique,
			COALESCE(am.amname, 'btree'),
			idx.indisvalid,
			idx.indisready,
			idx.indnkeyatts,
			idx.indnatts,
			ARRAY(
				SELECT pg_get_indexdef(idx.indexrelid, gs.pos, true)
				FROM generate_series(1, idx.indnkeyatts) AS gs(pos)
			),
			ARRAY(
				SELECT COALESCE(a.attname, '')
				FROM unnest(idx.indkey[0:idx.indnkeyatts-1]) WITH ORDINALITY AS k(attnum, ord)
				LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = idx.indrelid AND a.attnum = k.attnum AND k.attnum > 0
				ORDER BY k.ord
			),
			ARRAY(
				SELECT (COALESCE(am.amname, 'btree') = 'btree' AND (idx.indoption[gs.pos - 1] & 1) != 0)
				FROM generate_series(1, idx.indnkeyatts) AS gs(pos)
			),
			ARRAY(
				SELECT (
					COALESCE(am.amname, 'btree') = 'btree' AND (
						((idx.indoption[gs.pos - 1] & 1) = 0 AND (idx.indoption[gs.pos - 1] & 2) != 0) OR
						((idx.indoption[gs.pos - 1] & 1) != 0 AND (idx.indoption[gs.pos - 1] & 2) = 0)
					)
				)
				FROM generate_series(1, idx.indnkeyatts) AS gs(pos)
			),
			COALESCE(pg_get_expr(idx.indpred, idx.indrelid), ''),
			(ic.reloptions IS NOT NULL),
			idx.indisclustered,
			idx.indnullsnotdistinct
		FROM pg_catalog.pg_index idx
		JOIN pg_catalog.pg_class ic ON ic.oid = idx.indexrelid
		JOIN pg_catalog.pg_class tc ON tc.oid = idx.indrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = ic.relnamespace
		LEFT JOIN pg_catalog.pg_am am ON am.oid = ic.relam
		WHERE n.nspname = $1
		  AND NOT idx.indisprimary
		  AND NOT (n.nspname = $2 AND tc.relname = 'atlas_schema_revisions')
		ORDER BY tc.relname, ic.relname`, name, s.revSchema)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect indexes in %q: %w", name, err)
	}
	defer idxRows.Close()
	for idxRows.Next() {
		var tblName, idxName, amName, wherePred string
		var isUnique, isValid, isReady, hasRelOpts, isClustered, nullsNotDistinct bool
		var nKeyAtts, nAtts int
		var keyDefs, colNames []string
		var descFlags, nonDefaultNulls []bool
		if err := idxRows.Scan(&tblName, &idxName, &isUnique, &amName, &isValid, &isReady,
			&nKeyAtts, &nAtts, &keyDefs, &colNames, &descFlags, &nonDefaultNulls, &wherePred, &hasRelOpts, &isClustered, &nullsNotDistinct); err != nil {
			return nil, err
		}
		// PG-06: explicitly flag invalid/unready indexes (e.g. failed CREATE INDEX CONCURRENTLY)
		if !isValid || !isReady {
			addUnsup("invalid_index", idxName, fmt.Sprintf("PG-06: índice inválido/incompleto (indisvalid=%v, indisready=%v) em %s.%s; remova com DROP INDEX CONCURRENTLY %s.%s", isValid, isReady, name, tblName, quoteIdent(name), quoteIdent(idxName)))
			continue
		}
		if nKeyAtts != nAtts {
			addUnsup("index_include", idxName, "index with INCLUDE columns (indnkeyatts != indnatts) is not yet modeled")
		}
		if hasRelOpts {
			addUnsup("index_options", idxName, "index has non-default reloptions")
		}
		if isClustered {
			addUnsup("index_clustered", idxName, "index is clustered (indisclustered=true)")
		}
		if nullsNotDistinct {
			addUnsup("unique_nulls_not_distinct", idxName, "UNIQUE NULLS NOT DISTINCT index is not yet modeled")
		}
		for _, ndn := range nonDefaultNulls {
			if ndn {
				addUnsup("index_nulls_order", idxName, "index with explicit non-default NULLS FIRST/LAST ordering is not yet modeled")
				break
			}
		}
		ix := &schema.Index{
			Name:   idxName,
			Unique: isUnique,
			Type:   strings.ToUpper(amName),
			Where:  wherePred,
		}
		for i := 0; i < len(keyDefs); i++ {
			part := schema.IndexPart{}
			if i < len(descFlags) {
				part.Desc = descFlags[i]
			}
			if i < len(colNames) && colNames[i] != "" {
				part.Column = colNames[i]
			} else {
				part.Expr = keyDefs[i]
			}
			ix.Parts = append(ix.Parts, part)
		}
		if tbl, ok := tblMap[tblName]; ok {
			tbl.Indexes = append(tbl.Indexes, ix)
		} else if mv, ok := mvMap[tblName]; ok {
			mv.Indexes = append(mv.Indexes, ix)
		}
	}
	if err := idxRows.Err(); err != nil {
		return nil, err
	}

	// 3. Allowlist check across pg_class (non-ordinary), pg_proc, pg_type, pg_constraint (ALL contype),
	// pg_index (non-PK or non-default PK), pg_inherits, pg_rewrite, pg_policy, pg_trigger, pg_description.
	uRows, err := s.auxConn.Query(ctx, `
		SELECT kind, objname FROM (
			-- Any pg_class object in schema that is not a plain table ('r') or index ('i','I') or toast ('t') or partitioned ('p', handled above)
			SELECT CASE c.relkind
				WHEN 'v' THEN 'view'
				WHEN 'm' THEN 'materialized_view'
				WHEN 'S' THEN 'sequence'
				WHEN 'f' THEN 'foreign_table'
				WHEN 'c' THEN 'composite_type'
				ELSE 'relkind_' || c.relkind::text
			END AS kind, c.relname AS objname
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1
			  AND c.relkind NOT IN ('r', 'p', 'i', 'I', 't')
			  AND NOT (
				c.relkind IN ('v', 'm')
				AND NOT EXISTS (
					SELECT 1 FROM pg_catalog.pg_depend d
					WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e'
				)
			  )
			  AND NOT (
				c.relkind = 'S'
				AND NOT EXISTS (
					SELECT 1 FROM pg_catalog.pg_depend d
					WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype IN ('e', 'a', 'i')
				)
			  )
			  AND NOT (
				c.relkind = 'S'
				AND EXISTS (
					SELECT 1 FROM pg_catalog.pg_depend d
					WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid
					  AND d.refclassid = 'pg_catalog.pg_class'::regclass AND d.deptype = 'a'
				)
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM pg_catalog.pg_depend d
				JOIN pg_catalog.pg_extension ext ON ext.oid = d.refobjid AND d.refclassid = 'pg_catalog.pg_extension'::regclass
				WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e' AND ext.extnamespace = n.oid
			  )
			UNION ALL
			-- Views and materialized views with unmodeled reloptions (e.g. security_barrier, security_invoker, check_option, fillfactor)
			SELECT CASE c.relkind WHEN 'v' THEN 'view_options' ELSE 'matview_options' END, c.relname
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1
			  AND c.relkind IN ('v', 'm')
			  AND c.reloptions IS NOT NULL
			UNION ALL
			SELECT 'function', p.proname
			FROM pg_catalog.pg_proc p
			JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			WHERE n.nspname = $1
			  AND NOT (
				p.prokind IN ('f', 'p')
				AND NOT EXISTS (
					SELECT 1 FROM pg_catalog.pg_depend d
					WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e'
				)
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM pg_catalog.pg_depend d
				JOIN pg_catalog.pg_extension ext ON ext.oid = d.refobjid AND d.refclassid = 'pg_catalog.pg_extension'::regclass
				WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e' AND ext.extnamespace = n.oid
			  )
			UNION ALL
			SELECT CASE t.typtype
				WHEN 'e' THEN 'enum'
				WHEN 'd' THEN 'domain'
				WHEN 'c' THEN 'composite_type'
				WHEN 'r' THEN 'range_type'
				WHEN 'm' THEN 'multirange_type'
				ELSE 'type_' || t.typtype::text
			END, t.typname
			FROM pg_catalog.pg_type t
			JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
			WHERE n.nspname = $1
			  AND t.typtype NOT IN ('b', 'p')
			  AND NOT (
				t.typtype = 'e'
				AND NOT EXISTS (
					SELECT 1 FROM pg_catalog.pg_depend d
					WHERE d.classid = 'pg_catalog.pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e'
				)
			  )
			  AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.reltype = t.oid AND c.relkind IN ('r', 'p', 'v', 'm', 'f'))
			  AND NOT EXISTS (
				SELECT 1 FROM pg_catalog.pg_depend d
				JOIN pg_catalog.pg_extension ext ON ext.oid = d.refobjid AND d.refclassid = 'pg_catalog.pg_extension'::regclass
				WHERE d.classid = 'pg_catalog.pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e' AND ext.extnamespace = n.oid
			  )
			UNION ALL
			-- ALL pg_constraint contypes except modeled 'p' and standard PG 18+ validated/inheritable 'n' (NOT NULL)
			SELECT CASE con.contype
				WHEN 'f' THEN 'foreign_key'
				WHEN 'c' THEN 'check_constraint'
				WHEN 'u' THEN 'unique_constraint'
				WHEN 'x' THEN 'exclusion_constraint'
				WHEN 't' THEN 'constraint_trigger'
				WHEN 'n' THEN 'not_null_constraint_custom'
				ELSE 'constraint_' || con.contype::text
			END, con.conname
			FROM pg_catalog.pg_constraint con
			JOIN pg_catalog.pg_namespace n ON n.oid = con.connamespace
			LEFT JOIN pg_catalog.pg_class c ON c.oid = con.conrelid
			LEFT JOIN pg_catalog.pg_attribute na ON na.attrelid = con.conrelid AND con.contype = 'n' AND na.attnum = con.conkey[1]
			WHERE n.nspname = $1
			  AND NOT (n.nspname = $2 AND COALESCE(c.relname, '') = 'atlas_schema_revisions')
			  AND con.contype NOT IN ('p', 'f', 'c')
			  AND NOT (
				con.contype = 'u'
				AND con.convalidated
				AND NOT con.condeferrable
				AND NOT con.condeferred
			  )
			  AND NOT (
				con.contype = 'n'
				AND con.convalidated
				AND NOT con.connoinherit
				AND NOT con.condeferrable
				AND NOT con.condeferred
				AND na.attname IS NOT NULL
			  )
			UNION ALL
			-- PK indexes with non-default options/expressions/predicates/INCLUDE/invalid (non-PK indexes modeled in pass 2d)
			SELECT 'primary_key_index_custom', ic.relname
			FROM pg_catalog.pg_index idx
			JOIN pg_catalog.pg_class ic ON ic.oid = idx.indexrelid
			JOIN pg_catalog.pg_class tc ON tc.oid = idx.indrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = ic.relnamespace
			WHERE n.nspname = $1
			  AND NOT (n.nspname = $2 AND tc.relname = 'atlas_schema_revisions')
			  AND idx.indisprimary
			  AND (
				NOT idx.indisvalid
				OR NOT idx.indisready
				OR idx.indexprs IS NOT NULL
				OR idx.indpred IS NOT NULL
				OR idx.indnkeyatts != idx.indnatts
				OR EXISTS (SELECT 1 FROM unnest(idx.indoption) o WHERE o != 0)
				OR ic.reloptions IS NOT NULL
				OR idx.indisclustered
			  )
			UNION ALL
			-- Inheritance (child or parent; exclude declarative partitioning where parent.relkind = 'p')
			SELECT 'inheritance', c.relname
			FROM pg_catalog.pg_inherits inh
			JOIN pg_catalog.pg_class p ON p.oid = inh.inhparent
			JOIN pg_catalog.pg_class c ON c.oid = inh.inhrelid OR c.oid = inh.inhparent
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND p.relkind != 'p' AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
			UNION ALL
			-- Rewrite rules on tables
			SELECT 'rule', rw.rulename
			FROM pg_catalog.pg_rewrite rw
			JOIN pg_catalog.pg_class c ON c.oid = rw.ev_class
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relkind IN ('r', 'p') AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
			UNION ALL
			SELECT CASE WHEN c.relkind NOT IN ('r', 'p') THEN 'trigger' ELSE 'trigger_state' END, tg.tgname
			FROM pg_catalog.pg_trigger tg
			JOIN pg_catalog.pg_class c ON c.oid = tg.tgrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND NOT tg.tgisinternal AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
			  AND (c.relkind NOT IN ('r', 'p') OR tg.tgenabled != 'O')
			UNION ALL
			-- Standalone sequences with non-bigint data type (seqtypid != int8) are not yet modeled in schema.Sequence
			SELECT 'sequence_type', c.relname
			FROM pg_catalog.pg_sequence seq
			JOIN pg_catalog.pg_class c ON c.oid = seq.seqrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1
			  AND seq.seqtypid != 'bigint'::regtype
			  AND NOT EXISTS (
				SELECT 1 FROM pg_catalog.pg_depend d
				WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype IN ('e', 'a', 'i')
			  )

			UNION ALL
			-- Table or column comments in pg_description
			SELECT 'comment', c.relname || CASE WHEN d.objsubid > 0 THEN '.col_' || d.objsubid::text ELSE '' END
			FROM pg_catalog.pg_description d
			JOIN pg_catalog.pg_class c ON c.oid = d.objoid AND d.classoid = 'pg_catalog.pg_class'::regclass
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
			UNION ALL
			-- Parte A8: schema-level comment in pg_description (ignoring PG's built-in default on public)
			SELECT 'schema_comment', n.nspname
			FROM pg_catalog.pg_description d
			JOIN pg_catalog.pg_namespace n ON n.oid = d.objoid AND d.classoid = 'pg_catalog.pg_namespace'::regclass
			WHERE n.nspname = $1
			  AND NOT (n.nspname = 'public' AND d.description = 'standard public schema')
			UNION ALL
			-- Parte A8: comments on any other schema object (constraints, indexes, types, etc.) via pg_depend
			SELECT 'object_comment_' || d.classoid::regclass::text, d.objoid::text
			FROM pg_catalog.pg_description d
			JOIN pg_catalog.pg_depend dep ON dep.classid = d.classoid AND dep.objid = d.objoid
			JOIN pg_catalog.pg_namespace n ON n.nspname = $1
			WHERE d.classoid NOT IN ('pg_catalog.pg_class'::regclass, 'pg_catalog.pg_namespace'::regclass, 'pg_catalog.pg_extension'::regclass)
			  AND NOT EXISTS (
				SELECT 1 FROM pg_catalog.pg_depend d2
				JOIN pg_catalog.pg_extension ext ON ext.oid = d2.refobjid AND d2.refclassid = 'pg_catalog.pg_extension'::regclass
				WHERE d2.classid = d.classoid AND d2.objid = d.objoid AND d2.deptype = 'e' AND ext.extnamespace = n.oid
			  )
			  AND (
				(dep.refclassid = 'pg_catalog.pg_namespace'::regclass AND dep.refobjid = n.oid)
				OR (dep.refclassid = 'pg_catalog.pg_class'::regclass AND dep.refobjid IN (
					SELECT c.oid FROM pg_catalog.pg_class c WHERE c.relnamespace = n.oid AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
				))
			  )
			UNION ALL
			-- Parte A8: non-default column statistics target (attstattarget: -1 in PG<=16, NULL in PG17+)
			SELECT 'column_stattarget', c.relname || '.' || a.attname
			FROM pg_catalog.pg_attribute a
			JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1
			  AND c.relkind IN ('r', 'p')
			  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
			  AND a.attnum > 0 AND NOT a.attisdropped
			  AND a.attstattarget IS NOT NULL AND a.attstattarget != -1
			UNION ALL
			-- Parte A8: tables included in logical replication publications (pg_publication_rel)
			SELECT 'publication_rel', pub.pubname || ':' || c.relname
			FROM pg_catalog.pg_publication_rel pr
			JOIN pg_catalog.pg_publication pub ON pub.oid = pr.prpubid
			JOIN pg_catalog.pg_class c ON c.oid = pr.prrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
			UNION ALL
			-- Audit: FOR ALL TABLES publications (pg_publication.puballtables)
			SELECT 'publication_all_tables', pub.pubname
			FROM pg_catalog.pg_publication pub
			WHERE pub.puballtables
			UNION ALL
			-- Audit: TOAST table reloptions (e.g. ALTER TABLE t SET (toast.autovacuum_enabled = false))
			SELECT 'toast_reloptions', c.relname
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_catalog.pg_class toast ON toast.oid = c.reltoastrelid
			WHERE n.nspname = $1 AND c.relkind IN ('r', 'p') AND toast.reloptions IS NOT NULL
			UNION ALL
			-- Audit: non-default schema-level ACL (pg_namespace.nspacl)
			SELECT 'schema_acl', n.nspname
			FROM pg_catalog.pg_namespace n
			WHERE n.nspname = $1 AND n.nspname != 'public' AND n.nspacl IS NOT NULL
			UNION ALL
			-- Parte A8: general pg_depend catch-all — ANY object depending on the schema or its tables
			-- outside modeled catalog classes (pg_class, pg_constraint, pg_attrdef, and internal table pg_type)
			-- becomes an UnsupportedObject (catches pg_statistic_ext, pg_proc, pg_collation, pg_operator, future PG catalogs, etc.)
			SELECT DISTINCT 'dependent_' || dep.classid::regclass::text, dep.objid::text
			FROM pg_catalog.pg_depend dep
			JOIN pg_catalog.pg_namespace n ON n.nspname = $1
			WHERE dep.classid NOT IN (
				'pg_catalog.pg_class'::regclass,
				'pg_catalog.pg_constraint'::regclass,
				'pg_catalog.pg_attrdef'::regclass,
				'pg_catalog.pg_type'::regclass
			  )
			  AND NOT (
				dep.classid = 'pg_catalog.pg_rewrite'::regclass
				AND EXISTS (
					SELECT 1 FROM pg_catalog.pg_rewrite rw
					JOIN pg_catalog.pg_class rc ON rc.oid = rw.ev_class
					WHERE rw.oid = dep.objid AND rw.rulename = '_RETURN' AND rc.relkind IN ('v', 'm')
				)
			  )
			  AND NOT (
				dep.classid = 'pg_catalog.pg_proc'::regclass
				AND EXISTS (
					SELECT 1 FROM pg_catalog.pg_proc p
					WHERE p.oid = dep.objid AND p.prokind IN ('f', 'p')
					  AND NOT EXISTS (
						SELECT 1 FROM pg_catalog.pg_depend d2
						WHERE d2.classid = 'pg_catalog.pg_proc'::regclass AND d2.objid = p.oid AND d2.deptype = 'e'
					  )
				)
			  )
			  AND NOT (
				dep.classid = 'pg_catalog.pg_trigger'::regclass
				AND EXISTS (
					SELECT 1 FROM pg_catalog.pg_trigger tg
					JOIN pg_catalog.pg_class tc ON tc.oid = tg.tgrelid
					WHERE tg.oid = dep.objid AND NOT tg.tgisinternal AND tg.tgenabled = 'O' AND tc.relkind IN ('r', 'p')
				)
			  )
			  AND NOT (
				dep.classid = 'pg_catalog.pg_policy'::regclass
				AND EXISTS (
					SELECT 1 FROM pg_catalog.pg_policy pol
					JOIN pg_catalog.pg_class pc ON pc.oid = pol.polrelid
					WHERE pol.oid = dep.objid AND pc.relkind IN ('r', 'p')
				)
			  )
			  AND NOT (
				dep.classid = 'pg_catalog.pg_extension'::regclass
				AND EXISTS (
					SELECT 1 FROM pg_catalog.pg_extension ext
					WHERE ext.oid = dep.objid AND ext.extnamespace = n.oid
				)
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM pg_catalog.pg_depend d2
				JOIN pg_catalog.pg_extension ext ON ext.oid = d2.refobjid AND d2.refclassid = 'pg_catalog.pg_extension'::regclass
				WHERE d2.classid = dep.classid AND d2.objid = dep.objid AND d2.deptype = 'e' AND ext.extnamespace = n.oid
			  )
			  AND (
				(dep.refclassid = 'pg_catalog.pg_namespace'::regclass AND dep.refobjid = n.oid)
				OR (dep.refclassid = 'pg_catalog.pg_class'::regclass AND dep.refobjid IN (
					SELECT c.oid FROM pg_catalog.pg_class c WHERE c.relnamespace = n.oid AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
				))
			  )
		) sub ORDER BY kind, objname`, name, s.revSchema)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect unsupported objects in %q: %w", name, err)
	}
	defer uRows.Close()
	for uRows.Next() {
		var kind, objName string
		if err := uRows.Scan(&kind, &objName); err != nil {
			return nil, err
		}
		addUnsup(kind, objName, "PostgreSQL property/object is not in the supported allowlist")
	}
	if err := uRows.Err(); err != nil {
		return nil, err
	}

	return sc, nil
}

// IsEmptyForDev counts ALL non-system objects including DOMAIN, composite types, enums, ranges,
// tables, views, matviews, sequences, functions/procedures, and non-system schemas (A10).
func (s *session) IsEmptyForDev(ctx context.Context) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.auxMu.Lock()
	defer s.auxMu.Unlock()
	if s.closed || s.auxConn == nil {
		return false, provider.ErrSessionClosed
	}
	var cnt int
	err := s.auxConn.QueryRow(ctx, `
		SELECT (
			(SELECT COUNT(*) FROM pg_catalog.pg_class c
			 JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			 WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			   AND n.nspname NOT LIKE 'pg_toast%'
			   AND n.nspname NOT LIKE 'pg_temp%'
			   AND c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f', 'c'))
			+ (SELECT COUNT(*) FROM pg_catalog.pg_proc p
			   JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
			   WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			     AND n.nspname NOT LIKE 'pg_toast%'
			     AND n.nspname NOT LIKE 'pg_temp%')
			+ (SELECT COUNT(*) FROM pg_catalog.pg_type t
			   JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
			   WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
			     AND n.nspname NOT LIKE 'pg_toast%'
			     AND n.nspname NOT LIKE 'pg_temp%'
			     AND t.typtype IN ('e', 'd', 'c', 'r', 'm')
			     AND t.typname NOT LIKE 'pg_%'
			     AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_class c WHERE c.reltype = t.oid))
			+ (SELECT COUNT(*) FROM pg_catalog.pg_namespace
			   WHERE nspname NOT IN ('public', 'pg_catalog', 'information_schema')
			     AND nspname NOT LIKE 'pg_%')
		)`).Scan(&cnt)
	if err != nil {
		return false, err
	}
	return cnt == 0, nil
}

func lockKey(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("stratum:" + name))
	return int64(h.Sum64())
}

// Acquire honors timeout and context cancellation (A7).
func (s *session) Acquire(ctx context.Context, name string, timeout time.Duration) (provider.UnlockFunc, error) {
	if s.readOnly {
		return nil, fmt.Errorf("postgres: Acquire refused on ReadOnly session")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if timeout < 0 {
		return nil, fmt.Errorf("postgres: invalid negative lock timeout %v", timeout)
	}
	// PG-04: verify session pinning before acquiring any session-scoped advisory lock.
	s.mu.RLock()
	s.auxMu.Lock()
	if s.closed || s.auxConn == nil {
		s.auxMu.Unlock()
		s.mu.RUnlock()
		return nil, provider.ErrSessionClosed
	}
	pinErr := CheckSessionPinning(ctx, s.auxConn)
	s.auxMu.Unlock()
	s.mu.RUnlock()
	if pinErr != nil {
		return nil, pinErr
	}
	k := lockKey(name)
	deadline := time.Now().Add(timeout)
	for {
		s.mu.RLock()
		s.auxMu.Lock()
		if s.closed || s.auxConn == nil {
			s.auxMu.Unlock()
			s.mu.RUnlock()
			return nil, provider.ErrSessionClosed
		}
		var ok bool
		err := s.auxConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", k).Scan(&ok)
		s.auxMu.Unlock()
		s.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		if ok {
			return func(uctx context.Context) error {
				cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(uctx), 5*time.Second)
				defer cancel()
				s.mu.RLock()
				defer s.mu.RUnlock()
				s.auxMu.Lock()
				defer s.auxMu.Unlock()
				if s.closed || s.auxConn == nil {
					return nil
				}
				var unlocked bool
				if err := s.auxConn.QueryRow(cleanCtx, "SELECT pg_advisory_unlock($1)", k).Scan(&unlocked); err != nil {
					return err
				}
				if !unlocked {
					return fmt.Errorf("postgres: advisory lock %q was not held on unlock", name)
				}
				return nil
			}, nil
		}
		if timeout == 0 || time.Now().After(deadline) {
			return nil, fmt.Errorf("postgres: advisory lock %q timeout after %v", name, timeout)
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *session) ProbeActiveLock(ctx context.Context, key int64) (bool, provider.UnlockFunc, error) {
	s.mu.RLock()
	s.auxMu.Lock()
	if s.closed || s.auxConn == nil {
		s.auxMu.Unlock()
		s.mu.RUnlock()
		return false, nil, provider.ErrSessionClosed
	}
	if err := CheckSessionPinning(ctx, s.auxConn); err != nil {
		s.auxMu.Unlock()
		s.mu.RUnlock()
		return false, nil, err
	}
	var ok bool
	err := s.auxConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&ok)
	s.auxMu.Unlock()
	s.mu.RUnlock()
	if err != nil {
		return false, nil, err
	}
	if !ok {
		return false, nil, nil
	}
	return true, func(uctx context.Context) error {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(uctx), 5*time.Second)
		defer cancel()
		s.mu.RLock()
		defer s.mu.RUnlock()
		s.auxMu.Lock()
		defer s.auxMu.Unlock()
		if s.closed || s.auxConn == nil {
			return nil
		}
		var unlocked bool
		if err := s.auxConn.QueryRow(cleanCtx, "SELECT pg_advisory_unlock($1)", key).Scan(&unlocked); err != nil {
			return err
		}
		if !unlocked {
			return fmt.Errorf("postgres: probe advisory lock was not held on unlock")
		}
		return nil
	}, nil
}

func (s *session) BeginAtomic(ctx context.Context) (provider.TxHandle, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.closed || s.migConn == nil {
		return nil, provider.ErrSessionClosed
	}
	tx, err := s.migConn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	var origXID string
	if s.readOnly {
		if err := tx.QueryRow(ctx, "SELECT COALESCE(pg_current_xact_id_if_assigned()::text, '')").Scan(&origXID); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("postgres: capture read-only transaction identity: %w", err)
		}
	} else {
		if err := tx.QueryRow(ctx, "SELECT pg_current_xact_id()::text").Scan(&origXID); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("postgres: capture transaction identity: %w", err)
		}
	}
	return &pgTxHandle{sess: s, tx: tx, origXID: origXID}, nil
}

func (s *session) ExecNonTx(ctx context.Context, query string, args ...any) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	if s.statementTimeout > 0 && len(args) == 0 {
		trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		if strings.EqualFold(trimmed, "RESET statement_timeout") {
			query = fmt.Sprintf("SET statement_timeout = %d", s.statementTimeout.Milliseconds())
		}
	}
	_, err := s.migConn.Exec(ctx, query, args...)
	return err
}

func (s *session) ExecuteTypedOp(_ context.Context, _ provider.TxHandle, op plan.TypedOperation, _ *provider.RuntimeState) error {
	return fmt.Errorf("postgres G1.2: unsupported typed op %s/%s", op.Kind, op.Target)
}

func (s *session) DiscardMigrationConn() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.migConn != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := s.migConn.Close(closeCtx)
		s.migConn = nil
		return err
	}
	return nil
}

func (s *session) createRevisionsSQL() (string, string) {
	sc := s.revSchema
	if sc == "" {
		sc = "atlas_schema_revisions"
	}
	createSchema := fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s;", quoteIdent(sc))
	createTbl := fmt.Sprintf(`
CREATE TABLE IF NOT EXISTS %s (
	version VARCHAR NOT NULL PRIMARY KEY,
	description VARCHAR NOT NULL,
	type BIGINT NOT NULL DEFAULT 2,
	applied BIGINT NOT NULL DEFAULT 0,
	total BIGINT NOT NULL DEFAULT 0,
	executed_at TIMESTAMPTZ NOT NULL,
	execution_time BIGINT NOT NULL,
	error TEXT NULL,
	error_stmt TEXT NULL,
	hash VARCHAR NOT NULL,
	partial_hashes JSONB NULL,
	operator_version VARCHAR NOT NULL
);`, s.revTableSQL())
	return createSchema, createTbl
}

func (s *session) EnsureTable(ctx context.Context, tx provider.TxHandle) error {
	createSchema, createTbl := s.createRevisionsSQL()
	if tx != nil {
		if err := tx.Exec(ctx, createSchema); err != nil {
			return err
		}
		return tx.Exec(ctx, createTbl)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	if _, err := s.migConn.Exec(ctx, createSchema); err != nil {
		return err
	}
	_, err := s.migConn.Exec(ctx, createTbl)
	return err
}

func (s *session) ListRevisions(ctx context.Context) ([]provider.Revision, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.auxMu.Lock()
	defer s.auxMu.Unlock()
	if s.closed || s.auxConn == nil {
		return nil, provider.ErrSessionClosed
	}
	rows, err := s.auxConn.Query(ctx, fmt.Sprintf(`
		SELECT version, description, type, applied, total, executed_at, execution_time,
		       COALESCE(error, ''), COALESCE(error_stmt, ''), hash, COALESCE(partial_hashes::text, '[]'), operator_version
		FROM %s ORDER BY version ASC`, s.revTableSQL()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []provider.Revision
	for rows.Next() {
		var r provider.Revision
		var partialJSON string
		if err := rows.Scan(&r.Version, &r.Description, &r.Type, &r.Applied, &r.Total,
			&r.ExecutedAt, &r.ExecutionTimeNS, &r.Error, &r.ErrorStmt, &r.Hash, &partialJSON, &r.OperatorVersion); err != nil {
			return nil, err
		}
		if partialJSON != "" && partialJSON != "null" {
			if err := unmarshalJSONStrings(partialJSON, &r.PartialHashes); err != nil {
				return nil, fmt.Errorf("postgres: decode partial_hashes for %q: %w", r.Version, err)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListRevisionsTx reads revisions INSIDE the active transaction (Parte A6).
func (s *session) ListRevisionsTx(ctx context.Context, tx provider.TxHandle) ([]provider.Revision, error) {
	pgTx, ok := tx.(*pgTxHandle)
	if !ok || pgTx == nil || pgTx.tx == nil {
		return s.ListRevisions(ctx)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.closed || s.migConn == nil {
		return nil, provider.ErrSessionClosed
	}
	rows, err := pgTx.tx.Query(ctx, fmt.Sprintf(`
		SELECT version, description, type, applied, total, executed_at, execution_time,
		       COALESCE(error, ''), COALESCE(error_stmt, ''), hash, COALESCE(partial_hashes::text, '[]'), operator_version
		FROM %s ORDER BY version ASC`, s.revTableSQL()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []provider.Revision
	for rows.Next() {
		var r provider.Revision
		var partialJSON string
		if err := rows.Scan(&r.Version, &r.Description, &r.Type, &r.Applied, &r.Total,
			&r.ExecutedAt, &r.ExecutionTimeNS, &r.Error, &r.ErrorStmt, &r.Hash, &partialJSON, &r.OperatorVersion); err != nil {
			return nil, err
		}
		if partialJSON != "" && partialJSON != "null" {
			if err := unmarshalJSONStrings(partialJSON, &r.PartialHashes); err != nil {
				return nil, fmt.Errorf("postgres: invalid partial_hashes JSON for version %q: %w", r.Version, err)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *session) RecordApplied(ctx context.Context, tx provider.TxHandle, rev provider.Revision) error {
	ph := "null"
	if len(rev.PartialHashes) > 0 && rev.Applied < rev.Total {
		b, err := marshalJSONStrings(rev.PartialHashes)
		if err != nil {
			return err
		}
		ph = b
	}
	// Parte A6: strict INSERT (never ON CONFLICT DO UPDATE) so duplicate version fails atomically.
	q := fmt.Sprintf(`INSERT INTO %s
		(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULL, NULL, $8, $9::jsonb, $10)`, s.revTableSQL())
	args := []any{rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC(), rev.ExecutionTimeNS, rev.Hash, ph, rev.OperatorVersion}
	if tx != nil {
		return tx.Exec(ctx, q, args...)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	_, err := s.migConn.Exec(ctx, q, args...)
	return err
}

func (s *session) RecordInProgress(ctx context.Context, rev provider.Revision) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	ph, err := marshalJSONStrings(rev.PartialHashes)
	if err != nil {
		return err
	}
	_, err = s.migConn.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s
		(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'stratum:in_progress', $8, $9, $10::jsonb, $11)
		ON CONFLICT (version) DO UPDATE SET
			description=excluded.description,
			type=excluded.type,
			total=excluded.total,
			executed_at=excluded.executed_at,
			error='stratum:in_progress',
			error_stmt=excluded.error_stmt,
			hash=excluded.hash,
			operator_version=excluded.operator_version`, s.revTableSQL()),
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC(), rev.ExecutionTimeNS, rev.ErrorStmt, rev.Hash, ph, rev.OperatorVersion)
	return err
}

func (s *session) RecordStepApplied(ctx context.Context, version string, applied int, stmtHash string, elapsedNS int64) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	tag, err := s.migConn.Exec(ctx, fmt.Sprintf(`
		UPDATE %s
		SET
			applied = $1,
			partial_hashes = CASE
				WHEN $1 >= total THEN NULL
				WHEN $2 != '' THEN COALESCE(partial_hashes, '[]'::jsonb) || to_jsonb($2::text)
				ELSE partial_hashes
			END,
			execution_time = execution_time + $3,
			error = CASE WHEN $1 >= total THEN NULL ELSE 'stratum:in_progress' END,
			error_stmt = NULL
		WHERE version = $4`, s.revTableSQL()),
		applied, stmtHash, elapsedNS, version)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("postgres: revision %q not found", version)
	}
	return nil
}

// RecordStepAppliedTx atomically records a single statement checkpoint inside tx (Parte A4).
func (s *session) RecordStepAppliedTx(ctx context.Context, tx provider.TxHandle, rev provider.Revision, stmtHash string) error {
	if tx == nil {
		return fmt.Errorf("postgres: RecordStepAppliedTx requires non-nil tx")
	}
	var phVal any
	var errVal any
	if rev.Applied < rev.Total {
		errVal = "stratum:in_progress"
		if stmtHash != "" {
			encoded, err := marshalJSONStrings([]string{stmtHash})
			if err != nil {
				return err
			}
			phVal = encoded
		}
	}
	return tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s AS r
		(version, description, type, applied, total, executed_at, execution_time, error, error_stmt, hash, partial_hashes, operator_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULL, $9, $10::jsonb, $11)
		ON CONFLICT (version) DO UPDATE SET
			applied = excluded.applied,
			total = excluded.total,
			hash = CASE WHEN excluded.hash != '' THEN excluded.hash ELSE r.hash END,
			partial_hashes = CASE
				WHEN excluded.applied >= excluded.total THEN NULL
				WHEN $12 != '' THEN COALESCE(r.partial_hashes, '[]'::jsonb) || to_jsonb($12::text)
				ELSE r.partial_hashes
			END,
			execution_time = r.execution_time + excluded.execution_time,
			error = CASE WHEN excluded.applied >= excluded.total THEN NULL ELSE 'stratum:in_progress' END,
			error_stmt = NULL`, s.revTableSQL()),
		rev.Version, rev.Description, rev.Type, rev.Applied, rev.Total,
		rev.ExecutedAt.UTC(), rev.ExecutionTimeNS, errVal, rev.Hash, phVal, rev.OperatorVersion, stmtHash)
}

func (s *session) RecordFailure(ctx context.Context, rev provider.Revision) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.migMu.Lock()
	defer s.migMu.Unlock()
	if s.closed || s.migConn == nil {
		return provider.ErrSessionClosed
	}
	tag, err := s.migConn.Exec(ctx, fmt.Sprintf(`
		UPDATE %s
		SET error = $1, error_stmt = $2, execution_time = execution_time + $3
		WHERE version = $4`, s.revTableSQL()), rev.Error, rev.ErrorStmt, rev.ExecutionTimeNS, rev.Version)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("postgres: RecordFailure updated 0 rows for version %q", rev.Version)
	}
	return nil
}

type pgTxHandle struct {
	sess    *session
	tx      pgx.Tx
	origXID string
	done    bool
}

// VerifySameTx confirms PostgreSQL is still inside the exact same transaction opened by
// BeginAtomic by checking TxStatus == 'T' and comparing pg_current_xact_id() (Parte A3).
func (t *pgTxHandle) VerifySameTx(ctx context.Context) error {
	if t.sess != nil {
		t.sess.mu.RLock()
		defer t.sess.mu.RUnlock()
		t.sess.migMu.Lock()
		defer t.sess.migMu.Unlock()
	}
	if t.done {
		return fmt.Errorf("%w: postgres transaction is already closed", provider.ErrAmbiguousStep)
	}
	if t.sess != nil {
		c := t.sess.migConn
		if c == nil || c.PgConn().TxStatus() != 'T' {
			return fmt.Errorf("%w: postgres connection is no longer in an active transaction", provider.ErrAmbiguousStep)
		}
	}
	var curXID string
	if err := t.tx.QueryRow(ctx, "SELECT pg_current_xact_id()::text").Scan(&curXID); err != nil {
		return fmt.Errorf("%w: postgres failed to verify transaction identity: %v", provider.ErrAmbiguousStep, err)
	}
	if curXID != t.origXID {
		return fmt.Errorf("%w: postgres transaction identity changed (orig=%s, cur=%s)", provider.ErrAmbiguousStep, t.origXID, curXID)
	}
	return nil
}

func (t *pgTxHandle) Exec(ctx context.Context, query string, args ...any) error {
	if t.sess != nil {
		t.sess.mu.RLock()
		defer t.sess.mu.RUnlock()
		t.sess.migMu.Lock()
		defer t.sess.migMu.Unlock()
	}
	_, err := t.tx.Exec(ctx, query, args...)
	return err
}

type lockedPGRowScanner struct {
	sess  *session
	tx    pgx.Tx
	ctx   context.Context
	query string
	args  []any
}

func (r *lockedPGRowScanner) Scan(dest ...any) error {
	if r.sess != nil {
		r.sess.mu.RLock()
		defer r.sess.mu.RUnlock()
		r.sess.migMu.Lock()
		defer r.sess.migMu.Unlock()
		if r.sess.closed || r.sess.migConn == nil {
			return provider.ErrSessionClosed
		}
	}
	if r.tx == nil {
		return pgx.ErrTxClosed
	}
	return r.tx.QueryRow(r.ctx, r.query, r.args...).Scan(dest...)
}

func (t *pgTxHandle) QueryRow(ctx context.Context, query string, args ...any) provider.RowScanner {
	return &lockedPGRowScanner{
		sess:  t.sess,
		tx:    t.tx,
		ctx:   ctx,
		query: query,
		args:  args,
	}
}

type lockedPGAuxRowScanner struct {
	sess  *session
	ctx   context.Context
	query string
	args  []any
}

func (r *lockedPGAuxRowScanner) Scan(dest ...any) error {
	if r.sess == nil {
		return provider.ErrSessionClosed
	}
	r.sess.mu.RLock()
	defer r.sess.mu.RUnlock()
	r.sess.auxMu.Lock()
	defer r.sess.auxMu.Unlock()
	if r.sess.closed || r.sess.auxConn == nil {
		return provider.ErrSessionClosed
	}
	return r.sess.auxConn.QueryRow(r.ctx, r.query, r.args...).Scan(dest...)
}

// QueryRowNonTx executes a read-only query on auxConn without opening a transaction (PQ-PROV-05).
func (s *session) QueryRowNonTx(ctx context.Context, query string, args ...any) provider.RowScanner {
	return &lockedPGAuxRowScanner{
		sess:  s,
		ctx:   ctx,
		query: query,
		args:  args,
	}
}

func pgServerVersionFromConn(ctx context.Context, conn *pgx.Conn) (string, error) {
	if conn != nil && conn.PgConn() != nil {
		if v := strings.TrimSpace(conn.PgConn().ParameterStatus("server_version")); v != "" {
			return v, nil
		}
	}
	var verStr string
	if err := conn.QueryRow(ctx, "SHOW server_version").Scan(&verStr); err != nil {
		return "", err
	}
	return verStr, nil
}
func (t *pgTxHandle) Commit(ctx context.Context) error {
	if t.sess != nil {
		t.sess.mu.RLock()
		t.sess.migMu.Lock()
	}
	if t.done {
		if t.sess != nil {
			t.sess.migMu.Unlock()
			t.sess.mu.RUnlock()
		}
		return pgx.ErrTxClosed
	}
	err := t.tx.Commit(ctx)
	t.done = true
	if err == nil {
		if t.sess != nil {
			t.sess.migMu.Unlock()
			t.sess.mu.RUnlock()
		}
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		needDiscard := false
		if t.sess != nil {
			if c := t.sess.migConn; c != nil && c.PgConn().TxStatus() != 'I' {
				cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = t.tx.Rollback(cleanCtx)
				cancel()
				if c.PgConn().TxStatus() != 'I' {
					needDiscard = true
				}
			}
			t.sess.migMu.Unlock()
			t.sess.mu.RUnlock()
			if needDiscard {
				_ = t.sess.DiscardMigrationConn()
			}
		}
		return err
	}
	if t.sess != nil {
		t.sess.migMu.Unlock()
		t.sess.mu.RUnlock()
		// Unknown COMMIT outcome (network drop, EOF, canceled context): discard connection & fail closed (Parte A2).
		_ = t.sess.DiscardMigrationConn()
	}
	return fmt.Errorf("%w: postgres commit outcome unknown: %v", provider.ErrAmbiguousStep, err)
}
func (t *pgTxHandle) Rollback(ctx context.Context) error {
	if t.sess != nil {
		t.sess.mu.RLock()
		t.sess.migMu.Lock()
	}
	if t.done {
		if t.sess != nil {
			t.sess.migMu.Unlock()
			t.sess.mu.RUnlock()
		}
		return nil
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := t.tx.Rollback(cleanCtx)
	t.done = true
	needDiscard := false
	if t.sess != nil {
		if c := t.sess.migConn; c != nil && c.PgConn().TxStatus() != 'I' {
			needDiscard = true
		}
		t.sess.migMu.Unlock()
		t.sess.mu.RUnlock()
		if needDiscard {
			_ = t.sess.DiscardMigrationConn()
		}
	}
	if errors.Is(err, pgx.ErrTxClosed) {
		return nil
	}
	return err
}

func balancedParens(s string) bool {
	depth := 0
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if c == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					inStr = false
				}
			}
			continue
		}
		switch c {
		case '\'':
			inStr = true
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0 && !inStr
}
