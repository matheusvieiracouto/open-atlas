package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"stratum/pkg/config"
	"stratum/pkg/devdb"
	"stratum/pkg/diff"
	"stratum/pkg/migdir"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/registry"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

type migrateDownReport struct {
	DryRun     bool     `json:"dry_run,omitempty"`
	PlanHash   string   `json:"plan_hash,omitempty"`
	BackupPath string   `json:"backup_path,omitempty"`
	Reverted   []string `json:"reverted"`
	Current    string   `json:"current,omitempty"`
	Statements []string `json:"statements,omitempty"`
}

type migrateCheckpointReport struct {
	File    string `json:"file"`
	Version string `json:"version"`
	Path    string `json:"path"`
	Sum     string `json:"sum"`
}

type migrateRebaseEntry struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type migrateRebaseReport struct {
	Rebased []migrateRebaseEntry `json:"rebased"`
	Sum     string               `json:"sum"`
}

type migrateEditReport struct {
	File    string `json:"file"`
	Version string `json:"version"`
	Sum     string `json:"sum"`
}

type migrateRmReport struct {
	Removed []string `json:"removed"`
	Sum     string   `json:"sum"`
}

func inferMigDirDialect(args []string, envObj *config.Env) (string, error) {
	candidates := []string{}
	if u := strings.TrimSpace(flagValue(args, "--url", "-u")); u != "" {
		candidates = append(candidates, u)
	}
	if d := strings.TrimSpace(flagValue(args, "--dev-url", "")); d != "" {
		candidates = append(candidates, d)
	}
	if envObj != nil {
		if envObj.URL != "" {
			candidates = append(candidates, envObj.URL)
		}
		if envObj.Dev != "" {
			candidates = append(candidates, envObj.Dev)
		}
	}
	if len(candidates) == 0 {
		if fu := fallbackTargetURL(); fu != "" {
			candidates = append(candidates, fu)
		}
		if fd := fallbackDevURL(); fd != "" {
			candidates = append(candidates, fd)
		}
	}
	if len(candidates) == 0 {
		return "sqlite", nil
	}
	resolved, err := resolveEnvURIs(candidates, envObj)
	if err != nil {
		return "", err
	}
	for _, u := range resolved {
		if d, dErr := registry.DialectForURI(u); dErr == nil && d != "" {
			return d, nil
		}
	}
	return "sqlite", nil
}

