// Package migdir manages Atlas-compatible local migration directories:
// reading/sorting versioned *.sql files, parsing file directives, splitting SQL statements
// (including triggers and custom delimiters), computing/validating atlas.sum bit-for-bit
// with Atlas CE, and atomically writing new migration files.
package migdir

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"stratum/pkg/sqlcheck"
)

const (
	// HashFileName is the Atlas-compatible checksum file name.
	HashFileName = "atlas.sum"
	// DefaultDirName is the default local migration directory.
	DefaultDirName = "migrations"
)

var (
	// reDirective matches Atlas CE directives: ^([ -~]*)atlas:(\w+)(?: +(.+))*
	// Matching sql/migrate/dir.go in ariga.io/atlas@ac90f89c.
	reDirective = regexp.MustCompile(`^([ -~]*)atlas:(\w+)(?: +(.+))*`)
	reSafeName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
)

// File represents a single versioned SQL migration file in a LocalDir.
type File struct {
	Name    string
	Version string
	Desc    string
	Bytes   []byte
}

// Stmt represents a single SQL statement extracted from a migration file.
type Stmt struct {
	File  string
	Index int // 1-based statement index within File
	Text  string
}

// LocalDir represents an on-disk migration directory.
type LocalDir struct {
	Path string
}

// Open opens a local migration directory (strips optional file:// prefix).
// The directory does not need to exist yet (it will be created on write).
func Open(raw string) (*LocalDir, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		s = DefaultDirName
	}
	if strings.Contains(strings.ToLower(s), "atlas://") {
		return nil, fmt.Errorf("migdir: atlas:// URLs não são suportadas (Stratum opera 100%% localmente)")
	}
	isURI := false
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		isURI = true
		s = s[len("file://"):]
		if strings.HasPrefix(strings.ToLower(s), "localhost/") {
			s = s[len("localhost"):]
		}
	} else if strings.HasPrefix(strings.ToLower(s), "file:") {
		isURI = true
		s = s[len("file:"):]
	}
	if isURI {
		if unesc, uErr := url.PathUnescape(s); uErr == nil {
			s = unesc
		}
	}
	if strings.TrimSpace(s) == "" {
		return nil, fmt.Errorf("migdir: caminho de diretório vazio")
	}
	return &LocalDir{Path: filepath.Clean(s)}, nil
}

// Exists reports whether the directory exists on disk.
func (d *LocalDir) Exists() bool {
	fi, err := os.Stat(d.Path)
	return err == nil && fi.IsDir()
}

// Files returns all top-level *.sql migration files sorted lexicographically by name,
// matching Atlas CE LocalDir.Files().
func (d *LocalDir) Files() ([]*File, error) {
	entries, err := os.ReadDir(d.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("migdir: ler diretório %q: %w", d.Path, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".sql") {
			if e.Type()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("migdir: symlink não permitido em arquivo de migration %q", e.Name())
			}
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	files := make([]*File, 0, len(names))
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(d.Path, name))
		if err != nil {
			return nil, fmt.Errorf("migdir: ler arquivo %q: %w", name, err)
		}
		ver, desc := parseFileName(name)
		files = append(files, &File{
			Name:    name,
			Version: ver,
			Desc:    desc,
			Bytes:   data,
		})
	}
	return files, nil
}

func parseFileName(name string) (version, desc string) {
	base := strings.TrimSuffix(name, ".sql")
	parts := strings.SplitN(base, "_", 2)
	version = parts[0]
	if len(parts) == 2 {
		desc = parts[1]
	}
	return version, desc
}

