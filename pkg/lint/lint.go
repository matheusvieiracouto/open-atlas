// Package lint implements Stratum's static and semantic migration linter
// (REQ-LNT-001, REQ-LNT-005): destructive checks (DS101-DS104), data-dependent
// checks (DD101-DD103), granular `-- atlas:nolint` suppression (MIG-12), and
// `-- atlas:pos` source-location propagation (MIG-14).
package lint

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"stratum/pkg/migdir"
)

// Diagnostic represents a single lint finding on a migration statement.
type Diagnostic struct {
	Code      string            `json:"code"`
	Severity  string            `json:"severity"` // "error" | "warning"
	Message   string            `json:"message"`
	File      string            `json:"file"`
	StmtIndex int               `json:"stmt_index"`
	Target    string            `json:"target,omitempty"`
	SQL       string            `json:"sql,omitempty"`
	SourcePos *migdir.SourcePos `json:"source_pos,omitempty"`
}

// FileReport groups diagnostics for one migration file.
type FileReport struct {
	Name        string       `json:"name"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
}

// Report is the aggregated result of analyzing one or more migration files.
type Report struct {
	Passed       bool         `json:"passed"`
	Files        []FileReport `json:"files"`
	ErrorCount   int          `json:"error_count"`
	WarningCount int          `json:"warning_count"`
}

// Options configures lint analysis behavior (driven by atlas.hcl lint {} block).
// CustomRule defines a user-supplied declarative lint rule loaded from atlas.hcl (LNT-09).
type CustomRule struct {
	Code        string
	Description string
	Match       string // RE2 regex matched against migration statement SQL
	Message     string
	Severity    string // "error" | "warning"
	Dialect     string // optional dialect filter
}

type compiledCustomRule struct {
	rule CustomRule
	re   *regexp.Regexp
}

type Options struct {
	Dialect          string
	DestructiveError bool
	DataDependError  bool
	PGError          bool
	CustomRules      []CustomRule
}

// AnalyzeFiles runs DS101-DS104 and DD101-DD103 analyzers across the provided migration files.
// Each file is analyzed independently (tables created earlier in the same file are
// distinguished from pre-existing tables when evaluating DD102).
func AnalyzeFiles(files []*migdir.File, opts Options) (*Report, error) {
	compiledRules := make([]compiledCustomRule, 0, len(opts.CustomRules))
	for _, r := range opts.CustomRules {
		code := strings.TrimSpace(r.Code)
		if code == "" {
			return nil, fmt.Errorf("lint: custom rule exige code não vazio")
		}
		if strings.TrimSpace(r.Match) == "" {
			return nil, fmt.Errorf("lint: custom rule %q exige match regex não vazio", code)
		}
		re, err := regexp.Compile(r.Match)
		if err != nil {
			return nil, fmt.Errorf("lint: custom rule %q regex inválido %q: %w", code, r.Match, err)
		}
		sev := strings.ToLower(strings.TrimSpace(r.Severity))
		if sev == "" {
			sev = "warning"
		}
		if sev != "error" && sev != "warning" {
			return nil, fmt.Errorf("lint: custom rule %q severity inválido %q", code, r.Severity)
		}
		r.Code = code
		r.Severity = sev
		if strings.TrimSpace(r.Message) == "" {
			r.Message = fmt.Sprintf("custom rule %s matched", code)
		}
		compiledRules = append(compiledRules, compiledCustomRule{rule: r, re: re})
	}

	rep := &Report{
		Passed: true,
		Files:  make([]FileReport, 0, len(files)),
	}

	for _, f := range files {
		fr := FileReport{Name: f.Name}

		posList, err := f.PosDirectives()
		if err != nil {
			return nil, fmt.Errorf("lint %s: %w", f.Name, err)
		}
		posByTarget := make(map[string]migdir.SourcePos, len(posList))
		posByNorm := make(map[string]migdir.SourcePos, len(posList))
		for _, p := range posList {
			lowTarget := strings.ToLower(p.Target)
			posByTarget[lowTarget] = p
			posByNorm[normTableName(lowTarget)] = p
		}

		fileNolint := parseFileLevelNolint(f.Bytes)

		stmts, err := migdir.SplitStatements(f, opts.Dialect)
		if err != nil {
			return nil, fmt.Errorf("lint %s: %w", f.Name, err)
		}

		// Track tables created in this same migration file (new empty tables don't trigger DD102).
		createdInFile := make(map[string]bool)
		dLow := strings.ToLower(strings.TrimSpace(opts.Dialect))
		isPostgres := dLow == "postgres" || dLow == "postgresql" || dLow == "pg"

		// Tokenize each statement once so SQLite rebuild detection and statement linting share tokens.
		stmtTokens := make([][]sqlToken, len(stmts))
		for idx, st := range stmts {
			stmtTokens[idx] = tokenizeSQL(st.Text)
		}

		// Pre-scan for SQLite 12-step table rebuilds in this file (SQLite-family only):
		// CREATE TABLE __new_<tbl> ...; INSERT INTO __new_<tbl> ... SELECT ... FROM <tbl>; DROP TABLE <tbl>; ALTER TABLE __new_<tbl> RENAME TO <tbl>;
		var rebuiltDropIdx map[int]map[string]bool
		if !isPostgres {
			rebuiltDropIdx = detectSQLiteRebuiltTablesTokens(stmtTokens)
		}
		pgState := &pgFileState{txModeNone: f.TxMode() == "none"}

		for idx, st := range stmts {
			stmtNolint := parseStmtNolint(st.Text)
			tokens := stmtTokens[idx]
			if len(tokens) == 0 {
				continue
			}

			// Record newly created tables in this file (normalized).
			if tbl := createdTableName(tokens); tbl != "" {
				createdInFile[normTableName(tbl)] = true
			}

			findings := analyzeStatement(tokens, createdInFile, rebuiltDropIdx[idx], opts)
			if isPostgres {
				findings = append(findings, analyzePostgresStatement(tokens, createdInFile, pgState, opts)...)
			}
			for _, cr := range compiledRules {
				if cr.rule.Dialect != "" && opts.Dialect != "" && !strings.EqualFold(cr.rule.Dialect, opts.Dialect) {
					continue
				}
				if cr.re.MatchString(st.Text) {
					findings = append(findings, Diagnostic{
						Code:     cr.rule.Code,
						Severity: cr.rule.Severity,
						Message:  cr.rule.Message,
					})
				}
			}
			for _, d := range findings {
				if isSuppressed(d.Code, fileNolint) || isSuppressed(d.Code, stmtNolint) {
					continue
				}
				if d.Code == "PG104" {
					pgState.lockTimeoutWarned = true
				}
				d.File = f.Name
				d.StmtIndex = st.Index
				d.SQL = strings.TrimSpace(st.Text)
				if d.Target != "" {
					if sp, ok := lookupSourcePos(posByTarget, posByNorm, d.Target); ok {
						spCopy := sp
						d.SourcePos = &spCopy
					}
				}
				if d.Severity == "error" {
					rep.ErrorCount++
					rep.Passed = false
				} else {
					rep.WarningCount++
				}
				fr.Diagnostics = append(fr.Diagnostics, d)
			}
		}

		rep.Files = append(rep.Files, fr)
	}

	return rep, nil
}

// nolintSet represents suppressed lint codes (all=true means suppress all codes).
type nolintSet struct {
	all   bool
	codes map[string]bool
}

func isSuppressed(code string, ns nolintSet) bool {
	if ns.all {
		return true
	}
	if len(ns.codes) == 0 {
		return false
	}
	upper := strings.ToUpper(code)
	if ns.codes[upper] {
		return true
	}
	// Support prefix suppression such as "-- atlas:nolint destructive" or "-- atlas:nolint DS"
	if strings.HasPrefix(upper, "DS") && (ns.codes["DS"] || ns.codes["DESTRUCTIVE"]) {
		return true
	}
	if strings.HasPrefix(upper, "DD") && (ns.codes["DD"] || ns.codes["DATA_DEPEND"]) {
		return true
	}
	if strings.HasPrefix(upper, "PG") && (ns.codes["PG"] || ns.codes["POSTGRES"]) {
		return true
	}
	return false
}

// parseFileLevelNolint reads `-- atlas:nolint [codes...]` directives appearing before
// the first SQL statement in the file (separated by a blank line or top-of-file header).
func parseFileLevelNolint(content []byte) nolintSet {
	var ns nolintSet
	var headerNolints []string
	sawBlankAfterNolint := false
	inBlockComment := false
	rem := content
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
		t := strings.TrimSpace(string(rawLine))
		if inBlockComment {
			if end := strings.Index(t, "*/"); end >= 0 {
				inBlockComment = false
				t = strings.TrimSpace(t[end+2:])
				if t == "" {
					continue
				}
			} else {
				continue
			}
		}
		if t == "" {
			if len(headerNolints) > 0 {
				sawBlankAfterNolint = true
			}
			continue
		}
		if strings.HasPrefix(t, "/*") {
			if end := strings.Index(t[2:], "*/"); end >= 0 {
				rem := strings.TrimSpace(t[2+end+2:])
				if rem == "" {
					continue
				}
				t = rem
			} else {
				inBlockComment = true
				continue
			}
		}
		if strings.HasPrefix(t, "--") {
			body := strings.TrimSpace(t[2:])
			if strings.HasPrefix(body, "atlas:nolint") {
				rest := strings.TrimPrefix(body, "atlas:nolint")
				if rest == "" || rest[0] == ' ' || rest[0] == '\t' {
					headerNolints = append(headerNolints, strings.TrimSpace(rest))
				}
			}
			continue
		}
		// Reached first executable SQL line.
		break
	}
	// File-level nolint applies when followed by a blank line before SQL (Atlas CE convention),
	// otherwise it is attached to the first statement and handled by parseStmtNolint.
	if sawBlankAfterNolint {
		for _, payload := range headerNolints {
			mergeNolint(&ns, payload)
		}
	}
	return ns
}

// parseStmtNolint extracts `-- atlas:nolint [codes...]` comments directly attached to a statement.
func parseStmtNolint(stmtSQL string) nolintSet {
	var ns nolintSet
	inBlock := false
	rem := stmtSQL
	for len(rem) > 0 {
		var raw string
		if nl := strings.IndexByte(rem, '\n'); nl >= 0 {
			raw = rem[:nl]
			rem = rem[nl+1:]
		} else {
			raw = rem
			rem = ""
		}
		raw = strings.TrimSuffix(raw, "\r")
		t := strings.TrimSpace(raw)
		if inBlock {
			if end := strings.Index(t, "*/"); end >= 0 {
				inBlock = false
				t = strings.TrimSpace(t[end+2:])
				if t == "" {
					continue
				}
			} else {
				continue
			}
		}
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "/*") {
			if end := strings.Index(t[2:], "*/"); end >= 0 {
				rem := strings.TrimSpace(t[2+end+2:])
				if rem == "" {
					continue
				}
				t = rem
			} else {
				inBlock = true
				continue
			}
		}
		if strings.HasPrefix(t, "--") {
			body := strings.TrimSpace(t[2:])
			if strings.HasPrefix(body, "atlas:nolint") {
				rest := strings.TrimPrefix(body, "atlas:nolint")
				if rest == "" || rest[0] == ' ' || rest[0] == '\t' {
					mergeNolint(&ns, strings.TrimSpace(rest))
				}
			}
			continue
		}
		// Stop scanning leading comments once SQL begins.
		break
	}
	return ns
}

func mergeNolint(ns *nolintSet, payload string) {
	fields := strings.Fields(payload)
	if len(fields) == 0 {
		ns.all = true
		return
	}
	if ns.codes == nil {
		ns.codes = make(map[string]bool)
	}
	for _, f := range fields {
		for _, part := range strings.Split(f, ",") {
			part = strings.ToUpper(strings.TrimSpace(part))
			if part != "" {
				ns.codes[part] = true
			}
		}
	}
}

type sqlToken struct {
	text  string
	upper string
	ident bool
}

// tokenizeSQL splits a SQL statement into normalized tokens while stripping
// `--` and `/* ... */` comments and keeping quoted identifiers/literals intact.
func tokenizeSQL(src string) []sqlToken {
	var tokens []sqlToken
	i := 0
	n := len(src)
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		// Line comment
		if c == '-' && i+1 < n && src[i+1] == '-' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		// Block comment (supports PostgreSQL nested /* /* ... */ */)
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
		// PostgreSQL E'...' escaped string literal
		if (c == 'E' || c == 'e') && i+1 < n && src[i+1] == '\'' {
			start := i
			i += 2
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			txt := src[start:i]
			tokens = append(tokens, sqlToken{text: txt})
			continue
		}
		// PostgreSQL dollar-quoted string literal ($$...$$ or $tag$...$tag$)
		if c == '$' {
			j := i + 1
			for j < n && (src[j] == '_' || (src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z') || (j > i+1 && src[j] >= '0' && src[j] <= '9')) {
				j++
			}
			if j < n && src[j] == '$' {
				tag := src[i : j+1]
				start := i
				i = j + 1
				if endIdx := strings.Index(src[i:], tag); endIdx >= 0 {
					i += endIdx + len(tag)
				} else {
					i = n
				}
				txt := src[start:i]
				tokens = append(tokens, sqlToken{text: txt})
				continue
			}
		}
		// Single-quoted string literal
		if c == '\'' {
			start := i
			i++
			for i < n {
				if src[i] == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			txt := src[start:i]
			tokens = append(tokens, sqlToken{text: txt})
			continue
		}
		// SQLite bracket-quoted identifier ([...])
		if c == '[' {
			i++
			start := i
			for i < n && src[i] != ']' {
				i++
			}
			txt := src[start:i]
			if i < n {
				i++
			}
			tokens = append(tokens, sqlToken{text: txt, upper: strings.ToUpper(txt), ident: true})
			continue
		}
		// Quoted identifier ("..." or `...`)
		if c == '"' || c == '`' {
			quote := c
			i++
			valStart := i
			for i < n && src[i] != quote {
				i++
			}
			var txt string
			if i >= n {
				txt = src[valStart:i]
			} else if i+1 >= n || src[i+1] != quote {
				txt = src[valStart:i]
				i++
			} else {
				var sb strings.Builder
				sb.WriteString(src[valStart:i])
				for i < n {
					if src[i] == quote {
						if i+1 < n && src[i+1] == quote {
							sb.WriteByte(quote)
							i += 2
							continue
						}
						i++
						break
					}
					sb.WriteByte(src[i])
					i++
				}
				txt = sb.String()
			}
			tokens = append(tokens, sqlToken{text: txt, upper: strings.ToUpper(txt), ident: true})
			continue
		}
		// Punctuation
		if isLintPunct(c) {
			txt := src[i : i+1]
			tokens = append(tokens, sqlToken{text: txt, upper: txt})
			i++
			continue
		}
		// Word / number
		start := i
		for i < n && !isLintWordStop(src[i]) {
			i++
		}
		if i == start {
			txt := string(src[i])
			tokens = append(tokens, sqlToken{text: txt, upper: strings.ToUpper(txt)})
			i++
			continue
		}
		txt := src[start:i]
		tokens = append(tokens, sqlToken{text: txt, upper: strings.ToUpper(txt), ident: true})
	}
	return tokens
}

