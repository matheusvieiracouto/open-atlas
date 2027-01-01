package cli

import (
	"context"
	"database/sql"
	"encoding/json"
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
	"stratum/pkg/migdir"
	"stratum/pkg/provider"
	"stratum/pkg/provider/registry"
	"stratum/pkg/secret"
)

type migrateTestCaseResult struct {
	Name   string `json:"name"`
	File   string `json:"file,omitempty"`
	Passed bool   `json:"passed"`
	Error  string `json:"error,omitempty"`
}

type migrateTestReport struct {
	Passed int                     `json:"passed"`
	Failed int                     `json:"failed"`
	Total  int                     `json:"total"`
	Cases  []migrateTestCaseResult `json:"cases"`
}

type hclMigrateTestCase struct {
	Name  string
	File  string
	Steps []hclTestStep
}

type hclTestStep struct {
	Kind      string // "migrate" | "exec" | "assert" | "catch"
	SQL       string
	WantError string
	Target    string // optional version limit for migrate { to = "..." }
}

func runMigrateTest(ctx context.Context, args []string, stdout, _ io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	devURL := strings.TrimSpace(flagValue(args, "--dev-url", ""))
	if devURL == "" && envObj != nil {
		devURL = strings.TrimSpace(envObj.Dev)
	}
	if strings.HasPrefix(strings.ToLower(devURL), "env://") {
		resolved, rErr := resolveEnvURIs([]string{devURL}, envObj)
		if rErr != nil {
			return fmt.Errorf("migrate test: resolver --dev-url: %w", rErr)
		}
		if len(resolved) > 0 {
			devURL = resolved[0]
		}
	}
	if strings.Contains(strings.ToLower(devURL), "atlas://") {
		return fmt.Errorf("%w: atlas:// URL scheme is not supported in local-only Stratum", provider.ErrOutOfScopeCloud)
	}

	dialect := "sqlite"
	if devURL != "" {
		d, dErr := registry.DialectForURI(devURL)
		if dErr != nil {
			return fmt.Errorf("migrate test: --dev-url inválido: %w", dErr)
		}
		if d != "" {
			dialect = d
		}
	} else if envObj != nil && envObj.URL != "" {
		if d, dErr := registry.DialectForURI(envObj.URL); dErr == nil && d != "" {
			dialect = d
		}
	}

	runFilter := strings.TrimSpace(flagValue(args, "--run", ""))
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("formato não suportado em migrate test: %q (use text ou json)", format)
	}

	dir, files, _, err := openValidatedMigDir(args, proj, envObj, dialect)
	if err != nil {
		return err
	}

	var results []migrateTestCaseResult

	// Built-in test 1: replay all migrations cleanly on an isolated sandbox/dev DB.
	if runFilter == "" || strings.Contains("replay_all_migrations", runFilter) {
		replayErr := runMigrationReplayCheck(ctx, dialect, devURL, files)
		res := migrateTestCaseResult{
			Name:   "replay_all_migrations",
			File:   dir.Path,
			Passed: replayErr == nil,
		}
		if replayErr != nil {
			res.Error = secret.NewRedactor().Redact(replayErr.Error())
		}
		results = append(results, res)
	}

	// Discover any *.test.hcl files in dir.Path.
	testFiles, err := discoverMigrateTestFiles(dir.Path)
	if err != nil {
		return fmt.Errorf("migrate test: descobrir arquivos *.test.hcl: %w", err)
	}
	if len(testFiles) > 0 && !isSQLiteFamilyDialect(dialect) {
		return fmt.Errorf("migrate test: arquivos *.test.hcl são suportados apenas no dialeto sqlite (recebido %q); o replay completo de migrations suporta sqlite e postgres", dialect)
	}
	for _, tf := range testFiles {
		cases, err := parseMigrateTestHCL(tf)
		if err != nil {
			return fmt.Errorf("migrate test: parse %s: %w", tf, err)
		}
		for _, tc := range cases {
			if runFilter != "" && !strings.Contains(tc.Name, runFilter) {
				continue
			}
			execErr := executeSQLiteMigrateTestCase(ctx, files, tc)
			res := migrateTestCaseResult{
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

	rep := migrateTestReport{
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
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(stdout, string(b)); err != nil {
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
		fmt.Fprintf(stdout, "migrate test: %d passed, %d failed (%d total)\n", rep.Passed, rep.Failed, rep.Total)
	}

	if rep.Failed > 0 {
		return fmt.Errorf("migrate test: %d test case(s) failed", rep.Failed)
	}
	return nil
}

func runMigrationReplayCheck(ctx context.Context, dialect, devURL string, files []*migdir.File) error {
	var stmts []string
	for _, f := range migdir.EffectiveReplayFiles(files) {
		fs, err := migdir.SplitStatements(f, dialect)
		if err != nil {
			return fmt.Errorf("split %s: %w", f.Name, err)
		}
		for _, s := range fs {
			stmts = append(stmts, s.Text)
		}
	}
	if isSQLiteFamilyDialect(dialect) {
		if devURL == "" {
			devURL = "sqlite://:memory:"
		}
		_, err := devdb.EvalSQL(ctx, devURL, stmts)
		return err
	}
	if devURL == "" {
		return fmt.Errorf("--dev-url é obrigatório para testar migrations no dialeto %q", dialect)
	}
	_, _, err := devdb.EvalPGSQL(ctx, devURL, stmts)
	return err
}

func discoverMigrateTestFiles(dirPath string) ([]string, error) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(strings.ToLower(e.Name()), ".test.hcl") {
			out = append(out, filepath.Join(dirPath, e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}

func parseMigrateTestHCL(path string) ([]hclMigrateTestCase, error) {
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
	var cases []hclMigrateTestCase
	for _, blk := range body.Blocks {
		if blk.Type != "test" {
			continue
		}
		if len(blk.Labels) < 2 || blk.Labels[0] != "migrate" {
			continue
		}
		tc := hclMigrateTestCase{
			Name: blk.Labels[1],
			File: path,
		}
		for _, stepBlk := range blk.Body.Blocks {
			step := hclTestStep{Kind: stepBlk.Type}
			switch stepBlk.Type {
			case "migrate":
				if attr, ok := stepBlk.Body.Attributes["to"]; ok {
					v, d := attr.Expr.Value(nil)
					if d.HasErrors() || v.Type() != cty.String {
						return nil, fmt.Errorf("test %q: migrate.to must be a string", tc.Name)
					}
					step.Target = v.AsString()
				}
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

func executeSQLiteMigrateTestCase(ctx context.Context, files []*migdir.File, tc hclMigrateTestCase) error {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		return fmt.Errorf("enable foreign_keys in test sandbox: %w", err)
	}

	appliedIdx := 0
	for _, step := range tc.Steps {
		switch step.Kind {
		case "migrate":
			if step.Target != "" {
				targetIdx := -1
				for i := appliedIdx; i < len(files); i++ {
					if files[i].Version == step.Target {
						targetIdx = i
						break
					}
				}
				if targetIdx < 0 {
					return fmt.Errorf("migrate.to version %q not found in pending migrations", step.Target)
				}
				for appliedIdx <= targetIdx {
					f := files[appliedIdx]
					stmts, err := migdir.SplitStatements(f, "sqlite")
					if err != nil {
						return fmt.Errorf("migrate %s: %w", f.Name, err)
					}
					for _, st := range stmts {
						if _, err := db.ExecContext(ctx, st.Text); err != nil {
							return fmt.Errorf("migrate %s failed: %w", f.Name, err)
						}
					}
					appliedIdx++
				}
			} else {
				if appliedIdx == 0 {
					eff := migdir.EffectiveReplayFiles(files)
					if len(eff) > 0 && len(eff) < len(files) {
						appliedIdx = len(files) - len(eff)
					}
				}
				for appliedIdx < len(files) {
					f := files[appliedIdx]
					stmts, err := migdir.SplitStatements(f, "sqlite")
					if err != nil {
						return fmt.Errorf("migrate %s: %w", f.Name, err)
					}
					for _, st := range stmts {
						if _, err := db.ExecContext(ctx, st.Text); err != nil {
							return fmt.Errorf("migrate %s failed: %w", f.Name, err)
						}
					}
					appliedIdx++
				}
			}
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
				return fmt.Errorf("catch expected error for %q, but succeeded", step.SQL)
			}
			if step.WantError != "" && !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(step.WantError)) {
				return fmt.Errorf("catch error mismatch: got %q, want substring %q", err.Error(), step.WantError)
			}
		}
	}
	return nil
}

func isTruthySQLValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case int64:
		return x != 0
	case float64:
		return x != 0
	case bool:
		return x
	case string:
		low := strings.ToLower(strings.TrimSpace(x))
		return low != "" && low != "0" && low != "false"
	case []byte:
		low := strings.ToLower(strings.TrimSpace(string(x)))
		return low != "" && low != "0" && low != "false"
	default:
		return true
	}
}
