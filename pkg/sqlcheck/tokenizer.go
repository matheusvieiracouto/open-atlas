package sqlcheck

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TokenKind classifies a lexical token produced by the canonical per-dialect SQL tokenizer.
type TokenKind int

const (
	TokWord TokenKind = iota
	TokIdent
	TokString
	TokNumber
	TokPunct
	TokComment
)

// Token represents a single SQL token produced by Tokenize / TokenizeAll.
type Token struct {
	Kind         TokenKind
	Val          string // unquoted value for TokIdent, raw text for others
	Raw          string // exact original slice from input
	Start        int    // byte offset start in input
	End          int    // byte offset end in input
	IsEscapeStr  bool   // PostgreSQL E'...'
	IsUnicodeStr bool   // PostgreSQL U&'...'
	IsDollarStr  bool   // PostgreSQL $$...$$ or $tag$...$tag$
}

// Tokenize lexes SQL using the single canonical per-dialect tokenizer, omitting comments.
// Supported dialects: "sqlite" (also recognizes [...] and `...` identifiers) and "postgres"
// (also recognizes E'...', U&'...', $tag$...$tag$, and nested /* ... */ comments).
// An empty dialect defaults to "sqlite" rules (strictest quoting union for expression checks).
func Tokenize(dialect, src string) ([]Token, error) {
	return tokenizeInternal(dialect, src, false)
}

// TokenizeAll lexes SQL using the single canonical per-dialect tokenizer, retaining TokComment tokens.
func TokenizeAll(dialect, src string) ([]Token, error) {
	return tokenizeInternal(dialect, src, true)
}

func tokenizeInternal(dialect, src string, keepComments bool) ([]Token, error) {
	initCap := len(src) / 8
	if initCap < 8 {
		initCap = 8
	}
	return tokenizeInto(dialect, src, keepComments, make([]Token, 0, initCap))
}

