package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"stratum/pkg/config"
	"stratum/pkg/executor"
	"stratum/pkg/migdir"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/registry"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/sqlcheck"
)

// defaultCLILockName is shared across migrate apply, migrate down, and schema apply
// so concurrent destructive/migration operations mutually exclude each other.
const defaultCLILockName = "atlas_migrate_execute"

const defaultMigrateLockTimeout = 10 * time.Second

type migrateStatusReport struct {
	Status  string              `json:"status"`
	Current string              `json:"current"`
	Next    string              `json:"next"`
	Applied []string            `json:"applied"`
	Pending []string            `json:"pending"`
	Total   int                 `json:"total"`
	Error   string              `json:"error,omitempty"`
	Files   []provider.Revision `json:"revisions,omitempty"`
}

type migrateApplyReport struct {
	DryRun     bool     `json:"dry_run,omitempty"`
	Baseline   string   `json:"baseline,omitempty"`
	PlanHash   string   `json:"plan_hash,omitempty"`
	BackupPath string   `json:"backup_path,omitempty"`
	Applied    []string `json:"applied"`
	Skipped    []string `json:"skipped,omitempty"`
	Current    string   `json:"current,omitempty"`
}

func resolveLiveTargetURL(args []string, envObj *config.Env, cmdName string) (string, string, error) {
	rawURL := flagValue(args, "--url", "-u")
	if rawURL == "" && envObj != nil {
		rawURL = envObj.URL
	}
	if strings.TrimSpace(rawURL) == "" {
		rawURL = fallbackTargetURL()
	}
	if strings.TrimSpace(rawURL) == "" {
		return "", "", fmt.Errorf("flag --url (-u), env.url ou STRATUM_URL/DATABASE_URL é obrigatória para %s", cmdName)
	}
	if strings.HasPrefix(rawURL, "env://") {
		res, err := resolveEnvURIs([]string{rawURL}, envObj)
		if err != nil {
			return "", "", err
		}
		rawURL = res[0]
	}
	if strings.Contains(strings.ToLower(rawURL), "atlas://") {
		return "", "", fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
	}
	dialect, err := registry.DialectForURI(rawURL)
	if err != nil {
		return "", "", err
	}
	if dialect == "" {
		return "", "", fmt.Errorf("%s exige uma URL de banco de dados (sqlite://, postgres://, postgresql://, libsql://, d1:// ou turso://)", cmdName)
	}
	return rawURL, dialect, nil
}

func openValidatedMigDir(args []string, proj *config.Project, envObj *config.Env, dialect string) (*migdir.LocalDir, []*migdir.File, map[string]string, error) {
	dirURI, dirFromConfig, err := resolveMigrationDirURI(args, envObj)
	if err != nil {
		return nil, nil, nil, err
	}
	dir, err := migdir.Open(dirURI)
	if err != nil {
		return nil, nil, nil, err
	}
	if dirFromConfig && !filepath.IsAbs(dir.Path) && proj != nil && proj.BaseDir != "" {
		dir.Path = filepath.Join(proj.BaseDir, dir.Path)
	}
	if !dir.Exists() {
		return nil, nil, nil, fmt.Errorf("diretório de migrations %q não encontrado", dir.Path)
	}
	files, err := dir.Files()
	if err != nil {
		return nil, nil, nil, err
	}
	if _, err := migdir.ValidateDirFiles(dir, files, dialect); err != nil {
		return nil, nil, nil, err
	}
	hf, err := migdir.NewHashFile(files)
	if err != nil {
		return nil, nil, nil, err
	}
	fileHashes := make(map[string]string, len(hf))
	for _, e := range hf {
		fileHashes[e.N] = e.H
	}
	return dir, files, fileHashes, nil
}