// Directive returns all top-of-file global directives matching name (e.g. "txmode", "delimiter", "nolint", "sum").
// Global directives appear in leading comment lines before any non-comment SQL statement.
func (f *File) Directive(name string) []string {
	var out []string
	rem := f.Bytes
	inBlock := false
	for len(rem) > 0 {
		var rawLine []byte
		if nl := bytes.IndexByte(rem, '\n'); nl >= 0 {
			rawLine = rem[:nl]
			rem = rem[nl+1:]
		} else {
			rawLine = rem
			rem = nil
		}
		rawLine = bytes.TrimSuffix(rawLine, []byte{'\r'})
		trimmed := strings.TrimSpace(string(rawLine))
		if trimmed == "" {
			continue
		}
		if inBlock {
			commentPart := trimmed
			rest := ""
			if idx := strings.Index(trimmed, "*/"); idx >= 0 {
				commentPart = trimmed[:idx]
				inBlock = false
				rest = strings.TrimSpace(trimmed[idx+2:])
			}
			cleanLine := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(commentPart), "*"))
			if val, ok := matchDirective("/* "+cleanLine, name); ok {
				out = append(out, val)
			}
			if !inBlock && rest != "" && !strings.HasPrefix(rest, "--") && !strings.HasPrefix(rest, "#") && !strings.HasPrefix(rest, "/*") {
				break
			}
			continue
		}
		if strings.HasPrefix(trimmed, "/*") {
			commentPart := trimmed
			rest := ""
			if endIdx := strings.Index(trimmed, "*/"); endIdx >= 0 {
				commentPart = trimmed[:endIdx]
				rest = strings.TrimSpace(trimmed[endIdx+2:])
			} else {
				inBlock = true
			}
			if val, ok := matchDirective(commentPart, name); ok {
				out = append(out, strings.TrimSpace(val))
			}
			if rest != "" && !strings.HasPrefix(rest, "--") && !strings.HasPrefix(rest, "#") && !strings.HasPrefix(rest, "/*") {
				break
			}
			continue
		}
		if !strings.HasPrefix(trimmed, "--") && !strings.HasPrefix(trimmed, "#") {
			break
		}
		if !bytes.Contains(rawLine, []byte("atlas:")) {
			continue
		}
		if val, ok := matchDirective(trimmed, name); ok {
			out = append(out, strings.TrimSpace(val))
		}
	}
	return out
}

// FirstLineDirective checks the very first line of content for a directive matching name.
// This matches Atlas CE's directive(string(f.Bytes()), "sum") check inside NewHashFile.
func FirstLineDirective(content []byte, name string) (string, bool) {
	first := content
	if idx := bytes.IndexByte(content, '\n'); idx >= 0 {
		first = content[:idx]
	}
	first = bytes.TrimSuffix(first, []byte{'\r'})
	return matchDirective(string(first), name)
}

func matchDirective(line, name string) (string, bool) {
	if !strings.Contains(line, "atlas:") {
		return "", false
	}
	m := reDirective.FindStringSubmatch(line)
	if len(m) == 4 && m[2] == name {
		return m[3], true
	}
	return "", false
}

// TxMode returns the file's -- atlas:txmode directive value (e.g. "none"), or "".
// IsCheckpoint reports whether the migration file carries the -- atlas:checkpoint directive.
func (f *File) IsCheckpoint() bool {
	return len(f.Directive("checkpoint")) > 0
}

// EffectiveReplayFiles returns the slice of migration files needed to replay the
// full schema state: if one or more checkpoint files exist, replay starts from
// the latest checkpoint file (skipping earlier migrations already consolidated).
func EffectiveReplayFiles(files []*File) []*File {
	lastCP := -1
	for i, f := range files {
		if f.IsCheckpoint() {
			lastCP = i
		}
	}
	if lastCP >= 0 {
		return files[lastCP:]
	}
	return files
}

func (f *File) TxMode() string {
	ds := f.Directive("txmode")
	if len(ds) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(ds[len(ds)-1]))
}

// SplitStatements splits a migration file into individual SQL statements,
// honoring -- atlas:delimiter, comments, quoted strings/identifiers, PostgreSQL
// dollar-quoted strings, and SQLite CREATE TRIGGER ... BEGIN ... END; blocks.
func SplitStatements(f *File, dialect string) ([]Stmt, error) {
	src := string(f.Bytes)
	delim := ";"
	if ds := f.Directive("delimiter"); len(ds) > 0 && ds[0] != "" {
		delim = ds[0]
	}
	rawStmts, err := splitSQL(src, dialect, delim)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Name, err)
	}
	out := make([]Stmt, 0, len(rawStmts))
	for i, s := range rawStmts {
		out = append(out, Stmt{
			File:  f.Name,
			Index: i + 1,
			Text:  s,
		})
	}
	return out, nil
}

