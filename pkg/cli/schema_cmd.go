package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/template"

	"stratum/pkg/config"
	"stratum/pkg/envfile"
	"stratum/pkg/devdb"
	"stratum/pkg/diff"
	"stratum/pkg/hclschema"
	"stratum/pkg/loader"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/provider/registry"
	"stratum/pkg/schema"
)

func parseVars(rawVars []string) (map[string]string, error) {
	out := make(map[string]string, len(rawVars))
	for _, rv := range rawVars {
		idx := strings.IndexByte(rv, '=')
		if idx <= 0 {
			return nil, fmt.Errorf("formato inválido para --var %q (esperado nome=valor)", rv)
		}
		out[rv[:idx]] = rv[idx+1:]
	}
	return out, nil
}

func loadOptionalProjectEnv(args []string) (*config.Project, *config.Env, error) {
	envName := flagValue(args, "--env", "")
	explicitCfg := resolveConfigPath(args)
	envFromProfile := false
	if envName == "" {
		profiles := envfile.ResolveProfiles("", os.LookupEnv)
		if len(profiles) > 0 {
			if explicitCfg != "" {
				envName = profiles[len(profiles)-1]
				envFromProfile = true
			} else if _, statErr := os.Stat("atlas.hcl"); statErr == nil {
				envName = profiles[len(profiles)-1]
				envFromProfile = true
			}
		}
	}
	if envName == "" && explicitCfg == "" {
		return nil, nil, nil
	}
	vars, err := parseVars(flagValues(args, "--var", ""))
	if err != nil {
		return nil, nil, err
	}
	proj, err := config.Load(config.LoadOptions{
		ConfigPath: explicitCfg,
		Vars:       vars,
	})
	if err != nil {
		// If no explicit --config/STRATUM_CONFIG was provided and no atlas.hcl exists in cwd,
		// allow pure .env.<profile> / mise workflow without requiring atlas.hcl.
		if explicitCfg == "" && errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		if errors.Is(err, config.ErrCloudUnsupported) {
			return nil, nil, fmt.Errorf("%w: %v", provider.ErrOutOfScopeCloud, err)
		}
		return nil, nil, err
	}
	if envName == "" {
		return proj, nil, nil
	}
	envObj, err := proj.GetEnv(envName)
	if err != nil {
		// If atlas.hcl was discovered implicitly (no --config) or envName came from ambient
		// MISE_ENV/STRATUM_ENV and lacks this profile block, fall back cleanly to .env.<profile>.
		if explicitCfg == "" || envFromProfile {
			return proj, nil, nil
		}
		return nil, nil, err
	}
	return proj, envObj, nil
}

func openCLIProvider(dialect string, concurrentIdx bool) (provider.Provider, error) {
	if strings.EqualFold(dialect, "postgres") {
		return postgres.NewWithConcurrentIndex(concurrentIdx), nil
	}
	return registry.OpenProvider(dialect)
}

func validateCLIDevURL(ctx context.Context, dialect, devURL string, targets []string, stderr io.Writer) error {
	if strings.TrimSpace(devURL) == "" {
		return nil
	}
	devScheme := registry.SchemeOf(devURL)
	if devScheme == "libsql" || devScheme == "turso" || devScheme == "d1" {
		return fmt.Errorf("%w: --dev-url %s:// não é permitido para bancos remotos; use sqlite://file?mode=memory localmente", provider.ErrDevGuardBlocked, devScheme)
	}
	if strings.EqualFold(dialect, "postgres") {
		warnings, err := devdb.ValidatePGDevURL(ctx, devURL, targets...)
		for _, w := range warnings {
			fmt.Fprintf(stderr, "stratum: aviso: %s\n", w)
		}
		return err
	}
	return devdb.ValidateDevURL(ctx, devURL, targets...)
}