// runMigrateDown implements CLI-13 (stratum migrate down [count]).
func runMigrateDown(ctx context.Context, args []string, rawCount string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	targetURL, dialect, err := resolveLiveTargetURL(args, envObj, "migrate down")
	if err != nil {
		return err
	}
	devURL := strings.TrimSpace(flagValue(args, "--dev-url", ""))
	toVersion := strings.TrimSpace(flagValue(args, "--to-version", ""))
	revSchema := strings.TrimSpace(flagValue(args, "--revisions-schema", ""))
	lockTimeoutStr := strings.TrimSpace(flagValue(args, "--lock-timeout", ""))
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	dryRun := getBoolFlag(args, "--dry-run")
	autoApprove := getBoolFlag(args, "--auto-approve")
	noBackup := getBoolFlag(args, "--no-backup")

	if envObj != nil {
		if devURL == "" {
			devURL = strings.TrimSpace(envObj.Dev)
		}
		if revSchema == "" {
			revSchema = envObj.Migration.RevisionsSchema
		}
		if lockTimeoutStr == "" {
			lockTimeoutStr = envObj.Migration.LockTimeout
		}
	}
	if devURL == "" {
		devURL = fallbackDevURL()
	}
	if devURL != "" && strings.HasPrefix(devURL, "env://") {
		dr, dErr := resolveEnvURIs([]string{devURL}, envObj)
		if dErr != nil {
			return dErr
		}
		devURL = dr[0]
	}
	if err := rejectAtlasCloudURIs(devURL); err != nil {
		return err
	}

	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em migrate down: %q (use text ou json)", format)
	}
	if err := validateRevisionsSchema(dialect, revSchema); err != nil {
		return err
	}
	if rawCount != "" && toVersion != "" {
		return fmt.Errorf("migrate down: não é possível informar [count] e --to-version simultaneamente")
	}

	count := 1
	if rawCount != "" {
		n, err := strconv.Atoi(rawCount)
		if err != nil || n <= 0 {
			return fmt.Errorf("migrate down: count inválido %q (deve ser inteiro >= 1)", rawCount)
		}
		count = n
	}

	lockTimeout := defaultMigrateLockTimeout
	if lockTimeoutStr != "" {
		d, err := time.ParseDuration(lockTimeoutStr)
		if err != nil || d < 0 {
			return fmt.Errorf("--lock-timeout inválido %q", lockTimeoutStr)
		}
		lockTimeout = d
	}

	if err := validateCLIDevURL(ctx, dialect, devURL, []string{targetURL}, stderr); err != nil {
		return err
	}

	_, files, _, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}
	fileByVersion := make(map[string]*migdir.File, len(files))
	for _, f := range files {
		fileByVersion[f.Version] = f
	}

	p, err := openCLIProvider(dialect, false)
	if err != nil {
		return err
	}
	sess, err := p.Open(ctx, targetURL, provider.OpenOptions{
		LockTimeout:     lockTimeout,
		BusyTimeout:     openBusyTimeout(lockTimeoutStr, lockTimeout),
		RevisionsSchema: revSchema,
	})
	if err != nil {
		return fmt.Errorf("migrate down: abrir destino: %w", err)
	}
	defer func() { _ = sess.Close(context.WithoutCancel(ctx)) }()

	var unlock provider.UnlockFunc
	if !dryRun && autoApprove {
		unlock, err = sess.Locker().Acquire(ctx, defaultCLILockName, lockTimeout)
		if err != nil {
			return fmt.Errorf("migrate down: adquirir lock exclusivo: %w", err)
		}
		defer func() {
			if unlock != nil {
				_ = unlock(context.WithoutCancel(ctx))
			}
		}()
	}

	revs, err := readRevisionsReadOnly(ctx, sess.RevisionStore())
	if err != nil {
		return fmt.Errorf("migrate down: ler revisões: %w", err)
	}
	var baselineRevs []provider.Revision
	var appliedRevs []provider.Revision
	for _, r := range revs {
		if r.Error != "" {
			return fmt.Errorf("migrate down: revisão %s está em estado de erro/parcial (%s); resolva antes de reverter", r.Version, r.Error)
		}
		if (r.Type & provider.RevisionTypeBaseline) != 0 {
			baselineRevs = append(baselineRevs, r)
			continue
		}
		appliedRevs = append(appliedRevs, r)
	}
	if len(appliedRevs) == 0 {
		if strings.EqualFold(format, "json") {
			return writeJSONOutput(stdout, migrateDownReport{DryRun: dryRun, Reverted: []string{}})
		}
		_, err = fmt.Fprintln(stdout, "No applied migrations to revert.")
		return err
	}

	var keepRevs []provider.Revision
	var revertRevs []provider.Revision
	if toVersion != "" {
		found := false
		// Check if toVersion matches a baseline revision (reverts all post-baseline revisions).
		for _, b := range baselineRevs {
			if b.Version == toVersion {
				keepRevs = nil
				revertRevs = appliedRevs
				found = true
				break
			}
		}
		if !found {
			for i, r := range appliedRevs {
				if r.Version == toVersion {
					keepRevs = appliedRevs[:i+1]
					revertRevs = appliedRevs[i+1:]
					found = true
					break
				}
			}
		}
		if !found {
			return fmt.Errorf("migrate down: versão alvo --to-version %q não encontrada entre as revisões aplicadas", toVersion)
		}
	} else {
		if count > len(appliedRevs) {
			return fmt.Errorf("migrate down: solicitado reverter %d revisão(ões), mas apenas %d revisão(ões) aplicadas são revertíveis", count, len(appliedRevs))
		}
		splitIdx := len(appliedRevs) - count
		keepRevs = appliedRevs[:splitIdx]
		revertRevs = appliedRevs[splitIdx:]
	}
	if len(revertRevs) == 0 {
		if strings.EqualFold(format, "json") {
			return writeJSONOutput(stdout, migrateDownReport{DryRun: dryRun, Reverted: []string{}, Current: toVersion})
		}
		_, err = fmt.Fprintf(stdout, "Already at version %s, nothing to revert.\n", toVersion)
		return err
	}

	// Build full replay file list: baseline (if any) + remaining applied revisions,
	// honoring -- atlas:checkpoint so earlier consolidated migrations are not re-run.
	var replayFiles []*migdir.File
	for _, b := range baselineRevs {
		for _, f := range files {
			if f.Version <= b.Version {
				replayFiles = append(replayFiles, f)
			}
		}
	}
	seenReplay := make(map[string]bool, len(replayFiles))
	for _, f := range replayFiles {
		seenReplay[f.Version] = true
	}
	for _, r := range keepRevs {
		if seenReplay[r.Version] {
			continue
		}
		f, ok := fileByVersion[r.Version]
		if !ok {
			return fmt.Errorf("migrate down: arquivo da revisão aplicada %s não encontrado em --dir", r.Version)
		}
		seenReplay[r.Version] = true
		replayFiles = append(replayFiles, f)
	}
	replayFiles = migdir.EffectiveReplayFiles(replayFiles)

	var replayStmts []string
	for _, f := range replayFiles {
		fs, err := migdir.SplitStatements(f, dialect)
		if err != nil {
			return fmt.Errorf("migrate down: split %s: %w", f.Name, err)
		}
		for _, s := range fs {
			replayStmts = append(replayStmts, s.Text)
		}
	}

	var targetRealm *schema.Realm
	if strings.EqualFold(p.Dialect(), "sqlite") {
		dURL := devURL
		if dURL == "" {
			dURL = "sqlite://:memory:"
		}
		targetRealm, err = devdb.EvalSQL(ctx, dURL, replayStmts)
		if err != nil {
			return fmt.Errorf("migrate down: simular estado alvo em dev DB: %w", err)
		}
	} else {
		if devURL == "" {
			return fmt.Errorf("migrate down: --dev-url é obrigatório para reverter migrations no dialeto %q", dialect)
		}
		targetRealm, _, err = devdb.EvalPGSQL(ctx, devURL, replayStmts)
		if err != nil {
			return fmt.Errorf("migrate down: simular estado alvo em dev DB PostgreSQL: %w", err)
		}
	}

	liveRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		return fmt.Errorf("migrate down: inspecionar destino: %w", err)
	}

	ident, err := sess.Identity(ctx)
	if err != nil {
		return fmt.Errorf("migrate down: identificar destino: %w", err)
	}

	eng := diff.NewEngine()
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    Version,
		TargetIdentity: ident,
		FromState:      liveRealm,
		ToState:        targetRealm,
		Options: plan.PlanOptions{
			AllowDestructive: true,
			NoBackup:         noBackup,
		},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		return fmt.Errorf("migrate down: gerar plano reverso: %w", err)
	}

	revertedVers := make([]string, 0, len(revertRevs))
	for i := len(revertRevs) - 1; i >= 0; i-- {
		revertedVers = append(revertedVers, revertRevs[i].Version)
	}
	newCurrent := ""
	if len(keepRevs) > 0 {
		newCurrent = keepRevs[len(keepRevs)-1].Version
	} else if len(baselineRevs) > 0 {
		newCurrent = baselineRevs[len(baselineRevs)-1].Version
	}

	stmts, _, _ := inspectExecutionPlan(ep)
	if dryRun {
		if strings.EqualFold(format, "json") {
			return writeJSONOutput(stdout, migrateDownReport{
				DryRun:     true,
				PlanHash:   ep.PlanHash,
				Reverted:   revertedVers,
				Current:    newCurrent,
				Statements: stmts,
			})
		}
		fmt.Fprintf(stdout, "-- Planned revert of %d revision(s): %s (dry-run, plan_hash=%s)\n", len(revertedVers), strings.Join(revertedVers, ", "), ep.PlanHash)
		_, err = io.WriteString(stdout, formatPlanSQL(ep))
		return err
	}

	if !autoApprove {
		return fmt.Errorf("%w: migrate down é destrutivo e requer --auto-approve para reverter %s (use --dry-run para pré-visualizar; plan_hash=%s)", provider.ErrApprovalInvalid, strings.Join(revertedVers, ", "), ep.PlanHash)
	}

	var backupPath string
	if strings.EqualFold(dialect, "sqlite") && !noBackup && !isSQLiteMemoryURL(targetURL) {
		dbFile := extractSQLiteFilePath(targetURL)
		if dbFile != "" {
			bakDir := filepath.Join(filepath.Dir(dbFile), ".stratum-backups")
			bakName := fmt.Sprintf("%s.%s.down.bak.db", filepath.Base(dbFile), time.Now().UTC().Format("20060102T150405.000000000Z"))
			bakDest := filepath.Join(bakDir, bakName)
			bp, bErr := sqlite.BackupVacuumInto(ctx, sess, bakDest, sqlite.BackupOptions{})
			if bErr != nil {
				return fmt.Errorf("migrate down: backup pré-reversão SQLite falhou: %w", bErr)
			}
			backupPath = bp
		}
	}

	if strings.EqualFold(p.Dialect(), "sqlite") {
		fkState := &provider.RuntimeState{CapturedSettings: make(map[string]string), Sequences: make(map[string]int64)}
		if err := sess.Executor().ExecuteTypedOp(ctx, nil, plan.TypedOperation{Kind: plan.OpCaptureSetting, Target: "foreign_keys"}, fkState); err != nil {
			return fmt.Errorf("migrate down: capturar foreign_keys: %w", err)
		}
		if err := sess.Executor().ExecNonTx(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
			return fmt.Errorf("migrate down: desabilitar foreign_keys: %w", err)
		}
		execErr := executeExecutionPlan(ctx, dialect, sess, ep)
		restoreErr := sess.Executor().ExecuteTypedOp(ctx, nil, plan.TypedOperation{Kind: plan.OpRestoreSetting, Target: "foreign_keys"}, fkState)
		if execErr != nil {
			if backupPath != "" {
				return fmt.Errorf("migrate down: execução falhou (backup seguro em %s): %w", backupPath, execErr)
			}
			return fmt.Errorf("migrate down: execução falhou: %w", execErr)
		}
		if restoreErr != nil {
			return fmt.Errorf("migrate down: restaurar foreign_keys: %w", restoreErr)
		}
	} else {
		if err := executeExecutionPlan(ctx, dialect, sess, ep); err != nil {
			return fmt.Errorf("migrate down: execução falhou: %w", err)
		}
	}

	// Remove reverted revision entries from atlas_schema_revisions atomically.
	tx, err := sess.Executor().BeginAtomic(ctx)
	if err != nil {
		if backupPath != "" {
			return fmt.Errorf("migrate down: schema revertido, mas falhou ao atualizar atlas_schema_revisions (backup em %s): %w", backupPath, err)
		}
		return fmt.Errorf("migrate down: schema revertido, mas falhou ao iniciar transação em atlas_schema_revisions: %w", err)
	}
	for _, v := range revertedVers {
		var delSQL string
		if strings.EqualFold(dialect, "postgres") {
			sc := resolvePGRevisionsSchemaFromURL(targetURL, revSchema)
			qsc, qerr := quotePGIdentStrict(sc)
			if qerr != nil {
				_ = tx.Rollback(context.WithoutCancel(ctx))
				return fmt.Errorf("migrate down: --revisions-schema inválido: %w", qerr)
			}
			delSQL = fmt.Sprintf(`DELETE FROM %s."atlas_schema_revisions" WHERE "version" = $1`, qsc)
		} else {
			delSQL = `DELETE FROM "atlas_schema_revisions" WHERE "version" = ?`
		}
		if err := tx.Exec(ctx, delSQL, v); err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			if backupPath != "" {
				return fmt.Errorf("migrate down: schema revertido, mas falhou ao remover revisão %s de atlas_schema_revisions (backup em %s): %w", v, backupPath, err)
			}
			return fmt.Errorf("migrate down: schema revertido, mas falhou ao remover revisão %s de atlas_schema_revisions: %w", v, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		if backupPath != "" {
			return fmt.Errorf("migrate down: schema revertido, mas commit de atlas_schema_revisions falhou (backup em %s): %w", backupPath, err)
		}
		return fmt.Errorf("migrate down: schema revertido, mas commit de atlas_schema_revisions falhou: %w", err)
	}

	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, migrateDownReport{
			PlanHash:   ep.PlanHash,
			BackupPath: backupPath,
			Reverted:   revertedVers,
			Current:    newCurrent,
			Statements: stmts,
		})
	}
	fmt.Fprintf(stdout, "Reverted %d migration(s): %s (current: %s)\n", len(revertedVers), strings.Join(revertedVers, ", "), newCurrent)
	if backupPath != "" {
		fmt.Fprintf(stdout, "Backup: %s\n", backupPath)
	}
	return nil
}

