package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"stratum/pkg/migdir"
)

type importedMigration struct {
	SourceFile string `json:"source_file"`
	TargetFile string `json:"target_file"`
	Version    string `json:"version"`
	Name       string `json:"name"`
}

type migrateImportReport struct {
	Format   string              `json:"format"`
	FromDir  string              `json:"from_dir"`
	DestDir  string              `json:"dest_dir"`
	Imported []importedMigration `json:"imported"`
	Skipped  []string            `json:"skipped,omitempty"`
	SumHash  string              `json:"sum_hash"`
}

var (
	reFlywayFile        = regexp.MustCompile(`^V([0-9][0-9A-Za-z._-]*)__(.+)\.sql$`)
	reGooseFile         = regexp.MustCompile(`^([0-9]+)_(.+)\.sql$`)
	reGolangMigrateFile = regexp.MustCompile(`^([0-9]+)_(.+)\.up\.sql$`)
	rePrismaDir         = regexp.MustCompile(`^([0-9]+)_(.+)$`)
)

func runMigrateImport(_ context.Context, args []string, stdout, _ io.Writer) error {
	proj, envObj, err := loadOptionalProjectEnv(args)
	if err != nil {
		return err
	}

	fromURL := flagValue(args, "--from", "-f")
	hasExplicitDir := flagValue(args, "--dir", "") != "" || (envObj != nil && envObj.Migration.Dir != "") || fallbackMigrationDir() != ""
	dirFormat := strings.ToLower(strings.TrimSpace(flagValue(args, "--dir-format", "")))
	format := strings.TrimSpace(flagValue(args, "--format", ""))
	if format != "" && !strings.EqualFold(format, "text") && !strings.EqualFold(format, "json") {
		return fmt.Errorf("migrate import: --format inválido %q (use text ou json)", format)
	}

	if fromURL == "" {
		return fmt.Errorf("migrate import: flag --from é obrigatória (diretório de origem)")
	}
	if !hasExplicitDir {
		return fmt.Errorf("migrate import: flag --dir é obrigatória (diretório de destino)")
	}
	if dirFormat == "" {
		return fmt.Errorf("migrate import: flag --dir-format é obrigatória (flyway, goose, golang-migrate ou prisma)")
	}

	if err := rejectAtlasCloudURIs(fromURL); err != nil {
		return err
	}
	dirURI, dirFromConfig, err := resolveMigrationDirURI(args, envObj)
	if err != nil {
		return err
	}
	fromDir, err := migdir.Open(fromURL)
	if err != nil {
		return fmt.Errorf("migrate import: --from inválido: %w", err)
	}
	destDir, err := migdir.Open(dirURI)
	if err != nil {
		return fmt.Errorf("migrate import: --dir inválido: %w", err)
	}
	if dirFromConfig && !filepath.IsAbs(destDir.Path) && proj != nil && proj.BaseDir != "" {
		destDir.Path = filepath.Join(proj.BaseDir, destDir.Path)
	}
	fromPath := fromDir.Path
	destPath := destDir.Path

	type parsedImport struct {
		sourceRel string
		version   string
		desc      string
		sqlBody   string
	}
	var parsed []parsedImport
	var skipped []string

	switch dirFormat {
	case "flyway":
		entries, err := os.ReadDir(fromPath)
		if err != nil {
			return fmt.Errorf("migrate import (flyway): ler %q: %w", fromPath, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			m := reFlywayFile.FindStringSubmatch(e.Name())
			if m == nil {
				skipped = append(skipped, e.Name())
				continue
			}
			raw, err := os.ReadFile(filepath.Join(fromPath, e.Name()))
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(raw)) == "" {
				skipped = append(skipped, e.Name())
				continue
			}
			ver := sanitizeImportVersion(m[1])
			parsed = append(parsed, parsedImport{
				sourceRel: e.Name(),
				version:   ver,
				desc:      sanitizeImportDesc(m[2]),
				sqlBody:   string(raw),
			})
		}

	case "goose":
		entries, err := os.ReadDir(fromPath)
		if err != nil {
			return fmt.Errorf("migrate import (goose): ler %q: %w", fromPath, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			m := reGooseFile.FindStringSubmatch(e.Name())
			if m == nil {
				skipped = append(skipped, e.Name())
				continue
			}
			raw, err := os.ReadFile(filepath.Join(fromPath, e.Name()))
			if err != nil {
				return err
			}
			upSQL, gErr := extractGooseUpSQL(string(raw))
			if gErr != nil {
				return fmt.Errorf("migrate import (goose) %s: %w", e.Name(), gErr)
			}
			if strings.TrimSpace(upSQL) == "" {
				skipped = append(skipped, e.Name())
				continue
			}
			parsed = append(parsed, parsedImport{
				sourceRel: e.Name(),
				version:   m[1],
				desc:      sanitizeImportDesc(m[2]),
				sqlBody:   upSQL,
			})
		}

	case "golang-migrate":
		entries, err := os.ReadDir(fromPath)
		if err != nil {
			return fmt.Errorf("migrate import (golang-migrate): ler %q: %w", fromPath, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			m := reGolangMigrateFile.FindStringSubmatch(e.Name())
			if m == nil {
				skipped = append(skipped, e.Name())
				continue
			}
			raw, err := os.ReadFile(filepath.Join(fromPath, e.Name()))
			if err != nil {
				return err
			}
			if strings.TrimSpace(string(raw)) == "" {
				skipped = append(skipped, e.Name())
				continue
			}
			parsed = append(parsed, parsedImport{
				sourceRel: e.Name(),
				version:   m[1],
				desc:      sanitizeImportDesc(m[2]),
				sqlBody:   string(raw),
			})
		}

	case "prisma":
		entries, err := os.ReadDir(fromPath)
		if err != nil {
			return fmt.Errorf("migrate import (prisma): ler %q: %w", fromPath, err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				skipped = append(skipped, e.Name())
				continue
			}
			m := rePrismaDir.FindStringSubmatch(e.Name())
			if m == nil {
				skipped = append(skipped, e.Name())
				continue
			}
			sqlFile := filepath.Join(fromPath, e.Name(), "migration.sql")
			raw, err := os.ReadFile(sqlFile)
			if err != nil {
				if os.IsNotExist(err) {
					skipped = append(skipped, e.Name())
					continue
				}
				return err
			}
			if strings.TrimSpace(string(raw)) == "" {
				skipped = append(skipped, e.Name())
				continue
			}
			parsed = append(parsed, parsedImport{
				sourceRel: filepath.Join(e.Name(), "migration.sql"),
				version:   m[1],
				desc:      sanitizeImportDesc(m[2]),
				sqlBody:   string(raw),
			})
		}

	default:
		return fmt.Errorf("migrate import: --dir-format %q não suportado (use flyway, goose, golang-migrate ou prisma)", dirFormat)
	}

	if len(parsed) == 0 {
		return fmt.Errorf("migrate import: nenhuma migration válida encontrada em %q no formato %q", fromPath, dirFormat)
	}

	sort.Slice(parsed, func(i, j int) bool {
		if c := compareImportVersions(parsed[i].version, parsed[j].version); c != 0 {
			return c < 0
		}
		return parsed[i].desc < parsed[j].desc
	})

	// Refuse duplicate versions after normalization
	seenVer := make(map[string]string, len(parsed))
	for _, it := range parsed {
		if prev, dup := seenVer[it.version]; dup {
			return fmt.Errorf("migrate import: conflito de versão %q entre %q e %q", it.version, prev, it.sourceRel)
		}
		seenVer[it.version] = it.sourceRel
	}

	// Ensure destination dir exists and is clean (refuse overwriting existing SQL files)
	if err := os.MkdirAll(destPath, 0o755); err != nil {
		return fmt.Errorf("migrate import: criar diretório de destino %q: %w", destPath, err)
	}
	destEntries, err := os.ReadDir(destPath)
	if err != nil {
		return fmt.Errorf("migrate import: ler destino %q: %w", destPath, err)
	}
	for _, e := range destEntries {
		if !e.IsDir() && (strings.HasSuffix(strings.ToLower(e.Name()), ".sql") || strings.EqualFold(e.Name(), "atlas.sum")) {
			return fmt.Errorf("migrate import: diretório de destino %q já contém %s; use um diretório vazio", destPath, e.Name())
		}
	}

	d, err := migdir.Open(destPath)
	if err != nil {
		return fmt.Errorf("migrate import: abrir destino: %w", err)
	}

	var imported []importedMigration
	var writtenFiles []string
	commitOK := false
	defer func() {
		if !commitOK {
			for _, name := range writtenFiles {
				_ = os.Remove(filepath.Join(destPath, name))
			}
		}
	}()
	for _, it := range parsed {
		targetName := fmt.Sprintf("%s_%s.sql", it.version, it.desc)
		body := strings.TrimSpace(strings.ReplaceAll(it.sqlBody, "\r\n", "\n")) + "\n"
		if err := d.WriteFileAtomic(targetName, []byte(body)); err != nil {
			return fmt.Errorf("migrate import: gravar %q: %w", targetName, err)
		}
		writtenFiles = append(writtenFiles, targetName)
		imported = append(imported, importedMigration{
			SourceFile: it.sourceRel,
			TargetFile: targetName,
			Version:    it.version,
			Name:       it.desc,
		})
	}
	files, err := d.Files()
	if err != nil {
		return fmt.Errorf("migrate import: listar destino após importação: %w", err)
	}
	hf, err := migdir.NewHashFile(files)
	if err != nil {
		return fmt.Errorf("migrate import: calcular atlas.sum: %w", err)
	}
	if err := d.WriteSumFile(hf); err != nil {
		return fmt.Errorf("migrate import: gravar atlas.sum: %w", err)
	}
	commitOK = true

	sort.Strings(skipped)
	rep := migrateImportReport{
		Format:   dirFormat,
		FromDir:  fromPath,
		DestDir:  destPath,
		Imported: imported,
		Skipped:  skipped,
		SumHash:  hf.Sum(),
	}
	if strings.EqualFold(format, "json") {
		return writeJSONOutput(stdout, rep)
	}
	fmt.Fprintf(stdout, "Imported %d migration(s) from %s (%s) into %s (atlas.sum=%s)\n",
		len(imported), fromPath, dirFormat, destPath, hf.Sum())
	for _, m := range imported {
		fmt.Fprintf(stdout, "  %s -> %s\n", m.SourceFile, m.TargetFile)
	}
	return nil
}

func sanitizeImportVersion(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		} else if r == '.' || r == '-' || r == '_' {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "000000"
	}
	parts := strings.Split(out, "_")
	for i, pt := range parts {
		allDigits := len(pt) > 0 && len(pt) < 6
		for _, r := range pt {
			if r < '0' || r > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			parts[i] = fmt.Sprintf("%06s", pt)
		}
	}
	return strings.Join(parts, "_")
}

func sanitizeImportDesc(raw string) string {
	var b strings.Builder
	lastUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "migration"
	}
	return out
}