func isMissingSQLiteFile(dialect, rawURL string) bool {
	if !strings.EqualFold(dialect, "sqlite") {
		return false
	}
	u := strings.TrimSpace(rawURL)
	low := strings.ToLower(u)
	if strings.Contains(low, "mode=memory") || low == ":memory:" || strings.HasSuffix(low, "://:memory:") {
		return false
	}
	path := u
	if strings.HasPrefix(low, "sqlite3://") {
		path = u[len("sqlite3://"):]
	} else if strings.HasPrefix(low, "sqlite://") {
		path = u[len("sqlite://"):]
	}
	if strings.HasPrefix(strings.ToLower(path), "file:") {
		path = path[len("file:"):]
	}
	if idx := strings.Index(path, "?"); idx != -1 {
		path = path[:idx]
	}
	if path == "" || path == ":memory:" {
		return false
	}
	_, err := os.Stat(path)
	return os.IsNotExist(err)
}

func isMissingRevisionsTableErr(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "42P01" || pgErr.Code == "3F000"
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "no such table") && strings.Contains(low, "atlas_schema_revisions")
}

func readRevisionsReadOnly(ctx context.Context, rs provider.RevisionStore) ([]provider.Revision, error) {
	revs, err := rs.ListRevisions(ctx)
	if err != nil {
		if isMissingRevisionsTableErr(err) {
			return nil, nil
		}
		return nil, err
	}
	return revs, nil
}

func isSQLiteFamilyDialect(dialect string) bool {
	return strings.EqualFold(dialect, "sqlite") ||
		strings.EqualFold(dialect, "libsql") ||
		strings.EqualFold(dialect, "turso") ||
		strings.EqualFold(dialect, "d1")
}

// openBusyTimeout maps an explicit --lock-timeout 0s to time.Nanosecond so SQLite
// sets PRAGMA busy_timeout = 0 instead of falling back to the 5000ms unset default.
func openBusyTimeout(lockTimeoutStr string, lockTimeout time.Duration) time.Duration {
	if strings.TrimSpace(lockTimeoutStr) != "" && lockTimeout == 0 {
		return time.Nanosecond
	}
	return 0
}

func validateRevisionsSchema(dialect, revSchema string) error {
	if revSchema == "" {
		return nil
	}
	if isSQLiteFamilyDialect(dialect) && !strings.EqualFold(revSchema, "main") {
		return fmt.Errorf("--revisions-schema %q não é suportado no dialeto SQLite (use vazio ou 'main')", revSchema)
	}
	return nil
}

type migPlanState struct {
	applied        []string
	pending        []*migdir.File
	skipped        []string
	maxApplied     string
	openError      string
	maxBaseline    string
	revByVersion   map[string]provider.Revision
	hasAnyRevision bool
}