// runMigrateCheckpoint implements CLI-16 (stratum migrate checkpoint).
func runMigrateCheckpoint(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	devURL := strings.TrimSpace(flagValue(args, "--dev-url", ""))
	tag := strings.TrimSpace(flagValue(args, "--tag", ""))
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if envObj != nil && devURL == "" {
		devURL = strings.TrimSpace(envObj.Dev)
	}
	if devURL == "" {
		devURL = fallbackDevURL()
	}
	if devURL != "" && strings.HasPrefix(devURL, "env://") {
		dr, dErr := resolveEnvURIs([]string{devURL}, envObj)
		if dErr != nil {
			return dErr
		}
		devURL = dr[0]
	}
	if err := rejectAtlasCloudURIs(devURL); err != nil {
		return err
	}
	if tag == "" {
		tag = "checkpoint"
	}
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em migrate checkpoint: %q (use text ou json)", format)
	}
	// Fail-fast tag validation before replaying migrations.
	cleanTag, err := migdir.SanitizeName(tag)
	if err != nil {
		return fmt.Errorf("migrate checkpoint: --tag inválido: %w", err)
	}

	dialect, err := inferMigDirDialect(args, envObj)
	if err != nil {
		return err
	}
	if err := validateCLIDevURL(ctx, dialect, devURL, nil, stderr); err != nil {
		return err
	}

	dir, files, _, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("migrate checkpoint: diretório %q não possui arquivos de migration", dir.Path)
	}

	effectiveFiles := migdir.EffectiveReplayFiles(files)
	var stmts []string
	for _, f := range effectiveFiles {
		fs, err := migdir.SplitStatements(f, dialect)
		if err != nil {
			return fmt.Errorf("migrate checkpoint: split %s: %w", f.Name, err)
		}
		for _, s := range fs {
			stmts = append(stmts, s.Text)
		}
	}

	var realm *schema.Realm
	if isSQLiteFamilyDialect(dialect) {
		dURL := devURL
		if dURL == "" {
			dURL = "sqlite://:memory:"
		}
		realm, err = devdb.EvalSQL(ctx, dURL, stmts)
	} else {
		if devURL == "" {
			return fmt.Errorf("migrate checkpoint: --dev-url é obrigatório para o dialeto %q", dialect)
		}
		realm, _, err = devdb.EvalPGSQL(ctx, devURL, stmts)
	}
	if err != nil {
		return fmt.Errorf("migrate checkpoint: consolidar schema: %w", err)
	}

	ddl, err := renderRealmSQL(ctx, dialect, realm)
	if err != nil {
		return fmt.Errorf("migrate checkpoint: renderizar DDL: %w", err)
	}

	ver, err := dir.NextVersion(time.Now().UTC())
	if err != nil {
		return err
	}
	fileName := fmt.Sprintf("%s_%s.sql", ver, cleanTag)
	content := fmt.Sprintf("-- atlas:checkpoint\n%s", ddl)
	if err := dir.WriteMigrationAndSum(fileName, []byte(content)); err != nil {
		return fmt.Errorf("migrate checkpoint: gravar arquivo: %w", err)
	}
	hf, err := dir.ReadSumFile()
	if err != nil {
		return err
	}

	fullPath := filepath.Join(dir.Path, fileName)
	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, migrateCheckpointReport{
			File:    fileName,
			Version: ver,
			Path:    fullPath,
			Sum:     hf.Sum(),
		})
	}
	fmt.Fprintf(stdout, "Created checkpoint migration %s (%s)\n", fileName, fullPath)
	return nil
}