var reGooseDirective = regexp.MustCompile(`(?i)^\s*--\s*\+goose\s+(up|down|statementbegin|statementend)\b`)

// extractGooseUpSQL extracts only the "-- +goose Up" section (stopping at "-- +goose Down").
// Also strips "-- +goose StatementBegin" / "-- +goose StatementEnd" directives.
func extractGooseUpSQL(content string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	inUp := false
	sawUpMarker := false
	sawDownMarker := false
	var out []string
	for _, line := range lines {
		if m := reGooseDirective.FindStringSubmatch(line); m != nil {
			switch strings.ToLower(m[1]) {
			case "up":
				inUp = true
				sawUpMarker = true
			case "down":
				inUp = false
				sawDownMarker = true
			case "statementbegin", "statementend":
			}
			continue
		}
		if inUp {
			out = append(out, line)
		}
	}
	if !sawUpMarker {
		if sawDownMarker {
			return "", fmt.Errorf("arquivo Goose contém -- +goose Down sem seção -- +goose Up")
		}
		return strings.TrimSpace(content), nil
	}
	return strings.TrimSpace(strings.Join(out, "\n")), nil
}

func compareImportVersions(a, b string) int {
	pa := strings.Split(a, "_")
	pb := strings.Split(b, "_")
	n := len(pa)
	if len(pb) < n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		sa, sb := pa[i], pb[i]
		if sa == sb {
			continue
		}
		if isAllDigits(sa) && isAllDigits(sb) {
			ta := strings.TrimLeft(sa, "0")
			tb := strings.TrimLeft(sb, "0")
			if len(ta) != len(tb) {
				if len(ta) < len(tb) {
					return -1
				}
				return 1
			}
			if ta != tb {
				if ta < tb {
					return -1
				}
				return 1
			}
		}
		if sa < sb {
			return -1
		}
		return 1
	}
	if len(pa) < len(pb) {
		return -1
	}
	if len(pa) > len(pb) {
		return 1
	}
	return 0
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
