// Package envfile implements safe, local-first .env and profile-aware environment
// loading for Stratum, designed to integrate seamlessly with mise (MISE_ENV,
// mise.local.toml, mise.<env>.local.toml) and standard .env workflows across all
// providers (SQLite, PostgreSQL, libSQL/sqld, Turso, and Cloudflare D1).
package envfile

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"stratum/pkg/secret"
)

const maxEnvFileBytes = 1 << 20 // 1 MiB safety limit

var (
	// ErrInvalidProfile is returned when a profile name contains unsafe path characters.
	ErrInvalidProfile = errors.New("stratum: invalid environment profile name")
	// ErrInvalidEnvFile is returned when an env file has invalid syntax or unsafe file type.
	ErrInvalidEnvFile = errors.New("stratum: invalid env file")
)

// Options controls which .env files and profiles are discovered and loaded.
type Options struct {
	// BaseDir is the directory used for auto-discovered .env files (defaults to cwd).
	BaseDir string
	// BaseDirs lists multiple directories in lowest-to-highest precedence order for
	// auto-discovered .env files (e.g. repo root cwd, then --config subdirectory).
	// When non-empty, BaseDirs takes precedence over BaseDir.
	BaseDirs []string
	// Profiles lists active profile names in precedence order (lowest to highest),
	// e.g. from --env, STRATUM_ENV, or comma-separated MISE_ENV.
	Profiles []string
	// ExplicitFiles lists paths explicitly provided via --env-file (or STRATUM_ENV_FILE).
	// Missing explicit files return an error; missing auto-discovered files are ignored.
	ExplicitFiles []string
	// DisableAutoLoad skips auto-discovery of .env / .env.local / .env.<profile>[.local].
	DisableAutoLoad bool
	// LookupEnv overrides os.LookupEnv (useful for testing). Defaults to os.LookupEnv.
	LookupEnv func(string) (string, bool)
}

// Result reports what files and variables were loaded.
type Result struct {
	LoadedFiles []string
	Vars        map[string]string
	AppliedKeys []string
}