// runMigrateRebase implements CLI-17 (stratum migrate rebase <version>...).
func runMigrateRebase(ctx context.Context, args []string, versions []string, stdout, _ io.Writer) error {
	_ = ctx
	if len(versions) == 0 {
		return fmt.Errorf("migrate rebase exige ao menos uma versão como argumento posicional (ex.: stratum migrate rebase <version>)")
	}
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em migrate rebase: %q (use text ou json)", format)
	}
	dialect, err := inferMigDirDialect(args, envObj)
	if err != nil {
		return err
	}

	dir, files, _, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}

	byVer := make(map[string]*migdir.File, len(files))
	for _, f := range files {
		byVer[f.Version] = f
	}
	seen := make(map[string]bool, len(versions))
	targets := make([]*migdir.File, 0, len(versions))
	for _, v := range versions {
		v = strings.TrimSpace(v)
		if seen[v] {
			return fmt.Errorf("migrate rebase: versão duplicada %q", v)
		}
		seen[v] = true
		f, ok := byVer[v]
		if !ok {
			return fmt.Errorf("migrate rebase: versão %q não encontrada em %q", v, dir.Path)
		}
		targets = append(targets, f)
	}

	type renameOp struct{ oldPath, newPath string }
	var appliedRenames []renameOp
	rollbackRenames := func() {
		for i := len(appliedRenames) - 1; i >= 0; i-- {
			_ = os.Rename(appliedRenames[i].newPath, appliedRenames[i].oldPath)
		}
	}

	var rebased []migrateRebaseEntry
	now := time.Now().UTC()
	for _, f := range targets {
		newVer, err := dir.NextVersion(now)
		if err != nil {
			rollbackRenames()
			return err
		}
		newName := newVer + ".sql"
		if f.Desc != "" {
			newName = fmt.Sprintf("%s_%s.sql", newVer, f.Desc)
		}
		oldPath := filepath.Join(dir.Path, f.Name)
		newPath := filepath.Join(dir.Path, newName)
		if err := os.Rename(oldPath, newPath); err != nil {
			rollbackRenames()
			return fmt.Errorf("migrate rebase: renomear %s -> %s: %w", f.Name, newName, err)
		}
		appliedRenames = append(appliedRenames, renameOp{oldPath: oldPath, newPath: newPath})
		rebased = append(rebased, migrateRebaseEntry{From: f.Name, To: newName})
	}

	newFiles, err := dir.Files()
	if err != nil {
		rollbackRenames()
		return err
	}
	hf, err := migdir.NewHashFile(newFiles)
	if err != nil {
		rollbackRenames()
		return err
	}
	if err := dir.WriteSumFile(hf); err != nil {
		rollbackRenames()
		return err
	}

	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, migrateRebaseReport{
			Rebased: rebased,
			Sum:     hf.Sum(),
		})
	}
	for _, e := range rebased {
		fmt.Fprintf(stdout, "Rebased %s -> %s\n", e.From, e.To)
	}
	return nil
}