func readQualifiedName(tokens []sqlToken, idx int) (string, int) {
	if idx >= len(tokens) {
		return "", idx
	}
	// Skip IF EXISTS / IF NOT EXISTS
	if idx+1 < len(tokens) && tokens[idx].upper == "IF" && tokens[idx+1].upper == "EXISTS" {
		idx += 2
	} else if idx+2 < len(tokens) && tokens[idx].upper == "IF" && tokens[idx+1].upper == "NOT" && tokens[idx+2].upper == "EXISTS" {
		idx += 3
	}
	if idx >= len(tokens) {
		return "", idx
	}
	name := tokens[idx].text
	idx++
	if idx+1 < len(tokens) && tokens[idx].text == "." {
		name = name + "." + tokens[idx+1].text
		idx += 2
	}
	return name, idx
}

func createdTableName(tokens []sqlToken) string {
	if len(tokens) < 3 || tokens[0].upper != "CREATE" {
		return ""
	}
	idx := 1
	if tokens[idx].upper == "TEMP" || tokens[idx].upper == "TEMPORARY" || tokens[idx].upper == "UNLOGGED" {
		idx++
	}
	if idx >= len(tokens) || tokens[idx].upper != "TABLE" {
		return ""
	}
	idx++
	// Do not treat CREATE TABLE IF NOT EXISTS as freshly created: the table may already exist in production.
	if idx+2 < len(tokens) && tokens[idx].upper == "IF" && tokens[idx+1].upper == "NOT" && tokens[idx+2].upper == "EXISTS" {
		return ""
	}
	name, _ := readQualifiedName(tokens, idx)
	return name
}

