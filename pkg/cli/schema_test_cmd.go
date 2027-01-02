package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"stratum/pkg/devdb"
	"stratum/pkg/loader"
	"stratum/pkg/migdir"
	"stratum/pkg/provider"
	"stratum/pkg/provider/registry"
	"stratum/pkg/secret"
)

type schemaTestCaseResult struct {
	Name   string `json:"name"`
	File   string `json:"file,omitempty"`
	Passed bool   `json:"passed"`
	Error  string `json:"error,omitempty"`
}

type schemaTestReport struct {
	Passed int                    `json:"passed"`
	Failed int                    `json:"failed"`
	Total  int                    `json:"total"`
	Cases  []schemaTestCaseResult `json:"cases"`
}

type hclSchemaTestCase struct {
	Name  string
	File  string
	Steps []hclTestStep
}

func runSchemaTest(ctx context.Context, args []string, extraPaths []string, stdout, stderr io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}

	var srcURIs []string
	if u := strings.TrimSpace(flagValue(args, "--url", "-u")); u != "" {
		srcURIs = append(srcURIs, u)
	}
	srcURIs = append(srcURIs, flagValues(args, "--to", "")...)
	devURL := strings.TrimSpace(flagValue(args, "--dev-url", ""))
	runFilter := strings.TrimSpace(flagValue(args, "--run", ""))
	format := strings.TrimSpace(flagValue(args, "--format", ""))

	if envObj != nil {
		if len(srcURIs) == 0 {
			if len(envObj.Src) > 0 {
				srcURIs = envObj.Src
			} else if envObj.URL != "" {
				srcURIs = []string{envObj.URL}
			}
		}
		if devURL == "" {
			devURL = strings.TrimSpace(envObj.Dev)
		}
	}

	if len(srcURIs) == 0 {
		if fs := fallbackSchemaSrc(); fs != "" {
			srcURIs = []string{fs}
		} else if fu := fallbackTargetURL(); fu != "" {
			srcURIs = []string{fu}
		}
	}
	if devURL == "" {
		devURL = fallbackDevURL()
	}
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em schema test: %q (use text ou json)", format)
	}
	if len(srcURIs) == 0 {
		return fmt.Errorf("flag --url (-u), --to, env.src ou STRATUM_SRC/STRATUM_URL é obrigatória para schema test")
	}

	srcURIs, err = resolveEnvURIs(srcURIs, envObj)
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
	for _, checkU := range append(append([]string{}, srcURIs...), devURL) {
		if strings.Contains(strings.ToLower(checkU), "atlas://") {
			return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
		}
	}

	dialectURIs := append(append([]string{}, srcURIs...), devURL)
	if envObj != nil && envObj.URL != "" {
		dialectURIs = append(dialectURIs, envObj.URL)
	}
	dialect, err := registry.DetectDialect(dialectURIs...)
	if err != nil {
		return err
	}
	if err := validateCLIDevURL(ctx, dialect, devURL, srcURIs, stderr); err != nil {
		return err
	}

	baseDir := ""
	if proj != nil {
		baseDir = proj.BaseDir
	}
	realm, err := loadMergedSources(ctx, dialect, srcURIs, loader.Options{
		DevURL:     devURL,
		TargetURLs: srcURIs,
		BaseDir:    baseDir,
		Project:    proj,
		Stderr:     stderr,
	}, stderr)
	if err != nil {
		return fmt.Errorf("schema test: carregar schema: %w", err)
	}
	if err := reportUnsupportedObjects(realm, stderr); err != nil {
		return err
	}

	ddlSQL, err := renderRealmSQL(ctx, dialect, realm)
	if err != nil {
		return fmt.Errorf("schema test: renderizar DDL do schema: %w", err)
	}

	var results []schemaTestCaseResult

	// Built-in check: schema DDL evaluates cleanly in a fresh dev/sandbox DB.
	if runFilter == "" || strings.Contains("schema_valid", runFilter) {
		evalErr := evaluateSchemaDDLCheck(ctx, dialect, devURL, ddlSQL)
		res := schemaTestCaseResult{
			Name:   "schema_valid",
			Passed: evalErr == nil,
		}
		if evalErr != nil {
			res.Error = secret.NewRedactor().Redact(evalErr.Error())
		}
		results = append(results, res)
	}

	testFiles, err := discoverSchemaTestFiles(extraPaths, srcURIs)
	if err != nil {
		return fmt.Errorf("schema test: descobrir arquivos *.test.hcl: %w", err)
	}
	if len(testFiles) > 0 && !isSQLiteFamilyDialect(dialect) {
		return fmt.Errorf("schema test: arquivos *.test.hcl são suportados apenas no dialeto sqlite (recebido %q); a validação schema_valid suporta sqlite e postgres", dialect)
	}

	for _, tf := range testFiles {
		cases, err := parseSchemaTestHCL(tf)
		if err != nil {
			return fmt.Errorf("schema test: parse %s: %w", tf, err)
		}
		for _, tc := range cases {
			if runFilter != "" && !strings.Contains(tc.Name, runFilter) {
				continue
			}
			execErr := executeSQLiteSchemaTestCase(ctx, ddlSQL, tc)
			res := schemaTestCaseResult{
				Name:   tc.Name,
				File:   filepath.Base(tc.File),
				Passed: execErr == nil,
			}
			if execErr != nil {
				res.Error = execErr.Error()
			}
			results = append(results, res)
		}
	}

	rep := schemaTestReport{
		Total: len(results),
		Cases: results,
	}
	for _, r := range results {
		if r.Passed {
			rep.Passed++
		} else {
			rep.Failed++
		}
	}

	if strings.EqualFold(format, "json") {
		if err := writeJSONOutput(stdout, rep); err != nil {
			return err
		}
	} else {
		for _, r := range results {
			if r.Passed {
				fmt.Fprintf(stdout, "PASS %s\n", r.Name)
			} else {
				fmt.Fprintf(stdout, "FAIL %s: %s\n", r.Name, r.Error)
			}
		}
		fmt.Fprintf(stdout, "schema test: %d passed, %d failed (%d total)\n", rep.Passed, rep.Failed, rep.Total)
	}

	if runFilter != "" && rep.Total == 0 {
		return fmt.Errorf("schema test: nenhum caso de teste correspondeu ao filtro --run %q", runFilter)
	}
	if rep.Failed > 0 {
		return fmt.Errorf("schema test: %d test case(s) failed", rep.Failed)
	}
	return nil
}

