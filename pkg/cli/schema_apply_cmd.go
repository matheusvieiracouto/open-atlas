package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"stratum/pkg/config"
	"stratum/pkg/diff"
	"stratum/pkg/loader"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
)

type schemaApplyReport struct {
	Synced            bool     `json:"synced,omitempty"`
	DryRun            bool     `json:"dry_run,omitempty"`
	PlanHash          string   `json:"plan_hash,omitempty"`
	BackupPath        string   `json:"backup_path,omitempty"`
	AppliedOperations int      `json:"applied_operations"`
	Statements        []string `json:"statements,omitempty"`
}

func runSchemaApply(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}

	targetURL, dialect, err := resolveLiveTargetURL(args, envObj, "schema apply")
	if err != nil {
		return err
	}

	toURIs := flagValues(args, "--to", "")
	devURL := flagValue(args, "--dev-url", "")
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	schemas := splitCSV(flagValues(args, "--schema", "-s"))
	excludes := splitCSV(flagValues(args, "--exclude", ""))
	includes := splitCSV(flagValues(args, "--include", ""))
	lockTimeoutStr := strings.TrimSpace(flagValue(args, "--lock-timeout", ""))
	expectPlanHash := strings.TrimSpace(flagValue(args, "--expect-plan-hash", ""))

	dryRun := getBoolFlag(args, "--dry-run")
	autoApprove := getBoolFlag(args, "--auto-approve")
	allowDestructive := getBoolFlag(args, "--allow-destructive")
	allowLossyCast := getBoolFlag(args, "--allow-lossy-cast")
	noBackup := getBoolFlag(args, "--no-backup")
	allowAttach := getBoolFlag(args, "--allow-attach")

	if envObj != nil {
		if len(toURIs) == 0 && len(envObj.Src) > 0 {
			toURIs = envObj.Src
		}
		if devURL == "" {
			devURL = envObj.Dev
		}
		if len(schemas) == 0 {
			schemas = envObj.Schemas
		}
		if len(excludes) == 0 {
			excludes = envObj.Exclude
		}
		if lockTimeoutStr == "" {
			lockTimeoutStr = envObj.Migration.LockTimeout
		}
	}

	if len(toURIs) == 0 {
		return fmt.Errorf("flag --to ou env.src é obrigatória para schema apply")
	}
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em schema apply: %q (use text ou json)", format)
	}

	lockTimeout := defaultMigrateLockTimeout
	if lockTimeoutStr != "" {
		d, err := time.ParseDuration(lockTimeoutStr)
		if err != nil || d < 0 {
			return fmt.Errorf("--lock-timeout inválido %q: deve ser uma duração Go não negativa (ex: 10s)", lockTimeoutStr)
		}
		lockTimeout = d
	}

	toURIs, err = resolveEnvURIs(toURIs, envObj)
	if err != nil {
		return err
	}
	if devURL != "" && strings.HasPrefix(devURL, "env://") {
		dr, dErr := resolveEnvURIs([]string{devURL}, envObj)
		if dErr != nil {
			return dErr
		}
		devURL = dr[0]
	}
	for _, checkU := range append(append([]string{targetURL}, toURIs...), devURL) {
		if strings.Contains(strings.ToLower(checkU), "atlas://") {
			return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
		}
	}
	if _, err := parseFilterPatterns("--exclude", excludes); err != nil {
		return err
	}
	if _, err := parseFilterPatterns("--include", includes); err != nil {
		return err
	}

	allTargets := append([]string{targetURL}, toURIs...)
	if err := validateCLIDevURL(ctx, dialect, devURL, allTargets, stderr); err != nil {
		return err
	}

	var diffCfg config.DiffConfig
	if envObj != nil {
		diffCfg = envObj.Diff
	} else if proj != nil {
		diffCfg = proj.DefaultDiff
	}

	p, err := openCLIProvider(dialect, diffCfg.ConcurrentIdx)
	if err != nil {
		return err
	}
	sess, err := p.Open(ctx, targetURL, provider.OpenOptions{
		LockTimeout: lockTimeout,
		BusyTimeout: openBusyTimeout(lockTimeoutStr, lockTimeout),
		AllowAttach: allowAttach,
	})
	if err != nil {
		return fmt.Errorf("schema apply: abrir destino: %w", err)
	}
	defer func() { _ = sess.Close(context.WithoutCancel(ctx)) }()

	var unlock provider.UnlockFunc
	if !dryRun && autoApprove {
		unlock, err = sess.Locker().Acquire(ctx, defaultCLILockName, lockTimeout)
		if err != nil {
			return fmt.Errorf("schema apply: adquirir lock exclusivo: %w", err)
		}
		defer func() {
			if unlock != nil {
				_ = unlock(context.WithoutCancel(ctx))
			}
		}()
	}

	fromRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		return fmt.Errorf("schema apply: inspecionar destino: %w", err)
	}
	fromRealm, err = filterRealmStrict(fromRealm, schemas, excludes, includes)
	if err != nil {
		return err
	}
	if err := reportUnsupportedObjects(fromRealm, stderr); err != nil {
		return err
	}

	baseDir := ""
	if proj != nil {
		baseDir = proj.BaseDir
	}
	toRealm, err := loadMergedSources(ctx, dialect, toURIs, loader.Options{
		DevURL:     devURL,
		TargetURLs: allTargets,
		BaseDir:    baseDir,
		Project:    proj,
		Stderr:     stderr,
	}, stderr)
	if err != nil {
		return err
	}
	toRealm, err = filterRealmStrict(toRealm, schemas, excludes, includes)
	if err != nil {
		return err
	}
	if err := reportUnsupportedObjects(toRealm, stderr); err != nil {
		return err
	}
	if err := applyDiffSkipPolicy(dialect, fromRealm, toRealm, diffCfg); err != nil {
		return err
	}

	ident, err := sess.Identity(ctx)
	if err != nil {
		return fmt.Errorf("schema apply: identificar destino: %w", err)
	}

	eng := diff.NewEngine()
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    Version,
		TargetIdentity: ident,
		FromState:      fromRealm,
		ToState:        toRealm,
		DesiredStateRef: plan.DesiredStateRef{
			Kind: "uri",
			URI:  strings.Join(toURIs, ","),
		},
		Options: plan.PlanOptions{
			AllowDestructive: allowDestructive,
			AllowLossyCast:   allowLossyCast,
			NoBackup:         noBackup,
			AllowAttach:      allowAttach,
		},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		return err
	}

	if expectPlanHash != "" {
		if err := plan.VerifyExpectedHash(ep, expectPlanHash); err != nil {
			return err
		}
	}

	stmts, opCount, hasDestructive := inspectExecutionPlan(ep)
	if opCount == 0 {
		if strings.EqualFold(format, "json") {
			return writeJSONOutput(stdout, schemaApplyReport{
				Synced:   true,
				DryRun:   dryRun,
				PlanHash: ep.PlanHash,
			})
		}
		_, err = fmt.Fprintln(stdout, "Schema is synced, no changes to be made.")
		return err
	}

	if hasDestructive && !allowDestructive {
		return fmt.Errorf("%w: plano contém alterações destrutivas; use --allow-destructive para confirmar explicitamente (plan_hash=%s)", provider.ErrDestructiveBlocked, ep.PlanHash)
	}

	if dryRun {
		if strings.EqualFold(format, "json") {
			return writeJSONOutput(stdout, schemaApplyReport{
				DryRun:            true,
				PlanHash:          ep.PlanHash,
				AppliedOperations: 0,
				Statements:        stmts,
			})
		}
		fmt.Fprintf(stdout, "-- Planned changes (dry-run, plan_hash=%s):\n", ep.PlanHash)
		_, err = io.WriteString(stdout, formatPlanSQL(ep))
		return err
	}

	if !autoApprove {
		return fmt.Errorf("%w: schema apply requer --auto-approve para aplicar alterações sem confirmação interativa (use --dry-run para pré-visualizar; plan_hash=%s)", provider.ErrApprovalInvalid, ep.PlanHash)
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
				return fmt.Errorf("schema apply: backup pré-aplicação SQLite falhou: %w", bErr)
			}
			backupPath = bp
		}
	}

	if err := executeExecutionPlan(ctx, dialect, sess, ep); err != nil {
		if backupPath != "" {
			return fmt.Errorf("schema apply: execução falhou (backup seguro em %s): %w", backupPath, err)
		}
		return fmt.Errorf("schema apply: execução falhou: %w", err)
	}

	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, schemaApplyReport{
			PlanHash:          ep.PlanHash,
			BackupPath:        backupPath,
			AppliedOperations: opCount,
			Statements:        stmts,
		})
	}
	fmt.Fprintf(stdout, "Applied %d operation(s) (plan_hash=%s)\n", opCount, ep.PlanHash)
	if backupPath != "" {
		fmt.Fprintf(stdout, "Backup: %s\n", backupPath)
	}
	return nil
}

