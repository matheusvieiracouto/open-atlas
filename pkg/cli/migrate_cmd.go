package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"stratum/pkg/config"
	"stratum/pkg/diff"
	"stratum/pkg/loader"
	"stratum/pkg/migdir"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/d1"
	"stratum/pkg/provider/registry"
)

func resolveMigrationDirURI(args []string, envObj *config.Env) (string, bool, error) {
	dirURI := flagValue(args, "--dir", "")
	fromConfig := false
	if dirURI == "" && envObj != nil && envObj.Migration.Dir != "" {
		dirURI = envObj.Migration.Dir
		fromConfig = true
	}
	if dirURI == "" {
		if fd := fallbackMigrationDir(); fd != "" {
			dirURI = fd
		}
	}
	if dirURI == "" {
		dirURI = "file://" + migdir.DefaultDirName
	}
	if strings.HasPrefix(dirURI, "env://") {
		if envObj == nil {
			return "", false, fmt.Errorf("URI %q exige --env selecionado em atlas.hcl", dirURI)
		}
		if strings.EqualFold(strings.TrimPrefix(dirURI, "env://"), "migration.dir") {
			if envObj.Migration.Dir == "" {
				return "", false, fmt.Errorf("env.%s.migration.dir está vazio", envObj.Name)
			}
			dirURI = envObj.Migration.Dir
			fromConfig = true
		} else {
			return "", false, fmt.Errorf("atributo não suportado em --dir: %q", dirURI)
		}
	}
	if strings.Contains(strings.ToLower(dirURI), "atlas://") {
		return "", false, fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
	}
	return dirURI, fromConfig, nil
}