func computeMigrationPlan(files []*migdir.File, revs []provider.Revision, execOrder, pendingBaseline string) (*migPlanState, error) {
	st := &migPlanState{
		applied:        []string{},
		pending:        []*migdir.File{},
		revByVersion:   make(map[string]provider.Revision, len(revs)),
		hasAnyRevision: len(revs) > 0,
	}
	for _, r := range revs {
		st.revByVersion[r.Version] = r
		if (r.Type & provider.RevisionTypeBaseline) != 0 {
			if r.Error != "" && st.openError == "" {
				st.openError = fmt.Sprintf("baseline %s: %s", r.Version, r.Error)
			}
			if r.Version > st.maxBaseline {
				st.maxBaseline = r.Version
			}
			if r.Error == "" && r.Version > st.maxApplied {
				st.maxApplied = r.Version
			}
			continue
		}
		// Track maxApplied across all completed DB revisions, even if a file was removed locally.
		if (r.Type&provider.RevisionTypeResolved) != 0 || (r.Error == "" && ((r.Total > 0 && r.Applied >= r.Total) || (r.Total == 0 && r.Hash != ""))) {
			if r.Version > st.maxApplied {
				st.maxApplied = r.Version
			}
		}
	}
	effectiveBaseline := st.maxBaseline
	if pendingBaseline != "" && pendingBaseline > effectiveBaseline {
		effectiveBaseline = pendingBaseline
	}
	if effectiveBaseline > st.maxApplied {
		st.maxApplied = effectiveBaseline
	}

	if len(revs) == 0 && effectiveBaseline == "" {
		files = migdir.EffectiveReplayFiles(files)
	}
	var latestAppliedCheckpoint string
	for _, f := range files {
		if !f.IsCheckpoint() {
			continue
		}
		if _, ok := st.revByVersion[f.Version]; ok && f.Version > latestAppliedCheckpoint {
			latestAppliedCheckpoint = f.Version
		}
	}
	var rawPending []*migdir.File
	for _, f := range files {
		if len(revs) > 0 && f.IsCheckpoint() {
			if _, ok := st.revByVersion[f.Version]; !ok {
				continue
			}
		}
		if latestAppliedCheckpoint != "" && f.Version < latestAppliedCheckpoint {
			if _, hasRev := st.revByVersion[f.Version]; !hasRev {
				st.applied = append(st.applied, f.Version)
				if f.Version > st.maxApplied {
					st.maxApplied = f.Version
				}
				continue
			}
		}
		if effectiveBaseline != "" && f.Version <= effectiveBaseline {
			st.applied = append(st.applied, f.Version)
			if f.Version > st.maxApplied {
				st.maxApplied = f.Version
			}
			continue
		}
		if r, ok := st.revByVersion[f.Version]; ok {
			isComplete := (r.Type&provider.RevisionTypeResolved) != 0 || (r.Error == "" && ((r.Total > 0 && r.Applied >= r.Total) || (r.Total == 0 && r.Hash != "")))
			if isComplete {
				st.applied = append(st.applied, f.Version)
				if f.Version > st.maxApplied {
					st.maxApplied = f.Version
				}
				continue
			}
			if r.Error != "" && st.openError == "" {
				st.openError = fmt.Sprintf("version %s: %s", r.Version, r.Error)
			}
		}
		rawPending = append(rawPending, f)
	}

	for _, f := range rawPending {
		_, hasPartial := st.revByVersion[f.Version]
		isOutOfOrder := st.maxApplied != "" && f.Version < st.maxApplied && !hasPartial
		if isOutOfOrder {
			switch execOrder {
			case "linear":
				return nil, fmt.Errorf("migration %q (%s) está fora de ordem (última aplicada: %s); use --exec-order non-linear ou linear-skip", f.Name, f.Version, st.maxApplied)
			case "linear-skip":
				st.skipped = append(st.skipped, f.Version)
				continue
			case "non-linear":
				// allowed
			}
		}
		st.pending = append(st.pending, f)
	}
	return st, nil
}

func runMigrateStatus(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	_ = stderr
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	targetURL, dialect, err := resolveLiveTargetURL(args, envObj, "migrate status")
	if err != nil {
		return err
	}
	revSchema := flagValue(args, "--revisions-schema", "")
	format := flagValue(args, "--format", "")
	if envObj != nil {
		if revSchema == "" {
			revSchema = envObj.Migration.RevisionsSchema
		}
		if format == "" {
			format = envObj.Format.MigrateStatus
		}
	}
	if err := validateRevisionsSchema(dialect, revSchema); err != nil {
		return err
	}
	_, files, _, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}

	var revs []provider.Revision
	if !isMissingSQLiteFile(dialect, targetURL) {
		p, err := registry.OpenProvider(dialect)
		if err != nil {
			return err
		}
		sess, err := p.Open(ctx, targetURL, provider.OpenOptions{
			ReadOnly:        true,
			RevisionsSchema: revSchema,
		})
		if err != nil {
			return fmt.Errorf("migrate status: abrir conexão: %w", err)
		}
		defer func() { _ = sess.Close(context.WithoutCancel(ctx)) }()

		revs, err = readRevisionsReadOnly(ctx, sess.RevisionStore())
		if err != nil {
			return fmt.Errorf("migrate status: ler revisões: %w", err)
		}
	}

	// Status inspects all pending files without failing on out-of-order (non-linear view).
	st, err := computeMigrationPlan(files, revs, "non-linear", "")
	if err != nil {
		return err
	}
	pendingVers := make([]string, 0, len(st.pending))
	for _, f := range st.pending {
		pendingVers = append(pendingVers, f.Version)
	}

	rep := migrateStatusReport{
		Status:  "OK",
		Current: st.maxApplied,
		Next:    "Already at latest version",
		Applied: st.applied,
		Pending: pendingVers,
		Total:   len(files),
		Error:   st.openError,
		Files:   revs,
	}
	if rep.Current == "" {
		rep.Current = "No migration applied yet"
	}
	if len(pendingVers) > 0 {
		rep.Status = "PENDING"
		rep.Next = pendingVers[0]
	}
	if st.openError != "" {
		rep.Status = "PENDING"
	}

	if strings.EqualFold(strings.TrimSpace(format), "json") {
		return writeJSONOutput(stdout, rep)
	}
	if format != "" && !strings.EqualFold(strings.TrimSpace(format), "text") {
		return fmt.Errorf("formato não suportado em migrate status: %q (use text ou json)", format)
	}

	fmt.Fprintf(stdout, "Migration Status: %s\n", rep.Status)
	fmt.Fprintf(stdout, "  -- Current Version: %s\n", rep.Current)
	fmt.Fprintf(stdout, "  -- Next Version:    %s\n", rep.Next)
	fmt.Fprintf(stdout, "  -- Executed Files:  %d\n", len(rep.Applied))
	fmt.Fprintf(stdout, "  -- Pending Files:   %d\n", len(rep.Pending))
	if rep.Error != "" {
		fmt.Fprintf(stdout, "  -- Last Error:      %s\n", rep.Error)
	}
	return nil
}

