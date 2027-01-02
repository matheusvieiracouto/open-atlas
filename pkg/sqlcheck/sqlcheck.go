// Package sqlcheck validates SQL type names and scalar expressions rendered into DDL
// so untrusted Column.Type, Column.Default, Check.Expr, or Generated.Expr cannot inject
// statements, extra columns, or constraints (G1.3 Item 4).
package sqlcheck

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrUnsafeSQLFragment is returned when a type or expression fails strict validation.
var ErrUnsafeSQLFragment = errors.New("stratum: unsafe SQL fragment rejected")

var sqliteAllowedTypes = map[string]bool{
	"INTEGER":           true,
	"INT":               true,
	"TINYINT":           true,
	"SMALLINT":          true,
	"MEDIUMINT":         true,
	"BIGINT":            true,
	"UNSIGNED BIG INT":  true,
	"INT2":              true,
	"INT8":              true,
	"TEXT":              true,
	"CHARACTER":         true,
	"CHAR":              true,
	"VARCHAR":           true,
	"VARYING CHARACTER": true,
	"NCHAR":             true,
	"NATIVE CHARACTER":  true,
	"NVARCHAR":          true,
	"CLOB":              true,
	"REAL":              true,
	"DOUBLE":            true,
	"DOUBLE PRECISION":  true,
	"FLOAT":             true,
	"NUMERIC":           true,
	"DECIMAL":           true,
	"BOOLEAN":           true,
	"BOOL":              true,
	"DATE":              true,
	"DATETIME":          true,
	"TIMESTAMP":         true,
	"BLOB":              true,
	"ANY":               true,
	"JSON":              true,
	"JSONB":             true,
	"UUID":              true,
	"TIME":              true,
	"UNSIGNED INT":      true,
	"UNSIGNED INTEGER":  true,
}

var postgresAllowedTypes = map[string]bool{
	"SMALLINT":                    true,
	"INT2":                        true,
	"INTEGER":                     true,
	"INT":                         true,
	"INT4":                        true,
	"BIGINT":                      true,
	"INT8":                        true,
	"DECIMAL":                     true,
	"NUMERIC":                     true,
	"REAL":                        true,
	"FLOAT4":                      true,
	"DOUBLE PRECISION":            true,
	"FLOAT8":                      true,
	"SMALLSERIAL":                 true,
	"SERIAL2":                     true,
	"SERIAL":                      true,
	"SERIAL4":                     true,
	"BIGSERIAL":                   true,
	"SERIAL8":                     true,
	"MONEY":                       true,
	"CHARACTER VARYING":           true,
	"VARCHAR":                     true,
	"CHARACTER":                   true,
	"CHAR":                        true,
	"BPCHAR":                      true,
	"TEXT":                        true,
	"BYTEA":                       true,
	"TIMESTAMP":                   true,
	"TIMESTAMP WITHOUT TIME ZONE": true,
	"TIMESTAMP WITH TIME ZONE":    true,
	"TIMESTAMPTZ":                 true,
	"DATE":                        true,
	"TIME":                        true,
	"TIME WITHOUT TIME ZONE":      true,
	"TIME WITH TIME ZONE":         true,
	"TIMETZ":                      true,
	"INTERVAL":                    true,
	"BOOLEAN":                     true,
	"BOOL":                        true,
	"UUID":                        true,
	"JSON":                        true,
	"JSONB":                       true,
	"XML":                         true,
	"INET":                        true,
	"CIDR":                        true,
	"MACADDR":                     true,
	"MACADDR8":                    true,
	"BIT":                         true,
	"BIT VARYING":                 true,
	"VARBIT":                      true,
	"TSVECTOR":                    true,
	"TSQUERY":                     true,
	"OID":                         true,
	"REGCLASS":                    true,
	"INT4RANGE":                   true,
	"INT8RANGE":                   true,
	"NUMRANGE":                    true,
	"TSRANGE":                     true,
	"TSTZRANGE":                   true,
	"DATERANGE":                   true,
	"INT4MULTIRANGE":              true,
	"INT8MULTIRANGE":              true,
	"NUMMULTIRANGE":               true,
	"TSMULTIRANGE":                true,
	"TSTZMULTIRANGE":              true,
	"DATEMULTIRANGE":              true,
	"POINT":                       true,
	"LINE":                        true,
	"LSEG":                        true,
	"BOX":                         true,
	"PATH":                        true,
	"POLYGON":                     true,
	"CIRCLE":                      true,
}