func dsSeverity(opts Options) string {
	if opts.DestructiveError {
		return "error"
	}
	return "warning"
}

func ddSeverity(opts Options) string {
	if opts.DataDependError {
		return "error"
	}
	return "warning"
}

func analyzeStatement(tokens []sqlToken, createdInFile, rebuiltTables map[string]bool, opts Options) []Diagnostic {
	if len(tokens) < 2 {
		return nil
	}
	var diags []Diagnostic

	switch tokens[0].upper {
	case "DROP":
		idx := 1
		// Skip MATERIALIZED for DROP MATERIALIZED VIEW
		if idx < len(tokens) && tokens[idx].upper == "MATERIALIZED" {
			idx++
		}
		if idx >= len(tokens) {
			return nil
		}
		switch tokens[idx].upper {
		case "SCHEMA", "DATABASE":
			target, _ := readQualifiedName(tokens, idx+1)
			diags = append(diags, Diagnostic{
				Code:     "DS101",
				Severity: dsSeverity(opts),
				Target:   target,
				Message:  fmt.Sprintf("Dropping schema %q is destructive and will remove all objects inside it", target),
			})
		case "TABLE":
			for _, target := range readTargetList(tokens, idx+1) {
				if rebuiltTables[normTableName(target)] {
					continue
				}
				diags = append(diags, Diagnostic{
					Code:     "DS102",
					Severity: dsSeverity(opts),
					Target:   target,
					Message:  fmt.Sprintf("Dropping table %q is destructive and will delete all its data", target),
				})
			}
		case "VIEW":
			for _, target := range readTargetList(tokens, idx+1) {
				diags = append(diags, Diagnostic{
					Code:     "DS104",
					Severity: dsSeverity(opts),
					Target:   target,
					Message:  fmt.Sprintf("Dropping view %q may break queries depending on it", target),
				})
			}
		case "TRIGGER":
			target, _ := readQualifiedName(tokens, idx+1)
			diags = append(diags, Diagnostic{
				Code:     "DS104",
				Severity: dsSeverity(opts),
				Target:   target,
				Message:  fmt.Sprintf("Dropping trigger %q removes automated database behavior", target),
			})
		}

	case "TRUNCATE":
		idx := 1
		if idx < len(tokens) && tokens[idx].upper == "TABLE" {
			idx++
		}
		if idx < len(tokens) && tokens[idx].upper == "ONLY" {
			idx++
		}
		for _, target := range readTargetList(tokens, idx) {
			diags = append(diags, Diagnostic{
				Code:     "DS102",
				Severity: dsSeverity(opts),
				Target:   target,
				Message:  fmt.Sprintf("Truncating table %q is destructive and will delete all its data", target),
			})
		}

	case "CREATE":
		// DD102: CREATE UNIQUE INDEX [CONCURRENTLY] ... ON <table> ...
		if len(tokens) >= 4 && tokens[1].upper == "UNIQUE" && tokens[2].upper == "INDEX" {
			for i := 3; i < len(tokens)-1; i++ {
				if tokens[i].upper == "ON" {
					tbl, _ := readQualifiedName(tokens, i+1)
					if tbl != "" && !createdInFile[normTableName(tbl)] {
						diags = append(diags, Diagnostic{
							Code:     "DD102",
							Severity: ddSeverity(opts),
							Target:   tbl,
							Message:  fmt.Sprintf("Adding UNIQUE index on existing table %q will fail if duplicate values exist", tbl),
						})
					}
					break
				}
			}
		}

	case "ALTER":
		if len(tokens) < 4 || tokens[1].upper != "TABLE" {
			return nil
		}
		tbl, nextIdx := readAlterTableTarget(tokens, 2)
		if tbl == "" || nextIdx >= len(tokens) {
			return nil
		}
		// Split comma-separated ALTER TABLE actions at top-level parentheses depth 0.
		actions := splitTopLevelCommas(tokens[nextIdx:])
		for _, act := range actions {
			if len(act) == 0 {
				continue
			}
			diags = append(diags, analyzeAlterAction(tbl, act, createdInFile, opts)...)
		}
	}

	return diags
}

