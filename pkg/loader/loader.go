// Package loader loads SQLite and PostgreSQL schemas from sqlite://, postgres://,
// file://*.hcl, file://*.sql, directories, and data "external_schema" sources (B3),
// enforcing B5 / PG-02..PG-04 --dev-url safety.
package loader

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"stratum/pkg/config"
	"stratum/pkg/devdb"
	"stratum/pkg/hclschema"
	"stratum/pkg/provider"
	"stratum/pkg/provider/d1"
	"stratum/pkg/provider/libsql"
	"stratum/pkg/provider/postgres"
	"stratum/pkg/provider/sqlite"
	"stratum/pkg/provider/turso"
	"stratum/pkg/schema"
)

// Options controls how a schema source URI is loaded.
type Options struct {
	DevURL     string
	TargetURLs []string
	BaseDir    string
	Project    *config.Project
	Stderr     io.Writer
}

func defaultSchemaForDialect(dialect string) string {
	if isPGDialect(dialect) {
		return "public"
	}
	return "main"
}

func isPGDialect(dialect string) bool {
	d := strings.ToLower(strings.TrimSpace(dialect))
	return d == "postgres" || d == "postgresql" || d == "pg"
}

// LoadSQLite loads a schema.Realm from a SQLite URI.
func LoadSQLite(ctx context.Context, uri string, opts Options) (*schema.Realm, error) {
	return Load(ctx, "sqlite", uri, opts)
}

// Load loads a schema.Realm for the given dialect ("sqlite" or "postgres") from:
//   - sqlite://... / sqlite3://... (live SQLite database inspection)
//   - postgres://... / postgresql://... (live PostgreSQL database inspection)
//   - file://*.hcl (lossless HCL parse)
//   - file://*.sql (executed on validated --dev-url or ephemeral :memory: SQLite, then inspected)
//   - file://<dir> (all .hcl OR all .sql files in sorted order)
//   - external://<name> (runs data "external_schema" "<name>" and inspects SQL output)
func Load(ctx context.Context, dialect, uri string, opts Options) (*schema.Realm, error) {
	u := strings.TrimSpace(uri)
	if u == "" {
		return nil, fmt.Errorf("loader: URI de schema vazio")
	}
	lower := strings.ToLower(u)

	switch {
	case strings.HasPrefix(lower, "sqlite://") || strings.HasPrefix(lower, "sqlite3://"):
		return loadLiveSQLite(ctx, u)
	case strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://"):
		return loadLivePostgres(ctx, u)
	case strings.HasPrefix(lower, "libsql://"):
		return loadLiveProvider(ctx, libsql.New(), u)
	case strings.HasPrefix(lower, "d1://"):
		return loadLiveProvider(ctx, d1.New(), u)
	case strings.HasPrefix(lower, "turso://"):
		return loadLiveProvider(ctx, turso.New(), u)
	case strings.HasPrefix(lower, "external://"):
		name := u[len("external://"):]
		if opts.Project == nil || opts.Project.ExternalSchemas[name] == nil {
			return nil, fmt.Errorf("loader: external_schema %q não encontrado na configuração", name)
		}
		sqlBytes, err := opts.Project.ExternalSchemas[name].Run(ctx)
		if err != nil {
			return nil, err
		}
		return loadSQLBytesViaDev(ctx, dialect, []string{string(sqlBytes)}, opts)
	case strings.HasPrefix(lower, "file://"):
		p := u[len("file://"):]
		if strings.HasPrefix(strings.ToLower(p), "localhost/") {
			p = p[len("localhost"):]
		}
		if unesc, uErr := url.PathUnescape(p); uErr == nil {
			p = unesc
		}
		if !filepath.IsAbs(p) && opts.BaseDir != "" {
			p = filepath.Join(opts.BaseDir, p)
		}
		return loadFileOrDir(ctx, dialect, p, opts)
	default:
		// Allow plain filesystem path to .hcl, .sql, or dir
		p := u
		if !filepath.IsAbs(p) && opts.BaseDir != "" {
			p = filepath.Join(opts.BaseDir, p)
		}
		if _, err := os.Stat(p); err == nil {
			return loadFileOrDir(ctx, dialect, p, opts)
		}
		return nil, fmt.Errorf("loader: esquema de URI não suportado %q (use sqlite://, postgres://, libsql://, d1://, turso://, file:// ou external://)", u)
	}
}

