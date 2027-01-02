package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"stratum/pkg/config"
	"stratum/pkg/diff"
	"stratum/pkg/loader"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/registry"
)

type schemaPlanReport struct {
	PlanHash       string              `json:"plan_hash"`
	FromStateHash  string              `json:"from_state_hash"`
	ToStateHash    string              `json:"to_state_hash"`
	OperationCount int                 `json:"operation_count"`
	Destructive    bool                `json:"destructive"`
	OutFile        string              `json:"out_file,omitempty"`
	Statements     []string            `json:"statements"`
	Warnings       []string            `json:"warnings,omitempty"`
	Plan           *plan.ExecutionPlan `json:"plan,omitempty"`
}

func runSchemaPlan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}

	planFile := flagValue(args, "--plan", "")
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("schema plan: --format inválido %q (use text ou json)", format)
	}
	outFile := flagValue(args, "--out", "")

	// Mode 1: Inspect an existing saved plan file (--plan <path>)
	if planFile != "" {
		for _, bad := range []string{"--from", "-f", "--url", "-u", "--to", "--dev-url", "--out", "--allow-destructive", "--allow-lossy-cast", "--no-backup", "--allow-attach"} {
			if hasFlag(args, bad) {
				return fmt.Errorf("schema plan: flag %q não pode ser combinada com --plan", bad)
			}
		}
		raw, err := os.ReadFile(planFile)
		if err != nil {
			return fmt.Errorf("schema plan: ler arquivo de plano %q: %w", planFile, err)
		}
		var ep plan.ExecutionPlan
		if err := json.Unmarshal(raw, &ep); err != nil {
			return fmt.Errorf("schema plan: decodificar JSON de plano %q: %w", planFile, err)
		}
		if ep.PlanHash == "" {
			return fmt.Errorf("schema plan: arquivo de plano %q não contém plan_hash", planFile)
		}
		if err := plan.VerifyExpectedHash(&ep, ep.PlanHash); err != nil {
			return fmt.Errorf("schema plan: integridade do plano %q inválida: %w", planFile, err)
		}
		return writeSchemaPlanOutput(stdout, &ep, format, planFile)
	}

	// Mode 2: Generate a new ExecutionPlan from --from/--url to --to
	fromURIs := flagValues(args, "--from", "-f")
	if len(fromURIs) == 0 {
		if u := flagValue(args, "--url", "-u"); u != "" {
			fromURIs = []string{u}
		} else if envObj != nil && envObj.URL != "" {
			fromURIs = []string{envObj.URL}
		}
	}
	toURIs := flagValues(args, "--to", "")
	if len(toURIs) == 0 && envObj != nil && len(envObj.Src) > 0 {
		toURIs = append([]string(nil), envObj.Src...)
	}
	devURL := flagValue(args, "--dev-url", "")
	if devURL == "" && envObj != nil {
		devURL = envObj.Dev
	}
	schemas := splitCSV(flagValues(args, "--schema", "-s"))
	if len(schemas) == 0 && envObj != nil {
		schemas = append([]string(nil), envObj.Schemas...)
	}
	excludes := splitCSV(flagValues(args, "--exclude", ""))
	if len(excludes) == 0 && envObj != nil {
		excludes = append([]string(nil), envObj.Exclude...)
	}
	includes := splitCSV(flagValues(args, "--include", ""))
	allowDestructive := getBoolFlag(args, "--allow-destructive")
	allowLossyCast := getBoolFlag(args, "--allow-lossy-cast")
	noBackup := getBoolFlag(args, "--no-backup")
	allowAttach := getBoolFlag(args, "--allow-attach")

	if len(fromURIs) == 0 {
		if fu := fallbackTargetURL(); fu != "" {
			fromURIs = []string{fu}
		}
	}
	if len(toURIs) == 0 {
		if fs := fallbackSchemaSrc(); fs != "" {
			toURIs = []string{fs}
		}
	}
	if devURL == "" {
		devURL = fallbackDevURL()
	}
	if len(fromURIs) == 0 || len(toURIs) == 0 {
		return fmt.Errorf("schema plan: flags --from (ou --url) e --to são obrigatórias (ou --plan <arquivo> para inspecionar um plano salvo)")
	}

	fromURIs, err = resolveEnvURIs(fromURIs, envObj)
	if err != nil {
		return fmt.Errorf("schema plan: %w", err)
	}
	toURIs, err = resolveEnvURIs(toURIs, envObj)
	if err != nil {
		return fmt.Errorf("schema plan: %w", err)
	}
	if devURL != "" {
		resolvedDev, dErr := resolveEnvURIs([]string{devURL}, envObj)
		if dErr != nil {
			return fmt.Errorf("schema plan: %w", dErr)
		}
		if len(resolvedDev) > 0 {
			devURL = resolvedDev[0]
		}
	}
	if err := rejectAtlasCloudURIs(append(append(append([]string(nil), fromURIs...), toURIs...), devURL)...); err != nil {
		return err
	}

	dialectURIs := append(append([]string(nil), fromURIs...), toURIs...)
	if devURL != "" {
		dialectURIs = append(dialectURIs, devURL)
	}
	dialect, err := registry.DetectDialect(dialectURIs...)
	if err != nil {
		return fmt.Errorf("schema plan: %w", err)
	}

	var diffCfg config.DiffConfig
	if envObj != nil {
		diffCfg = envObj.Diff
	} else if proj != nil {
		diffCfg = proj.DefaultDiff
	}

	baseDir := ""
	if proj != nil {
		baseDir = proj.BaseDir
	}
	var allTargets []string
	for _, u := range append(append([]string(nil), fromURIs...), toURIs...) {
		if isLiveDBURI(u) {
			allTargets = append(allTargets, u)
		}
	}
	if err := validateCLIDevURL(ctx, dialect, devURL, allTargets, stderr); err != nil {
		return fmt.Errorf("schema plan: %w", err)
	}

	fromRealm, err := loadMergedSources(ctx, dialect, fromURIs, loader.Options{
		DevURL:     devURL,
		TargetURLs: allTargets,
		BaseDir:    baseDir,
		Project:    proj,
		Stderr:     stderr,
	}, stderr)
	if err != nil {
		return fmt.Errorf("schema plan: carregar --from: %w", err)
	}
	fromRealm, err = filterRealmStrictForDialect(fromRealm, dialect, schemas, excludes, includes)
	if err != nil {
		return err
	}
	if err := reportUnsupportedObjects(fromRealm, stderr); err != nil {
		return err
	}

	toRealm, err := loadMergedSources(ctx, dialect, toURIs, loader.Options{
		DevURL:     devURL,
		TargetURLs: allTargets,
		BaseDir:    baseDir,
		Project:    proj,
		Stderr:     stderr,
	}, stderr)
	if err != nil {
		return fmt.Errorf("schema plan: carregar --to: %w", err)
	}
	toRealm, err = filterRealmStrictForDialect(toRealm, dialect, schemas, excludes, includes)
	if err != nil {
		return err
	}
	if err := reportUnsupportedObjects(toRealm, stderr); err != nil {
		return err
	}
	if err := applyDiffSkipPolicy(dialect, fromRealm, toRealm, diffCfg); err != nil {
		return err
	}

	p, err := openCLIProvider(dialect, diffCfg.ConcurrentIdx)
	if err != nil {
		return err
	}
	ident := defaultSchemaPlanIdentity(dialect)
	if len(fromURIs) == 1 && isLiveDBURI(fromURIs[0]) {
		sess, oerr := p.Open(ctx, fromURIs[0], provider.OpenOptions{ReadOnly: true})
		if oerr != nil {
			return fmt.Errorf("schema plan: abrir banco vivo %q para identidade: %w", fromURIs[0], oerr)
		}
		liveID, ierr := sess.Identity(ctx)
		_ = sess.Close(context.WithoutCancel(ctx))
		if ierr != nil {
			return fmt.Errorf("schema plan: consultar identidade de %q: %w", fromURIs[0], ierr)
		}
		ident = liveID
	}

	ep, err := diff.NewEngine().GeneratePlan(ctx, plan.PlanRequest{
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

	if outFile != "" {
		if dir := filepath.Dir(outFile); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("schema plan: criar diretório para %q: %w", outFile, err)
			}
		}
		raw, err := json.MarshalIndent(ep, "", "  ")
		if err != nil {
			return fmt.Errorf("schema plan: serializar plano: %w", err)
		}
		if err := writeFileAtomic0600(outFile, append(raw, '\n')); err != nil {
			return fmt.Errorf("schema plan: gravar %q: %w", outFile, err)
		}
	}

	return writeSchemaPlanOutput(stdout, ep, format, outFile)
}

