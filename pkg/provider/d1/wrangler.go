package d1

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"stratum/pkg/migdir"
	"stratum/pkg/sqlcheck"
)

// WranglerExportOptions configures Wrangler-compatible migration export (D1-05).
type WranglerExportOptions struct {
	OutDir    string // default "./migrations"
	Overwrite bool
}

// WranglerExportResult reports generated ./migrations/*.sql files and any compatibility warnings.
type WranglerExportResult struct {
	Files    []string
	Warnings []string
}

// ExportWranglerMigrations exports SQL migration files from srcDir into sequential
// Wrangler format (0001_name.sql, 0002_name.sql, ...) compatible with `wrangler d1 migrations apply` (D1-05).
// Rejects interactive SQL transaction statements (D1-90) and emits warnings for virtual/FTS5 tables.
func ExportWranglerMigrations(srcDir string, opts WranglerExportOptions) (WranglerExportResult, error) {
	outDir := strings.TrimSpace(opts.OutDir)
	if outDir == "" {
		outDir = "./migrations"
	}
	dir, err := migdir.Open(srcDir)
	if err != nil {
		return WranglerExportResult{}, fmt.Errorf("d1 wrangler export: open source dir: %w", err)
	}
	absSrc, err1 := filepath.Abs(dir.Path)
	absOut, err2 := filepath.Abs(outDir)
	if err1 == nil && err2 == nil && absSrc == absOut {
		return WranglerExportResult{}, fmt.Errorf("d1 wrangler export: output dir %q cannot be the same as source migration dir %q (use --wrangler-dir)", outDir, dir.Path)
	}
	files, err := dir.Files()
	if err != nil {
		return WranglerExportResult{}, fmt.Errorf("d1 wrangler export: list source migrations: %w", err)
	}
	if len(files) == 0 {
		return WranglerExportResult{}, nil
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return WranglerExportResult{}, fmt.Errorf("d1 wrangler export: create output dir %q: %w", outDir, err)
	}

	var res WranglerExportResult
	commitOK := false
	defer func() {
		if !commitOK {
			for _, p := range res.Files {
				_ = os.Remove(p)
			}
			res.Files = nil
		}
	}()
	for i, f := range files {
		sqlText := stripTxModeDirective(string(f.Bytes))
		cleaned := &migdir.File{Name: f.Name, Version: f.Version, Desc: f.Desc, Bytes: []byte(sqlText)}
		stmts, sErr := migdir.SplitStatements(cleaned, "sqlite")
		if sErr != nil {
			return res, fmt.Errorf("d1 wrangler export: %s: %w", f.Name, sErr)
		}
		if len(stmts) > 0 {
			for _, st := range stmts {
				if err := ValidateStatementLimits(strings.TrimSpace(st.Text), 0); err != nil {
					return res, fmt.Errorf("d1 wrangler export: %s (stmt %d): %w", f.Name, st.Index, err)
				}
			}
		} else if strings.TrimSpace(sqlText) != "" {
			if err := ValidateStatementLimits(sqlText, 0); err != nil {
				return res, fmt.Errorf("d1 wrangler export: %s: %w", f.Name, err)
			}
		}
		if containsCreateVirtualTableSQL(sqlText) {
			res.Warnings = append(res.Warnings, fmt.Sprintf(
				"%s contém CREATE VIRTUAL TABLE (ex.: FTS5), que pode ser incompatível com `wrangler d1 export`",
				f.Name,
			))
		}

		desc := strings.TrimSpace(f.Desc)
		if desc == "" {
			desc = "migration"
		}
		desc = sanitizeWranglerSlug(desc)
		outName := fmt.Sprintf("%04d_%s.sql", i+1, desc)
		destPath := filepath.Join(outDir, outName)
		if !opts.Overwrite {
			if _, stErr := os.Stat(destPath); stErr == nil {
				return res, fmt.Errorf("d1 wrangler export: file %q already exists (use overwrite to replace)", destPath)
			}
		}

		header := fmt.Sprintf("-- Exported by Stratum for Cloudflare D1 Wrangler (%s)\n", f.Name)
		content := header + strings.TrimSpace(sqlText) + "\n"
		if err := writeFileAtomic(destPath, []byte(content), 0o644); err != nil {
			return res, fmt.Errorf("d1 wrangler export: write %q: %w", destPath, err)
		}
		res.Files = append(res.Files, destPath)
	}
	commitOK = true
	return res, nil
}

func sanitizeWranglerSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else if r == ' ' || r == '.' {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_-")
	if out == "" {
		return "migration"
	}
	return out
}

func writeFileAtomic(destPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(destPath)
	tmp, err := os.CreateTemp(dir, ".stratum-wrangler-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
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
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func containsCreateVirtualTableSQL(src string) bool {
	toks, err := sqlcheck.Tokenize("sqlite", src)
	if err != nil {
		return false
	}
	// Zero-alloc 3-state matcher for CREATE [TEMP|TEMPORARY] VIRTUAL TABLE.
	state := 0 // 0=init, 1=saw CREATE, 2=saw CREATE [TEMP] VIRTUAL
	for _, tk := range toks {
		if tk.Kind != sqlcheck.TokWord {
			continue
		}
		switch state {
		case 0:
			if strings.EqualFold(tk.Val, "CREATE") {
				state = 1
			}
		case 1:
			if strings.EqualFold(tk.Val, "VIRTUAL") {
				state = 2
			} else if strings.EqualFold(tk.Val, "TEMP") || strings.EqualFold(tk.Val, "TEMPORARY") {
				// stay in state 1 (allow optional TEMP/TEMPORARY)
			} else if strings.EqualFold(tk.Val, "CREATE") {
				state = 1
			} else {
				state = 0
			}
		case 2:
			if strings.EqualFold(tk.Val, "TABLE") {
				return true
			}
			if strings.EqualFold(tk.Val, "CREATE") {
				state = 1
			} else {
				state = 0
			}
		}
	}
	return false
}

func stripTxModeDirective(src string) string {
	norm := strings.ReplaceAll(src, "\r\n", "\n")
	toks, err := sqlcheck.TokenizeAll("sqlite", norm)
	if err != nil {
		return norm
	}
	// Only strip `-- atlas:txmode ...` when it appears as a standalone comment token
	// (never inside string literals or quoted identifiers).
	var ranges [][2]int
	for _, tk := range toks {
		if tk.Kind != sqlcheck.TokComment {
			continue
		}
		t := strings.TrimSpace(tk.Raw)
		if !strings.HasPrefix(t, "--") {
			continue
		}
		body := strings.TrimSpace(t[2:])
		if !strings.HasPrefix(strings.ToLower(body), "atlas:txmode") {
			continue
		}
		// Expand to full line only if the rest of the line before tk.Start is whitespace.
		lineStart := tk.Start
		for lineStart > 0 && norm[lineStart-1] != '\n' {
			lineStart--
		}
		if strings.TrimSpace(norm[lineStart:tk.Start]) == "" {
			end := tk.End
			if end < len(norm) && norm[end] == '\n' {
				end++
			}
			ranges = append(ranges, [2]int{lineStart, end})
		} else {
			ranges = append(ranges, [2]int{tk.Start, tk.End})
		}
	}
	if len(ranges) == 0 {
		return norm
	}
	var b strings.Builder
	b.Grow(len(norm))
	prev := 0
	for _, r := range ranges {
		if r[0] > prev {
			b.WriteString(norm[prev:r[0]])
		}
		if r[1] > prev {
			prev = r[1]
		}
	}
	if prev < len(norm) {
		b.WriteString(norm[prev:])
	}
	return b.String()
}