func splitSQL(src, dialect, delim string) ([]string, error) {
	if delim != ";" {
		return splitByCustomDelimiter(src, delim, dialect), nil
	}
	toks, err := sqlcheck.TokenizeAll(dialect, src)
	if err != nil {
		return nil, fmt.Errorf("erro de tokenização SQL: %w", err)
	}
	var stmts []string
	stmtStart := 0
	inTriggerBody := false
	triggerBeginDepth := 0
	prevNonComment := make([]sqlcheck.Token, 0, 8)
	isCreateTrigger := false
	isCreateRoutine := false
	hasExec := false

	for i := 0; i < len(toks); i++ {
		tk := toks[i]
		if tk.Kind == sqlcheck.TokComment {
			continue
		}
		if tk.Kind == sqlcheck.TokWord {
			up := strings.ToUpper(tk.Val)
			if len(prevNonComment) < 6 {
				prevNonComment = append(prevNonComment, tk)
				if !isCreateTrigger && !isCreateRoutine && len(prevNonComment) >= 2 && strings.EqualFold(prevNonComment[0].Val, "CREATE") {
					idx := 1
					if idx+1 < len(prevNonComment) && strings.EqualFold(prevNonComment[idx].Val, "OR") && strings.EqualFold(prevNonComment[idx+1].Val, "REPLACE") {
						idx += 2
					}
					if idx < len(prevNonComment) {
						w := strings.ToUpper(prevNonComment[idx].Val)
						if w == "TEMP" || w == "TEMPORARY" || w == "CONSTRAINT" {
							idx++
						}
					}
					if idx < len(prevNonComment) {
						obj := strings.ToUpper(prevNonComment[idx].Val)
						if obj == "TRIGGER" {
							isCreateTrigger = true
						} else if obj == "FUNCTION" || obj == "PROCEDURE" {
							isCreateRoutine = true
						}
					}
				}
			}
			if isCreateTrigger {
				if up == "BEGIN" {
					inTriggerBody = true
					triggerBeginDepth++
				} else if up == "CASE" && inTriggerBody {
					triggerBeginDepth++
				} else if up == "END" && inTriggerBody {
					if !isMigBlockEndSuffix(toks, i+1) {
						triggerBeginDepth--
						if triggerBeginDepth <= 0 {
							inTriggerBody = false
							triggerBeginDepth = 0
						}
					}
				}
			} else if isCreateRoutine {
				if up == "BEGIN" {
					// PostgreSQL SQL-standard body: BEGIN ATOMIC ... END;
					nextWord := ""
					for j := i + 1; j < len(toks); j++ {
						if toks[j].Kind == sqlcheck.TokComment {
							continue
						}
						if toks[j].Kind == sqlcheck.TokWord {
							nextWord = strings.ToUpper(toks[j].Val)
						}
						break
					}
					if inTriggerBody || nextWord == "ATOMIC" {
						inTriggerBody = true
						triggerBeginDepth++
					}
				} else if up == "CASE" && inTriggerBody {
					triggerBeginDepth++
				} else if up == "END" && inTriggerBody {
					if !isMigBlockEndSuffix(toks, i+1) {
						triggerBeginDepth--
						if triggerBeginDepth <= 0 {
							inTriggerBody = false
							triggerBeginDepth = 0
						}
					}
				}
			}
		}
		if tk.Kind == sqlcheck.TokPunct && tk.Val == ";" && !inTriggerBody {
			if hasExec {
				if chunk := strings.TrimSpace(src[stmtStart:tk.Start]); chunk != "" {
					stmts = append(stmts, chunk)
				}
			}
			stmtStart = tk.End
			prevNonComment = prevNonComment[:0]
			isCreateTrigger = false
			isCreateRoutine = false
			inTriggerBody = false
			triggerBeginDepth = 0
			hasExec = false
			continue
		}
		hasExec = true
	}
	if hasExec && stmtStart < len(src) {
		if chunk := strings.TrimSpace(src[stmtStart:]); chunk != "" {
			stmts = append(stmts, chunk)
		}
	}
	return stmts, nil
}

func isMigBlockEndSuffix(toks []sqlcheck.Token, start int) bool {
	for j := start; j < len(toks); j++ {
		if toks[j].Kind == sqlcheck.TokComment {
			continue
		}
		if toks[j].Kind != sqlcheck.TokWord {
			return false
		}
		switch strings.ToUpper(toks[j].Val) {
		case "IF", "LOOP", "WHILE", "FOR", "REPEAT":
			return true
		}
		return false
	}
	return false
}

func hasExecutableTokens(dialect, s string) bool {
	if strings.TrimSpace(s) == "" {
		return false
	}
	toks, err := sqlcheck.Tokenize(dialect, s)
	if err != nil {
		return true
	}
	return len(toks) > 0
}