func inspectExecutionPlan(ep *plan.ExecutionPlan) (stmts []string, opCount int, hasDestructive bool) {
	if ep == nil {
		return nil, 0, false
	}
	for _, g := range ep.Groups {
		for _, op := range g.Operations {
			s := strings.TrimSpace(op.SQL)
			if s == "" && op.TypedOp == nil {
				continue
			}
			opCount++
			if s != "" {
				stmts = append(stmts, s)
			}
			if op.Destructive {
				hasDestructive = true
			}
		}
	}
	return stmts, opCount, hasDestructive
}

func isSQLiteForeignKeysPragma(sqlStr string) (toggle string, ok bool) {
	low := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(sqlStr), ";")))
	low = strings.Join(strings.Fields(low), " ")
	switch low {
	case "pragma foreign_keys = off", "pragma foreign_keys=off", "pragma foreign_keys = 0", "pragma foreign_keys=0":
		return "off", true
	case "pragma foreign_keys = on", "pragma foreign_keys=on", "pragma foreign_keys = 1", "pragma foreign_keys=1":
		return "on", true
	default:
		return "", false
	}
}

func isSQLiteForeignKeyCheckPragma(sqlStr string) bool {
	low := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(sqlStr), ";")))
	low = strings.Join(strings.Fields(low), " ")
	return low == "pragma foreign_key_check"
}

