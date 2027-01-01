package lint

import (
	"fmt"
	"strings"
)

type pgFileState struct {
	txModeNone        bool
	hasLockTimeout    bool
	lockTimeoutWarned bool
}

// volatilePGFunctions maps uppercase PostgreSQL volatile function names that
// force a full table rewrite when used in ADD COLUMN ... NOT NULL DEFAULT on PG 11+.
var volatilePGFunctions = map[string]bool{
	"RANDOM":             true,
	"CLOCK_TIMESTAMP":    true,
	"GEN_RANDOM_UUID":    true,
	"UUID_GENERATE_V4":   true,
	"UUID_GENERATE_V1":   true,
	"UUID_GENERATE_V1MC": true,
	"NEXTVAL":            true,
	"TIMEOFDAY":          true,
	"TXID_CURRENT":       true,
	"PG_CURRENT_XACT_ID": true,
	"SETVAL":             true,
}

func analyzePostgresStatement(tokens []sqlToken, createdInFile map[string]bool, st *pgFileState, opts Options) []Diagnostic {
	if len(tokens) == 0 {
		return nil
	}
	var out []Diagnostic

	// Detect SET [LOCAL|SESSION] lock_timeout (= | TO) <val> or SELECT set_config('lock_timeout', ...).
	if matched, enabled := parseLockTimeoutSetting(tokens, st.txModeNone); matched {
		st.hasLockTimeout = enabled
		if !enabled {
			st.lockTimeoutWarned = false
		}
		return nil
	}

	// PG105: Non-transactional statement in a file without -- atlas:txmode none.
	if reason, nonTx := isPGNonTransactionalStmt(tokens); nonTx && !st.txModeNone {
		out = append(out, Diagnostic{
			Code:     "PG105",
			Severity: "error",
			Message:  fmt.Sprintf("PostgreSQL statement %s cannot run inside a transaction block; add '-- atlas:txmode none' at the top of the migration file", reason),
		})
	}

	// PG104: Lock-acquiring DDL without prior effective SET lock_timeout in the same file.
	// Note: st.lockTimeoutWarned is set by the caller in lint.go only if PG104 is not suppressed by nolint.
	if !st.hasLockTimeout && !st.lockTimeoutWarned && isPGLockAcquiringDDL(tokens, createdInFile) {
		out = append(out, Diagnostic{
			Code:     "PG104",
			Severity: "warning",
			Message:  "DDL acquires a table lock without a prior SET lock_timeout; consider setting lock_timeout to avoid blocking concurrent queries",
		})
	}

	// PG101: CREATE [UNIQUE] INDEX or DROP INDEX without CONCURRENTLY on pre-existing table.
	if diag, ok := checkPG101ConcurrentIndex(tokens, createdInFile); ok {
		out = append(out, diag)
	}

	// PG102, PG103, PG106: ALTER TABLE checks on pre-existing tables.
	if len(tokens) >= 3 && tokens[0].upper == "ALTER" && tokens[1].upper == "TABLE" {
		tbl, next := readAlterTableTarget(tokens, 2)
		if tbl != "" && !createdInFile[normTableName(tbl)] && next < len(tokens) {
			actions := splitTopLevelCommas(tokens[next:])
			for _, act := range actions {
				if len(act) == 0 {
					continue
				}
				if d, ok := checkPG102AddConstraintNotValid(tbl, act); ok {
					out = append(out, d)
				}
				if d, ok := checkPG103AlterColumnType(tbl, act); ok {
					out = append(out, d)
				}
				if d, ok := checkPG106VolatileNotNullDefault(tbl, act); ok {
					out = append(out, d)
				}
			}
		}
	}

	if opts.PGError {
		for i := range out {
			if out[i].Severity == "warning" {
				out[i].Severity = "error"
			}
		}
	}
	return out
}

// readAlterTableTarget parses [IF EXISTS] [ONLY] [schema.]table.
func readAlterTableTarget(tokens []sqlToken, idx int) (string, int) {
	if idx+1 < len(tokens) && tokens[idx].upper == "IF" && tokens[idx+1].upper == "EXISTS" {
		idx += 2
	}
	if idx < len(tokens) && tokens[idx].upper == "ONLY" {
		idx++
	}
	return readQualifiedName(tokens, idx)
}