func splitTopLevelCommas(tokens []sqlToken) [][]sqlToken {
	var parts [][]sqlToken
	depth := 0
	start := 0
	for i, tk := range tokens {
		switch tk.text {
		case "(":
			depth++
		case ")":
			if depth > 0 {
				depth--
			}
		case ",":
			if depth == 0 {
				parts = append(parts, tokens[start:i])
				start = i + 1
			}
		case ";":
			if depth == 0 {
				parts = append(parts, tokens[start:i])
				return parts
			}
		}
	}
	if start < len(tokens) {
		parts = append(parts, tokens[start:])
	}
	return parts
}

func analyzeAlterAction(tbl string, act []sqlToken, createdInFile map[string]bool, opts Options) []Diagnostic {
	var diags []Diagnostic
	if len(act) < 2 {
		return nil
	}

	switch act[0].upper {
	case "DROP":
		// DS103: DROP [COLUMN] [IF EXISTS] <col> (exclude DROP CONSTRAINT / DROP INDEX)
		idx := 1
		if act[idx].upper == "CONSTRAINT" || act[idx].upper == "INDEX" || act[idx].upper == "PRIMARY" || act[idx].upper == "FOREIGN" || act[idx].upper == "CHECK" {
			return nil
		}
		if act[idx].upper == "COLUMN" {
			idx++
		}
		col, _ := readQualifiedName(act, idx)
		if col != "" {
			diags = append(diags, Diagnostic{
				Code:     "DS103",
				Severity: dsSeverity(opts),
				Target:   tbl + "." + col,
				Message:  fmt.Sprintf("Dropping column %q from table %q is destructive and will delete all values in that column", col, tbl),
			})
		}

	case "ADD":
		// DD102: ADD [CONSTRAINT <name>] UNIQUE (...) or ADD [COLUMN] <col> <type> UNIQUE
		if containsKeywordTopLevel(act, "UNIQUE") {
			if !createdInFile[normTableName(tbl)] {
				diags = append(diags, Diagnostic{
					Code:     "DD102",
					Severity: ddSeverity(opts),
					Target:   tbl,
					Message:  fmt.Sprintf("Adding UNIQUE constraint on existing table %q will fail if duplicate values exist", tbl),
				})
			}
		}
		// DD101: ADD [COLUMN] <col> <type> ... NOT NULL without DEFAULT
		if act[1].upper != "CONSTRAINT" && act[1].upper != "PRIMARY" && act[1].upper != "FOREIGN" && act[1].upper != "CHECK" && act[1].upper != "UNIQUE" {
			idx := 1
			if act[idx].upper == "COLUMN" {
				idx++
			}
			col, _ := readQualifiedName(act, idx)
			if !createdInFile[normTableName(tbl)] && hasNotNull(act) && !hasNonNullDefaultTopLevel(act) && !containsKeywordTopLevel(act, "GENERATED") {
				diags = append(diags, Diagnostic{
					Code:     "DD101",
					Severity: ddSeverity(opts),
					Target:   tbl + "." + col,
					Message:  fmt.Sprintf("Adding non-nullable column %q to table %q without a DEFAULT value will fail if the table is not empty", col, tbl),
				})
			}
		}

	case "ALTER":
		// DD103: ALTER [COLUMN] <col> [SET DATA] TYPE <new_type>
		idx := 1
		if idx < len(act) && act[idx].upper == "COLUMN" {
			idx++
		}
		if idx >= len(act) {
			return nil
		}
		col := act[idx].text
		for i := idx + 1; i < len(act); i++ {
			if act[i].upper == "TYPE" && i+1 < len(act) {
				newType := collectTypeSpec(act[i+1:])
				diags = append(diags, Diagnostic{
					Code:     "DD103",
					Severity: ddSeverity(opts),
					Target:   tbl + "." + col,
					Message:  fmt.Sprintf("Altering column %q on table %q to type %q may cause data truncation or conversion errors", col, tbl, newType),
				})
				break
			}
		}
	}

	return diags
}

