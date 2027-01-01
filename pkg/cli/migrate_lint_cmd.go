package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"stratum/pkg/config"
	"stratum/pkg/lint"
	"stratum/pkg/migdir"
	"stratum/pkg/provider"
	"stratum/pkg/provider/registry"
)

func runMigrateLint(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	_ = stderr
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}
	dirURI, dirFromConfig, err := resolveMigrationDirURI(args, envObj)
	if err != nil {
		return err
	}
	devURL := flagValue(args, "--dev-url", "")
	latestStr := strings.TrimSpace(flagValue(args, "--latest", ""))
	gitDir := strings.TrimSpace(flagValue(args, "--git-dir", ""))
	gitBase := strings.TrimSpace(flagValue(args, "--git-base", ""))
	format := strings.TrimSpace(flagValue(args, "--format", ""))

	var lintCfg config.LintConfig
	if envObj != nil {
		lintCfg = envObj.Lint
		if devURL == "" {
			devURL = envObj.Dev
		}
		if format == "" {
			format = envObj.Format.MigrateLint
		}
	} else if proj != nil {
		lintCfg = proj.DefaultLint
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

	latest := lintCfg.Latest
	if latestStr != "" {
		n, err := strconv.Atoi(latestStr)
		if err != nil || n < 0 {
			return fmt.Errorf("migrate lint: --latest deve ser inteiro >= 0, recebido %q", latestStr)
		}
		latest = n
	}
	if gitDir == "" {
		gitDir = lintCfg.GitDir
	}
	if gitBase == "" {
		gitBase = lintCfg.GitBase
	}
	if latest > 0 && gitBase != "" {
		return fmt.Errorf("migrate lint: --latest e --git-base não podem ser usados juntos")
	}
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("migrate lint: formato não suportado %q (use text ou json)", format)
	}

	dir, err := migdir.Open(dirURI)
	if err != nil {
		return err
	}
	if dirFromConfig && !filepath.IsAbs(dir.Path) && proj != nil && proj.BaseDir != "" {
		dir.Path = filepath.Join(proj.BaseDir, dir.Path)
	}
	if !dir.Exists() {
		return fmt.Errorf("migrate lint: diretório %q não encontrado", dir.Path)
	}

	dialectURIs := []string{}
	if devURL != "" {
		dialectURIs = append(dialectURIs, devURL)
	}
	if envObj != nil && envObj.URL != "" {
		dialectURIs = append(dialectURIs, envObj.URL)
	}
	dialect := "sqlite"
	if len(dialectURIs) > 0 {
		d, dErr := registry.DetectDialect(dialectURIs...)
		if dErr != nil {
			return fmt.Errorf("migrate lint: URL inválida: %w", dErr)
		}
		if d != "" {
			dialect = d
		}
	}

	files, err := dir.Files()
	if err != nil {
		return err
	}
	if _, err := migdir.ValidateDirFiles(dir, files, dialect); err != nil {
		return err
	}

	selected := files
	if gitBase != "" {
		selected, err = selectGitChangedFiles(ctx, dir.Path, gitDir, gitBase, files)
		if err != nil {
			return err
		}
	} else if latest > 0 && latest < len(files) {
		selected = files[len(files)-latest:]
	}

	customRules := make([]lint.CustomRule, 0, len(lintCfg.Rules))
	for _, r := range lintCfg.Rules {
		customRules = append(customRules, lint.CustomRule{
			Code:        r.Code,
			Description: r.Description,
			Match:       r.Match,
			Message:     r.Message,
			Severity:    r.Severity,
			Dialect:     r.Dialect,
		})
	}
	rep, err := lint.AnalyzeFiles(selected, lint.Options{
		Dialect:          dialect,
		DestructiveError: lintCfg.DestructiveError,
		DataDependError:  lintCfg.DataDependError,
		PGError:          lintCfg.PGError,
		CustomRules:      customRules,
	})
	if err != nil {
		return err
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
		if rep.ErrorCount == 0 && rep.WarningCount == 0 {
			fmt.Fprintf(stdout, "Lint passed (%d files checked, 0 issues)\n", len(selected))
		} else {
			for _, fr := range rep.Files {
				for _, d := range fr.Diagnostics {
					posSuffix := ""
					if d.SourcePos != nil {
						posSuffix = fmt.Sprintf(" (source %s:%d)", d.SourcePos.File, d.SourcePos.Line)
					}
					fmt.Fprintf(stdout, "%s:%d: [%s] %s: %s%s\n", fr.Name, d.StmtIndex, strings.ToUpper(d.Severity), d.Code, d.Message, posSuffix)
				}
			}
		}
	}

	if !rep.Passed {
		return fmt.Errorf("%w: %d lint error(s), %d warning(s)", ErrLintFailed, rep.ErrorCount, rep.WarningCount)
	}
	return nil
}

func selectGitChangedFiles(ctx context.Context, migDirPath, gitDir, gitBase string, allFiles []*migdir.File) ([]*migdir.File, error) {
	if strings.HasPrefix(gitBase, "-") {
		return nil, fmt.Errorf("migrate lint: --git-base inválido %q (não pode começar com '-')", gitBase)
	}
	repoDir := gitDir
	if repoDir == "" {
		repoDir = migDirPath
	}
	absMigDir, err := filepath.Abs(migDirPath)
	if err != nil {
		return nil, err
	}
	topCmd := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "--show-toplevel")
	topOut, err := topCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("migrate lint: --git-base exige um repositório git válido em %q: %w", repoDir, err)
	}
	repoRoot := strings.TrimSpace(string(topOut))

	// Validate gitBase resolves to a real commit/ref (prevents argument injection).
	verifyCmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "rev-parse", "--verify", "--end-of-options", gitBase+"^{commit}")
	if out, err := verifyCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("migrate lint: --git-base %q inválido: %s", gitBase, strings.TrimSpace(string(out)))
	}

	changed := make(map[string]bool)
	addLines := func(raw []byte) {
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			changed[filepath.Clean(filepath.Join(repoRoot, line))] = true
		}
	}

	// 1. Committed changes since merge-base (<gitBase>...HEAD)
	diffCommitted := exec.CommandContext(ctx, "git", "-C", repoRoot, "-c", "core.quotepath=false", "diff", "--no-ext-diff", "--name-only", "--diff-filter=ACMR", gitBase+"...HEAD", "--")
	if out, err := diffCommitted.Output(); err != nil {
		return nil, fmt.Errorf("migrate lint: git diff contra %q falhou: %w", gitBase, err)
	} else {
		addLines(out)
	}

	// 2. Uncommitted working-tree/staged changes
	diffWorking := exec.CommandContext(ctx, "git", "-C", repoRoot, "-c", "core.quotepath=false", "diff", "--no-ext-diff", "--name-only", "--diff-filter=ACMR", "HEAD", "--")
	if out, err := diffWorking.Output(); err != nil {
		return nil, fmt.Errorf("migrate lint: git diff HEAD falhou: %w", err)
	} else {
		addLines(out)
	}

	// 3. Untracked migration files
	untrackedCmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "-c", "core.quotepath=false", "ls-files", "--others", "--exclude-standard")
	if uOut, uErr := untrackedCmd.Output(); uErr != nil {
		return nil, fmt.Errorf("migrate lint: git ls-files untracked falhou: %w", uErr)
	} else {
		addLines(uOut)
	}

	var selected []*migdir.File
	for _, f := range allFiles {
		full := filepath.Clean(filepath.Join(absMigDir, f.Name))
		if changed[full] {
			selected = append(selected, f)
		}
	}
	return selected, nil
}
