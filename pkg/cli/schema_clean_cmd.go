package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

type schemaCleanReport struct {
	Clean             bool     `json:"clean,omitempty"`
	DryRun            bool     `json:"dry_run,omitempty"`
	PlanHash          string   `json:"plan_hash,omitempty"`
	BackupPath        string   `json:"backup_path,omitempty"`
	DroppedOperations int      `json:"dropped_operations"`
	Statements        []string `json:"statements,omitempty"`
}

func runSchemaClean(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	_, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}

	targetURL, dialect, err := resolveLiveTargetURL(args, envObj, "schema clean")
	if err != nil {
		return err
	}

	schemas := splitCSV(flagValues(args, "--schema", "-s"))
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	lockTimeoutStr := strings.TrimSpace(flagValue(args, "--lock-timeout", ""))
	dryRun := getBoolFlag(args, "--dry-run")
	autoApprove := getBoolFlag(args, "--auto-approve")
	noBackup := getBoolFlag(args, "--no-backup")

	if envObj != nil {
		if len(schemas) == 0 {
			schemas = envObj.Schemas
		}
		if lockTimeoutStr == "" {
			lockTimeoutStr = envObj.Migration.LockTimeout
		}
	}

	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em schema clean: %q (use text ou json)", format)
	}

	lockTimeout := defaultMigrateLockTimeout
	if lockTimeoutStr != "" {
		d, err := time.ParseDuration(lockTimeoutStr)
		if err != nil || d < 0 {
			return fmt.Errorf("--lock-timeout inválido %q: deve ser uma duração Go não negativa (ex: 10s)", lockTimeoutStr)
		}
		lockTimeout = d
	}

	p, err := openCLIProvider(dialect, false)
	if err != nil {
		return err
	}
	sess, err := p.Open(ctx, targetURL, provider.OpenOptions{
		LockTimeout: lockTimeout,
		BusyTimeout: openBusyTimeout(lockTimeoutStr, lockTimeout),
	})
	if err != nil {
		return fmt.Errorf("schema clean: abrir destino: %w", err)
	}
	defer func() { _ = sess.Close(context.WithoutCancel(ctx)) }()

	var unlock provider.UnlockFunc
	if !dryRun && autoApprove {
		unlock, err = sess.Locker().Acquire(ctx, "stratum_schema_clean", lockTimeout)
		if err != nil {
			return fmt.Errorf("schema clean: adquirir lock exclusivo: %w", err)
		}
		defer func() {
			if unlock != nil {
				_ = unlock(context.WithoutCancel(ctx))
			}
		}()
	}

	currentRealm, err := sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
	if err != nil {
		return fmt.Errorf("schema clean: inspecionar destino: %w", err)
	}
	currentRealm, err = filterRealmStrictForDialect(currentRealm, dialect, schemas, nil, nil)
	if err != nil {
		return err
	}

	// Build an empty target realm preserving the schema containers so all objects inside them are dropped.
	emptyRealm := &schema.Realm{}
	for _, sc := range currentRealm.Schemas {
		emptyRealm.Schemas = append(emptyRealm.Schemas, &schema.Schema{Name: sc.Name})
	}
	if len(emptyRealm.Schemas) == 0 {
		defSchema := "main"
		if strings.EqualFold(dialect, "postgres") {
			defSchema = "public"
		}
		emptyRealm.Schemas = []*schema.Schema{{Name: defSchema}}
	}

	ident, err := sess.Identity(ctx)
	if err != nil {
		return fmt.Errorf("schema clean: identificar destino: %w", err)
	}

	eng := diff.NewEngine()
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    Version,
		TargetIdentity: ident,
		FromState:      currentRealm,
		ToState:        emptyRealm,
		Options: plan.PlanOptions{
			AllowDestructive: true,
		},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		return err
	}

	stmts, opCount, _ := inspectExecutionPlan(ep)
	if opCount == 0 {
		if strings.EqualFold(format, "json") {
			return writeJSONOutput(stdout, schemaCleanReport{
				Clean:    true,
				DryRun:   dryRun,
				PlanHash: ep.PlanHash,
			})
		}
		_, err = fmt.Fprintln(stdout, "Database is already clean, no changes to be made.")
		return err
	}

	if dryRun {
		if strings.EqualFold(format, "json") {
			return writeJSONOutput(stdout, schemaCleanReport{
				DryRun:            true,
				PlanHash:          ep.PlanHash,
				DroppedOperations: 0,
				Statements:        stmts,
			})
		}
		fmt.Fprintf(stdout, "-- Planned clean operations (dry-run, plan_hash=%s):\n", ep.PlanHash)
		_, err = io.WriteString(stdout, formatPlanSQL(ep))
		return err
	}

	if !autoApprove {
		return fmt.Errorf("%w: schema clean é destrutivo e exige --auto-approve (use --dry-run para pré-visualizar; plan_hash=%s)", provider.ErrApprovalInvalid, ep.PlanHash)
	}

	var backupPath string
	if strings.EqualFold(dialect, "sqlite") && !noBackup && !isSQLiteMemoryURL(targetURL) {
		dbFile := extractSQLiteFilePath(targetURL)
		if dbFile != "" {
			bakDir := filepath.Join(filepath.Dir(dbFile), ".stratum-backups")
			bakName := fmt.Sprintf("%s.%s.clean.bak.db", filepath.Base(dbFile), time.Now().UTC().Format("20060102T150405.000000000Z"))
			bakDest := filepath.Join(bakDir, bakName)
			bp, bErr := sqlite.BackupVacuumInto(ctx, sess, bakDest, sqlite.BackupOptions{})
			if bErr != nil {
				return fmt.Errorf("schema clean: backup pré-limpeza SQLite falhou: %w", bErr)
			}
			backupPath = bp
		}
	}

	if strings.EqualFold(p.Dialect(), "sqlite") {
		// Capture current foreign_keys setting, disable outside tx for FK-safe full drop, and restore original value.
		fkState := &provider.RuntimeState{CapturedSettings: make(map[string]string), Sequences: make(map[string]int64)}
		if err := sess.Executor().ExecuteTypedOp(ctx, nil, plan.TypedOperation{Kind: plan.OpCaptureSetting, Target: "foreign_keys"}, fkState); err != nil {
			return fmt.Errorf("schema clean: capturar foreign_keys: %w", err)
		}
		if err := sess.Executor().ExecNonTx(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
			return fmt.Errorf("schema clean: desabilitar foreign_keys: %w", err)
		}
		execErr := executeExecutionPlan(ctx, dialect, sess, ep)
		restoreErr := sess.Executor().ExecuteTypedOp(ctx, nil, plan.TypedOperation{Kind: plan.OpRestoreSetting, Target: "foreign_keys"}, fkState)
		if execErr != nil {
			if backupPath != "" {
				return fmt.Errorf("schema clean: execução falhou (backup seguro em %s): %w", backupPath, execErr)
			}
			return fmt.Errorf("schema clean: execução falhou: %w", execErr)
		}
		if restoreErr != nil {
			return fmt.Errorf("schema clean: restaurar foreign_keys: %w", restoreErr)
		}
	} else {
		if err := executeExecutionPlan(ctx, dialect, sess, ep); err != nil {
			return fmt.Errorf("schema clean: execução falhou: %w", err)
		}
	}

	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, schemaCleanReport{
			Clean:             true,
			PlanHash:          ep.PlanHash,
			BackupPath:        backupPath,
			DroppedOperations: opCount,
			Statements:        stmts,
		})
	}
	fmt.Fprintf(stdout, "Cleaned database (%d operation(s), plan_hash=%s)\n", opCount, ep.PlanHash)
	if backupPath != "" {
		fmt.Fprintf(stdout, "Backup: %s\n", backupPath)
	}
	return nil
}