func hasNotNull(tokens []sqlToken) bool {
	depth := 0
	for i := 0; i < len(tokens)-1; i++ {
		if tokens[i].text == "(" {
			depth++
			continue
		}
		if tokens[i].text == ")" && depth > 0 {
			depth--
			continue
		}
		if depth == 0 && tokens[i].upper == "NOT" && tokens[i+1].upper == "NULL" {
			return true
		}
	}
	return false
}

func hasNonNullDefaultTopLevel(tokens []sqlToken) bool {
	depth := 0
	for i, t := range tokens {
		switch t.text {
		case "(":
			depth++
		case ")":
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 && t.upper == "DEFAULT" {
				j := i + 1
				// Unwrap arbitrarily nested outer parens: DEFAULT ((NULL))
				openCount := 0
				for j < len(tokens) && tokens[j].text == "(" {
					openCount++
					j++
				}
				if j < len(tokens) {
					cur := tokens[j].upper
					if cur == "NULL" || strings.HasPrefix(cur, "NULL::") {
						return false
					}
					if cur == "CAST" && j+2 < len(tokens) && tokens[j+1].text == "(" {
						inner := tokens[j+2].upper
						if inner == "NULL" || strings.HasPrefix(inner, "NULL::") {
							return false
						}
					}
				}
				return true
			}
		}
	}
	return false
}