func runMigrateApply(ctx context.Context, args []string, rawCount string, stdout, stderr io.Writer) error {
	_ = stderr
	var limit int
	if rawCount != "" {
		n, err := strconv.Atoi(rawCount)
		if err != nil || n <= 0 {
			return fmt.Errorf("migrate apply: argumento [count] deve ser um inteiro positivo (>= 1), recebido %q", rawCount)
		}
		limit = n
	}

	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	targetURL, dialect, err := resolveLiveTargetURL(args, envObj, "migrate apply")
	if err != nil {
		return err
	}

	revSchema := flagValue(args, "--revisions-schema", "")
	lockTimeoutStr := flagValue(args, "--lock-timeout", "")
	txMode := strings.ToLower(strings.TrimSpace(flagValue(args, "--tx-mode", "")))
	execOrder := strings.ToLower(strings.TrimSpace(flagValue(args, "--exec-order", "")))
	baseline := strings.TrimSpace(flagValue(args, "--baseline", ""))
	allowDirty := getBoolFlag(args, "--allow-dirty")
	dryRun := getBoolFlag(args, "--dry-run")
	expectPlanHash := strings.TrimSpace(flagValue(args, "--expect-plan-hash", ""))
	allowAttach := getBoolFlag(args, "--allow-attach")
	noBackup := getBoolFlag(args, "--no-backup")
	format := flagValue(args, "--format", "")

	if envObj != nil {
		if revSchema == "" {
			revSchema = envObj.Migration.RevisionsSchema
		}
		if lockTimeoutStr == "" {
			lockTimeoutStr = envObj.Migration.LockTimeout
		}
		if execOrder == "" {
			execOrder = strings.ToLower(strings.TrimSpace(envObj.Migration.ExecOrder))
		}
		if baseline == "" {
			baseline = strings.TrimSpace(envObj.Migration.Baseline)
		}
		if format == "" {
			format = envObj.Format.MigrateApply
		}
	}
	if txMode == "" {
		txMode = "file"
	}
	if txMode != "file" && txMode != "none" {
		return fmt.Errorf("migrate apply: --tx-mode inválido %q (suportados: file, none)", txMode)
	}
	if execOrder == "" {
		execOrder = "linear"
	}
	if execOrder != "linear" && execOrder != "linear-skip" && execOrder != "non-linear" {
		return fmt.Errorf("migrate apply: --exec-order inválido %q (suportados: linear, linear-skip, non-linear)", execOrder)
	}
	lockTimeout := defaultMigrateLockTimeout
	if lockTimeoutStr != "" {
		d, err := time.ParseDuration(lockTimeoutStr)
		if err != nil || d < 0 {
			return fmt.Errorf("migrate apply: --lock-timeout inválido %q (use duração não negativa, ex.: 10s)", lockTimeoutStr)
		}
		lockTimeout = d
	}
	if err := validateRevisionsSchema(dialect, revSchema); err != nil {
		return err
	}
	if format != "" && !strings.EqualFold(strings.TrimSpace(format), "text") && !strings.EqualFold(strings.TrimSpace(format), "json") {
		return fmt.Errorf("formato não suportado em migrate apply: %q (use text ou json)", format)
	}

	_, files, fileHashes, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}

	var baselineFile *migdir.File
	if baseline != "" {
		for _, f := range files {
			if f.Version == baseline {
				baselineFile = f
				break
			}
		}
		if baselineFile == nil {
			return fmt.Errorf("migrate apply: versão --baseline %q não encontrada no diretório de migrations", baseline)
		}
	}

	var (
		sess provider.Session
		revs []provider.Revision
	)
	missingDrySQLite := dryRun && isMissingSQLiteFile(dialect, targetURL)
	if !missingDrySQLite {
		p, err := registry.OpenProvider(dialect)
		if err != nil {
			return err
		}
		openOpts := provider.OpenOptions{
			ReadOnly:        dryRun,
			LockTimeout:     lockTimeout,
			BusyTimeout:     openBusyTimeout(lockTimeoutStr, lockTimeout),
			RevisionsSchema: revSchema,
			AllowAttach:     allowAttach,
		}
		sess, err = p.Open(ctx, targetURL, openOpts)
		if err != nil {
			return fmt.Errorf("migrate apply: abrir conexão: %w", err)
		}
		defer func() { _ = sess.Close(context.WithoutCancel(ctx)) }()

		if !dryRun {
			unlock, err := sess.Locker().Acquire(ctx, defaultCLILockName, lockTimeout)
			if err != nil {
				return fmt.Errorf("migrate apply: adquirir lock: %w", err)
			}
			defer func() { _ = unlock(context.WithoutCancel(ctx)) }()
		}

		revs, err = readRevisionsReadOnly(ctx, sess.RevisionStore())
		if err != nil {
			return fmt.Errorf("migrate apply: ler revisões: %w", err)
		}
	}

	if baseline != "" && len(revs) > 0 {
		return fmt.Errorf("migrate apply: --baseline não pode ser usado quando já existem revisões aplicadas (%d encontradas)", len(revs))
	}
	if !missingDrySQLite && len(revs) == 0 && !allowDirty && baseline == "" {
		empty, err := sess.Inspector().IsEmptyForDev(ctx)
		if err != nil {
			return fmt.Errorf("migrate apply: verificar estado limpo do banco: %w", err)
		}
		if !empty {
			return fmt.Errorf("migrate apply: database is not clean (objetos pré-existentes encontrados sem revisões); use --allow-dirty ou --baseline <versão>")
		}
	}

	st, err := computeMigrationPlan(files, revs, execOrder, baseline)
	if err != nil {
		return err
	}

	toApply := st.pending
	if limit > 0 && len(toApply) > limit {
		toApply = toApply[:limit]
	}

	var migPlan *plan.ExecutionPlan
	if missingDrySQLite {
		if expectPlanHash != "" {
			return fmt.Errorf("%w: cannot verify --expect-plan-hash during --dry-run on a non-existent SQLite database file (create the file first so TargetIdentity is stable)", plan.ErrHashMismatch)
		}
	} else {
		migPlan, err = buildMigrateExecutionPlan(ctx, sess, dialect, targetURL, baseline, txMode, execOrder, toApply)
		if err != nil {
			return fmt.Errorf("migrate apply: construir plano: %w", err)
		}
		if expectPlanHash != "" {
			if err := plan.VerifyExpectedHash(migPlan, expectPlanHash); err != nil {
				return err
			}
		}
	}
	planHash := ""
	if migPlan != nil {
		planHash = migPlan.PlanHash
	}

	if dryRun {
		planned := make([]string, 0, len(toApply))
		for _, f := range toApply {
			planned = append(planned, f.Version)
		}
		if strings.EqualFold(strings.TrimSpace(format), "json") {
			return writeJSONOutput(stdout, migrateApplyReport{
				DryRun:   true,
				Baseline: baseline,
				PlanHash: planHash,
				Applied:  planned,
				Skipped:  st.skipped,
				Current:  st.maxApplied,
			})
		}
		if planHash != "" {
			fmt.Fprintf(stdout, "-- PlanHash: %s\n", planHash)
		}
		if baseline != "" {
			fmt.Fprintf(stdout, "-- [dry-run] baseline version %s\n", baseline)
		}
		if len(toApply) == 0 {
			fmt.Fprintln(stdout, "No migration files to execute")
			return nil
		}
		for _, f := range toApply {
			fmt.Fprintf(stdout, "-- [dry-run] %s\n%s\n", f.Name, strings.TrimSpace(string(f.Bytes)))
		}
		return nil
	}

	if baseline != "" {
		if err := recordBaselineRevision(ctx, sess, baselineFile, fileHashes[baselineFile.Name]); err != nil {
			return fmt.Errorf("migrate apply: gravar baseline %s: %w", baseline, err)
		}
	}

	if len(toApply) == 0 {
		if strings.EqualFold(strings.TrimSpace(format), "json") {
			return writeJSONOutput(stdout, migrateApplyReport{
				Baseline: baseline,
				PlanHash: planHash,
				Applied:  []string{},
				Skipped:  st.skipped,
				Current:  st.maxApplied,
			})
		}
		if baseline != "" {
			fmt.Fprintf(stdout, "Baseline set to version %s. No migration files to execute\n", baseline)
			return nil
		}
		fmt.Fprintln(stdout, "No migration files to execute")
		return nil
	}

	var backupPath string
	if strings.EqualFold(dialect, "sqlite") && !noBackup && !isSQLiteMemoryURL(targetURL) {
		dbFile := extractSQLiteFilePath(targetURL)
		if dbFile != "" {
			bakDir := filepath.Join(filepath.Dir(dbFile), ".stratum-backups")
			bakName := fmt.Sprintf("%s.%s.bak.db", filepath.Base(dbFile), time.Now().UTC().Format("20060102T150405.000000000Z"))
			bakDest := filepath.Join(bakDir, bakName)
			bp, bErr := sqlite.BackupVacuumInto(ctx, sess, bakDest, sqlite.BackupOptions{})
			if bErr != nil {
				return fmt.Errorf("migrate apply: backup pré-migração SQLite falhou: %w", bErr)
			}
			backupPath = bp
		}
	}

	appliedVers := make([]string, 0, len(toApply))
	for _, f := range toApply {
		parsedStmts, err := migdir.SplitStatements(f, dialect)
		if err != nil {
			return fmt.Errorf("migrate apply: %s: %w", f.Name, err)
		}
		stmtTexts := make([]string, 0, len(parsedStmts))
		for _, ps := range parsedStmts {
			stmtTexts = append(stmtTexts, ps.Text)
		}
		fileHash := fileHashes[f.Name]
		useNonTx := (txMode == "none" || strings.EqualFold(f.TxMode(), "none")) && len(stmtTexts) > 0
		if useNonTx {
			if err := executor.ApplyNonTxWithResumeHash(ctx, sess, f.Version, f.Desc, fileHash, stmtTexts, buildCatalogProver(dialect, sess)); err != nil {
				return fmt.Errorf("migrate apply: %s: %w", f.Name, err)
			}
		} else {
			if err := executor.ApplyAtomicWithCheckpoint(ctx, sess, f.Version, f.Desc, fileHash, stmtTexts); err != nil {
				return fmt.Errorf("migrate apply: %s: %w", f.Name, err)
			}
		}
		appliedVers = append(appliedVers, f.Version)
	}

	lastApplied := st.maxApplied
	for _, v := range appliedVers {
		if v > lastApplied {
			lastApplied = v
		}
	}
	if strings.EqualFold(strings.TrimSpace(format), "json") {
		return writeJSONOutput(stdout, migrateApplyReport{
			Baseline:   baseline,
			PlanHash:   planHash,
			BackupPath: backupPath,
			Applied:    appliedVers,
			Skipped:    st.skipped,
			Current:    lastApplied,
		})
	}
	for _, f := range toApply {
		fmt.Fprintf(stdout, "Migrating to version %s (%s)\n", f.Version, f.Name)
	}
	fmt.Fprintf(stdout, "Applied %d migration(s); current version: %s\n", len(appliedVers), lastApplied)
	return nil
}