// splitEditorArgs splits an EDITOR command line respecting single and double quotes
// without invoking a shell.
func splitEditorArgs(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	hasToken := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
			hasToken = true
		case c == '"' && !inSingle:
			inDouble = !inDouble
			hasToken = true
		case (c == ' ' || c == '\t') && !inSingle && !inDouble:
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteByte(c)
			hasToken = true
		}
	}
	if inSingle || inDouble {
		return nil, fmt.Errorf("aspas não fechadas em EDITOR/VISUAL: %q", s)
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args, nil
}

// runMigrateEdit implements CLI-18 (stratum migrate edit [version]).
func runMigrateEdit(ctx context.Context, args []string, rawVersion string, stdout, _ io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em migrate edit: %q (use text ou json)", format)
	}
	dialect, err := inferMigDirDialect(args, envObj)
	if err != nil {
		return err
	}

	dir, files, _, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("migrate edit: diretório %q não possui arquivos de migration", dir.Path)
	}

	var target *migdir.File
	if strings.TrimSpace(rawVersion) == "" {
		target = files[len(files)-1]
	} else {
		for _, f := range files {
			if f.Version == rawVersion || f.Name == rawVersion {
				target = f
				break
			}
		}
		if target == nil {
			return fmt.Errorf("migrate edit: versão %q não encontrada em %q", rawVersion, dir.Path)
		}
	}

	editor := strings.TrimSpace(os.Getenv("EDITOR"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("VISUAL"))
	}
	if editor == "" {
		return fmt.Errorf("migrate edit: defina a variável de ambiente EDITOR ou VISUAL para editar %s", target.Name)
	}
	parts, err := splitEditorArgs(editor)
	if err != nil || len(parts) == 0 {
		return fmt.Errorf("migrate edit: EDITOR/VISUAL inválido: %w", err)
	}

	targetPath := filepath.Join(dir.Path, target.Name)
	origBytes, err := os.ReadFile(targetPath)
	if err != nil {
		return err
	}

	restoreOrig := func() {
		_ = os.WriteFile(targetPath, origBytes, 0o644)
	}

	cmdArgs := append(parts[1:], targetPath)
	cmd := exec.CommandContext(ctx, parts[0], cmdArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		restoreOrig()
		return fmt.Errorf("migrate edit: editor %q falhou: %w", editor, err)
	}

	// Validate edited file (merge conflicts, -- atlas:pos, SQL split, MIG-15 manual tx control) before updating atlas.sum.
	editedBytes, err := os.ReadFile(targetPath)
	if err != nil {
		restoreOrig()
		return err
	}
	if migdir.DetectMergeConflict(editedBytes) {
		restoreOrig()
		return fmt.Errorf("migrate edit: marcadores de conflito Git detectados em %s; edição revertida", target.Name)
	}
	editedFile := &migdir.File{Name: target.Name, Version: target.Version, Desc: target.Desc, Bytes: editedBytes}
	if _, err := editedFile.PosDirectives(); err != nil {
		restoreOrig()
		return fmt.Errorf("migrate edit: diretiva -- atlas:pos inválida em %s (edição revertida): %w", target.Name, err)
	}
	stmts, err := migdir.SplitStatements(editedFile, dialect)
	if err != nil {
		restoreOrig()
		return fmt.Errorf("migrate edit: erro de sintaxe/split em %s (edição revertida): %w", target.Name, err)
	}
	if !strings.EqualFold(editedFile.TxMode(), "none") {
		for _, st := range stmts {
			if err := sqlcheck.CheckNoTxControl(dialect, st.Text); err != nil {
				restoreOrig()
				return fmt.Errorf("migrate edit: violação MIG-15 em %s (edição revertida): %w", target.Name, err)
			}
		}
	}

	newFiles, err := dir.Files()
	if err != nil {
		restoreOrig()
		return err
	}
	hf, err := migdir.NewHashFile(newFiles)
	if err != nil {
		restoreOrig()
		return err
	}
	if err := dir.WriteSumFile(hf); err != nil {
		restoreOrig()
		return err
	}

	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, migrateEditReport{
			File:    target.Name,
			Version: target.Version,
			Sum:     hf.Sum(),
		})
	}
	fmt.Fprintf(stdout, "Updated %s and recalculated atlas.sum (%s)\n", target.Name, hf.Sum())
	return nil
}