func detectDialectFromURI(u string) string {
	low := strings.ToLower(strings.TrimSpace(u))
	switch {
	case strings.HasPrefix(low, "postgres://"), strings.HasPrefix(low, "postgresql://"):
		return "postgres"
	case strings.HasPrefix(low, "sqlite://"), strings.HasPrefix(low, "sqlite3://"):
		return "sqlite"
	case strings.HasPrefix(low, "libsql://"):
		return "libsql"
	case strings.HasPrefix(low, "turso://"):
		return "turso"
	case strings.HasPrefix(low, "d1://"):
		return "d1"
	default:
		return ""
	}
}

func isLiveDBURI(u string) bool {
	return detectDialectFromURI(u) != ""
}

func defaultSchemaPlanIdentity(dialect string) plan.TargetIdentity {
	d := strings.ToLower(strings.TrimSpace(dialect))
	if d == "" {
		d = "sqlite"
	}
	if d == "postgres" || d == "postgresql" {
		return plan.TargetIdentity{
			Dialect:      "postgres",
			Engine:       "postgres",
			Capabilities: plan.Capabilities{SupportsSchemas: true},
		}
	}
	return plan.TargetIdentity{
		Dialect: d,
		Engine:  d,
	}
}

func writeSchemaPlanOutput(stdout io.Writer, ep *plan.ExecutionPlan, format, outFile string) error {
	stmts, opCount, hasDestructive := inspectExecutionPlan(ep)
	var warnings []string
	for _, g := range ep.Groups {
		warnings = append(warnings, g.Warnings...)
	}
	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, schemaPlanReport{
			PlanHash:       ep.PlanHash,
			FromStateHash:  ep.FromStateHash,
			ToStateHash:    ep.ToStateHash,
			OperationCount: opCount,
			Destructive:    hasDestructive,
			OutFile:        outFile,
			Statements:     stmts,
			Warnings:       warnings,
			Plan:           ep,
		})
	}
	if opCount == 0 {
		fmt.Fprintf(stdout, "-- Schema is synced, no changes planned (plan_hash=%s)\n", ep.PlanHash)
		return nil
	}
	fmt.Fprintf(stdout, "-- Stratum Execution Plan (plan_hash=%s, operations=%d, destructive=%v)\n", ep.PlanHash, opCount, hasDestructive)
	if outFile != "" {
		fmt.Fprintf(stdout, "-- Saved plan: %s\n", outFile)
	}
	for _, w := range warnings {
		fmt.Fprintf(stdout, "-- WARNING: %s\n", w)
	}
	_, err := io.WriteString(stdout, formatPlanSQL(ep))
	return err
}

func writeFileAtomic0600(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".stratum-plan-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}