func recordBaselineRevision(ctx context.Context, sess provider.Session, f *migdir.File, fileHash string) error {
	rs := sess.RevisionStore()
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()
	if err := rs.EnsureTable(ctx, tx); err != nil {
		return err
	}
	if err := rs.RecordApplied(ctx, tx, provider.Revision{
		Version:         f.Version,
		Description:     f.Desc,
		Type:            provider.RevisionTypeBaseline,
		Applied:         0,
		Total:           0,
		ExecutedAt:      time.Now().UTC(),
		Hash:            strings.TrimPrefix(fileHash, "h1:"),
		OperatorVersion: "stratum-" + Version,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	committed = true
	return nil
}

func buildMigrateExecutionPlan(ctx context.Context, sess provider.Session, dialect, targetURL, baseline, txMode, execOrder string, toApply []*migdir.File) (*plan.ExecutionPlan, error) {
	groups := make([]plan.PlanGroup, 0, len(toApply))
	for _, f := range toApply {
		stmts, err := migdir.SplitStatements(f, dialect)
		if err != nil {
			return nil, err
		}
		fileTx := plan.TxModeAtomicTx
		if txMode == "none" || strings.EqualFold(f.TxMode(), "none") {
			fileTx = plan.TxModeNone
		}
		ops := make([]plan.Operation, 0, len(stmts))
		for _, s := range stmts {
			ops = append(ops, plan.Operation{
				SQL:        s.Text,
				DisplaySQL: s.Text,
			})
		}
		groups = append(groups, plan.PlanGroup{
			ID:         f.Name,
			TxMode:     fileTx,
			Operations: ops,
		})
	}
	var tid plan.TargetIdentity
	if sess != nil {
		var err error
		tid, err = sess.Identity(ctx)
		if err != nil {
			return nil, fmt.Errorf("target identity: %w", err)
		}
	} else {
		tid = plan.TargetIdentity{Dialect: dialect, Engine: dialect, DatabaseID: sanitizeTargetForPlan(targetURL)}
	}
	ep := &plan.ExecutionPlan{
		SchemaVersion:  plan.SchemaVersion,
		ToolVersion:    Version,
		TargetIdentity: tid,
		DesiredStateRef: plan.DesiredStateRef{
			Kind: "dir",
			URI:  fmt.Sprintf("baseline=%s;tx=%s;order=%s", baseline, txMode, execOrder),
		},
		Groups: groups,
	}
	if err := plan.Seal(ep); err != nil {
		return nil, err
	}
	return ep, nil
}

func sanitizeTargetForPlan(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Scheme != "" {
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		return u.String()
	}
	if idx := strings.Index(rawURL, "://"); idx != -1 {
		scheme := rawURL[:idx+3]
		rest := rawURL[idx+3:]
		if at := strings.LastIndex(rest, "@"); at != -1 {
			rest = rest[at+1:]
		}
		if q := strings.Index(rest, "?"); q != -1 {
			rest = rest[:q]
		}
		return scheme + rest
	}
	return rawURL
}

func isSQLiteMemoryURL(rawURL string) bool {
	low := strings.ToLower(strings.TrimSpace(rawURL))
	return low == ":memory:" || strings.Contains(low, "mode=memory") || strings.HasSuffix(low, "://:memory:")
}

func extractSQLiteFilePath(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	low := strings.ToLower(u)
	if strings.HasPrefix(low, "sqlite3://") {
		u = u[len("sqlite3://"):]
	} else if strings.HasPrefix(low, "sqlite://") {
		u = u[len("sqlite://"):]
	}
	u = strings.TrimPrefix(u, "file:")
	if idx := strings.IndexByte(u, '?'); idx >= 0 {
		u = u[:idx]
	}
	return u
}

// buildCatalogProver returns a conservative catalog prover for allowlisted CREATE TABLE/INDEX/VIEW
// statements stuck in stratum:in_progress during TxModeNone execution (Code Review MÉDIA #6 + ALTA-2).
func buildCatalogProver(dialect string, sess provider.Session) executor.ProveAppliedFunc {
	return func(ctx context.Context, stmt string) (bool, error) {
		toks, err := sqlcheck.Tokenize(dialect, stmt)
		if err != nil {
			return false, err
		}
		type tokItem struct {
			val    string
			quoted bool
		}
		var words []tokItem
		for _, tk := range toks {
			if tk.Kind == sqlcheck.TokWord || tk.Kind == sqlcheck.TokIdent {
				raw := tk.Val
				quoted := tk.Kind == sqlcheck.TokIdent
				words = append(words, tokItem{val: raw, quoted: quoted})
			} else if tk.Kind == sqlcheck.TokPunct && tk.Val == "." {
				words = append(words, tokItem{val: "."})
			}
		}
		if len(words) < 3 || !strings.EqualFold(words[0].val, "CREATE") {
			return false, nil
		}
		idx := 1
		// TEMP/TEMPORARY objects are session-scoped and cannot be proven across sessions.
		if idx < len(words) && (strings.EqualFold(words[idx].val, "TEMP") || strings.EqualFold(words[idx].val, "TEMPORARY")) {
			return false, nil
		}
		// Skip OR REPLACE (e.g., CREATE OR REPLACE VIEW)
		if idx+1 < len(words) && strings.EqualFold(words[idx].val, "OR") && strings.EqualFold(words[idx+1].val, "REPLACE") {
			idx += 2
		}
		if idx < len(words) && strings.EqualFold(words[idx].val, "UNIQUE") {
			idx++
		}
		if idx >= len(words) {
			return false, nil
		}
		kind := strings.ToUpper(words[idx].val)
		idx++
		if kind == "INDEX" && idx < len(words) && strings.EqualFold(words[idx].val, "CONCURRENTLY") {
			idx++
		}
		if idx+2 < len(words) &&
			strings.EqualFold(words[idx].val, "IF") &&
			strings.EqualFold(words[idx+1].val, "NOT") &&
			strings.EqualFold(words[idx+2].val, "EXISTS") {
			idx += 3
		}
		if idx >= len(words) {
			return false, nil
		}
		unquote := func(it tokItem) string {
			v := it.val
			if len(v) < 2 {
				return v
			}
			switch {
			case v[0] == '"' && v[len(v)-1] == '"':
				return strings.ReplaceAll(v[1:len(v)-1], `""`, `"`)
			case v[0] == '`' && v[len(v)-1] == '`':
				return strings.ReplaceAll(v[1:len(v)-1], "``", "`")
			case v[0] == '[' && v[len(v)-1] == ']':
				return v[1 : len(v)-1]
			default:
				return v
			}
		}
		targetSchema := ""
		schemaQuoted := false
		targetName := unquote(words[idx])
		nameQuoted := words[idx].quoted
		if idx+2 < len(words) && words[idx+1].val == "." {
			targetSchema = targetName
			schemaQuoted = nameQuoted
			targetName = unquote(words[idx+2])
			nameQuoted = words[idx+2].quoted
		}
		matchIdent := func(got, want string, quoted bool) bool {
			if quoted {
				return got == want
			}
			return strings.EqualFold(got, want)
		}
		realm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
		if err != nil {
			return false, err
		}
		defaultSchema := "main"
		if strings.EqualFold(dialect, "postgres") {
			defaultSchema = "public"
		}
		for _, sc := range realm.Schemas {
			if targetSchema != "" {
				if !matchIdent(sc.Name, targetSchema, schemaQuoted) {
					continue
				}
			} else if len(realm.Schemas) > 1 && !strings.EqualFold(sc.Name, defaultSchema) {
				// Avoid cross-schema false positives when statement did not qualify schema.
				continue
			}
			switch kind {
			case "TABLE":
				for _, t := range sc.Tables {
					if matchIdent(t.Name, targetName, nameQuoted) {
						return true, nil
					}
				}
			case "INDEX":
				for _, t := range sc.Tables {
					for _, ix := range t.Indexes {
						if matchIdent(ix.Name, targetName, nameQuoted) {
							return true, nil
						}
					}
				}
			case "VIEW":
				for _, v := range sc.Views {
					if matchIdent(v.Name, targetName, nameQuoted) {
						return true, nil
					}
				}
			}
		}
		return false, nil
	}
}
