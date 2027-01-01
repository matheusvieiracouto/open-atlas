package migdir

import (
	"fmt"
	"strings"

	"stratum/pkg/sqlcheck"
)

// ValidationReport summarizes structural and checksum validation of a migration directory.
type ValidationReport struct {
	Dir        string
	FileCount  int
	StmtCount  int
	ChecksumOK bool
}

// ValidateDir validates checksum integrity (atlas.sum), duplicate version prefixes,
// SQL statement splitting, and MIG-15 (forbidding manual BEGIN/COMMIT/ROLLBACK/SAVEPOINT
// unless the file declares `-- atlas:txmode none`).
func ValidateDir(dir *LocalDir, dialect string) (*ValidationReport, error) {
	files, err := dir.Files()
	if err != nil {
		return nil, err
	}
	return ValidateDirFiles(dir, files, dialect)
}

// ParsedMigrationFile holds the pre-split statements and txMode of a validated migration file.
type ParsedMigrationFile struct {
	File   *File
	TxMode string
	Stmts  []Stmt
}

// ValidateDirFiles validates checksum integrity, duplicate version prefixes, SQL splitting,
// and MIG-15 rules using pre-loaded migration files (avoiding redundant disk reads).
func ValidateDirFiles(dir *LocalDir, files []*File, dialect string) (*ValidationReport, error) {
	rep, _, err := ValidateAndSplitDirFiles(dir, files, dialect)
	return rep, err
}

// ValidateAndSplitDirFiles validates files and returns their already-split statements and txMode,
// avoiding redundant SQL tokenization during migration replay.
func ValidateAndSplitDirFiles(dir *LocalDir, files []*File, dialect string) (*ValidationReport, []ParsedMigrationFile, error) {
	if err := ValidateSumFiles(dir, files); err != nil {
		return nil, nil, err
	}
	seenVer := make(map[string]string, len(files))
	parsed := make([]ParsedMigrationFile, 0, len(files))
	totalStmts := 0
	for _, f := range files {
		if _, err := f.PosDirectives(); err != nil {
			return nil, nil, fmt.Errorf("MIG-14: %s: %w", f.Name, err)
		}
		if DetectMergeConflict(f.Bytes) {
			return nil, nil, fmt.Errorf("migdir: marcadores de conflito de merge Git detectados em %q", f.Name)
		}
		if prev, dup := seenVer[f.Version]; dup {
			return nil, nil, fmt.Errorf("migdir: versão duplicada %q entre %q e %q", f.Version, prev, f.Name)
		}
		seenVer[f.Version] = f.Name

		stmts, err := SplitStatements(f, dialect)
		if err != nil {
			return nil, nil, err
		}
		txMode := f.TxMode()
		for _, st := range stmts {
			totalStmts++
			if txMode != "none" {
				if err := sqlcheck.CheckNoTxControl(dialect, st.Text); err != nil {
					return nil, nil, fmt.Errorf("MIG-15: %s:%d: %w (adicione '-- atlas:txmode none' no topo do arquivo apenas se transação manual for intencional)", f.Name, st.Index, err)
				}
			}
		}
		parsed = append(parsed, ParsedMigrationFile{
			File:   f,
			TxMode: txMode,
			Stmts:  stmts,
		})
	}
	return &ValidationReport{
		Dir:        dir.Path,
		FileCount:  len(files),
		StmtCount:  totalStmts,
		ChecksumOK: true,
	}, parsed, nil
}

// FormatStmtError formats a replay execution error with <file>:<stmt_index>.
func FormatStmtError(file string, index int, err error) error {
	if strings.TrimSpace(file) == "" {
		return err
	}
	return fmt.Errorf("%s:%d: %w", file, index, err)
}