func evaluateSchemaDDLCheck(ctx context.Context, dialect, devURL, ddlSQL string) error {
	if strings.TrimSpace(ddlSQL) == "" {
		return nil
	}
	stmts, err := splitRawSQL(ddlSQL, dialect)
	if err != nil {
		return err
	}
	if isSQLiteFamilyDialect(dialect) {
		if devURL == "" {
			devURL = "sqlite://:memory:"
		}
		_, err := devdb.EvalSQL(ctx, devURL, stmts)
		return err
	}
	if devURL == "" {
		return fmt.Errorf("--dev-url é obrigatório para testar schema no dialeto %q", dialect)
	}
	_, _, err = devdb.EvalPGSQL(ctx, devURL, stmts)
	return err
}

func splitRawSQL(raw, dialect string) ([]string, error) {
	f := &migdir.File{Name: "schema.sql", Bytes: []byte(raw)}
	parsed, err := migdir.SplitStatements(f, dialect)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(parsed))
	for _, s := range parsed {
		if t := strings.TrimSpace(s.Text); t != "" {
			out = append(out, t)
		}
	}
	return out, nil
}

func discoverSchemaTestFiles(extraPaths, srcURIs []string) ([]string, error) {
	seen := make(map[string]bool)
	var out []string
	addFile := func(p string) {
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if !seen[abs] {
			seen[abs] = true
			out = append(out, abs)
		}
	}

	if len(extraPaths) > 0 {
		for _, p := range extraPaths {
			clean := strings.TrimPrefix(p, "file://")
			fi, err := os.Stat(clean)
			if err != nil {
				return nil, err
			}
			if fi.IsDir() {
				found, err := discoverMigrateTestFiles(clean)
				if err != nil {
					return nil, err
				}
				for _, f := range found {
					addFile(f)
				}
			} else {
				addFile(clean)
			}
		}
		sort.Strings(out)
		return out, nil
	}

	// Auto-discover *.test.hcl alongside file:// schema sources.
	for _, u := range srcURIs {
		if !strings.HasPrefix(u, "file://") {
			continue
		}
		p := strings.TrimPrefix(u, "file://")
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		dir := p
		if !fi.IsDir() {
			dir = filepath.Dir(p)
		}
		found, err := discoverMigrateTestFiles(dir)
		if err != nil {
			return nil, err
		}
		for _, f := range found {
			addFile(f)
		}
	}
	sort.Strings(out)
	return out, nil
}