var allowedNiladicFuncs = map[string]bool{
	"CURRENT_TIMESTAMP":       true,
	"CURRENT_DATE":            true,
	"CURRENT_TIME":            true,
	"LOCALTIME":               true,
	"LOCALTIMESTAMP":          true,
	"CURRENT_USER":            true,
	"SESSION_USER":            true,
	"USER":                    true,
	"NOW()":                   true,
	"GEN_RANDOM_UUID()":       true,
	"UUID_GENERATE_V4()":      true,
	"CLOCK_TIMESTAMP()":       true,
	"STATEMENT_TIMESTAMP()":   true,
	"TRANSACTION_TIMESTAMP()": true,
	"RANDOM()":                true,
}

// DDL/DML/constraint keywords never allowed inside a scalar DEFAULT or GENERATED expression.
var forbiddenExprKeywords = map[string]bool{
	"CREATE":     true,
	"DROP":       true,
	"ALTER":      true,
	"INSERT":     true,
	"UPDATE":     true,
	"DELETE":     true,
	"TRUNCATE":   true,
	"GRANT":      true,
	"REVOKE":     true,
	"ATTACH":     true,
	"DETACH":     true,
	"PRAGMA":     true,
	"COPY":       true,
	"EXECUTE":    true,
	"CALL":       true,
	"DO":         true,
	"REFERENCES": true,
	"CHECK":      true,
	"PRIMARY":    true,
	"FOREIGN":    true,
	"UNIQUE":     true,
	"CONSTRAINT": true,
	"COLLATE":    true,
	"CONFLICT":   true,
	"DEFAULT":    true,
	"GENERATED":  true,
	"SELECT":     true,
	"UNION":      true,
}