func loadLiveSQLite(ctx context.Context, rawURL string) (*schema.Realm, error) {
	path, isMem, err := devdb.ExtractSQLiteFilePath(rawURL)
	if err != nil {
		return nil, err
	}
	dsn := path
	openOpts := provider.OpenOptions{ReadOnly: true}
	if isMem {
		dsn = ":memory:"
		openOpts.ReadOnly = false
	} else {
		fi, statErr := os.Stat(path)
		if statErr != nil {
			return nil, fmt.Errorf("loader: banco SQLite não encontrado %q: %w", rawURL, statErr)
		}
		if fi.IsDir() {
			return nil, fmt.Errorf("loader: caminho SQLite %q é um diretório", rawURL)
		}
	}
	p := sqlite.New()
	sess, err := p.Open(ctx, dsn, openOpts)
	if err != nil {
		return nil, fmt.Errorf("loader: open sqlite %q: %w", rawURL, err)
	}
	defer sess.Close(ctx)
	return sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
}

func loadLivePostgres(ctx context.Context, rawURL string) (*schema.Realm, error) {
	p := postgres.New()
	sess, err := p.Open(ctx, rawURL, provider.OpenOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("loader: open postgres: %w", err)
	}
	defer sess.Close(ctx)
	return sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
}

func loadFileOrDir(ctx context.Context, dialect, path string, opts Options) (*schema.Realm, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("loader: stat %q: %w", path, err)
	}
	if !fi.IsDir() {
		ext := strings.ToLower(filepath.Ext(path))
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("loader: read %q: %w", path, err)
		}
		switch ext {
		case ".hcl":
			return hclschema.Unmarshal(dialect, data, path)
		case ".sql":
			return loadSQLBytesViaDev(ctx, dialect, []string{string(data)}, opts)
		default:
			return nil, fmt.Errorf("loader: extensão de arquivo não suportada %q (use .hcl ou .sql)", ext)
		}
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("loader: readdir %q: %w", path, err)
	}
	var hclFiles, sqlFiles []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		switch ext {
		case ".hcl":
			hclFiles = append(hclFiles, filepath.Join(path, e.Name()))
		case ".sql":
			sqlFiles = append(sqlFiles, filepath.Join(path, e.Name()))
		}
	}
	sort.Strings(hclFiles)
	sort.Strings(sqlFiles)
	if len(hclFiles) > 0 && len(sqlFiles) > 0 {
		return nil, fmt.Errorf("loader: diretório %q mistura arquivos .hcl e .sql; use apenas um formato por diretório", path)
	}
	if len(hclFiles) == 0 && len(sqlFiles) == 0 {
		return &schema.Realm{Schemas: []*schema.Schema{{Name: defaultSchemaForDialect(dialect)}}}, nil
	}
	if len(hclFiles) > 0 {
		var merged bytes.Buffer
		for _, f := range hclFiles {
			b, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			merged.Write(b)
			merged.WriteByte('\n')
		}
		return hclschema.Unmarshal(dialect, merged.Bytes(), path)
	}
	var sqlChunks []string
	for _, f := range sqlFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		sqlChunks = append(sqlChunks, string(b))
	}
	return loadSQLBytesViaDev(ctx, dialect, sqlChunks, opts)
}