// ResolveProfiles determines the active profile list using precedence:
// 1. CLI --env flag (if non-empty)
// 2. STRATUM_ENV environment variable
// 3. MISE_ENV environment variable (supports comma-separated lists like "ci,preview")
func ResolveProfiles(cliEnv string, lookup func(string) (string, bool)) []string {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	raw := strings.TrimSpace(cliEnv)
	if raw == "" {
		if v, ok := lookup("STRATUM_ENV"); ok && strings.TrimSpace(v) != "" {
			raw = strings.TrimSpace(v)
		} else if v, ok := lookup("MISE_ENV"); ok && strings.TrimSpace(v) != "" {
			raw = strings.TrimSpace(v)
		}
	}
	if raw == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// ValidateProfileName ensures a profile name cannot perform path traversal or form malformed filenames.
func ValidateProfileName(name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "..") || name[0] == '.' || name[len(name)-1] == '.' {
		return fmt.Errorf("%w: %q", ErrInvalidProfile, name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.'
		if !ok {
			return fmt.Errorf("%w: %q (allowed: letters, digits, '_', '-', '.')", ErrInvalidProfile, name)
		}
	}
	return nil
}

// CandidateFiles returns the ordered list of auto-discovered .env files for BaseDir and Profiles:
//  1. .env
//  2. .env.local
//  3. For each profile p: .env.<p>, then .env.<p>.local
func CandidateFiles(baseDir string, profiles []string) ([]string, error) {
	if baseDir == "" {
		var err error
		baseDir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	files := []string{
		filepath.Join(baseDir, ".env"),
		filepath.Join(baseDir, ".env.local"),
	}
	for _, p := range profiles {
		if err := ValidateProfileName(p); err != nil {
			return nil, err
		}
		if strings.EqualFold(p, "local") {
			continue
		}
		files = append(files,
			filepath.Join(baseDir, ".env."+p),
			filepath.Join(baseDir, ".env."+p+".local"),
		)
	}
	return files, nil
}

// Load reads auto-discovered and explicit .env files according to Options without
// mutating process environment variables.
// Precedence: existing process env vars (mise/shell/CI) always win during expansion
// and application; among loaded files, later files override earlier files.
func Load(opts Options) (*Result, error) {
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	res := &Result{
		Vars: make(map[string]string),
	}

	var autoFiles []string
	if !opts.DisableAutoLoad {
		dirs := opts.BaseDirs
		if len(dirs) == 0 {
			dirs = []string{opts.BaseDir}
		}
		seenPaths := make(map[string]bool)
		for _, d := range dirs {
			cands, err := CandidateFiles(d, opts.Profiles)
			if err != nil {
				return nil, err
			}
			for _, c := range cands {
				clean := filepath.Clean(c)
				if abs, err := filepath.Abs(clean); err == nil {
					clean = abs
				}
				if seenPaths[clean] {
					continue
				}
				seenPaths[clean] = true
				autoFiles = append(autoFiles, c)
			}
		}
	}

	priorLookup := func(key string) (string, bool) {
		v, ok := res.Vars[key]
		return v, ok
	}

	for _, path := range autoFiles {
		raw, err := readEnvFileSafe(path, false)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		parsed, err := parseEnv(raw, path, lookup, priorLookup)
		if err != nil {
			return nil, err
		}
		for _, kv := range parsed {
			res.Vars[kv.Key] = kv.Value
		}
		res.LoadedFiles = append(res.LoadedFiles, path)
	}

	for _, path := range opts.ExplicitFiles {
		p := strings.TrimSpace(path)
		if p == "" {
			continue
		}
		raw, err := readEnvFileSafe(p, true)
		if err != nil {
			return nil, fmt.Errorf("%w: cannot read --env-file %q: %w", ErrInvalidEnvFile, p, err)
		}
		parsed, err := parseEnv(raw, p, lookup, priorLookup)
		if err != nil {
			return nil, err
		}
		for _, kv := range parsed {
			res.Vars[kv.Key] = kv.Value
		}
		res.LoadedFiles = append(res.LoadedFiles, p)
	}

	return res, nil
}

// LoadAndApply loads .env files per opts, applies any keys not already set in the
// process environment, registers sensitive values with redactor, and returns a
// restore function that reverts process environment mutations (safe for in-process CLI calls).
// Note: mutates process-global environment and is not safe for concurrent invocations.
func LoadAndApply(opts Options, redactor *secret.Redactor) (*Result, func(), error) {
	res, err := Load(opts)
	if err != nil {
		return nil, func() {}, err
	}

	keys := make([]string, 0, len(res.Vars))
	for k := range res.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var applied []string
	for _, k := range keys {
		v := res.Vars[k]
		if existingVal, exists := os.LookupEnv(k); exists {
			// Process environment (mise, shell, CI) always takes precedence over .env files,
			// but still register sensitive pre-existing values for redaction.
			RegisterSensitive(redactor, k, existingVal)
			continue
		}
		if err := os.Setenv(k, v); err != nil {
			for i := len(applied) - 1; i >= 0; i-- {
				_ = os.Unsetenv(applied[i])
			}
			return nil, func() {}, fmt.Errorf("envfile: setenv %q: %w", k, err)
		}
		applied = append(applied, k)
		res.AppliedKeys = append(res.AppliedKeys, k)
		RegisterSensitive(redactor, k, v)
	}

	// Also register sensitive values already in the process environment for known Stratum/provider keys.
	RegisterProcessSecrets(redactor)

	restore := func() {
		for i := len(applied) - 1; i >= 0; i-- {
			_ = os.Unsetenv(applied[i])
		}
	}
	return res, restore, nil
}

// RegisterProcessSecrets registers known sensitive provider env vars currently in
// os.Environ with the redactor so mise.local.toml / shell secrets never leak in errors.
func RegisterProcessSecrets(redactor *secret.Redactor) {
	if redactor == nil {
		return
	}
	knownKeys := []string{
		"STRATUM_URL",
		"STRATUM_DEV_URL",
		"DATABASE_URL",
		"POSTGRES_URL",
		"POSTGRESQL_URL",
		"PGDSN",
		"PGPASSWORD",
		"TURSO_DATABASE_URL",
		"LIBSQL_URL",
		"STRATUM_LIBSQL_URL",
		"STRATUM_TURSO_URL",
		"TURSO_AUTH_TOKEN",
		"LIBSQL_AUTH_TOKEN",
		"STRATUM_LIBSQL_AUTH_TOKEN",
		"STRATUM_TURSO_AUTH_TOKEN",
		"CLOUDFLARE_API_TOKEN",
		"CLOUDFLARE_API_KEY",
		"D1_API_TOKEN",
	}
	for _, k := range knownKeys {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			RegisterSensitive(redactor, k, v)
		}
	}
}

// RegisterSensitive registers a value (and embedded URL/DSN credentials, if any) in redactor
// when the variable name looks sensitive or the value contains credentials.
func RegisterSensitive(redactor *secret.Redactor, key, val string) {
	if redactor == nil || val == "" {
		return
	}
	// 1. URL-style DSNs (register both decoded and raw percent-encoded forms).
	if strings.Contains(val, "://") {
		registerRawURLCredentials(redactor, val)
		if u, err := url.Parse(val); err == nil {
			if u.User != nil {
				if pw, hasPW := u.User.Password(); hasPW && pw != "" {
					redactor.Register(pw)
				}
			}
			for qk, qvs := range u.Query() {
				if isSensitiveQueryKey(qk) {
					for _, qv := range qvs {
						if qv != "" {
							redactor.Register(qv)
							if esc := url.QueryEscape(qv); esc != qv {
								redactor.Register(esc)
							}
						}
					}
				}
			}
			// Also scan raw query string for raw percent-encoded values.
			if u.RawQuery != "" {
				for _, pair := range strings.Split(u.RawQuery, "&") {
					if eq := strings.IndexByte(pair, '='); eq > 0 {
						rk := pair[:eq]
						rv := pair[eq+1:]
						if isSensitiveQueryKey(rk) && rv != "" {
							redactor.Register(rv)
						}
					}
				}
			}
		}
	}
	// 2. PostgreSQL keyword/value DSNs (e.g. "host=db user=app password=secret").
	registerKeywordDSNPassword(redactor, val)

	// 3. Sensitive variable names.
	if isSensitiveKeyName(key) {
		redactor.Register(val)
	}
}

func registerRawURLCredentials(redactor *secret.Redactor, raw string) {
	schemeEnd := strings.Index(raw, "://")
	if schemeEnd < 0 {
		return
	}
	rest := raw[schemeEnd+3:]
	// Authority ends at first '/', '?', or '#'
	authEnd := strings.IndexAny(rest, "/?#")
	authority := rest
	if authEnd >= 0 {
		authority = rest[:authEnd]
	}
	at := strings.LastIndexByte(authority, '@')
	if at < 0 {
		return
	}
	userInfo := authority[:at]
	colon := strings.IndexByte(userInfo, ':')
	if colon < 0 {
		return
	}
	rawPW := userInfo[colon+1:]
	if rawPW != "" {
		redactor.Register(rawPW)
		if dec, err := url.PathUnescape(rawPW); err == nil && dec != "" && dec != rawPW {
			redactor.Register(dec)
		}
	}
}

func registerKeywordDSNPassword(redactor *secret.Redactor, val string) {
	lower := strings.ToLower(val)
	if !strings.Contains(lower, "password=") && !strings.Contains(lower, "pwd=") {
		return
	}
	for _, field := range strings.Fields(val) {
		eq := strings.IndexByte(field, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToLower(field[:eq])
		if k == "password" || k == "pwd" {
			v := strings.Trim(field[eq+1:], "'\"")
			if v != "" {
				redactor.Register(v)
			}
		}
	}
}

func isSensitiveQueryKey(k string) bool {
	switch strings.ToLower(k) {
	case "authtoken", "auth_token", "token", "access_token", "password", "pass", "pwd", "api_key", "apikey", "key", "jwt", "secret":
		return true
	}
	return isSensitiveKeyName(k)
}

func isSensitiveKeyName(key string) bool {
	u := strings.ToUpper(key)
	for _, marker := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "API_KEY", "APIKEY", "PRIVATE_KEY", "CREDENTIAL", "AUTH"} {
		if strings.Contains(u, marker) {
			return true
		}
	}
	return false
}

func readEnvFileSafe(path string, allowSymlink bool) (string, error) {
	var (
		f   *os.File
		err error
	)
	if allowSymlink {
		f, err = openRegularAllowSymlink(path)
	} else {
		f, err = openRegularNoFollow(path)
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %q must be a regular file", ErrInvalidEnvFile, path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxEnvFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxEnvFileBytes {
		return "", fmt.Errorf("%w: %q exceeds maximum size of %d bytes", ErrInvalidEnvFile, path, maxEnvFileBytes)
	}
	return string(raw), nil
}

// Entry represents a single parsed key-value pair from a .env file.
type Entry struct {
	Key   string
	Value string
}

// Parse parses a dotenv document into ordered key-value entries.
// Supports:
//   - Comments (# ...) and blank lines
//   - Optional leading "export " prefix
//   - Single-quoted literals ('...', multiline, no escape/var expansion)
//   - Double-quoted strings ("...", multiline, \n \r \t \" \\ \$ escapes, ${VAR}/$VAR expansion)
//   - Unquoted values with inline comment stripping (" # ...") and ${VAR}/$VAR expansion
func Parse(src, filename string, lookup func(string) (string, bool)) ([]Entry, error) {
	return parseEnv(src, filename, nil, lookup)
}

// parseEnv parses a dotenv document with explicit expansion precedence:
// processLookup (e.g. mise/shell/CI) > localVars (earlier lines in same file) > priorLookup (earlier .env files).
func parseEnv(src, filename string, processLookup, priorLookup func(string) (string, bool)) ([]Entry, error) {
	// Strip UTF-8 BOM if present.
	src = strings.TrimPrefix(src, "\uFEFF")
	// Normalize CRLF to LF for uniform multiline handling.
	src = strings.ReplaceAll(src, "\r\n", "\n")

	var out []Entry
	localVars := make(map[string]string)
	resolve := func(k string) (string, bool) {
		if processLookup != nil {
			if v, ok := processLookup(k); ok {
				return v, true
			}
		}
		if v, ok := localVars[k]; ok {
			return v, true
		}
		if priorLookup != nil {
			return priorLookup(k)
		}
		return "", false
	}

	i := 0
	n := len(src)
	lineNo := 1
	for i < n {
		// Skip leading horizontal whitespace
		for i < n && (src[i] == ' ' || src[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		// Blank line
		if src[i] == '\n' {
			i++
			lineNo++
			continue
		}
		// Full-line comment
		if src[i] == '#' {
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}

		entryLine := lineNo

		// Optional "export " prefix
		if strings.HasPrefix(src[i:], "export") && i+6 < n && (src[i+6] == ' ' || src[i+6] == '\t') {
			i += 6
			for i < n && (src[i] == ' ' || src[i] == '\t') {
				i++
			}
		}

		// Parse key up to '=' or '\n'
		keyStart := i
		for i < n && src[i] != '=' && src[i] != '\n' {
			i++
		}
		if i >= n || src[i] != '=' {
			return nil, fmt.Errorf("%w: %s:%d: expected KEY=VALUE", ErrInvalidEnvFile, filename, entryLine)
		}
		key := strings.TrimSpace(src[keyStart:i])
		if !isValidEnvKey(key) {
			return nil, fmt.Errorf("%w: %s:%d: invalid variable name %q", ErrInvalidEnvFile, filename, entryLine, key)
		}
		i++ // consume '='

		// Skip horizontal whitespace after '='
		afterEq := i
		for i < n && (src[i] == ' ' || src[i] == '\t') {
			i++
		}
		sawSpaceAfterEq := i > afterEq

		var val string
		if i >= n || src[i] == '\n' {
			val = ""
		} else if src[i] == '#' && sawSpaceAfterEq {
			// KEY= # inline comment with empty value
			val = ""
			for i < n && src[i] != '\n' {
				i++
			}
		} else if src[i] == '\'' {
			// Single-quoted literal
			i++ // consume opening quote
			start := i
			closed := false
			for i < n {
				if src[i] == '\n' {
					lineNo++
				}
				if src[i] == '\'' {
					val = src[start:i]
					i++ // consume closing quote
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("%w: %s:%d: unterminated single-quoted value for %q", ErrInvalidEnvFile, filename, entryLine, key)
			}
			if err := consumeTrailingSpaceOrComment(src, &i, filename, entryLine, key); err != nil {
				return nil, err
			}
		} else if src[i] == '"' {
			// Double-quoted with escapes & variable expansion
			i++ // consume opening quote
			var b strings.Builder
			closed := false
			for i < n {
				c := src[i]
				if c == '\n' {
					lineNo++
					b.WriteByte(c)
					i++
					continue
				}
				if c == '\\' && i+1 < n {
					next := src[i+1]
					switch next {
					case 'n':
						b.WriteByte('\n')
					case 'r':
						b.WriteByte('\r')
					case 't':
						b.WriteByte('\t')
					case '"':
						b.WriteByte('"')
					case '\\':
						b.WriteByte('\\')
					case '$':
						b.WriteByte('$')
					default:
						b.WriteByte('\\')
						b.WriteByte(next)
					}
					i += 2
					continue
				}
				if c == '"' {
					i++ // consume closing quote
					closed = true
					break
				}
				if c == '$' {
					expanded, advance := expandDollar(src, i, resolve)
					lineNo += strings.Count(src[i:i+advance], "\n")
					b.WriteString(expanded)
					i += advance
					continue
				}
				b.WriteByte(c)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("%w: %s:%d: unterminated double-quoted value for %q", ErrInvalidEnvFile, filename, entryLine, key)
			}
			val = b.String()
			if err := consumeTrailingSpaceOrComment(src, &i, filename, entryLine, key); err != nil {
				return nil, err
			}
		} else {
			// Unquoted value: up to end of line or whitespace-preceded '#'
			valStart := i
			for i < n && src[i] != '\n' {
				if src[i] == '#' && i > valStart && (src[i-1] == ' ' || src[i-1] == '\t') {
					break
				}
				i++
			}
			rawVal := strings.TrimSpace(src[valStart:i])
			// Skip rest of line if stopped at inline comment
			for i < n && src[i] != '\n' {
				i++
			}
			val = expandString(rawVal, resolve)
		}

		// Consume trailing newline if present
		if i < n && src[i] == '\n' {
			i++
			lineNo++
		}

		localVars[key] = val
		out = append(out, Entry{Key: key, Value: val})
	}
	return out, nil
}

func consumeTrailingSpaceOrComment(src string, i *int, filename string, lineNo int, key string) error {
	n := len(src)
	for *i < n && (src[*i] == ' ' || src[*i] == '\t') {
		*i++
	}
	if *i < n && src[*i] == '#' {
		for *i < n && src[*i] != '\n' {
			*i++
		}
		return nil
	}
	if *i < n && src[*i] != '\n' {
		return fmt.Errorf("%w: %s:%d: unexpected trailing characters after quoted value for %q", ErrInvalidEnvFile, filename, lineNo, key)
	}
	return nil
}

func expandString(s string, resolve func(string) (string, bool)) string {
	if !strings.ContainsRune(s, '$') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '$' {
			b.WriteByte('$')
			i += 2
			continue
		}
		if s[i] == '$' {
			expanded, advance := expandDollar(s, i, resolve)
			b.WriteString(expanded)
			i += advance
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func expandDollar(s string, pos int, resolve func(string) (string, bool)) (string, int) {
	n := len(s)
	if pos+1 >= n {
		return "$", 1
	}
	// ${VAR}, ${VAR:-default}, ${VAR-default} (with balanced brace nesting)
	if s[pos+1] == '{' {
		depth := 1
		end := -1
		for j := pos + 2; j < n; j++ {
			if s[j] == '$' && j+1 < n && s[j+1] == '{' {
				depth++
				j++
				continue
			}
			if s[j] == '}' {
				depth--
				if depth == 0 {
					end = j
					break
				}
			}
		}
		if end < 0 {
			return "$", 1
		}
		expr := s[pos+2 : end]
		advance := (end + 1) - pos
		name := expr
		defaultVal := ""
		hasDefault := false
		useDefaultOnEmpty := false
		if dash := strings.IndexByte(expr, '-'); dash > 0 {
			if expr[dash-1] == ':' && dash > 1 {
				name = expr[:dash-1]
				defaultVal = expr[dash+1:]
				hasDefault = true
				useDefaultOnEmpty = true
			} else {
				name = expr[:dash]
				defaultVal = expr[dash+1:]
				hasDefault = true
				useDefaultOnEmpty = false
			}
		}
		if isValidEnvKey(name) {
			v, ok := resolve(name)
			if ok && (!useDefaultOnEmpty || v != "") {
				return v, advance
			}
			if hasDefault {
				return expandString(defaultVal, resolve), advance
			}
			return "", advance
		}
		return s[pos : pos+advance], advance
	}
	// $VAR
	if isEnvKeyStart(s[pos+1]) {
		j := pos + 2
		for j < n && isEnvKeyChar(s[j]) {
			j++
		}
		name := s[pos+1 : j]
		if v, ok := resolve(name); ok {
			return v, j - pos
		}
		return "", j - pos
	}
	return "$", 1
}

func isEnvKeyStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isEnvKeyChar(c byte) bool {
	return isEnvKeyStart(c) || (c >= '0' && c <= '9')
}

func isValidEnvKey(s string) bool {
	if s == "" || !isEnvKeyStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isEnvKeyChar(s[i]) {
			return false
		}
	}
	return true
}