func containsKeywordTopLevel(tokens []sqlToken, kw string) bool {
	depth := 0
	for _, tk := range tokens {
		if tk.text == "(" {
			depth++
			continue
		}
		if tk.text == ")" && depth > 0 {
			depth--
			continue
		}
		if depth == 0 && tk.upper == kw {
			return true
		}
	}
	return false
}

func collectTypeSpec(tokens []sqlToken) string {
	var parts []string
	depth := 0
	for _, tk := range tokens {
		if depth == 0 && (tk.upper == "USING" || tk.upper == "COLLATE" || tk.upper == "NOT" || tk.upper == "NULL" || tk.upper == "DEFAULT" || tk.text == ";") {
			break
		}
		if tk.text == "(" {
			depth++
		} else if tk.text == ")" && depth > 0 {
			depth--
		}
		parts = append(parts, tk.text)
	}
	return strings.Join(parts, " ")
}

func normTableName(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(low, "public.") {
		return strings.TrimPrefix(low, "public.")
	}
	if strings.HasPrefix(low, "main.") {
		return strings.TrimPrefix(low, "main.")
	}
	return low
}

func readTargetList(tokens []sqlToken, idx int) []string {
	// Skip leading IF EXISTS once before comma-separated target list
	if idx+1 < len(tokens) && tokens[idx].upper == "IF" && tokens[idx+1].upper == "EXISTS" {
		idx += 2
	}
	var targets []string
	for _, seg := range splitTopLevelCommas(tokens[idx:]) {
		if len(seg) == 0 {
			continue
		}
		name, _ := readQualifiedName(seg, 0)
		if name != "" && !strings.EqualFold(name, "CASCADE") && !strings.EqualFold(name, "RESTRICT") {
			targets = append(targets, name)
		}
	}
	return targets
}