func loadSQLBytesViaDev(ctx context.Context, dialect string, sqlChunks []string, opts Options) (*schema.Realm, error) {
	if isPGDialect(dialect) {
		realm, warnings, err := devdb.EvalPGSQL(ctx, opts.DevURL, sqlChunks, opts.TargetURLs...)
		if opts.Stderr != nil {
			for _, w := range warnings {
				fmt.Fprintf(opts.Stderr, "stratum: aviso: %s\n", w)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("loader: falha ao executar SQL no banco dev PostgreSQL: %w", err)
		}
		return realm, nil
	}
	realm, err := devdb.EvalSQL(ctx, opts.DevURL, sqlChunks, opts.TargetURLs...)
	if err != nil {
		return nil, fmt.Errorf("loader: falha ao executar SQL no banco dev: %w", err)
	}
	return realm, nil
}

// LoadSQLiteMulti loads one or more SQLite schema URIs.
func LoadSQLiteMulti(ctx context.Context, uris []string, opts Options) (*schema.Realm, error) {
	return LoadMulti(ctx, "sqlite", uris, opts)
}

// LoadMulti loads one or more schema URIs for the given dialect. When multiple .sql files
// are passed, they are executed in order inside a single shared dev session so cross-file
// references work. Duplicate table names across merged sources return an explicit error.
func LoadMulti(ctx context.Context, dialect string, uris []string, opts Options) (*schema.Realm, error) {
	if len(uris) == 0 {
		return &schema.Realm{Schemas: []*schema.Schema{{Name: defaultSchemaForDialect(dialect)}}}, nil
	}
	if len(uris) == 1 {
		return Load(ctx, dialect, uris[0], opts)
	}
	// Check if all URIs are plain .sql files; if so, execute in one shared dev session.
	allSQL := true
	sqlPaths := make([]string, 0, len(uris))
	for _, raw := range uris {
		u := strings.TrimSpace(raw)
		p := u
		if strings.HasPrefix(strings.ToLower(u), "file://") {
			p = u[len("file://"):]
			if strings.HasPrefix(strings.ToLower(p), "localhost/") {
				p = p[len("localhost"):]
			}
			if unesc, uErr := url.PathUnescape(p); uErr == nil {
				p = unesc
			}
		} else if strings.Contains(u, "://") {
			allSQL = false
			break
		}
		if !filepath.IsAbs(p) && opts.BaseDir != "" {
			p = filepath.Join(opts.BaseDir, p)
		}
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || strings.ToLower(filepath.Ext(p)) != ".sql" {
			allSQL = false
			break
		}
		sqlPaths = append(sqlPaths, p)
	}
	if allSQL {
		chunks := make([]string, 0, len(sqlPaths))
		for _, p := range sqlPaths {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("loader: read %q: %w", p, err)
			}
			chunks = append(chunks, string(b))
		}
		return loadSQLBytesViaDev(ctx, dialect, chunks, opts)
	}
	merged := &schema.Realm{}
	bySchema := make(map[string]*schema.Schema)
	seenTables := make(map[string]map[string]bool)
	seenRoles := make(map[string]bool)
	seenEnums := make(map[string]map[string]bool)
	seenViews := make(map[string]map[string]bool)
	seenMatViews := make(map[string]map[string]bool)
	seenFuncs := make(map[string]map[string]bool)
	seenProcs := make(map[string]map[string]bool)
	seenSeqs := make(map[string]map[string]bool)
	seenDBExts := make(map[string]map[string]bool)
	for _, u := range uris {
		r, err := Load(ctx, dialect, u, opts)
		if err != nil {
			return nil, err
		}
		merged.UnsupportedObjects = append(merged.UnsupportedObjects, r.UnsupportedObjects...)
		for _, role := range r.Roles {
			rk := strings.ToLower(role.Name)
			if seenRoles[rk] {
				return nil, fmt.Errorf("loader: role %q duplicada entre fontes", role.Name)
			}
			seenRoles[rk] = true
			merged.Roles = append(merged.Roles, role)
		}
		if len(r.Extensions) > 0 {
			if merged.Extensions == nil {
				merged.Extensions = make(map[string]any, len(r.Extensions))
			}
			for k, v := range r.Extensions {
				merged.Extensions[k] = v
			}
		}
		merged.CustomObjects = append(merged.CustomObjects, r.CustomObjects...)
		for _, sc := range r.Schemas {
			skey := strings.ToLower(sc.Name)
			dst, ok := bySchema[skey]
			if !ok {
				dst = &schema.Schema{Name: sc.Name}
				bySchema[skey] = dst
				seenTables[skey] = make(map[string]bool)
				seenViews[skey] = make(map[string]bool)
				seenEnums[skey] = make(map[string]bool)
				seenMatViews[skey] = make(map[string]bool)
				seenFuncs[skey] = make(map[string]bool)
				seenProcs[skey] = make(map[string]bool)
				seenSeqs[skey] = make(map[string]bool)
				seenDBExts[skey] = make(map[string]bool)
				merged.Schemas = append(merged.Schemas, dst)
			}
			for _, tbl := range sc.Tables {
				lk := strings.ToLower(tbl.Name)
				if seenTables[skey][lk] {
					return nil, fmt.Errorf("loader: tabela %q duplicada entre fontes do schema %q", tbl.Name, sc.Name)
				}
				seenTables[skey][lk] = true
				dst.Tables = append(dst.Tables, tbl)
			}
			for _, v := range sc.Views {
				vKey := strings.ToLower(v.Name)
				if seenViews[skey][vKey] {
					return nil, fmt.Errorf("loader: view %q duplicada entre fontes do schema %q", v.Name, sc.Name)
				}
				seenViews[skey][vKey] = true
				dst.Views = append(dst.Views, v)
			}
			for _, en := range sc.Enums {
				ek := strings.ToLower(en.Name)
				if seenEnums[skey][ek] {
					return nil, fmt.Errorf("loader: enum %q duplicado entre fontes do schema %q", en.Name, sc.Name)
				}
				seenEnums[skey][ek] = true
				dst.Enums = append(dst.Enums, en)
			}
			for _, mv := range sc.MaterializedViews {
				mk := strings.ToLower(mv.Name)
				if seenMatViews[skey][mk] {
					return nil, fmt.Errorf("loader: materialized view %q duplicada entre fontes do schema %q", mv.Name, sc.Name)
				}
				seenMatViews[skey][mk] = true
				dst.MaterializedViews = append(dst.MaterializedViews, mv)
			}
			for _, fn := range sc.Functions {
				fk := strings.ToLower(fn.Name) + "(" + strings.ToLower(strings.TrimSpace(fn.Args)) + ")"
				if seenFuncs[skey][fk] {
					return nil, fmt.Errorf("loader: function %q duplicada entre fontes do schema %q", fn.Name, sc.Name)
				}
				seenFuncs[skey][fk] = true
				dst.Functions = append(dst.Functions, fn)
			}
			for _, pr := range sc.Procedures {
				pk := strings.ToLower(pr.Name) + "(" + strings.ToLower(strings.TrimSpace(pr.Args)) + ")"
				if seenProcs[skey][pk] {
					return nil, fmt.Errorf("loader: procedure %q duplicada entre fontes do schema %q", pr.Name, sc.Name)
				}
				seenProcs[skey][pk] = true
				dst.Procedures = append(dst.Procedures, pr)
			}
			for _, sq := range sc.Sequences {
				qk := strings.ToLower(sq.Name)
				if seenSeqs[skey][qk] {
					return nil, fmt.Errorf("loader: sequence %q duplicada entre fontes do schema %q", sq.Name, sc.Name)
				}
				seenSeqs[skey][qk] = true
				dst.Sequences = append(dst.Sequences, sq)
			}
			for _, ex := range sc.DBExtensions {
				xk := strings.ToLower(ex.Name)
				if seenDBExts[skey][xk] {
					return nil, fmt.Errorf("loader: extension %q duplicada entre fontes do schema %q", ex.Name, sc.Name)
				}
				seenDBExts[skey][xk] = true
				dst.DBExtensions = append(dst.DBExtensions, ex)
			}
			if len(sc.Extensions) > 0 {
				if dst.Extensions == nil {
					dst.Extensions = make(map[string]any, len(sc.Extensions))
				}
				for k, v := range sc.Extensions {
					dst.Extensions[k] = v
				}
			}
			dst.CustomObjects = append(dst.CustomObjects, sc.CustomObjects...)
			dst.UnsupportedObjects = append(dst.UnsupportedObjects, sc.UnsupportedObjects...)
		}
	}
	return merged, nil
}

func loadLiveProvider(ctx context.Context, p provider.Provider, rawURL string) (*schema.Realm, error) {
	sess, err := p.Open(ctx, rawURL, provider.OpenOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("loader: abrir %s: %w", p.Name(), err)
	}
	defer sess.Close(ctx)
	return sess.Inspector().InspectRealm(ctx, provider.InspectOptions{})
}