// parseLockTimeoutSetting detects SET [LOCAL|SESSION] lock_timeout (= | TO) <val>
// and SELECT set_config('lock_timeout', '<val>', <is_local>).
// Returns (matched, enabled), where enabled=false when value is 0/DEFAULT or LOCAL under txmode none.
func parseLockTimeoutSetting(tokens []sqlToken, txModeNone bool) (bool, bool) {
	if len(tokens) >= 4 && tokens[0].upper == "SET" {
		idx := 1
		isLocal := false
		if idx < len(tokens) && tokens[idx].upper == "LOCAL" {
			isLocal = true
			idx++
		} else if idx < len(tokens) && tokens[idx].upper == "SESSION" {
			idx++
		}
		if idx >= len(tokens) || tokens[idx].upper != "LOCK_TIMEOUT" {
			return false, false
		}
		idx++
		if idx < len(tokens) && (tokens[idx].text == "=" || tokens[idx].upper == "TO") {
			idx++
		}
		if idx >= len(tokens) {
			return true, false
		}
		if isLocal && txModeNone {
			// SET LOCAL is a no-op outside a transaction block (autocommit / txmode none).
			return true, false
		}
		return true, isPositiveLockTimeoutValue(tokens[idx].text)
	}

	// SELECT [pg_catalog.]set_config('lock_timeout', '<val>', <is_local>)
	if len(tokens) >= 8 && tokens[0].upper == "SELECT" {
		fnIdx := 1
		if fnIdx+2 < len(tokens) && tokens[fnIdx+1].text == "." {
			fnIdx += 2
		}
		if fnIdx+6 < len(tokens) && tokens[fnIdx].upper == "SET_CONFIG" && tokens[fnIdx+1].text == "(" {
			args := splitTopLevelCommas(tokens[fnIdx+2:])
			if len(args) >= 2 && len(args[0]) > 0 && len(args[1]) > 0 {
				param := strings.ToLower(strings.Trim(args[0][0].text, "'"))
				if param == "lock_timeout" {
					isLocal := false
					if len(args) >= 3 && len(args[2]) > 0 && args[2][0].upper == "TRUE" {
						isLocal = true
					}
					if isLocal && txModeNone {
						return true, false
					}
					return true, isPositiveLockTimeoutValue(args[1][0].text)
				}
			}
		}
	}
	return false, false
}

func isPositiveLockTimeoutValue(raw string) bool {
	v := strings.TrimSpace(strings.Trim(raw, "'"))
	if v == "" || strings.EqualFold(v, "DEFAULT") || strings.HasPrefix(v, "-") {
		return false
	}
	// Strip leading sign and trailing PostgreSQL time units (us, ms, s, min, h, d).
	lower := strings.ToLower(v)
	for _, unit := range []string{"min", "ms", "us", "s", "h", "d"} {
		if strings.HasSuffix(lower, unit) {
			lower = strings.TrimSpace(strings.TrimSuffix(lower, unit))
			break
		}
	}
	// Check if numeric part has any non-zero digit.
	hasNonZero := false
	for i := 0; i < len(lower); i++ {
		if lower[i] >= '1' && lower[i] <= '9' {
			hasNonZero = true
			break
		}
	}
	return hasNonZero
}

// isPGNonTransactionalStmt matches only PostgreSQL statements that genuinely
// cannot execute inside a transaction block.
func isPGNonTransactionalStmt(tokens []sqlToken) (string, bool) {
	if len(tokens) == 0 {
		return "", false
	}
	switch tokens[0].upper {
	case "VACUUM":
		return "VACUUM", true
	case "ALTER":
		if len(tokens) >= 2 && tokens[1].upper == "SYSTEM" {
			return "ALTER SYSTEM", true
		}
	case "CREATE":
		if len(tokens) >= 2 && tokens[1].upper == "DATABASE" {
			return "CREATE DATABASE", true
		}
		// CREATE [UNIQUE] INDEX CONCURRENTLY
		idx := 1
		if idx < len(tokens) && tokens[idx].upper == "UNIQUE" {
			idx++
		}
		if idx+1 < len(tokens) && tokens[idx].upper == "INDEX" && tokens[idx+1].upper == "CONCURRENTLY" {
			return "CREATE INDEX CONCURRENTLY", true
		}
	case "DROP":
		if len(tokens) >= 2 && tokens[1].upper == "DATABASE" {
			return "DROP DATABASE", true
		}
		// DROP INDEX CONCURRENTLY
		if len(tokens) >= 3 && tokens[1].upper == "INDEX" && tokens[2].upper == "CONCURRENTLY" {
			return "DROP INDEX CONCURRENTLY", true
		}
	case "REFRESH":
		// REFRESH MATERIALIZED VIEW CONCURRENTLY
		if len(tokens) >= 4 && tokens[1].upper == "MATERIALIZED" && tokens[2].upper == "VIEW" && tokens[3].upper == "CONCURRENTLY" {
			return "REFRESH MATERIALIZED VIEW CONCURRENTLY", true
		}
	case "REINDEX":
		// REINDEX [ ( option [, ...] ) ] { INDEX | TABLE | SCHEMA | DATABASE | SYSTEM } CONCURRENTLY
		idx := 1
		if idx < len(tokens) && tokens[idx].text == "(" {
			depth := 1
			idx++
			for idx < len(tokens) && depth > 0 {
				if tokens[idx].text == "(" {
					depth++
				} else if tokens[idx].text == ")" {
					depth--
				}
				idx++
			}
		}
		if idx+1 < len(tokens) && tokens[idx+1].upper == "CONCURRENTLY" {
			switch tokens[idx].upper {
			case "INDEX", "TABLE", "SCHEMA", "DATABASE", "SYSTEM":
				return "REINDEX CONCURRENTLY", true
			}
		}
	}
	return "", false
}

