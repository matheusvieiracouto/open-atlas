package loader

import (
	"context"
	"fmt"
	"path/filepath"

	"stratum/pkg/devdb"
	"stratum/pkg/migdir"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/schema"
)

// ReplaySQLiteMigrations validates atlas.sum and MIG-15 rules in dirURI and replays
// all versioned *.sql files in lexicographical order inside a sandboxed SQLite dev DB.
func ReplaySQLiteMigrations(ctx context.Context, dirURI string, opts Options) (*schema.Realm, error) {
	return ReplayMigrations(ctx, "sqlite", dirURI, opts)
}

// ReplayMigrations validates atlas.sum and MIG-15 rules in dirURI for the given dialect
// ("sqlite" or "postgres") and replays all versioned *.sql files in lexicographical order
// inside a sandboxed/rolled-back dev DB, returning the resulting schema.Realm.
func ReplayMigrations(ctx context.Context, dialect, dirURI string, opts Options) (*schema.Realm, error) {
	dir, err := migdir.Open(dirURI)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(dir.Path) && opts.BaseDir != "" {
		dir.Path = filepath.Join(opts.BaseDir, dir.Path)
	}
	defSchema := defaultSchemaForDialect(dialect)
	if !dir.Exists() {
		return &schema.Realm{Schemas: []*schema.Schema{{Name: defSchema}}}, nil
	}
	files, err := dir.Files()
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		if err := migdir.ValidateSumFiles(dir, files); err != nil {
			return nil, err
		}
		return &schema.Realm{Schemas: []*schema.Schema{{Name: defSchema}}}, nil
	}
	_, parsed, err := migdir.ValidateAndSplitDirFiles(dir, files, dialect)
	if err != nil {
		return nil, err
	}
	effFiles := migdir.EffectiveReplayFiles(files)
	startIdx := len(files) - len(effFiles)
	if startIdx < 0 {
		startIdx = 0
	}
	parsed = parsed[startIdx:]

	if isPGDialect(dialect) {
		var pgStmts []postgres.LabeledStmt
		for _, pf := range parsed {
			for _, st := range pf.Stmts {
				pgStmts = append(pgStmts, postgres.LabeledStmt{
					File:   st.File,
					Index:  st.Index,
					SQL:    st.Text,
					TxMode: pf.TxMode,
				})
			}
		}
		if len(pgStmts) == 0 {
			return &schema.Realm{Schemas: []*schema.Schema{{Name: defSchema}}}, nil
		}
		realm, warnings, err := devdb.EvalPGLabeledSQL(ctx, opts.DevURL, pgStmts, opts.TargetURLs...)
		if opts.Stderr != nil {
			for _, w := range warnings {
				fmt.Fprintf(opts.Stderr, "stratum: aviso: %s\n", w)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("loader: replay de migrations PostgreSQL em %q falhou: %w", dir.Path, err)
		}
		return realm, nil
	}

	var stmts []sqlite.LabeledStmt
	for _, pf := range parsed {
		for _, st := range pf.Stmts {
			stmts = append(stmts, sqlite.LabeledStmt{
				File:   st.File,
				Index:  st.Index,
				SQL:    st.Text,
				TxMode: pf.TxMode,
			})
		}
	}
	if len(stmts) == 0 {
		return &schema.Realm{Schemas: []*schema.Schema{{Name: defSchema}}}, nil
	}
	realm, err := devdb.EvalLabeledSQL(ctx, opts.DevURL, stmts, opts.TargetURLs...)
	if err != nil {
		return nil, fmt.Errorf("loader: replay de migrations em %q falhou: %w", dir.Path, err)
	}
	return realm, nil
}