func splitCSV(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, part := range strings.Split(v, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func resolveEnvURIs(uris []string, envObj *config.Env) ([]string, error) {
	var out []string
	for _, raw := range uris {
		u := strings.TrimSpace(raw)
		if !strings.HasPrefix(u, "env://") {
			out = append(out, raw)
			continue
		}
		if envObj == nil {
			return nil, fmt.Errorf("URI %q exige --env selecionado em atlas.hcl", raw)
		}
		attr := strings.ToLower(strings.TrimPrefix(u, "env://"))
		switch attr {
		case "url":
			if envObj.URL == "" {
				return nil, fmt.Errorf("env.%s.url está vazio para %q", envObj.Name, raw)
			}
			out = append(out, envObj.URL)
		case "src":
			if len(envObj.Src) == 0 {
				return nil, fmt.Errorf("env.%s.src está vazio para %q", envObj.Name, raw)
			}
			out = append(out, envObj.Src...)
		case "dev":
			if envObj.Dev == "" {
				return nil, fmt.Errorf("env.%s.dev está vazio para %q", envObj.Name, raw)
			}
			out = append(out, envObj.Dev)
		default:
			return nil, fmt.Errorf("atributo desconhecido em %q (suportados: env://url, env://src, env://dev)", raw)
		}
	}
	return out, nil
}

func reportUnsupportedObjects(realm *schema.Realm, stderr io.Writer) error {
	if realm == nil {
		return nil
	}
	seen := make(map[string]bool)
	var all []schema.UnsupportedObject
	add := func(u schema.UnsupportedObject) {
		k := u.Kind + "|" + u.Schema + "|" + u.Name + "|" + u.Reason
		if !seen[k] {
			seen[k] = true
			all = append(all, u)
		}
	}
	for _, u := range realm.UnsupportedObjects {
		add(u)
	}
	for _, sc := range realm.Schemas {
		for _, u := range sc.UnsupportedObjects {
			add(u)
		}
	}
	var fatal []string
	for _, u := range all {
		switch u.Kind {
		case "virtual_table":
			fmt.Fprintf(stderr, "stratum: aviso: objeto não suportado ignorado (%s %q): %s\n", u.Kind, u.Name, u.Reason)
		default:
			fatal = append(fatal, fmt.Sprintf("%s %q: %s", u.Kind, u.Name, u.Reason))
		}
	}
	if len(fatal) > 0 {
		return fmt.Errorf("objeto(s) não suportado(s) impedem representação fiel do schema: %s", strings.Join(fatal, "; "))
	}
	return nil
}

func runSchemaInspect(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	u := flagValue(args, "--url", "-u")
	devURL := flagValue(args, "--dev-url", "")
	format := flagValue(args, "--format", "")
	schemas := splitCSV(flagValues(args, "--schema", "-s"))
	excludes := splitCSV(flagValues(args, "--exclude", ""))
	includes := splitCSV(flagValues(args, "--include", ""))

	if envObj != nil {
		if u == "" {
			u = envObj.URL
		}
		if devURL == "" {
			devURL = envObj.Dev
		}
		if format == "" {
			format = envObj.Format.SchemaInspect
		}
		if len(schemas) == 0 {
			schemas = envObj.Schemas
		}
		if len(excludes) == 0 {
			excludes = envObj.Exclude
		}
	}
	if u == "" {
		u = fallbackTargetURL()
	}
	if devURL == "" {
		devURL = fallbackDevURL()
	}
	if u == "" {
		return fmt.Errorf("flag --url (-u), env.url ou STRATUM_URL/DATABASE_URL é obrigatória para schema inspect")
	}
	resolvedURLs, err := resolveEnvURIs([]string{u}, envObj)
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
	for _, checkU := range append(append([]string{}, resolvedURLs...), devURL) {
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
	dialectURIs := append(append([]string{}, resolvedURLs...), devURL)
	if envObj != nil && envObj.URL != "" {
		dialectURIs = append(dialectURIs, envObj.URL)
	}
	dialect, err := registry.DetectDialect(dialectURIs...)
	if err != nil {
		return err
	}
	if err := validateCLIDevURL(ctx, dialect, devURL, resolvedURLs, stderr); err != nil {
		return err
	}
	baseDir := ""
	if proj != nil {
		baseDir = proj.BaseDir
	}
	realm, err := loadMergedSources(ctx, dialect, resolvedURLs, loader.Options{
		DevURL:     devURL,
		TargetURLs: resolvedURLs,
		BaseDir:    baseDir,
		Project:    proj,
		Stderr:     stderr,
	}, stderr)
	if err != nil {
		return err
	}
	realm, err = filterRealmStrictForDialect(realm, dialect, schemas, excludes, includes)
	if err != nil {
		return err
	}
	if err := reportUnsupportedObjects(realm, stderr); err != nil {
		return err
	}

	return renderInspectOutput(ctx, dialect, realm, format, stdout)
}

func renderInspectOutput(ctx context.Context, dialect string, realm *schema.Realm, format string, stdout io.Writer) error {
	f := strings.TrimSpace(format)
	if f == "" || strings.EqualFold(f, "hcl") {
		hclOut, err := hclschema.Marshal(dialect, realm)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, hclOut)
		return err
	}
	if strings.EqualFold(f, "json") {
		return writeJSONOutput(stdout, realm)
	}
	if strings.EqualFold(f, "sql") {
		sqlOut, err := renderRealmSQL(ctx, dialect, realm)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, sqlOut)
		return err
	}
	// Go template support (Atlas CE compatible: '{{ sql . }}', '{{ json . }}', '{{ hcl . }}')
	tmpl, err := template.New("inspect").Funcs(template.FuncMap{
		"sql": func(v any, indent ...string) (string, error) {
			return renderRealmSQL(ctx, dialect, realm)
		},
		"hcl": func(v any) (string, error) {
			return hclschema.Marshal(dialect, realm)
		},
		"json": func(v any) (string, error) {
			b, err := json.MarshalIndent(realm, "", "  ")
			return string(b), err
		},
	}).Parse(f)
	if err != nil {
		return fmt.Errorf("formato --format inválido %q: %w", f, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, realm); err != nil {
		return fmt.Errorf("erro ao executar --format %q: %w", f, err)
	}
	out := buf.String()
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	_, err = io.WriteString(stdout, out)
	return err
}

func renderRealmSQL(ctx context.Context, dialect string, realm *schema.Realm) (string, error) {
	p, err := registry.OpenProvider(dialect)
	if err != nil {
		return "", err
	}
	eng := diff.NewEngine()
	defSchema := "main"
	if strings.EqualFold(dialect, "postgres") {
		defSchema = "public"
	}
	empty := &schema.Realm{Schemas: []*schema.Schema{{Name: defSchema}}}
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    Version,
		TargetIdentity: defaultSchemaPlanIdentity(dialect),
		FromState:      empty,
		ToState:        realm,
		Options:        plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		return "", err
	}
	return formatPlanSQL(ep), nil
}

func formatPlanSQL(ep *plan.ExecutionPlan) string {
	var b strings.Builder
	for _, g := range ep.Groups {
		for _, w := range g.Warnings {
			fmt.Fprintf(&b, "-- WARNING: %s\n", w)
		}
		for _, op := range g.Operations {
			s := strings.TrimSpace(op.SQL)
			if s == "" {
				continue
			}
			if !strings.HasSuffix(s, ";") {
				s += ";"
			}
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func loadMergedSources(ctx context.Context, dialect string, uris []string, opts loader.Options, stderr io.Writer) (*schema.Realm, error) {
	for _, u := range uris {
		if strings.HasPrefix(u, "external://") && opts.Project != nil {
			if ext := opts.Project.ExternalSchemas[strings.TrimPrefix(u, "external://")]; ext != nil {
				fmt.Fprintf(stderr, "stratum: executando external_schema %q: %s\n", ext.Name, ext.DisplayCommand)
			}
		}
	}
	return loader.LoadMulti(ctx, dialect, uris, opts)
}

func runSchemaDiff(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	fromURIs := flagValues(args, "--from", "-f")
	toURIs := flagValues(args, "--to", "")
	devURL := flagValue(args, "--dev-url", "")
	format := flagValue(args, "--format", "")
	schemas := splitCSV(flagValues(args, "--schema", "-s"))
	excludes := splitCSV(flagValues(args, "--exclude", ""))
	includes := splitCSV(flagValues(args, "--include", ""))

	if envObj != nil {
		if len(fromURIs) == 0 && envObj.URL != "" {
			fromURIs = []string{envObj.URL}
		}
		if len(toURIs) == 0 && len(envObj.Src) > 0 {
			toURIs = envObj.Src
		}
		if devURL == "" {
			devURL = envObj.Dev
		}
		if format == "" {
			format = envObj.Format.SchemaDiff
		}
		if len(schemas) == 0 {
			schemas = envObj.Schemas
		}
		if len(excludes) == 0 {
			excludes = envObj.Exclude
		}
	}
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
		return fmt.Errorf("flags --from e --to são obrigatórias para schema diff")
	}
	fromURIs, err = resolveEnvURIs(fromURIs, envObj)
	if err != nil {
		return err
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
	for _, checkU := range append(append(append([]string{}, fromURIs...), toURIs...), devURL) {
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

	baseDir := ""
	if proj != nil {
		baseDir = proj.BaseDir
	}
	allTargets := append(append([]string{}, fromURIs...), toURIs...)
	dialectURIs := append(append([]string{}, allTargets...), devURL)
	if envObj != nil && envObj.URL != "" {
		dialectURIs = append(dialectURIs, envObj.URL)
	}
	dialect, err := registry.DetectDialect(dialectURIs...)
	if err != nil {
		return err
	}
	if err := validateCLIDevURL(ctx, dialect, devURL, allTargets, stderr); err != nil {
		return err
	}
	lopts := loader.Options{
		DevURL:     devURL,
		TargetURLs: allTargets,
		BaseDir:    baseDir,
		Project:    proj,
		Stderr:     stderr,
	}

	fromRealm, err := loadMergedSources(ctx, dialect, fromURIs, lopts, stderr)
	if err != nil {
		return err
	}
	toRealm, err := loadMergedSources(ctx, dialect, toURIs, lopts, stderr)
	if err != nil {
		return err
	}
	fromRealm, err = filterRealmStrictForDialect(fromRealm, dialect, schemas, excludes, includes)
	if err != nil {
		return err
	}
	if err := reportUnsupportedObjects(fromRealm, stderr); err != nil {
		return err
	}
	toRealm, err = filterRealmStrictForDialect(toRealm, dialect, schemas, excludes, includes)
	if err != nil {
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
	ep, err := eng.GeneratePlan(ctx, plan.PlanRequest{
		ToolVersion:    Version,
		TargetIdentity: defaultSchemaPlanIdentity(dialect),
		FromState:      fromRealm,
		ToState:        toRealm,
		Options:        plan.PlanOptions{AllowDestructive: true},
	}, p.DiffHooks(), p.PlanRenderer())
	if err != nil {
		return err
	}

	sqlOut := formatPlanSQL(ep)
	hasDrift := strings.TrimSpace(sqlOut) != ""
	f := strings.TrimSpace(format)

	if !hasDrift && (f == "" || strings.EqualFold(f, "sql")) {
		fmt.Fprintln(stdout, "Schemas are synced, no changes to be made.")
		return nil
	}

	var writeErr error
	switch {
	case f == "" || strings.EqualFold(f, "sql"):
		_, writeErr = io.WriteString(stdout, sqlOut)
	case strings.EqualFold(f, "json"):
		writeErr = writeJSONOutput(stdout, ep)
	default:
		tmpl, err := template.New("diff").Funcs(template.FuncMap{
			"sql": func(v any, indent ...string) string {
				return sqlOut
			},
			"json": func(v any) (string, error) {
				b, err := json.MarshalIndent(ep, "", "  ")
				return string(b), err
			},
		}).Parse(f)
		if err != nil {
			return fmt.Errorf("formato --format inválido %q: %w", f, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, ep); err != nil {
			return fmt.Errorf("erro ao executar --format %q: %w", f, err)
		}
		out := buf.String()
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		_, writeErr = io.WriteString(stdout, out)
	}
	if writeErr != nil {
		return writeErr
	}
	if hasDrift && getBoolFlag(args, "--detailed-exit-codes") {
		return ErrDriftDetected
	}
	return nil
}