var (
	reTypeParams    = regexp.MustCompile(`\(\s*[0-9]+(\s*,\s*[0-9]+)?\s*\)`)
	reArraySuffix   = regexp.MustCompile(`(\s*\[\s*\])+$`)
	reQualifiedType = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\.[A-Za-z_][A-Za-z0-9_]*$`)
	reNumericLit    = regexp.MustCompile(`^[+-]?(0[xX][0-9a-fA-F]+|([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?)$`)
	reHexBlobLit    = regexp.MustCompile(`^[xX]'[0-9a-fA-F]*'$`)
	reDollarTag     = regexp.MustCompile(`\$[A-Za-z0-9_]*\$`)
)

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// ValidateType validates a column type against the union of supported SQLite and PostgreSQL types
// (or a qualified PostgreSQL type name schema.type).
func ValidateType(raw string) error {
	return ValidateTypeForDialect("", raw)
}

// ValidateTypeForDialect validates raw against the dialect's strict type allowlist
// (with optional numeric precision/scale parameters and, for PostgreSQL, array brackets or
// schema-qualified type names). Rejects DDL/constraint clauses such as
// "TEXT REFERENCES users ON DELETE CASCADE" or "INTEGER PRIMARY KEY".
func ValidateTypeForDialect(dialect, raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		if isSQLiteDialect(dialect) {
			return nil // SQLite allows untyped columns (Parte B1)
		}
		return fmt.Errorf("%w: empty column type", ErrUnsafeSQLFragment)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: control character in column type %q", ErrUnsafeSQLFragment, s)
		}
	}
	if strings.ContainsAny(s, ";\"'`\\$") || strings.Contains(s, "--") || strings.Contains(s, "/*") || strings.Contains(s, "*/") {
		return fmt.Errorf("%w: forbidden character or comment in column type %q", ErrUnsafeSQLFragment, s)
	}

	d := strings.ToLower(strings.TrimSpace(dialect))
	base := s

	// Optional PostgreSQL array brackets [] (e.g. text[], integer[][])
	if d == "" || d == "postgres" || d == "postgresql" || d == "pg" {
		base = strings.TrimSpace(reArraySuffix.ReplaceAllString(base, ""))
	} else if strings.Contains(base, "[") || strings.Contains(base, "]") {
		return fmt.Errorf("%w: array brackets not allowed for dialect %q in type %q", ErrUnsafeSQLFragment, dialect, s)
	}

	// Optional precision/scale parameters: e.g. varchar(255), numeric(10, 2), timestamp(6) with time zone
	// Allow at most one (...) parameter group of digits/comma.
	hasParams := false
	if strings.ContainsAny(base, "()") {
		hasParams = true
		locs := reTypeParams.FindAllStringIndex(base, -1)
		if len(locs) != 1 {
			return fmt.Errorf("%w: invalid type parameters in %q", ErrUnsafeSQLFragment, s)
		}
		base = strings.TrimSpace(base[:locs[0][0]] + " " + base[locs[0][1]:])
		if strings.ContainsAny(base, "()") {
			return fmt.Errorf("%w: stray parentheses in type %q", ErrUnsafeSQLFragment, s)
		}
	}

	norm := strings.ToUpper(collapseSpaces(base))
	switch d {
	case "sqlite", "sqlite3":
		if sqliteAllowedTypes[norm] {
			return nil
		}
		return fmt.Errorf("%w: type %q is not in SQLite allowlist", ErrUnsafeSQLFragment, s)
	case "postgres", "postgresql", "pg":
		if postgresAllowedTypes[norm] {
			return nil
		}
		if !hasParams && reQualifiedType.MatchString(base) {
			return nil
		}
		return fmt.Errorf("%w: type %q is not in PostgreSQL allowlist", ErrUnsafeSQLFragment, s)
	default:
		if sqliteAllowedTypes[norm] || postgresAllowedTypes[norm] || (!hasParams && reQualifiedType.MatchString(base)) {
			return nil
		}
		return fmt.Errorf("%w: type %q is not in allowlist", ErrUnsafeSQLFragment, s)
	}
}

// ValidateDefault validates a DEFAULT clause expression and returns its safe rendered form.
// Allowed forms:
//  1. Literal: numeric, single-quoted string '...' (optionally with PG ::type cast), TRUE, FALSE, NULL, X'...'
//  2. Allowlisted 0-argument function / niladic SQL keyword (e.g. CURRENT_TIMESTAMP, now(), gen_random_uuid())
//  3. Parenthesized scalar expression (...) with balanced parens, no top-level comma, and no DDL/constraint keywords.
//
// Rejects E'...', U&'...', $$, semicolons, comments, backslashes, top-level commas, and trailing clauses
// (e.g. "0, extra TEXT", "0 CHECK (a=0)", "E'\\' || '; DROP TABLE t; --'").
func ValidateDefault(dialect, expr string) (string, error) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return "", fmt.Errorf("%w: empty DEFAULT expression", ErrUnsafeSQLFragment)
	}
	var stackBuf [32]Token
	toks, err := scanBasicSafetyInto("DEFAULT", s, stackBuf[:0])
	if err != nil {
		return "", err
	}

	c0 := s[0]
	// 1. Numeric literal
	if (c0 >= '0' && c0 <= '9') || c0 == '+' || c0 == '-' || c0 == '.' {
		if reNumericLit.MatchString(s) {
			return s, nil
		}
	}
	// 2. Boolean / NULL literal
	if len(s) == 4 || len(s) == 5 {
		if strings.EqualFold(s, "TRUE") || strings.EqualFold(s, "FALSE") || strings.EqualFold(s, "NULL") {
			return s, nil
		}
	}
	// 3. SQLite hex blob literal X'...'
	if (c0 == 'X' || c0 == 'x') && len(s) >= 3 && s[1] == '\'' {
		if reHexBlobLit.MatchString(s) {
			return s, nil
		}
	}
	// 4. Allowlisted 0-argument function / niladic keyword (dialect-aware)
	if isIdentStart(c0) {
		var normFunc string
		if !strings.ContainsAny(s, " \t\n\r") {
			var upBuf [32]byte
			if len(s) <= len(upBuf) {
				for i := 0; i < len(s); i++ {
					ch := s[i]
					if ch >= 'a' && ch <= 'z' {
						ch -= 'a' - 'A'
					}
					upBuf[i] = ch
				}
				if isSQLiteDialect(dialect) {
					u := string(upBuf[:len(s)])
					if u == "CURRENT_TIMESTAMP" || u == "CURRENT_DATE" || u == "CURRENT_TIME" {
						return s, nil
					}
				} else if allowedNiladicFuncs[string(upBuf[:len(s)])] {
					return s, nil
				}
				goto afterNiladic
			}
		}
		normFunc = strings.ToUpper(strings.ReplaceAll(collapseSpaces(s), " ()", "()"))
		if isSQLiteDialect(dialect) {
			if normFunc == "CURRENT_TIMESTAMP" || normFunc == "CURRENT_DATE" || normFunc == "CURRENT_TIME" {
				return s, nil
			}
		} else if allowedNiladicFuncs[normFunc] {
			return s, nil
		}
	}