// runMigrateRm implements CLI-19 (stratum migrate rm [version...]).
func runMigrateRm(ctx context.Context, args []string, versions []string, stdout, _ io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em migrate rm: %q (use text ou json)", format)
	}
	dialect, err := inferMigDirDialect(args, envObj)
	if err != nil {
		return err
	}

	dir, files, _, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("migrate rm: diretório %q não possui arquivos de migration", dir.Path)
	}

	byVer := make(map[string]*migdir.File, len(files))
	for _, f := range files {
		byVer[f.Version] = f
	}

	var targets []*migdir.File
	if len(versions) == 0 {
		targets = []*migdir.File{files[len(files)-1]}
	} else {
		seen := make(map[string]bool, len(versions))
		for _, v := range versions {
			v = strings.TrimSpace(v)
			if seen[v] {
				return fmt.Errorf("migrate rm: versão duplicada %q", v)
			}
			seen[v] = true
			f, ok := byVer[v]
			if !ok {
				return fmt.Errorf("migrate rm: versão %q não encontrada em %q", v, dir.Path)
			}
			targets = append(targets, f)
		}
	}

	// If --url (or env.URL) is provided, resolve env:// and block removing any version already applied.
	rawURL := strings.TrimSpace(flagValue(args, "--url", "-u"))
	if rawURL == "" && envObj != nil {
		rawURL = strings.TrimSpace(envObj.URL)
	}
	if rawURL == "" {
		rawURL = fallbackTargetURL()
	}
	if rawURL != "" && strings.HasPrefix(rawURL, "env://") {
		res, err := resolveEnvURIs([]string{rawURL}, envObj)
		if err != nil {
			return err
		}
		rawURL = res[0]
	}
	if rawURL != "" {
		urlDialect, err := registry.DialectForURI(rawURL)
		if err != nil {
			return err
		}
		if urlDialect != "" && !isMissingSQLiteFile(urlDialect, rawURL) {
			revSchema := strings.TrimSpace(flagValue(args, "--revisions-schema", ""))
			if revSchema == "" && envObj != nil {
				revSchema = envObj.Migration.RevisionsSchema
			}
			if err := validateRevisionsSchema(urlDialect, revSchema); err != nil {
				return err
			}
			p, err := openCLIProvider(urlDialect, false)
			if err != nil {
				return err
			}
			sess, err := p.Open(ctx, rawURL, provider.OpenOptions{ReadOnly: true, RevisionsSchema: revSchema})
			if err != nil {
				return fmt.Errorf("migrate rm: verificar revisões em --url: %w", err)
			}
			revs, rErr := readRevisionsReadOnly(ctx, sess.RevisionStore())
			_ = sess.Close(context.WithoutCancel(ctx))
			if rErr != nil {
				return fmt.Errorf("migrate rm: ler revisões em --url: %w", rErr)
			}
			appliedSet := make(map[string]bool, len(revs))
			for _, r := range revs {
				appliedSet[r.Version] = true
			}
			for _, t := range targets {
				if appliedSet[t.Version] {
					return fmt.Errorf("%w: migrate rm recusou remover versão %s (%s) porque ela já foi aplicada no banco alvo", provider.ErrDestructiveBlocked, t.Version, t.Name)
				}
			}
		}
	}

	// Snapshot files before removal so any partial failure restores everything atomically.
	type backupFile struct {
		path string
		data []byte
	}
	var removedBackups []backupFile
	restoreRemoved := func() {
		for _, bf := range removedBackups {
			_ = os.WriteFile(bf.path, bf.data, 0o644)
		}
	}

	removed := make([]string, 0, len(targets))
	for _, t := range targets {
		fp := filepath.Join(dir.Path, t.Name)
		data, err := os.ReadFile(fp)
		if err != nil {
			restoreRemoved()
			return fmt.Errorf("migrate rm: ler %s: %w", t.Name, err)
		}
		if err := os.Remove(fp); err != nil {
			restoreRemoved()
			return fmt.Errorf("migrate rm: remover %s: %w", t.Name, err)
		}
		removedBackups = append(removedBackups, backupFile{path: fp, data: data})
		removed = append(removed, t.Name)
	}

	remaining, err := dir.Files()
	if err != nil {
		restoreRemoved()
		return err
	}
	hf, err := migdir.NewHashFile(remaining)
	if err != nil {
		restoreRemoved()
		return err
	}
	if err := dir.WriteSumFile(hf); err != nil {
		restoreRemoved()
		return err
	}

	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, migrateRmReport{
			Removed: removed,
			Sum:     hf.Sum(),
		})
	}
	for _, name := range removed {
		fmt.Fprintf(stdout, "Removed %s\n", name)
	}
	fmt.Fprintf(stdout, "Updated atlas.sum (%s)\n", hf.Sum())
	return nil
}