func tokenizeInto(dialect, src string, keepComments bool, out []Token) ([]Token, error) {
	var isPG, isEmpty bool
	switch dialect {
	case "sqlite", "sqlite3":
	case "":
		isEmpty = true
	case "postgres", "postgresql", "pg":
		isPG = true
	default:
		d := strings.ToLower(strings.TrimSpace(dialect))
		isEmpty = d == ""
		isPG = d == "postgres" || d == "postgresql" || d == "pg"
	}
	isSQLite := !isPG // "sqlite" or ""

	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		if c < 0x80 {
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' {
				i++
				continue
			}
		} else {
			r, sz := utf8.DecodeRuneInString(src[i:])
			if unicode.IsSpace(r) {
				i += sz
				continue
			}
		}
		// Line comment --
		if c == '-' && i+1 < n && src[i+1] == '-' {
			start := i
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			if keepComments {
				out = append(out, Token{Kind: TokComment, Val: src[start:i], Raw: src[start:i], Start: start, End: i})
			}
			continue
		}
		// Block comment /* ... */ (nested in PostgreSQL)
		if c == '/' && i+1 < n && src[i+1] == '*' {
			start := i
			i += 2
			depth := 1
			for i < n && depth > 0 {
				if isPG && src[i] == '/' && i+1 < n && src[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if src[i] == '*' && i+1 < n && src[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			if depth != 0 {
				return nil, fmt.Errorf("unterminated block comment")
			}
			if keepComments {
				out = append(out, Token{Kind: TokComment, Val: src[start:i], Raw: src[start:i], Start: start, End: i})
			}
			continue
		}
		// PostgreSQL E'...' / e'...' escape string literal (also flagged in empty dialect so ValidateExpr catches it)
		if (c == 'E' || c == 'e') && i+1 < n && src[i+1] == '\'' && (isPG || isEmpty) {
			start := i
			i += 2
			closed := false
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
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated escape string literal")
			}
			raw := src[start:i]
			out = append(out, Token{Kind: TokString, Val: raw, Raw: raw, Start: start, End: i, IsEscapeStr: true})
			continue
		}
		// PostgreSQL U&'...' / u&'...' unicode string literal (also flagged in empty dialect)
		if (c == 'U' || c == 'u') && i+2 < n && src[i+1] == '&' && src[i+2] == '\'' && (isPG || isEmpty) {
			start := i
			i += 3
			closed := false
			for i < n {
				if src[i] == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated unicode string literal")
			}
			raw := src[start:i]
			out = append(out, Token{Kind: TokString, Val: raw, Raw: raw, Start: start, End: i, IsUnicodeStr: true})
			continue
		}
		// SQLite hex blob literal X'...' / x'...'
		if isSQLite && (c == 'X' || c == 'x') && i+1 < n && src[i+1] == '\'' {
			start := i
			i += 2
			closed := false
			for i < n {
				if src[i] == '\'' {
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated blob literal")
			}
			raw := src[start:i]
			out = append(out, Token{Kind: TokString, Val: raw, Raw: raw, Start: start, End: i})
			continue
		}
		// Dollar-quoted string $$...$$ or $tag$...$tag$ (PostgreSQL & empty dialect)
		if c == '$' && (isPG || isEmpty) {
			if tagEnd := matchDollarTag(src, i); tagEnd > i {
				tag := src[i:tagEnd]
				start := i
				closeIdx := strings.Index(src[tagEnd:], tag)
				if closeIdx < 0 {
					return nil, fmt.Errorf("unterminated dollar-quoted string %s", tag)
				}
				i = tagEnd + closeIdx + len(tag)
				raw := src[start:i]
				out = append(out, Token{Kind: TokString, Val: raw, Raw: raw, Start: start, End: i, IsDollarStr: true})
				continue
			}
		}
		// Single-quoted string literal '...'
		if c == '\'' {
			start := i
			i++
			closed := false
			for i < n {
				if src[i] == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string literal")
			}
			raw := src[start:i]
			out = append(out, Token{Kind: TokString, Val: raw, Raw: raw, Start: start, End: i})
			continue
		}
		// Double-quoted identifier "..." (all dialects) or backtick `...` (SQLite)
		if c == '"' || (isSQLite && c == '`') {
			start := i
			quote := c
			i++
			valStart := i
			var sb strings.Builder
			hasEscape := false
			closed := false
			for i < n {
				if src[i] == quote {
					if i+1 < n && src[i+1] == quote {
						if !hasEscape {
							hasEscape = true
							sb.WriteString(src[valStart:i])
						}
						sb.WriteByte(quote)
						i += 2
						continue
					}
					valEnd := i
					i++
					closed = true
					var val string
					if hasEscape {
						val = sb.String()
					} else {
						val = src[valStart:valEnd]
					}
					out = append(out, Token{Kind: TokIdent, Val: val, Raw: src[start:i], Start: start, End: i})
					break
				}
				if hasEscape {
					sb.WriteByte(src[i])
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated quoted identifier")
			}
			continue
		}
		// SQLite bracket-quoted identifier [...]
		if isSQLite && c == '[' {
			start := i
			i++
			valStart := i
			for i < n && src[i] != ']' {
				i++
			}
			if i >= n {
				return nil, fmt.Errorf("unterminated bracket identifier")
			}
			val := src[valStart:i]
			i++ // consume ']'
			out = append(out, Token{Kind: TokIdent, Val: val, Raw: src[start:i], Start: start, End: i})
			continue
		}
		// Numbers (hex 0x..., or digits optionally with decimal/exponent)
		if c >= '0' && c <= '9' {
			start := i
			if c == '0' && i+1 < n && (src[i+1] == 'x' || src[i+1] == 'X') {
				j := i + 2
				for j < n && ((src[j] >= '0' && src[j] <= '9') || (src[j] >= 'a' && src[j] <= 'f') || (src[j] >= 'A' && src[j] <= 'F')) {
					j++
				}
				if j > i+2 {
					i = j
					raw := src[start:i]
					out = append(out, Token{Kind: TokNumber, Val: raw, Raw: raw, Start: start, End: i})
					continue
				}
			}
			for i < n && ((src[i] >= '0' && src[i] <= '9') || src[i] == '.') {
				i++
			}
			if i < n && (src[i] == 'e' || src[i] == 'E') {
				j := i + 1
				if j < n && (src[j] == '+' || src[j] == '-') {
					j++
				}
				if j < n && src[j] >= '0' && src[j] <= '9' {
					i = j
					for i < n && src[i] >= '0' && src[i] <= '9' {
						i++
					}
				}
			}
			raw := src[start:i]
			out = append(out, Token{Kind: TokNumber, Val: raw, Raw: raw, Start: start, End: i})
			continue
		}
		// Unquoted words / keywords / identifiers
		if isWordStart(c) {
			start := i
			for i < n && isWordChar(src[i]) {
				i++
			}
			raw := src[start:i]
			out = append(out, Token{Kind: TokWord, Val: raw, Raw: raw, Start: start, End: i})
			continue
		}
		// Multi-char operators: ::, ||, !=, <>, <=, >=
		if i+1 < n {
			two := src[i : i+2]
			if two == "::" || two == "||" || two == "!=" || two == "<>" || two == "<=" || two == ">=" {
				out = append(out, Token{Kind: TokPunct, Val: two, Raw: two, Start: i, End: i + 2})
				i += 2
				continue
			}
		}
		// Single-char punctuation/operator
		raw := src[i : i+1]
		out = append(out, Token{Kind: TokPunct, Val: raw, Raw: raw, Start: i, End: i + 1})
		i++
	}
	return out, nil
}

// matchDollarTag returns the index just past $tag$ if src[start:] begins with a valid PostgreSQL
// dollar-quote tag ($[A-Za-z_][A-Za-z0-9_]*$ or $$), otherwise returns -1.
func matchDollarTag(src string, start int) int {
	n := len(src)
	if start >= n || src[start] != '$' {
		return -1
	}
	j := start + 1
	if j < n && src[j] == '$' {
		return j + 1
	}
	if j < n && isIdentStart(src[j]) {
		j++
		for j < n && isIdentChar(src[j]) {
			j++
		}
		if j < n && src[j] == '$' {
			return j + 1
		}
	}
	return -1
}

func isWordStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b >= 0x80
}

func isWordChar(b byte) bool {
	return isWordStart(b) || (b >= '0' && b <= '9') || b == '$'
}

// CheckNoTxControl rejects transaction-control statements in atomic mode (Parte A3):
// BEGIN, START TRANSACTION, COMMIT, END, ROLLBACK, ABORT, SAVEPOINT, RELEASE, PREPARE TRANSACTION.
// Uses the single canonical tokenizer so comments, string literals, dollar-quoted strings,
// quoted identifiers, CASE...END expressions, and CREATE TRIGGER / FUNCTION bodies are ignored.
func isBlockEndSuffix(toks []Token, i int) bool {
	for j := i + 1; j < len(toks); j++ {
		if toks[j].Kind == TokComment {
			continue
		}
		if toks[j].Kind == TokWord {
			switch strings.ToUpper(toks[j].Val) {
			case "IF", "LOOP", "WHILE", "FOR", "REPEAT":
				return true
			}
		}
		return false
	}
	return false
}

// walkTopLevelTokens walks SQL tokens while tracking parentheses and trigger/function
// BEGIN...END bodies without allocating per-token uppercase strings (PQ-CORE-04).
func walkTopLevelTokens(toks []Token, onTopStmtStart func(i int) error, onAfterTopSemi func() error) error {
	parenDepth := 0
	inTriggerHeader := false
	inFuncHeader := false
	bodyDepth := 0
	caseDepth := 0
	atStmtStart := true
	seenTopSemi := false

	for i := 0; i < len(toks); i++ {
		if seenTopSemi && onAfterTopSemi != nil {
			if err := onAfterTopSemi(); err != nil {
				return err
			}
		}
		tok := toks[i]
		if tok.Kind == TokPunct {
			switch tok.Val {
			case "(":
				parenDepth++
				atStmtStart = false
			case ")":
				if parenDepth > 0 {
					parenDepth--
				}
				atStmtStart = false
			case ";":
				if parenDepth == 0 && bodyDepth == 0 {
					seenTopSemi = true
					atStmtStart = true
					inTriggerHeader = false
					inFuncHeader = false
				}
			default:
				atStmtStart = false
			}
			continue
		}
		if tok.Kind != TokWord {
			atStmtStart = false
			continue
		}
		if bodyDepth > 0 {
			if strings.EqualFold(tok.Val, "CASE") {
				caseDepth++
			} else if strings.EqualFold(tok.Val, "BEGIN") {
				bodyDepth++
			} else if strings.EqualFold(tok.Val, "END") {
				if isBlockEndSuffix(toks, i) {
					continue
				}
				if caseDepth > 0 {
					caseDepth--
				} else {
					bodyDepth--
					if bodyDepth == 0 {
						inTriggerHeader = false
						inFuncHeader = false
					}
				}
			}
			continue
		}
		if atStmtStart && parenDepth == 0 {
			if onTopStmtStart != nil {
				if err := onTopStmtStart(i); err != nil {
					return err
				}
			}
			if strings.EqualFold(tok.Val, "CREATE") {
				j := i + 1
				for j < len(toks) && toks[j].Kind == TokWord {
					v := toks[j].Val
					if strings.EqualFold(v, "TEMP") || strings.EqualFold(v, "TEMPORARY") || strings.EqualFold(v, "OR") || strings.EqualFold(v, "REPLACE") || strings.EqualFold(v, "CONSTRAINT") {
						j++
						continue
					}
					if strings.EqualFold(v, "TRIGGER") {
						inTriggerHeader = true
					} else if strings.EqualFold(v, "FUNCTION") || strings.EqualFold(v, "PROCEDURE") {
						inFuncHeader = true
					}
					break
				}
			}
			atStmtStart = false
			continue
		}
		if inTriggerHeader && parenDepth == 0 && strings.EqualFold(tok.Val, "BEGIN") {
			bodyDepth = 1
			caseDepth = 0
		} else if inFuncHeader && parenDepth == 0 && strings.EqualFold(tok.Val, "BEGIN") && i+1 < len(toks) && toks[i+1].Kind == TokWord && strings.EqualFold(toks[i+1].Val, "ATOMIC") {
			bodyDepth = 1
			caseDepth = 0
			i++
		}
	}
	return nil
}

func CheckNoTxControl(dialect, stmt string) error {
	toks, err := Tokenize(dialect, stmt)
	if err != nil {
		return fmt.Errorf("sqlcheck: cannot tokenize statement in atomic mode: %w", err)
	}
	return walkTopLevelTokens(toks, func(i int) error {
		v := toks[i].Val
		switch {
		case strings.EqualFold(v, "BEGIN"), strings.EqualFold(v, "COMMIT"), strings.EqualFold(v, "END"),
			strings.EqualFold(v, "ROLLBACK"), strings.EqualFold(v, "ABORT"), strings.EqualFold(v, "SAVEPOINT"), strings.EqualFold(v, "RELEASE"):
			return fmt.Errorf("sqlcheck: transaction control statement %q is not allowed in atomic mode", strings.ToUpper(v))
		case strings.EqualFold(v, "START"):
			if i+1 < len(toks) && toks[i+1].Kind == TokWord && strings.EqualFold(toks[i+1].Val, "TRANSACTION") {
				return fmt.Errorf("sqlcheck: transaction control statement \"START TRANSACTION\" is not allowed in atomic mode")
			}
		case strings.EqualFold(v, "PREPARE"):
			if i+1 < len(toks) && toks[i+1].Kind == TokWord && strings.EqualFold(toks[i+1].Val, "TRANSACTION") {
				return fmt.Errorf("sqlcheck: transaction control statement \"PREPARE TRANSACTION\" is not allowed in atomic mode")
			}
		}
		return nil
	}, nil)
}

// CheckSingleStatement rejects input containing more than one top-level SQL statement
// (an unquoted semicolon outside parentheses and trigger/function bodies followed by
// additional non-comment tokens) (Parte A4).
func CheckSingleStatement(dialect, stmt string) error {
	var stackBuf [32]Token
	toks, err := tokenizeInto(dialect, stmt, false, stackBuf[:0])
	if err != nil {
		return fmt.Errorf("sqlcheck: cannot tokenize statement: %w", err)
	}
	return walkTopLevelTokens(toks, nil, func() error {
		return fmt.Errorf("sqlcheck: multi-statement SQL is not allowed in a single step")
	})
}

// NonTxClassification describes whether a statement must run outside a transaction (Parte A4).
type NonTxClassification struct {
	NeedsNonTx      bool
	IsCreateIdxConc bool
	IndexSchema     string
	IndexName       string
	TargetTable     string
}

// ClassifyNonTxStatement determines whether a statement cannot or must not run inside
// a regular transaction (CONCURRENTLY, VACUUM, CALL, DO, PRAGMA, CREATE/DROP DATABASE,
// ALTER SYSTEM, DISCARD, CLUSTER) (Parte A4).
func ClassifyNonTxStatement(dialect, stmt string) NonTxClassification {
	var stackBuf [48]Token
	toks, err := tokenizeInto(dialect, stmt, false, stackBuf[:0])
	if err != nil || len(toks) == 0 {
		return NonTxClassification{}
	}
	var w0, w1, w2 string
	wordCount := 0
	for _, t := range toks {
		if t.Kind == TokWord {
			switch wordCount {
			case 0:
				w0 = t.Val
			case 1:
				w1 = t.Val
			case 2:
				w2 = t.Val
			}
			wordCount++
			if wordCount == 3 {
				break
			}
		}
	}
	if wordCount == 0 {
		return NonTxClassification{}
	}
	if strings.EqualFold(w0, "VACUUM") || strings.EqualFold(w0, "CALL") ||
		strings.EqualFold(w0, "DO") || strings.EqualFold(w0, "PRAGMA") ||
		strings.EqualFold(w0, "DISCARD") || strings.EqualFold(w0, "CLUSTER") {
		return NonTxClassification{NeedsNonTx: true}
	}
	if strings.EqualFold(w0, "ALTER") && wordCount >= 2 && strings.EqualFold(w1, "SYSTEM") {
		return NonTxClassification{NeedsNonTx: true}
	}
	if (strings.EqualFold(w0, "CREATE") || strings.EqualFold(w0, "DROP")) &&
		wordCount >= 2 && strings.EqualFold(w1, "DATABASE") {
		return NonTxClassification{NeedsNonTx: true}
	}
	// Check for CONCURRENTLY at top-level (CREATE [UNIQUE] INDEX CONCURRENTLY, DROP INDEX CONCURRENTLY,
	// REINDEX ... CONCURRENTLY, REFRESH MATERIALIZED VIEW CONCURRENTLY).
	parenDepth := 0
	for i, t := range toks {
		if t.Kind == TokPunct {
			if t.Val == "(" {
				parenDepth++
			} else if t.Val == ")" && parenDepth > 0 {
				parenDepth--
			}
			continue
		}
		if parenDepth == 0 && t.Kind == TokWord && strings.EqualFold(t.Val, "CONCURRENTLY") {
			cls := NonTxClassification{NeedsNonTx: true}
			// Extract index name for CREATE [UNIQUE] INDEX CONCURRENTLY [IF NOT EXISTS] [schema.]name
			if strings.EqualFold(w0, "CREATE") {
				if wordCount >= 2 && strings.EqualFold(w1, "INDEX") {
					cls.IsCreateIdxConc = true
				} else if wordCount >= 3 && strings.EqualFold(w1, "UNIQUE") && strings.EqualFold(w2, "INDEX") {
					cls.IsCreateIdxConc = true
				}
			}
			if cls.IsCreateIdxConc {
				j := i + 1
				// Skip optional IF NOT EXISTS
				if j+2 < len(toks) &&
					toks[j].Kind == TokWord && strings.EqualFold(toks[j].Val, "IF") &&
					toks[j+1].Kind == TokWord && strings.EqualFold(toks[j+1].Val, "NOT") &&
					toks[j+2].Kind == TokWord && strings.EqualFold(toks[j+2].Val, "EXISTS") {
					j += 3
				}
				pgNormIdent := func(tok Token) string {
					if tok.Kind == TokWord {
						return strings.ToLower(tok.Val)
					}
					return tok.Val
				}
				if j < len(toks) && (toks[j].Kind == TokWord || toks[j].Kind == TokIdent) {
					if j+2 < len(toks) && toks[j+1].Kind == TokPunct && toks[j+1].Val == "." &&
						(toks[j+2].Kind == TokWord || toks[j+2].Kind == TokIdent) {
						cls.IndexSchema = pgNormIdent(toks[j])
						cls.IndexName = pgNormIdent(toks[j+2])
						j += 3
					} else if !(toks[j].Kind == TokWord && strings.EqualFold(toks[j].Val, "ON")) {
						cls.IndexName = pgNormIdent(toks[j])
						j++
					}
				}
				// Scan for ON [ONLY] [schema.]table to capture target schema and table
				for k := j; k < len(toks); k++ {
					if toks[k].Kind == TokWord && strings.EqualFold(toks[k].Val, "ON") {
						m := k + 1
						if m < len(toks) && toks[m].Kind == TokWord && strings.EqualFold(toks[m].Val, "ONLY") {
							m++
						}
						if m < len(toks) && (toks[m].Kind == TokWord || toks[m].Kind == TokIdent) {
							if m+2 < len(toks) && toks[m+1].Kind == TokPunct && toks[m+1].Val == "." &&
								(toks[m+2].Kind == TokWord || toks[m+2].Kind == TokIdent) {
								if cls.IndexSchema == "" {
									cls.IndexSchema = pgNormIdent(toks[m])
								}
								cls.TargetTable = pgNormIdent(toks[m+2])
							} else {
								cls.TargetTable = pgNormIdent(toks[m])
							}
						}
						break
					}
				}
			}
			return cls
		}
	}
	return NonTxClassification{}
}