afterNiladic:
	// 5. Single-quoted string literal (optionally followed by PG ::type cast)
	if s[0] == '\'' {
		endIdx, ok := matchSingleQuotedToks(toks)
		if !ok {
			return "", fmt.Errorf("%w: unclosed string literal in DEFAULT %q", ErrUnsafeSQLFragment, s)
		}
		rest := strings.TrimSpace(s[endIdx:])
		if rest == "" {
			return s, nil
		}
		if strings.HasPrefix(rest, "::") {
			if isSQLiteDialect(dialect) {
				return "", fmt.Errorf("%w: PostgreSQL ::type cast not allowed in SQLite DEFAULT %q", ErrUnsafeSQLFragment, s)
			}
			castType := strings.TrimSpace(rest[2:])
			if err := ValidateTypeForDialect("postgres", castType); err != nil {
				return "", fmt.Errorf("%w: invalid type cast in DEFAULT %q: %v", ErrUnsafeSQLFragment, s, err)
			}
			return s, nil
		}
		return "", fmt.Errorf("%w: trailing tokens after string literal in DEFAULT %q", ErrUnsafeSQLFragment, s)
	}

	// 5b. SQLite double-quoted string literal in DEFAULT (e.g. DEFAULT "texto")
	if isSQLiteDialect(dialect) && s[0] == '"' {
		if len(toks) == 1 && toks[0].Kind == TokIdent && toks[0].Start == 0 && toks[0].End == len(s) {
			return s, nil
		}
	}

	// 6. Parenthesized expression: must start with '(' and its matching ')' must be the very last byte
	//    (optionally followed by PG ::type cast).
	if s[0] == '(' {
		closeIdx, closeTokIdx, ok := matchBalancedParenToks(toks)
		if !ok {
			return "", fmt.Errorf("%w: unbalanced parentheses in DEFAULT %q", ErrUnsafeSQLFragment, s)
		}
		rest := strings.TrimSpace(s[closeIdx+1:])
		if rest != "" {
			if strings.HasPrefix(rest, "::") {
				if isSQLiteDialect(dialect) {
					return "", fmt.Errorf("%w: PostgreSQL ::type cast not allowed in SQLite DEFAULT %q", ErrUnsafeSQLFragment, s)
				}
				castType := strings.TrimSpace(rest[2:])
				if err := ValidateTypeForDialect("postgres", castType); err != nil {
					return "", fmt.Errorf("%w: invalid type cast in DEFAULT %q: %v", ErrUnsafeSQLFragment, s, err)
				}
			} else {
				return "", fmt.Errorf("%w: trailing tokens after parenthesized DEFAULT %q", ErrUnsafeSQLFragment, s)
			}
		}
		inner := s[1:closeIdx]
		if err := checkForbiddenKeywordsToks("DEFAULT", inner, toks[1:closeTokIdx]); err != nil {
			return "", err
		}
		return s, nil
	}

	return "", fmt.Errorf("%w: DEFAULT %q must be a literal, allowlisted 0-arg function, or parenthesized expression", ErrUnsafeSQLFragment, s)
}