func lookupSourcePos(posByTarget, posByNorm map[string]migdir.SourcePos, target string) (migdir.SourcePos, bool) {
	low := strings.ToLower(strings.TrimSpace(target))
	if sp, ok := posByTarget[low]; ok {
		return sp, true
	}
	// Strip schema prefix (e.g. "public.users" -> "users") or match qualified target against bare key
	if dot := strings.LastIndexByte(low, '.'); dot != -1 {
		bare := low[dot+1:]
		if sp, ok := posByTarget[bare]; ok {
			return sp, true
		}
		// For table.column targets (DS103/DD101/DD103), fall back to table position
		tblPart := low[:dot]
		if sp, ok := posByTarget[tblPart]; ok && (sp.Kind == "" || sp.Kind == "table") {
			return sp, true
		}
		if sp, ok := posByTarget[normTableName(tblPart)]; ok && (sp.Kind == "" || sp.Kind == "table") {
			return sp, true
		}
		if sp, ok := posByNorm[normTableName(tblPart)]; ok && (sp.Kind == "" || sp.Kind == "table") {
			return sp, true
		}
	}
	if sp, ok := posByNorm[normTableName(low)]; ok {
		return sp, true
	}
	return migdir.SourcePos{}, false
}

func isLintPunct(c byte) bool {
	switch c {
	case '(', ')', ',', ';', '.':
		return true
	}
	return false
}

