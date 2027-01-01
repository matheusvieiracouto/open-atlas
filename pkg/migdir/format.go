package migdir

import (
	"fmt"
	"strings"

	"stratum/pkg/plan"
	"stratum/pkg/sqlcheck"
)

// FormatOptions controls how a plan.ExecutionPlan is rendered into a versioned .sql migration file.
type FormatOptions struct {
	Dialect   string
	Qualifier string
}

// FormatMigrationSQL renders a compiled plan.ExecutionPlan into an Atlas-compatible versioned SQL file
// with LF line endings. When any group or operation requires non-transactional execution (e.g., SQLite
// 12-step table rebuild with PRAGMA foreign_keys = OFF/ON or PostgreSQL CONCURRENTLY),
// it automatically prepends `-- atlas:txmode none`.
func FormatMigrationSQL(ep *plan.ExecutionPlan, opts FormatOptions) ([]byte, error) {
	if ep == nil {
		return nil, fmt.Errorf("migdir: plano nil")
	}
	needsTxNone := planRequiresTxModeNone(ep, opts.Dialect)

	var b strings.Builder
	if needsTxNone {
		b.WriteString("-- atlas:txmode none\n\n")
	}

	written := 0
	for _, g := range ep.Groups {
		for _, op := range g.Operations {
			sqlText := strings.TrimSpace(op.SQL)
			if sqlText == "" {
				continue
			}
			if written > 0 {
				b.WriteByte('\n')
			}
			if desc := strings.TrimSpace(op.Description); desc != "" {
				desc = strings.ReplaceAll(desc, "\r\n", " ")
				desc = strings.ReplaceAll(desc, "\n", " ")
				fmt.Fprintf(&b, "-- %s\n", desc)
			}
			sqlText = strings.ReplaceAll(sqlText, "\r\n", "\n")
			b.WriteString(sqlText)
			if !strings.HasSuffix(sqlText, ";") {
				b.WriteByte(';')
			}
			b.WriteByte('\n')
			written++
		}
	}
	return []byte(b.String()), nil
}

func planRequiresTxModeNone(ep *plan.ExecutionPlan, dialect string) bool {
	if ep == nil {
		return false
	}
	for _, g := range ep.Groups {
		if g.TxMode == plan.TxModeNone {
			return true
		}
		for _, op := range g.Operations {
			if toks, err := sqlcheck.Tokenize(dialect, op.SQL); err == nil {
				if len(toks) >= 2 && toks[0].Kind == sqlcheck.TokWord && strings.EqualFold(toks[0].Val, "PRAGMA") &&
					toks[1].Kind == sqlcheck.TokWord && strings.EqualFold(toks[1].Val, "FOREIGN_KEYS") {
					return true
				}
				for idx, tk := range toks {
					if tk.Kind == sqlcheck.TokWord && strings.EqualFold(tk.Val, "CONCURRENTLY") {
						return true
					}
					if idx+1 < len(toks) && tk.Kind == sqlcheck.TokWord && strings.EqualFold(tk.Val, "ALTER") &&
						toks[idx+1].Kind == sqlcheck.TokWord && strings.EqualFold(toks[idx+1].Val, "TYPE") {
						for j := idx + 2; j+1 < len(toks); j++ {
							if toks[j].Kind == sqlcheck.TokWord && strings.EqualFold(toks[j].Val, "ADD") &&
								toks[j+1].Kind == sqlcheck.TokWord && strings.EqualFold(toks[j+1].Val, "VALUE") {
								return true
							}
						}
					}
				}
			}
		}
	}
	return false
}