func runMigrateDiff(ctx context.Context, args []string, rawName string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	dirURI, dirFromConfig, err := resolveMigrationDirURI(args, envObj)
	if err != nil {
		return err
	}
	toURIs := flagValues(args, "--to", "")
	devURL := flagValue(args, "--dev-url", "")
	format := flagValue(args, "--format", "")
	qualifier := flagValue(args, "--qualifier", "")
	dryRun := getBoolFlag(args, "--dry-run")
	schemas := splitCSV(flagValues(args, "--schema", "-s"))
	excludes := splitCSV(flagValues(args, "--exclude", ""))
	includes := splitCSV(flagValues(args, "--include", ""))

	if envObj != nil {
		if len(toURIs) == 0 {
			toURIs = envObj.Src
		}
		if devURL == "" {
			devURL = envObj.Dev
		}
		if format == "" {
			format = envObj.Format.MigrateDiff
		}
		if len(schemas) == 0 {
			schemas = envObj.Schemas
		}
		if len(excludes) == 0 {
			excludes = envObj.Exclude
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
	if len(toURIs) == 0 {
		return fmt.Errorf("flag --to, env.src ou STRATUM_SRC é obrigatória para migrate diff")
	}
	resolvedTo, err := resolveEnvURIs(toURIs, envObj)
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
	for _, checkU := range append(append([]string{}, resolvedTo...), devURL) {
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
	dialectURIs := append(append([]string{}, resolvedTo...), devURL)
	if envObj != nil && envObj.URL != "" {
		dialectURIs = append(dialectURIs, envObj.URL)
	}
	dialect, err := registry.DetectDialect(dialectURIs...)
	if err != nil {
		return err
	}
	if qualifier != "" && isSQLiteFamilyDialect(dialect) && !strings.EqualFold(qualifier, "main") {
		return fmt.Errorf("--qualifier %q não é suportado no dialeto SQLite (use vazio ou 'main')", qualifier)
	}
	migName, err := migdir.SanitizeName(rawName)
	if err != nil {
		return err
	}

	if err := validateCLIDevURL(ctx, dialect, devURL, resolvedTo, stderr); err != nil {
		return err
	}

	baseDir := ""
	if proj != nil {
		baseDir = proj.BaseDir
	}
	dir, err := migdir.Open(dirURI)
	if err != nil {
		return err
	}
	if dirFromConfig && !filepath.IsAbs(dir.Path) && baseDir != "" {
		dir.Path = filepath.Join(baseDir, dir.Path)
	}

	lopts := loader.Options{
		DevURL:     devURL,
		TargetURLs: resolvedTo,
		BaseDir:    baseDir,
		Project:    proj,
		Stderr:     stderr,
	}

	fromRealm, err := loader.ReplayMigrations(ctx, dialect, dir.Path, lopts)
	if err != nil {
		return err
	}
	toRealm, err := loadMergedSources(ctx, dialect, resolvedTo, lopts, stderr)
	if err != nil {
		return err
	}

	fromRealm, err = filterRealmStrictForDialect(fromRealm, dialect, schemas, excludes, includes)
	if err != nil {
		return err
	}
	toRealm, err = filterRealmStrictForDialect(toRealm, dialect, schemas, excludes, includes)
	if err != nil {
		return err
	}
	if err := reportUnsupportedObjects(fromRealm, stderr); err != nil {
		return err
	}
	if err := reportUnsupportedObjects(toRealm, stderr); err != nil {
		return err
	}
	var diffCfg config.DiffConfig
	if envObj != nil {
		diffCfg = envObj.Diff
		if err := applyDiffSkipPolicy(dialect, fromRealm, toRealm, diffCfg); err != nil {
			return err
		}
	} else if proj != nil {
		diffCfg = proj.DefaultDiff
		if err := applyDiffSkipPolicy(dialect, fromRealm, toRealm, diffCfg); err != nil {
			return err
		}
	}

	p, err := openCLIProvider(dialect, diffCfg.ConcurrentIdx)
	if err != nil {
		return err
	}
	eng := diff.NewEngine()
	pl, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    Version,
		TargetIdentity: defaultSchemaPlanIdentity(dialect),
		FromState:      fromRealm,
		ToState:        toRealm,
		Options:        plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		return fmt.Errorf("migrate diff plan: %w", err)
	}
	hasOps := false
	for _, g := range pl.Groups {
		for _, op := range g.Operations {
			if strings.TrimSpace(op.SQL) != "" {
				hasOps = true
				break
			}
		}
	}
	if !hasOps {
		if getBoolFlag(args, "--export-wrangler") && !dryRun {
			wranglerDir := flagValue(args, "--wrangler-dir", "")
			wRes, wErr := d1.ExportWranglerMigrations(dir.Path, d1.WranglerExportOptions{
				OutDir:    wranglerDir,
				Overwrite: true,
			})
			if wErr != nil {
				return wErr
			}
			for _, w := range wRes.Warnings {
				fmt.Fprintf(stderr, "stratum: aviso wrangler: %s\n", w)
			}
		}
		fmt.Fprintln(stdout, "The migration directory is synced with desired schema, no changes to be made")
		return nil
	}

	sqlBytes, err := migdir.FormatMigrationSQL(pl, migdir.FormatOptions{
		Dialect:   dialect,
		Qualifier: qualifier,
	})
	if err != nil {
		return err
	}

	ver, err := dir.NextVersion(time.Now().UTC())
	if err != nil {
		return err
	}
	filename := ver + ".sql"
	if migName != "" {
		filename = ver + "_" + migName + ".sql"
	}

	if dryRun {
		if strings.EqualFold(strings.TrimSpace(format), "json") {
			payload := map[string]any{
				"file": filename,
				"dir":  dir.Path,
				"sql":  string(sqlBytes),
				"plan": pl,
			}
			return writeJSONOutput(stdout, payload)
		}
		fmt.Fprintf(stdout, "-- %s\n%s", filepath.Join(dir.Path, filename), string(sqlBytes))
		return nil
	}

	if err := dir.WriteMigrationAndSum(filename, sqlBytes); err != nil {
		return err
	}

	if getBoolFlag(args, "--export-wrangler") {
		wranglerDir := flagValue(args, "--wrangler-dir", "")
		wRes, wErr := d1.ExportWranglerMigrations(dir.Path, d1.WranglerExportOptions{
			OutDir:    wranglerDir,
			Overwrite: true,
		})
		if wErr != nil {
			return wErr
		}
		for _, w := range wRes.Warnings {
			fmt.Fprintf(stderr, "stratum: aviso wrangler: %s\n", w)
		}
	}

	if strings.EqualFold(strings.TrimSpace(format), "json") {
		payload := map[string]any{
			"file": filename,
			"path": filepath.Join(dir.Path, filename),
			"dir":  dir.Path,
			"sql":  string(sqlBytes),
		}
		return writeJSONOutput(stdout, payload)
	}
	fmt.Fprintf(stdout, "%s\n", filepath.Join(dir.Path, filename))
	return nil
}

func runMigrateNew(ctx context.Context, args []string, rawName string, stdout, stderr io.Writer) error {
	_ = ctx
	_ = stderr
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	dirURI, dirFromConfig, err := resolveMigrationDirURI(args, envObj)
	if err != nil {
		return err
	}
	migName, err := migdir.SanitizeName(rawName)
	if err != nil {
		return err
	}
	dir, err := migdir.Open(dirURI)
	if err != nil {
		return err
	}
	if dirFromConfig && !filepath.IsAbs(dir.Path) && proj != nil && proj.BaseDir != "" {
		dir.Path = filepath.Join(proj.BaseDir, dir.Path)
	}
	if dir.Exists() {
		if err := migdir.ValidateSum(dir); err != nil {
			return err
		}
	}
	ver, err := dir.NextVersion(time.Now().UTC())
	if err != nil {
		return err
	}
	filename := ver + ".sql"
	if migName != "" {
		filename = ver + "_" + migName + ".sql"
	}
	if err := dir.WriteMigrationAndSum(filename, []byte{}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s\n", filepath.Join(dir.Path, filename))
	return nil
}

func runMigrateHash(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	_ = ctx
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	dirURI, dirFromConfig, err := resolveMigrationDirURI(args, envObj)
	if err != nil {
		return err
	}
	dir, err := migdir.Open(dirURI)
	if err != nil {
		return err
	}
	if dirFromConfig && !filepath.IsAbs(dir.Path) && proj != nil && proj.BaseDir != "" {
		dir.Path = filepath.Join(proj.BaseDir, dir.Path)
	}
	if !dir.Exists() {
		return fmt.Errorf("migrate hash: diretório %q não encontrado", dir.Path)
	}
	files, err := dir.Files()
	if err != nil {
		return err
	}
	hf, err := migdir.NewHashFile(files)
	if err != nil {
		return err
	}
	if err := dir.WriteSumFile(hf); err != nil {
		return err
	}
	_ = dir.EnsureGitAttributes()
	fmt.Fprintf(stdout, "%s\n", filepath.Join(dir.Path, migdir.HashFileName))
	return nil
}

func runMigrateValidate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	dirURI, dirFromConfig, err := resolveMigrationDirURI(args, envObj)
	if err != nil {
		return err
	}
	devURL := flagValue(args, "--dev-url", "")
	if devURL == "" && envObj != nil {
		devURL = envObj.Dev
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
	if strings.Contains(strings.ToLower(devURL), "atlas://") {
		return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
	}
	dir, err := migdir.Open(dirURI)
	if err != nil {
		return err
	}
	baseDir := ""
	if proj != nil {
		baseDir = proj.BaseDir
	}
	if dirFromConfig && !filepath.IsAbs(dir.Path) && baseDir != "" {
		dir.Path = filepath.Join(baseDir, dir.Path)
	}
	if !dir.Exists() {
		return fmt.Errorf("migrate validate: diretório %q não encontrado", dir.Path)
	}
	dialectURIs := []string{devURL}
	if envObj != nil && envObj.URL != "" {
		dialectURIs = append(dialectURIs, envObj.URL)
	}
	dialect, err := registry.DetectDialect(dialectURIs...)
	if err != nil {
		return err
	}
	rep, err := migdir.ValidateDir(dir, dialect)
	if err != nil {
		return err
	}
	if rep.FileCount > 0 {
		var targetURLs []string
		if envObj != nil && envObj.URL != "" {
			targetURLs = append(targetURLs, envObj.URL)
		}
		if err := validateCLIDevURL(ctx, dialect, devURL, targetURLs, stderr); err != nil {
			return err
		}
		if _, err := loader.ReplayMigrations(ctx, dialect, dir.Path, loader.Options{
			DevURL:     devURL,
			TargetURLs: targetURLs,
			BaseDir:    baseDir,
			Project:    proj,
			Stderr:     stderr,
		}); err != nil {
			return err
		}
	}
	fmt.Fprintf(stdout, "Migration directory %q is valid (%d files, %d statements, atlas.sum OK)\n", dir.Path, rep.FileCount, rep.StmtCount)
	return nil
}