func isPGLockAcquiringDDL(tokens []sqlToken, createdInFile map[string]bool) bool {
	if len(tokens) < 2 {
		return false
	}
	switch tokens[0].upper {
	case "ALTER":
		if tokens[1].upper == "TABLE" {
			tbl, _ := readAlterTableTarget(tokens, 2)
			return tbl != "" && !createdInFile[normTableName(tbl)]
		}
	case "DROP":
		if tokens[1].upper == "TABLE" || tokens[1].upper == "INDEX" {
			if tokens[1].upper == "INDEX" && len(tokens) >= 3 && tokens[2].upper == "CONCURRENTLY" {
				return false
			}
			return true
		}
	case "CREATE":
		idx := 1
		if idx < len(tokens) && tokens[idx].upper == "UNIQUE" {
			idx++
		}
		if idx < len(tokens) && tokens[idx].upper == "INDEX" {
			if idx+1 < len(tokens) && tokens[idx+1].upper == "CONCURRENTLY" {
				return false
			}
			tbl := findCreateIndexTable(tokens, idx+1)
			return tbl == "" || !createdInFile[normTableName(tbl)]
		}
	case "TRUNCATE":
		return true
	}
	return false
}

func findCreateIndexTable(tokens []sqlToken, start int) string {
	idx := start
	if idx < len(tokens) && tokens[idx].upper == "CONCURRENTLY" {
		idx++
	}
	if idx+2 < len(tokens) && tokens[idx].upper == "IF" && tokens[idx+1].upper == "NOT" && tokens[idx+2].upper == "EXISTS" {
		idx += 3
	}
	// If the next token is not ON (or if there is another ON immediately after, e.g. index named "on"),
	// skip the optional index name first.
	if idx < len(tokens) {
		if tokens[idx].upper != "ON" || (idx+1 < len(tokens) && tokens[idx+1].upper == "ON") {
			idx++
		}
	}
	for i := idx; i < len(tokens); i++ {
		if tokens[i].upper == "ON" {
			tIdx := i + 1
			if tIdx < len(tokens) && tokens[tIdx].upper == "ONLY" {
				tIdx++
			}
			tbl, _ := readQualifiedName(tokens, tIdx)
			return tbl
		}
	}
	return ""
}

func checkPG101ConcurrentIndex(tokens []sqlToken, createdInFile map[string]bool) (Diagnostic, bool) {
	if len(tokens) < 3 {
		return Diagnostic{}, false
	}
	// CREATE [UNIQUE] INDEX [IF NOT EXISTS] ... ON [ONLY] <table>
	if tokens[0].upper == "CREATE" {
		idx := 1
		if idx < len(tokens) && tokens[idx].upper == "UNIQUE" {
			idx++
		}
		if idx < len(tokens) && tokens[idx].upper == "INDEX" {
			if idx+1 < len(tokens) && tokens[idx+1].upper == "CONCURRENTLY" {
				return Diagnostic{}, false
			}
			tbl := findCreateIndexTable(tokens, idx+1)
			if tbl != "" && createdInFile[normTableName(tbl)] {
				return Diagnostic{}, false
			}
			return Diagnostic{
				Code:     "PG101",
				Severity: "warning",
				Target:   tbl,
				Message:  "CREATE INDEX without CONCURRENTLY blocks writes on PostgreSQL; use CREATE INDEX CONCURRENTLY with '-- atlas:txmode none'",
			}, true
		}
	}
	// DROP INDEX [IF EXISTS] <name>
	if tokens[0].upper == "DROP" && tokens[1].upper == "INDEX" {
		if len(tokens) >= 3 && tokens[2].upper == "CONCURRENTLY" {
			return Diagnostic{}, false
		}
		target, _ := readQualifiedName(tokens, 2)
		return Diagnostic{
			Code:     "PG101",
			Severity: "warning",
			Target:   target,
			Message:  "DROP INDEX without CONCURRENTLY acquires AccessExclusiveLock on PostgreSQL; use DROP INDEX CONCURRENTLY with '-- atlas:txmode none'",
		}, true
	}
	return Diagnostic{}, false
}