func splitByCustomDelimiter(src, delim, dialect string) []string {
	if delim == "" {
		return nil
	}
	dLow := strings.ToLower(strings.TrimSpace(dialect))
	isPG := dLow == "postgres" || dLow == "postgresql" || dLow == "pg"
	isSQLite := !isPG
	var out []string
	start := 0
	n := len(src)
	dlen := len(delim)
	for i := 0; i < n; {
		c := src[i]
		// Skip line comments -- ...
		if c == '-' && i+1 < n && src[i+1] == '-' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		// Skip block comments /* ... */ (supports PostgreSQL nesting)
		if c == '/' && i+1 < n && src[i+1] == '*' {
			depth := 1
			i += 2
			for i+1 < n && depth > 0 {
				if src[i] == '/' && src[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if src[i] == '*' && src[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			if depth > 0 {
				i = n
			}
			continue
		}
		// Skip PostgreSQL E'...' escaped strings (only in PG dialect and on token boundary)
		if isPG && (c == 'E' || c == 'e') && (i == 0 || !isMigIdentByte(src[i-1])) && i+1 < n && src[i+1] == '\'' {
			i += 2
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == '\'' {
					i++
					if i < n && src[i] == '\'' {
						i++
						continue
					}
					break
				}
				i++
			}
			continue
		}
		// Skip PostgreSQL U&'...' unicode strings
		if isPG && (c == 'U' || c == 'u') && i+2 < n && src[i+1] == '&' && src[i+2] == '\'' {
			i += 3
			for i < n {
				if src[i] == '\'' {
					i++
					if i < n && src[i] == '\'' {
						i++
						continue
					}
					break
				}
				i++
			}
			continue
		}
		// Skip SQLite bracket-quoted identifiers ([...]) only in SQLite dialect
		if isSQLite && c == '[' {
			i++
			for i < n && src[i] != ']' {
				i++
			}
			if i < n {
				i++
			}
			continue
		}
		// Skip PostgreSQL dollar-quoted strings ($tag$...$tag$) only in PG dialect
		if isPG && c == '$' {
			j := i + 1
			for j < n && (src[j] == '_' || (src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z') || (j > i+1 && src[j] >= '0' && src[j] <= '9')) {
				j++
			}
			if j < n && src[j] == '$' {
				tag := src[i : j+1]
				i = j + 1
				if closeIdx := strings.Index(src[i:], tag); closeIdx >= 0 {
					i += closeIdx + len(tag)
				} else {
					i = n
				}
				continue
			}
		}
		// Skip quoted strings/identifiers ('...', "...", `...`)
		if c == '\'' || c == '"' || c == '`' {
			q := c
			i++
			for i < n {
				if src[i] == q {
					i++
					if i < n && src[i] == q {
						i++
						continue
					}
					break
				}
				i++
			}
			continue
		}
		if i+dlen <= n && src[i:i+dlen] == delim {
			chunk := strings.TrimSpace(src[start:i])
			if hasExecutableTokens(dialect, chunk) {
				out = append(out, chunk)
			}
			i += dlen
			start = i
			continue
		}
		i++
	}
	if start < n {
		chunk := strings.TrimSpace(src[start:])
		if hasExecutableTokens(dialect, chunk) {
			out = append(out, chunk)
		}
	}
	return out
}

// NextVersion computes a monotonic UTC timestamp version (YYYYMMDDHHMMSS).
// If the current timestamp is <= the highest existing numeric version in dir,
// it increments by 1 second until strictly greater.
func (d *LocalDir) NextVersion(now time.Time) (string, error) {
	files, err := d.Files()
	if err != nil {
		return "", err
	}
	ts := now.UTC()
	var maxVer int64
	for _, f := range files {
		if v, err := strconv.ParseInt(f.Version, 10, 64); err == nil && v > maxVer {
			maxVer = v
		}
	}
	candStr := ts.Format("20060102150405")
	candInt, _ := strconv.ParseInt(candStr, 10, 64)
	if candInt <= maxVer {
		// Try parsing maxVer as YYYYMMDDHHMMSS and adding 1 second; fallback to maxVer+1.
		if tMax, err := time.Parse("20060102150405", strconv.FormatInt(maxVer, 10)); err == nil {
			candStr = tMax.Add(time.Second).Format("20060102150405")
		} else {
			candStr = strconv.FormatInt(maxVer+1, 10)
		}
	}
	return candStr, nil
}

// SanitizeName validates a user-supplied migration name.
// Empty name is allowed (produces <version>.sql); non-empty names must be safe path segments.
func SanitizeName(name string) (string, error) {
	s := strings.TrimSpace(name)
	if s == "" {
		return "", nil
	}
	s = strings.ReplaceAll(s, " ", "_")
	if strings.Contains(s, "..") || strings.ContainsAny(s, `/\`) {
		return "", fmt.Errorf("migdir: nome de migration inválido %q (não pode conter separadores de caminho ou '..')", name)
	}
	if !reSafeName.MatchString(s) {
		return "", fmt.Errorf("migdir: nome de migration inválido %q (use apenas letras, dígitos, '_' ou '-')", name)
	}
	return s, nil
}

// WriteFileAtomic writes data to path inside d.Path using temp file + fsync + rename.
func (d *LocalDir) WriteFileAtomic(name string, data []byte) error {
	if name == "" || name == "." || name == ".." || filepath.IsAbs(name) || strings.ContainsAny(name, "/\\") {
		return fmt.Errorf("migdir: nome de arquivo inválido %q", name)
	}
	if err := os.MkdirAll(d.Path, 0o755); err != nil {
		return fmt.Errorf("migdir: criar diretório %q: %w", d.Path, err)
	}
	tmp, err := os.CreateTemp(d.Path, ".stratum-tmp-*")
	if err != nil {
		return fmt.Errorf("migdir: criar arquivo temporário em %q: %w", d.Path, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("migdir: gravar arquivo temporário: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("migdir: sincronizar arquivo temporário: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("migdir: fechar arquivo temporário: %w", err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return fmt.Errorf("migdir: ajustar permissões: %w", err)
	}
	dst := filepath.Join(d.Path, name)
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("migdir: renomear para %q: %w", dst, err)
	}
	cleanup = false
	return nil
}

// EnsureGitAttributes creates a .gitattributes file in d.Path with LF line-ending rules
// if one does not already exist (REQ-MIG-002).
func (d *LocalDir) EnsureGitAttributes() error {
	p := filepath.Join(d.Path, ".gitattributes")
	if _, err := os.Lstat(p); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	content := "# Enforce LF line endings for deterministic atlas.sum hashes across OSes\n*.sql text eol=lf\natlas.sum text eol=lf\n"
	return d.WriteFileAtomic(".gitattributes", []byte(content))
}

// WriteMigrationAndSum writes a new migration file and updates atlas.sum atomically.
// If updating atlas.sum fails, the newly written migration file is rolled back.
func (d *LocalDir) WriteMigrationAndSum(name string, content []byte) error {
	if strings.ContainsAny(name, `/\`) || !strings.HasSuffix(name, ".sql") {
		return fmt.Errorf("migdir: nome de arquivo inválido %q", name)
	}
	dst := filepath.Join(d.Path, name)
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("migdir: arquivo de migration %q já existe", dst)
	}
	if err := d.writeFileExclusive(name, content); err != nil {
		return err
	}
	files, err := d.Files()
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	hf, err := NewHashFile(files)
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	sumPath := filepath.Join(d.Path, HashFileName)
	prevSum, prevSumErr := os.ReadFile(sumPath)
	gaPath := filepath.Join(d.Path, ".gitattributes")
	_, gaStatErr := os.Lstat(gaPath)
	gaExisted := gaStatErr == nil
	if err := d.EnsureGitAttributes(); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("migdir: garantir .gitattributes: %w", err)
	}
	if err := d.WriteSumFile(hf); err != nil {
		_ = os.Remove(dst)
		if !gaExisted {
			_ = os.Remove(gaPath)
		}
		if prevSumErr == nil {
			_ = d.WriteFileAtomic(HashFileName, prevSum)
		}
		return err
	}
	return nil
}

// writeFileExclusive writes content to a temp file and atomically links it to dst
// without overwriting any pre-existing file or symlink (closes TOCTOU race).
func (d *LocalDir) writeFileExclusive(name string, content []byte) error {
	if err := os.MkdirAll(d.Path, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(d.Path, name)
	tmp, err := os.CreateTemp(d.Path, ".stratum-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(content); err != nil {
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
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Link(tmpName, dst); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("migdir: arquivo de migration %q já existe", dst)
		}
		// Fallback on filesystems without hardlink support: re-check Lstat then rename.
		if _, lErr := os.Lstat(dst); lErr == nil {
			return fmt.Errorf("migdir: arquivo de migration %q já existe", dst)
		}
		if renErr := os.Rename(tmpName, dst); renErr != nil {
			return renErr
		}
		cleanup = false
		return nil
	}
	return nil
}

func isMigIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}