func parseSchemaTestHCL(path string) ([]hclSchemaTestCase, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, diags := hclsyntax.ParseConfig(raw, path, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return nil, fmt.Errorf("HCL syntax error: %s", diags.Error())
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("unexpected HCL body type")
	}
	var cases []hclSchemaTestCase
	for _, blk := range body.Blocks {
		if blk.Type != "test" {
			continue
		}
		if len(blk.Labels) < 2 {
			return nil, fmt.Errorf("test block em %s exige 2 labels (ex.: test \"schema\" \"nome\")", path)
		}
		if blk.Labels[0] == "migrate" {
			continue
		}
		if blk.Labels[0] != "schema" {
			return nil, fmt.Errorf("test block tipo %q não suportado em %s (esperado \"schema\")", blk.Labels[0], path)
		}
		tc := hclSchemaTestCase{
			Name: blk.Labels[1],
			File: path,
		}
		for _, stepBlk := range blk.Body.Blocks {
			step := hclTestStep{Kind: stepBlk.Type}
			switch stepBlk.Type {
			case "exec", "assert", "catch":
				attr, ok := stepBlk.Body.Attributes["sql"]
				if !ok {
					return nil, fmt.Errorf("test %q: block %q requires sql attribute", tc.Name, stepBlk.Type)
				}
				v, d := attr.Expr.Value(nil)
				if d.HasErrors() || v.Type() != cty.String {
					return nil, fmt.Errorf("test %q: %s.sql must be a string", tc.Name, stepBlk.Type)
				}
				step.SQL = v.AsString()
				if stepBlk.Type == "catch" {
					if eAttr, ok := stepBlk.Body.Attributes["error"]; ok {
						ev, ed := eAttr.Expr.Value(nil)
						if ed.HasErrors() || ev.Type() != cty.String {
							return nil, fmt.Errorf("test %q: catch.error must be a string", tc.Name)
						}
						step.WantError = ev.AsString()
					}
				}
			default:
				return nil, fmt.Errorf("test %q: unsupported step block %q", tc.Name, stepBlk.Type)
			}
			tc.Steps = append(tc.Steps, step)
		}
		cases = append(cases, tc)
	}
	return cases, nil
}

func executeSQLiteSchemaTestCase(ctx context.Context, ddlSQL string, tc hclSchemaTestCase) error {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		return fmt.Errorf("enable foreign_keys in test sandbox: %w", err)
	}

	if strings.TrimSpace(ddlSQL) != "" {
		stmts, err := splitRawSQL(ddlSQL, "sqlite")
		if err != nil {
			return fmt.Errorf("split schema DDL: %w", err)
		}
		for _, st := range stmts {
			if _, err := db.ExecContext(ctx, st); err != nil {
				return fmt.Errorf("apply schema DDL failed (%s): %w", st, err)
			}
		}
	}

	for _, step := range tc.Steps {
		switch step.Kind {
		case "exec":
			if _, err := db.ExecContext(ctx, step.SQL); err != nil {
				return fmt.Errorf("exec failed (%s): %w", step.SQL, err)
			}
		case "assert":
			var val any
			err := db.QueryRowContext(ctx, step.SQL).Scan(&val)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("assertion failed (%s): query returned no rows", step.SQL)
			}
			if err != nil {
				return fmt.Errorf("assert query failed (%s): %w", step.SQL, err)
			}
			if !isTruthySQLValue(val) {
				return fmt.Errorf("assertion failed (%s): got %v", step.SQL, val)
			}
		case "catch":
			_, err := db.ExecContext(ctx, step.SQL)
			if err == nil {
				return fmt.Errorf("catch expected error for (%s), but succeeded", step.SQL)
			}
			if step.WantError != "" && !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(step.WantError)) {
				return fmt.Errorf("catch error %q did not match expected %q", err.Error(), step.WantError)
			}
		}
	}
	return nil
}