// ValidateExpr validates a scalar SQL expression (DEFAULT, GENERATED, CHECK).
func ValidateExpr(kind, expr string) error {
	if strings.EqualFold(strings.TrimSpace(kind), "DEFAULT") {
		_, err := ValidateDefault("", expr)
		return err
	}
	s := strings.TrimSpace(expr)
	if s == "" {
		return fmt.Errorf("%w: empty %s expression", ErrUnsafeSQLFragment, kind)
	}
	var stackBuf [32]Token
	toks, err := scanBasicSafetyInto(kind, s, stackBuf[:0])
	if err != nil {
		return err
	}
	return checkForbiddenKeywordsToks(kind, s, toks)
}

// scanBasicSafety uses the single canonical tokenizer (TokenizeAll) to reject control chars,
// comments, semicolons, backslashes, dollar-quoting ($$/$tag$), escape/unicode strings (E'...', U&'...'),
// unbalanced quotes/parens, and top-level commas — including SQLite [...] and `...` identifiers (Parte A7).
func scanBasicSafety(kind, s string) ([]Token, error) {
	return scanBasicSafetyInto(kind, s, nil)
}

func scanBasicSafetyInto(kind, s string, buf []Token) ([]Token, error) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			return nil, fmt.Errorf("%w: control character forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
		}
		if c == 0x7f {
			return nil, fmt.Errorf("%w: control character forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
		}
	}
	toks, err := tokenizeInto("", s, true, buf)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid SQL tokens in %s expression %q: %v", ErrUnsafeSQLFragment, kind, s, err)
	}
	// Newlines/CR outside quoted strings are allowed in multiline CHECK/GENERATED/WHERE/INDEX_PART expressions,
	// but forbidden in DEFAULT and other single-line contexts.
	allowOuterNewline := false
	switch kind {
	case "CHECK", "GENERATED", "WHERE", "INDEX_PART":
		allowOuterNewline = true
	case "DEFAULT":
	default:
		switch strings.ToUpper(strings.TrimSpace(kind)) {
		case "CHECK", "GENERATED", "WHERE", "INDEX_PART":
			allowOuterNewline = true
		}
	}
	if !allowOuterNewline {
		prevEnd := 0
		for _, tk := range toks {
			if strings.ContainsAny(s[prevEnd:tk.Start], "\n\r") {
				return nil, fmt.Errorf("%w: newline forbidden outside string literal in %s expression %q", ErrUnsafeSQLFragment, kind, s)
			}
			if tk.Kind != TokString && strings.ContainsAny(s[tk.Start:tk.End], "\n\r") {
				return nil, fmt.Errorf("%w: newline forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
			}
			prevEnd = tk.End
		}
		if strings.ContainsAny(s[prevEnd:], "\n\r") {
			return nil, fmt.Errorf("%w: newline forbidden outside string literal in %s expression %q", ErrUnsafeSQLFragment, kind, s)
		}
	}
	depth := 0
	for _, tk := range toks {
		switch tk.Kind {
		case TokComment:
			return nil, fmt.Errorf("%w: comment forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
		case TokString:
			if tk.IsEscapeStr {
				return nil, fmt.Errorf("%w: escape string literal E'...' forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
			}
			if tk.IsUnicodeStr {
				return nil, fmt.Errorf("%w: unicode string literal U&'...' forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
			}
			if tk.IsDollarStr {
				return nil, fmt.Errorf("%w: dollar-quoted string forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
			}
		case TokPunct:
			switch tk.Val {
			case "(":
				depth++
			case ")":
				depth--
				if depth < 0 {
					return nil, fmt.Errorf("%w: unbalanced ')' in %s expression %q", ErrUnsafeSQLFragment, kind, s)
				}
			case ",":
				if depth == 0 {
					return nil, fmt.Errorf("%w: top-level comma forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
				}
			case ";":
				return nil, fmt.Errorf("%w: semicolon forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
			case "\\":
				return nil, fmt.Errorf("%w: backslash forbidden in %s expression %q", ErrUnsafeSQLFragment, kind, s)
			}
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("%w: unbalanced parentheses in %s expression %q", ErrUnsafeSQLFragment, kind, s)
	}
	return toks, nil
}

func checkForbiddenKeywordsToks(kind, s string, toks []Token) error {
	var upBuf [32]byte
	for _, tk := range toks {
		if tk.Kind == TokWord {
			v := tk.Val
			if len(v) <= len(upBuf) {
				for i := 0; i < len(v); i++ {
					c := v[i]
					if c >= 'a' && c <= 'z' {
						c -= 'a' - 'A'
					}
					upBuf[i] = c
				}
				if forbiddenExprKeywords[string(upBuf[:len(v)])] {
					return fmt.Errorf("%w: forbidden keyword %q in %s expression %q", ErrUnsafeSQLFragment, string(upBuf[:len(v)]), kind, s)
				}
			} else {
				word := strings.ToUpper(v)
				if forbiddenExprKeywords[word] {
					return fmt.Errorf("%w: forbidden keyword %q in %s expression %q", ErrUnsafeSQLFragment, word, kind, s)
				}
			}
		}
	}
	return nil
}

func matchSingleQuotedToks(toks []Token) (int, bool) {
	if len(toks) == 0 || toks[0].Kind != TokString || toks[0].Start != 0 {
		return 0, false
	}
	if toks[0].IsEscapeStr || toks[0].IsUnicodeStr || toks[0].IsDollarStr {
		return 0, false
	}
	return toks[0].End, true
}

func matchBalancedParenToks(toks []Token) (closeByte int, closeTokIdx int, ok bool) {
	if len(toks) == 0 || toks[0].Kind != TokPunct || toks[0].Val != "(" {
		return 0, 0, false
	}
	depth := 0
	for i, tk := range toks {
		if tk.Kind == TokPunct {
			if tk.Val == "(" {
				depth++
			} else if tk.Val == ")" {
				depth--
				if depth == 0 {
					return tk.Start, i, true
				}
			}
		}
	}
	return 0, 0, false
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentChar(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

func isSQLiteDialect(dialect string) bool {
	switch dialect {
	case "sqlite", "sqlite3":
		return true
	case "", "postgres", "postgresql", "pg":
		return false
	default:
		d := strings.ToLower(strings.TrimSpace(dialect))
		return d == "sqlite" || d == "sqlite3"
	}
}

// ValidateCollationName ensures a collation identifier is safe against SQL injection.
// Allows standard SQLite and PostgreSQL/ICU collation names (e.g. NOCASE, POSIX, en-US, en_US.UTF-8, C.UTF-8, und-x-icu).
func ValidateCollationName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil
	}
	if strings.Contains(trimmed, "--") || strings.Contains(trimmed, "..") {
		return fmt.Errorf("%w: invalid collation name %q", ErrUnsafeSQLFragment, name)
	}
	for i, r := range trimmed {
		if i == 0 {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_') {
				return fmt.Errorf("%w: invalid collation name %q", ErrUnsafeSQLFragment, name)
			}
			continue
		}
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.') {
			return fmt.Errorf("%w: invalid collation name %q", ErrUnsafeSQLFragment, name)
		}
	}
	last := trimmed[len(trimmed)-1]
	if last == '-' || last == '.' {
		return fmt.Errorf("%w: invalid collation name %q", ErrUnsafeSQLFragment, name)
	}
	return nil
}