func executeExecutionPlan(ctx context.Context, dialect string, sess provider.Session, ep *plan.ExecutionPlan) error {
	state := &provider.RuntimeState{
		CapturedSettings: make(map[string]string),
		Sequences:        make(map[string]int64),
	}
	exec := sess.Executor()
	isSQLite := strings.EqualFold(dialect, "sqlite") || strings.EqualFold(dialect, "libsql") || strings.EqualFold(dialect, "turso")

	for _, g := range ep.Groups {
		if len(g.Operations) == 0 {
			continue
		}
		if g.TxMode == plan.TxModeNone || g.TxMode == plan.TxModeAutoCommitDDL {
			applied := 0
			timeoutDisabled := false
			restoreTimeoutOnErr := func() {
				if timeoutDisabled {
					_ = exec.ExecNonTx(context.WithoutCancel(ctx), "RESET statement_timeout;")
					timeoutDisabled = false
				}
			}
			for _, op := range g.Operations {
				if op.TypedOp != nil {
					if err := exec.ExecuteTypedOp(ctx, nil, *op.TypedOp, state); err != nil {
						restoreTimeoutOnErr()
						return fmt.Errorf("grupo %s op %s (%s) (%d operação(ões) já aplicadas): %w", g.ID, op.ID, op.TypedOp.Kind, applied, err)
					}
					applied++
					continue
				}
				if s := strings.TrimSpace(op.SQL); s != "" {
					if err := exec.ExecNonTx(ctx, s); err != nil {
						restoreTimeoutOnErr()
						return fmt.Errorf("grupo %s op %s (%d operação(ões) já aplicadas): %w", g.ID, op.ID, applied, err)
					}
					norm := strings.ToLower(strings.Join(strings.Fields(strings.TrimSuffix(s, ";")), " "))
					if norm == "set statement_timeout = 0" || norm == "set statement_timeout=0" {
						timeoutDisabled = true
					} else if norm == "reset statement_timeout" {
						timeoutDisabled = false
					}
					applied++
				}
			}
			continue
		}

		// SQLite ignores PRAGMA foreign_keys = OFF inside an active transaction.
		// If this atomic group contains a foreign_keys toggle (e.g. 12-step table rebuild),
		// capture the current setting and toggle it outside the transaction via ExecNonTx
		// (which enforces SQL-06 re-read verification), then restore after Commit/Rollback.
		needsFKOff := false
		if isSQLite {
			for _, op := range g.Operations {
				if op.TypedOp == nil {
					if tog, ok := isSQLiteForeignKeysPragma(op.SQL); ok && tog == "off" {
						needsFKOff = true
						break
					}
				}
			}
		}
		if needsFKOff {
			if err := exec.ExecuteTypedOp(ctx, nil, plan.TypedOperation{
				Kind:   plan.OpCaptureSetting,
				Target: "foreign_keys",
			}, state); err != nil {
				return fmt.Errorf("grupo %s: capturar foreign_keys: %w", g.ID, err)
			}
			if err := exec.ExecNonTx(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
				return fmt.Errorf("grupo %s: desabilitar foreign_keys fora da transação: %w", g.ID, err)
			}
		}
		restoreFK := func() error {
			if !needsFKOff {
				return nil
			}
			return exec.ExecuteTypedOp(context.WithoutCancel(ctx), nil, plan.TypedOperation{
				Kind:   plan.OpRestoreSetting,
				Target: "foreign_keys",
			}, state)
		}

		tx, err := exec.BeginAtomic(ctx)
		if err != nil {
			_ = restoreFK()
			return fmt.Errorf("grupo %s: iniciar transação: %w", g.ID, err)
		}
		for _, op := range g.Operations {
			if op.TypedOp != nil {
				if err := exec.ExecuteTypedOp(ctx, tx, *op.TypedOp, state); err != nil {
					_ = tx.Rollback(ctx)
					_ = restoreFK()
					return fmt.Errorf("grupo %s op %s (%s): %w", g.ID, op.ID, op.TypedOp.Kind, err)
				}
				continue
			}
			s := strings.TrimSpace(op.SQL)
			if s == "" {
				continue
			}
			if isSQLite {
				if _, ok := isSQLiteForeignKeysPragma(s); ok && needsFKOff {
					// Already handled outside the transaction.
					continue
				}
				if isSQLiteForeignKeyCheckPragma(s) {
					var tbl, parent string
					var rowid, fkid any
					chkErr := tx.QueryRow(ctx, "PRAGMA foreign_key_check;").Scan(&tbl, &rowid, &parent, &fkid)
					if chkErr == nil {
						_ = tx.Rollback(ctx)
						_ = restoreFK()
						return fmt.Errorf("grupo %s op %s: PRAGMA foreign_key_check detectou violação (table=%s rowid=%v parent=%s fkid=%v)", g.ID, op.ID, tbl, rowid, parent, fkid)
					}
					if !errors.Is(chkErr, sql.ErrNoRows) {
						_ = tx.Rollback(ctx)
						_ = restoreFK()
						return fmt.Errorf("grupo %s op %s: PRAGMA foreign_key_check falhou: %w", g.ID, op.ID, chkErr)
					}
					continue
				}
			}
			if err := tx.Exec(ctx, s); err != nil {
				_ = tx.Rollback(ctx)
				_ = restoreFK()
				return fmt.Errorf("grupo %s op %s: %w", g.ID, op.ID, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			_ = tx.Rollback(ctx)
			_ = restoreFK()
			return fmt.Errorf("grupo %s: commit: %w", g.ID, err)
		}
		if err := restoreFK(); err != nil {
			return fmt.Errorf("grupo %s: restaurar foreign_keys: %w", g.ID, err)
		}
	}
	return nil
}

func writeJSONOutput(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}