func checkPG102AddConstraintNotValid(tbl string, act []sqlToken) (Diagnostic, bool) {
	if len(act) < 2 || act[0].upper != "ADD" {
		return Diagnostic{}, false
	}
	j := 1
	if j < len(act) && act[j].upper == "CONSTRAINT" {
		j += 2 // skip CONSTRAINT <name>
	}
	if j >= len(act) {
		return Diagnostic{}, false
	}
	isFK := act[j].upper == "FOREIGN" && j+1 < len(act) && act[j+1].upper == "KEY"
	isCheck := act[j].upper == "CHECK"
	if !isFK && !isCheck {
		return Diagnostic{}, false
	}

	// Scan action at top-level depth for NOT VALID.
	depth := 0
	for k := j; k < len(act); k++ {
		if act[k].text == "(" {
			depth++
			continue
		}
		if act[k].text == ")" && depth > 0 {
			depth--
			continue
		}
		if depth == 0 && act[k].upper == "NOT" && k+1 < len(act) && act[k+1].upper == "VALID" {
			return Diagnostic{}, false
		}
	}
	kind := "CHECK"
	if isFK {
		kind = "FOREIGN KEY"
	}
	return Diagnostic{
		Code:     "PG102",
		Severity: "warning",
		Target:   tbl,
		Message:  fmt.Sprintf("Adding %s constraint to %q without NOT VALID acquires AccessExclusiveLock during full table scan; add NOT VALID then VALIDATE CONSTRAINT", kind, tbl),
	}, true
}

func checkPG103AlterColumnType(tbl string, act []sqlToken) (Diagnostic, bool) {
	if len(act) < 3 || act[0].upper != "ALTER" {
		return Diagnostic{}, false
	}
	j := 1
	if j < len(act) && act[j].upper == "COLUMN" {
		j++
	}
	if j >= len(act) {
		return Diagnostic{}, false
	}
	col := act[j].text
	k := j + 1
	if k+1 < len(act) && act[k].upper == "SET" && act[k+1].upper == "DATA" {
		k += 2
	}
	if k < len(act) && act[k].upper == "TYPE" {
		return Diagnostic{
			Code:     "PG103",
			Severity: "warning",
			Target:   tbl + "." + col,
			Message:  fmt.Sprintf("ALTER COLUMN %q.%q TYPE may rewrite the entire table under AccessExclusiveLock on PostgreSQL", tbl, col),
		}, true
	}
	return Diagnostic{}, false
}

func checkPG106VolatileNotNullDefault(tbl string, act []sqlToken) (Diagnostic, bool) {
	if len(act) < 4 || act[0].upper != "ADD" {
		return Diagnostic{}, false
	}
	j := 1
	if j < len(act) && act[j].upper == "COLUMN" {
		j++
	}
	if j+2 < len(act) && act[j].upper == "IF" && act[j+1].upper == "NOT" && act[j+2].upper == "EXISTS" {
		j += 3
	}
	if j >= len(act) {
		return Diagnostic{}, false
	}
	switch act[j].upper {
	case "CONSTRAINT", "FOREIGN", "CHECK", "UNIQUE", "PRIMARY":
		return Diagnostic{}, false
	}
	col := act[j].text
	if !hasNotNull(act[j+1:]) {
		return Diagnostic{}, false
	}
	// Find top-level DEFAULT and inspect only tokens belonging to the DEFAULT expression.
	depth := 0
	defaultIdx := -1
	for k := j + 1; k < len(act); k++ {
		if act[k].text == "(" {
			depth++
			continue
		}
		if act[k].text == ")" && depth > 0 {
			depth--
			continue
		}
		if depth == 0 && act[k].upper == "DEFAULT" {
			defaultIdx = k + 1
			break
		}
	}
	if defaultIdx < 0 || defaultIdx >= len(act) {
		return Diagnostic{}, false
	}
	depth = 0
	for k := defaultIdx; k < len(act); k++ {
		if act[k].text == "(" {
			depth++
			continue
		}
		if act[k].text == ")" && depth > 0 {
			depth--
			continue
		}
		if depth == 0 {
			switch act[k].upper {
			case "CHECK", "CONSTRAINT", "NOT", "NULL", "PRIMARY", "UNIQUE", "REFERENCES", "COLLATE", "GENERATED":
				return Diagnostic{}, false
			}
		}
		if k+1 < len(act) && act[k].ident && volatilePGFunctions[act[k].upper] && act[k+1].text == "(" {
			return Diagnostic{
				Code:     "PG106",
				Severity: "warning",
				Target:   tbl + "." + col,
				Message:  fmt.Sprintf("Adding NOT NULL column %q.%q with volatile DEFAULT (%s) forces a full table rewrite on PostgreSQL", tbl, col, strings.ToLower(act[k].text)),
			}, true
		}
	}
	return Diagnostic{}, false
}