func isLintWordStop(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '(', ')', ',', ';', '.', '"', '\'', '`', '-', '/', '[', ']':
		return true
	}
	return false
}

func detectSQLiteRebuiltTables(stmts []migdir.Stmt) map[string]bool {
	stmtTokens := make([][]sqlToken, len(stmts))
	for i, st := range stmts {
		stmtTokens[i] = tokenizeSQL(st.Text)
	}
	byIdx := detectSQLiteRebuiltTablesTokens(stmtTokens)
	out := make(map[string]bool, len(byIdx))
	for _, tbls := range byIdx {
		for tbl := range tbls {
			out[tbl] = true
		}
	}
	return out
}

func detectSQLiteRebuiltTablesTokens(stmtTokens [][]sqlToken) map[int]map[string]bool {
	// Strict 4-stage state machine per table:
	// 1: CREATE TABLE __new_<tbl>
	// 2: INSERT INTO __new_<tbl> ... SELECT ... FROM <tbl>
	// 3: DROP TABLE <tbl>
	// 4: ALTER TABLE __new_<tbl> RENAME TO <tbl>
	// Returns map[dropStmtIndex]map[normTableName]true so only the exact rebuild DROP is suppressed.
	stage := make(map[string]int)
	pendingDropIdx := make(map[string]int)
	rebuiltByIdx := make(map[int]map[string]bool)
	for stmtIdx, tokens := range stmtTokens {
		if len(tokens) == 0 {
			continue
		}
		if tbl := createdTableName(tokens); tbl != "" {
			bare := normTableName(tbl)
			if strings.HasPrefix(bare, "__new_") {
				orig := strings.TrimPrefix(bare, "__new_")
				if stage[orig] == 0 {
					stage[orig] = 1
				}
			}
			continue
		}
		// Stage 2: INSERT INTO __new_<tbl> ... SELECT ... FROM <tbl>
		if len(tokens) >= 6 && tokens[0].upper == "INSERT" && tokens[1].upper == "INTO" {
			dstTbl, nextIdx := readQualifiedName(tokens, 2)
			bareDst := normTableName(dstTbl)
			if strings.HasPrefix(bareDst, "__new_") {
				orig := strings.TrimPrefix(bareDst, "__new_")
				if stage[orig] == 1 {
					sawSelect := false
					for j := nextIdx; j < len(tokens); j++ {
						if tokens[j].upper == "SELECT" {
							sawSelect = true
						} else if sawSelect && tokens[j].upper == "FROM" && j+1 < len(tokens) {
							srcTbl, _ := readQualifiedName(tokens, j+1)
							if normTableName(srcTbl) == orig {
								stage[orig] = 2
								break
							}
						}
					}
				}
			}
			continue
		}
		// Stage 3: DROP TABLE [IF EXISTS] <tbl>
		if len(tokens) >= 3 && tokens[0].upper == "DROP" && tokens[1].upper == "TABLE" {
			for _, target := range readTargetList(tokens, 2) {
				orig := normTableName(target)
				if stage[orig] == 2 {
					stage[orig] = 3
					pendingDropIdx[orig] = stmtIdx
				}
			}
			continue
		}
		// Stage 4: ALTER TABLE __new_<tbl> RENAME TO <tbl>
		if len(tokens) >= 6 && tokens[0].upper == "ALTER" && tokens[1].upper == "TABLE" {
			srcTbl, nextIdx := readQualifiedName(tokens, 2)
			if nextIdx+2 < len(tokens) && tokens[nextIdx].upper == "RENAME" && tokens[nextIdx+1].upper == "TO" {
				dstTbl, _ := readQualifiedName(tokens, nextIdx+2)
				bareSrc := normTableName(srcTbl)
				bareDst := normTableName(dstTbl)
				if bareSrc == "__new_"+bareDst && stage[bareDst] == 3 {
					dIdx := pendingDropIdx[bareDst]
					if rebuiltByIdx[dIdx] == nil {
						rebuiltByIdx[dIdx] = make(map[string]bool)
					}
					rebuiltByIdx[dIdx][bareDst] = true
					// Reset stage so a second rebuild in the same file can also be tracked cleanly.
					stage[bareDst] = 0
				}
			}
		}
	}
	return rebuiltByIdx
}
