package sqlite

import (
	"fmt"
	"strings"

	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

var colConstraintKeywords = map[string]bool{
	"CONSTRAINT": true,
	"PRIMARY":    true,
	"NOT":        true,
	"NULL":       true,
	"UNIQUE":     true,
	"CHECK":      true,
	"DEFAULT":    true,
	"COLLATE":    true,
	"REFERENCES": true,
	"GENERATED":  true,
	"AS":         true,
}

func tokUpper(t sqlcheck.Token) string {
	if t.Kind != sqlcheck.TokWord {
		return ""
	}
	s := t.Val
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || c >= 0x80 {
			return strings.ToUpper(s)
		}
	}
	return s
}

func isIdentOrWord(t sqlcheck.Token) bool {
	return t.Kind == sqlcheck.TokWord || t.Kind == sqlcheck.TokIdent
}

func unquoteSQLiteTableName(t sqlcheck.Token) string {
	if t.Kind == sqlcheck.TokString && len(t.Val) >= 2 && t.Val[0] == '\'' && t.Val[len(t.Val)-1] == '\'' {
		return strings.ReplaceAll(t.Val[1:len(t.Val)-1], "''", "'")
	}
	return t.Val
}

// matchParenToken returns the index of the closing ')' matching toks[openIdx] == '('.
func matchParenToken(toks []sqlcheck.Token, openIdx int) (int, error) {
	if openIdx >= len(toks) || toks[openIdx].Kind != sqlcheck.TokPunct || toks[openIdx].Val != "(" {
		return -1, fmt.Errorf("expected '('")
	}
	depth := 0
	for i := openIdx; i < len(toks); i++ {
		if toks[i].Kind == sqlcheck.TokPunct {
			if toks[i].Val == "(" {
				depth++
			} else if toks[i].Val == ")" {
				depth--
				if depth == 0 {
					return i, nil
				}
			}
		}
	}
	return -1, fmt.Errorf("unbalanced '('")
}

// splitTopLevelCommas splits a token slice on commas at parenDepth == 0.
func splitTopLevelCommas(toks []sqlcheck.Token) [][]sqlcheck.Token {
	var parts [][]sqlcheck.Token
	depth := 0
	start := 0
	for i, tk := range toks {
		if tk.Kind == sqlcheck.TokPunct {
			switch tk.Val {
			case "(":
				depth++
			case ")":
				if depth > 0 {
					depth--
				}
			case ",":
				if depth == 0 {
					parts = append(parts, toks[start:i])
					start = i + 1
				}
			}
		}
	}
	if start < len(toks) {
		parts = append(parts, toks[start:])
	}
	return parts
}

func parseFKAction(toks []sqlcheck.Token, pos int) (string, int, error) {
	if pos >= len(toks) || toks[pos].Kind != sqlcheck.TokWord {
		return "", pos, fmt.Errorf("expected FK action")
	}
	w := tokUpper(toks[pos])
	switch w {
	case "CASCADE", "RESTRICT":
		return w, pos + 1, nil
	case "NO":
		if pos+1 < len(toks) && tokUpper(toks[pos+1]) == "ACTION" {
			return "", pos + 2, nil
		}
		return "", pos, fmt.Errorf("expected ACTION after NO")
	case "SET":
		if pos+1 < len(toks) {
			nw := tokUpper(toks[pos+1])
			if nw == "NULL" || nw == "DEFAULT" {
				return "SET " + nw, pos + 2, nil
			}
		}
		return "", pos, fmt.Errorf("expected NULL or DEFAULT after SET")
	default:
		return "", pos, fmt.Errorf("unsupported FK action %q", toks[pos].Val)
	}
}

func fkDeferKey(fk *schema.ForeignKey) string {
	cols := make([]string, len(fk.Columns))
	for i, c := range fk.Columns {
		cols[i] = strings.ToLower(c)
	}
	rcols := make([]string, len(fk.RefColumns))
	for i, c := range fk.RefColumns {
		rcols[i] = strings.ToLower(c)
	}
	return strings.ToLower(fk.Name) + "|" + strings.Join(cols, ",") + "->" + strings.ToLower(fk.RefTable) + "(" + strings.Join(rcols, ",") + ")"
}

func setFKDeferrable(tbl *schema.Table, fk *schema.ForeignKey, def string) {
	if def == "" {
		return
	}
	if tbl.Extensions == nil {
		tbl.Extensions = make(map[string]any)
	}
	m, ok := tbl.Extensions["sqlite.fk_deferrable"].(map[string]string)
	if !ok {
		m = make(map[string]string)
		if raw, okAny := tbl.Extensions["sqlite.fk_deferrable"].(map[string]any); okAny {
			for k, v := range raw {
				if s, okStr := v.(string); okStr {
					m[k] = s
				}
			}
		}
		tbl.Extensions["sqlite.fk_deferrable"] = m
	}
	m[fkDeferKey(fk)] = def
}

func getFKDeferrable(tbl *schema.Table, fk *schema.ForeignKey) string {
	if tbl == nil || tbl.Extensions == nil || fk == nil {
		return ""
	}
	if m, ok := tbl.Extensions["sqlite.fk_deferrable"].(map[string]string); ok {
		return m[fkDeferKey(fk)]
	}
	if m, ok := tbl.Extensions["sqlite.fk_deferrable"].(map[string]any); ok {
		if s, ok := m[fkDeferKey(fk)].(string); ok {
			return s
		}
	}
	return ""
}

func parseFKClauses(toks []sqlcheck.Token, pos int) (refTbl string, refCols []string, onDel, onUpd, deferrable string, nextPos int, err error) {
	if pos >= len(toks) || !isIdentOrWord(toks[pos]) {
		return "", nil, "", "", "", pos, fmt.Errorf("expected referenced table name")
	}
	refTbl = toks[pos].Val
	pos++
	if pos < len(toks) && toks[pos].Kind == sqlcheck.TokPunct && toks[pos].Val == "(" {
		closeIdx, mErr := matchParenToken(toks, pos)
		if mErr != nil {
			return "", nil, "", "", "", pos, mErr
		}
		for _, part := range splitTopLevelCommas(toks[pos+1 : closeIdx]) {
			if len(part) != 1 || !isIdentOrWord(part[0]) {
				return "", nil, "", "", "", pos, fmt.Errorf("invalid FK referenced column")
			}
			refCols = append(refCols, part[0].Val)
		}
		pos = closeIdx + 1
	}
	for pos < len(toks) {
		w := tokUpper(toks[pos])
		if w == "ON" && pos+1 < len(toks) {
			kind := tokUpper(toks[pos+1])
			if kind == "DELETE" {
				act, np, aErr := parseFKAction(toks, pos+2)
				if aErr != nil {
					return "", nil, "", "", "", pos, aErr
				}
				onDel = act
				pos = np
				continue
			}
			if kind == "UPDATE" {
				act, np, aErr := parseFKAction(toks, pos+2)
				if aErr != nil {
					return "", nil, "", "", "", pos, aErr
				}
				onUpd = act
				pos = np
				continue
			}
			return "", nil, "", "", "", pos, fmt.Errorf("unsupported ON %s clause in FK", toks[pos+1].Val)
		}
		if w == "MATCH" {
			return "", nil, "", "", "", pos, fmt.Errorf("unsupported FK clause %q", toks[pos].Val)
		}
		if w == "NOT" {
			if pos+1 < len(toks) && tokUpper(toks[pos+1]) == "DEFERRABLE" {
				deferrable = "NOT DEFERRABLE"
				pos += 2
				if pos+1 < len(toks) && tokUpper(toks[pos]) == "INITIALLY" {
					initMode := tokUpper(toks[pos+1])
					if initMode == "DEFERRED" || initMode == "IMMEDIATE" {
						deferrable += " INITIALLY " + initMode
						pos += 2
					} else {
						return "", nil, "", "", "", pos, fmt.Errorf("unsupported FK INITIALLY %q", toks[pos+1].Val)
					}
				}
				continue
			}
			// Otherwise likely NOT NULL on column constraint
			break
		}
		if w == "DEFERRABLE" {
			deferrable = "DEFERRABLE"
			pos++
			if pos+1 < len(toks) && tokUpper(toks[pos]) == "INITIALLY" {
				initMode := tokUpper(toks[pos+1])
				if initMode == "DEFERRED" || initMode == "IMMEDIATE" {
					deferrable += " INITIALLY " + initMode
					pos += 2
				} else {
					return "", nil, "", "", "", pos, fmt.Errorf("unsupported FK INITIALLY %q", toks[pos+1].Val)
				}
			}
			continue
		}
		break
	}
	return refTbl, refCols, onDel, onUpd, deferrable, pos, nil
}

func parseIndexPartTokens(origSQL string, part []sqlcheck.Token) (schema.IndexPart, error) {
	if len(part) == 0 {
		return schema.IndexPart{}, fmt.Errorf("empty index part")
	}
	end := len(part)
	var desc bool
	var collate string

	// Trailing ASC / DESC
	if end > 1 {
		last := tokUpper(part[end-1])
		if last == "DESC" {
			desc = true
			end--
		} else if last == "ASC" {
			end--
		}
	}
	// Trailing COLLATE <name>
	if end >= 3 && tokUpper(part[end-2]) == "COLLATE" && isIdentOrWord(part[end-1]) {
		collate = strings.ToUpper(part[end-1].Val)
		end -= 2
	}
	if end == 0 {
		return schema.IndexPart{}, fmt.Errorf("empty index key before modifiers")
	}
	opClass := ""
	if collate != "" {
		opClass = "COLLATE:" + collate
	}
	if end == 1 && isIdentOrWord(part[0]) {
		return schema.IndexPart{
			Column:  part[0].Val,
			Desc:    desc,
			OpClass: opClass,
		}, nil
	}
	expr := strings.TrimSpace(origSQL[part[0].Start:part[end-1].End])
	return schema.IndexPart{
		Expr:    expr,
		Desc:    desc,
		OpClass: opClass,
	}, nil
}

// parseSQLiteCreateTable parses a SQLite CREATE TABLE DDL into *schema.Table in O(tokens)
// using the single canonical SQLite tokenizer (Parte B1 + B6).
func parseSQLiteCreateTable(origSQL string, schemaName string, withoutRowID, strict bool) (*schema.Table, error) {
	toks, err := sqlcheck.Tokenize("sqlite", origSQL)
	if err != nil {
		return nil, fmt.Errorf("tokenize CREATE TABLE: %w", err)
	}
	// Strip trailing semicolons
	for len(toks) > 0 && toks[len(toks)-1].Kind == sqlcheck.TokPunct && toks[len(toks)-1].Val == ";" {
		toks = toks[:len(toks)-1]
	}
	if len(toks) < 5 || tokUpper(toks[0]) != "CREATE" {
		return nil, fmt.Errorf("not a CREATE TABLE statement")
	}
	pos := 1
	if pos < len(toks) && (tokUpper(toks[pos]) == "TEMP" || tokUpper(toks[pos]) == "TEMPORARY") {
		pos++
	}
	if pos >= len(toks) || tokUpper(toks[pos]) != "TABLE" {
		return nil, fmt.Errorf("expected TABLE keyword")
	}
	pos++
	// Optional IF NOT EXISTS
	if pos+2 < len(toks) && tokUpper(toks[pos]) == "IF" && tokUpper(toks[pos+1]) == "NOT" && tokUpper(toks[pos+2]) == "EXISTS" {
		pos += 3
	}
	if pos >= len(toks) || (!isIdentOrWord(toks[pos]) && toks[pos].Kind != sqlcheck.TokString) {
		return nil, fmt.Errorf("expected table name")
	}
	tblName := unquoteSQLiteTableName(toks[pos])
	pos++
	// Optional schema.table
	if pos+1 < len(toks) && toks[pos].Kind == sqlcheck.TokPunct && toks[pos].Val == "." && (isIdentOrWord(toks[pos+1]) || toks[pos+1].Kind == sqlcheck.TokString) {
		tblName = unquoteSQLiteTableName(toks[pos+1])
		pos += 2
	}
	if pos >= len(toks) || toks[pos].Kind != sqlcheck.TokPunct || toks[pos].Val != "(" {
		return nil, fmt.Errorf("expected '(' after table name %q (CREATE TABLE AS SELECT not supported)", tblName)
	}
	closeIdx, err := matchParenToken(toks, pos)
	if err != nil {
		return nil, err
	}

	tbl := &schema.Table{
		Name:         tblName,
		Schema:       schemaName,
		WithoutRowID: withoutRowID,
		Strict:       strict,
	}

	// Parse trailing table options after ')'
	optPos := closeIdx + 1
	for optPos < len(toks) {
		if toks[optPos].Kind == sqlcheck.TokPunct && toks[optPos].Val == "," {
			optPos++
			continue
		}
		w := tokUpper(toks[optPos])
		if w == "WITHOUT" && optPos+1 < len(toks) && tokUpper(toks[optPos+1]) == "ROWID" {
			tbl.WithoutRowID = true
			optPos += 2
			continue
		}
		if w == "STRICT" {
			tbl.Strict = true
			optPos++
			continue
		}
		return nil, fmt.Errorf("unsupported table option %q", toks[optPos].Val)
	}

	items := splitTopLevelCommas(toks[pos+1 : closeIdx])
	for _, item := range items {
		if len(item) == 0 {
			continue
		}
		firstUpper := tokUpper(item[0])
		isTableConstraint := firstUpper == "CONSTRAINT" || firstUpper == "PRIMARY" ||
			firstUpper == "UNIQUE" || firstUpper == "CHECK" || firstUpper == "FOREIGN"
		if isTableConstraint {
			if err := parseTableConstraint(origSQL, tbl, item); err != nil {
				return nil, err
			}
			continue
		}
		if err := parseColumnDef(origSQL, tbl, item); err != nil {
			return nil, err
		}
	}

	if tbl.PrimaryKey != nil && len(tbl.PrimaryKey.Columns) > 0 {
		pkSet := make(map[string]bool, len(tbl.PrimaryKey.Columns))
		for _, pc := range tbl.PrimaryKey.Columns {
			pkSet[strings.ToLower(pc)] = true
		}
		singlePK := len(tbl.PrimaryKey.Columns) == 1
		for _, c := range tbl.Columns {
			if pkSet[strings.ToLower(c.Name)] {
				if tbl.WithoutRowID || (tbl.Strict && !(singlePK && strings.EqualFold(strings.TrimSpace(c.Type), "INTEGER"))) {
					c.Null = false
				}
			}
		}
	}
	return tbl, nil
}

func parseTableConstraint(origSQL string, tbl *schema.Table, item []sqlcheck.Token) error {
	pos := 0
	var cName string
	if tokUpper(item[pos]) == "CONSTRAINT" {
		if pos+1 >= len(item) || !isIdentOrWord(item[pos+1]) {
			return fmt.Errorf("expected constraint name")
		}
		cName = item[pos+1].Val
		pos += 2
	}
	if pos >= len(item) {
		return fmt.Errorf("incomplete table constraint")
	}
	kw := tokUpper(item[pos])
	switch kw {
	case "PRIMARY":
		if pos+1 >= len(item) || tokUpper(item[pos+1]) != "KEY" {
			return fmt.Errorf("expected KEY after PRIMARY")
		}
		pos += 2
		closeIdx, err := matchParenToken(item, pos)
		if err != nil {
			return err
		}
		var cols []string
		for _, p := range splitTopLevelCommas(item[pos+1 : closeIdx]) {
			if len(p) == 0 || !isIdentOrWord(p[0]) {
				return fmt.Errorf("invalid PK column")
			}
			if len(p) == 2 && tokUpper(p[1]) == "ASC" {
				cols = append(cols, p[0].Val)
			} else if len(p) == 1 {
				cols = append(cols, p[0].Val)
			} else {
				return fmt.Errorf("unsupported modifier in PRIMARY KEY column %q", p[0].Val)
			}
		}
		if closeIdx+1 < len(item) {
			return fmt.Errorf("unsupported trailing clause in PRIMARY KEY: %q", item[closeIdx+1].Val)
		}
		tbl.PrimaryKey = &schema.PrimaryKey{Name: cName, Columns: cols}
		return nil

	case "UNIQUE":
		pos++
		closeIdx, err := matchParenToken(item, pos)
		if err != nil {
			return err
		}
		if closeIdx+1 < len(item) {
			return fmt.Errorf("unsupported trailing clause in UNIQUE: %q", item[closeIdx+1].Val)
		}
		var parts []schema.IndexPart
		for _, p := range splitTopLevelCommas(item[pos+1 : closeIdx]) {
			ip, err := parseIndexPartTokens(origSQL, p)
			if err != nil {
				return err
			}
			parts = append(parts, ip)
		}
		tbl.Indexes = append(tbl.Indexes, &schema.Index{
			Name:       cName,
			Unique:     true,
			Parts:      parts,
			Extensions: map[string]any{"sqlite.constraint": "unique"},
		})
		return nil

	case "CHECK":
		pos++
		closeIdx, err := matchParenToken(item, pos)
		if err != nil {
			return err
		}
		if closeIdx+1 < len(item) {
			return fmt.Errorf("unsupported trailing clause in CHECK: %q", item[closeIdx+1].Val)
		}
		expr := strings.TrimSpace(origSQL[item[pos].End:item[closeIdx].Start])
		tbl.Checks = append(tbl.Checks, &schema.Check{Name: cName, Expr: expr})
		return nil

	case "FOREIGN":
		if pos+1 >= len(item) || tokUpper(item[pos+1]) != "KEY" {
			return fmt.Errorf("expected KEY after FOREIGN")
		}
		pos += 2
		closeIdx, err := matchParenToken(item, pos)
		if err != nil {
			return err
		}
		var cols []string
		for _, p := range splitTopLevelCommas(item[pos+1 : closeIdx]) {
			if len(p) != 1 || !isIdentOrWord(p[0]) {
				return fmt.Errorf("invalid FOREIGN KEY column")
			}
			cols = append(cols, p[0].Val)
		}
		pos = closeIdx + 1
		if pos >= len(item) || tokUpper(item[pos]) != "REFERENCES" {
			return fmt.Errorf("expected REFERENCES in FOREIGN KEY")
		}
		refTbl, refCols, onDel, onUpd, deferrable, nextPos, err := parseFKClauses(item, pos+1)
		if err != nil {
			return err
		}
		if nextPos < len(item) {
			return fmt.Errorf("unsupported trailing clause in FOREIGN KEY: %q", item[nextPos].Val)
		}
		fk := &schema.ForeignKey{
			Name:       cName,
			Columns:    cols,
			RefTable:   refTbl,
			RefColumns: refCols,
			OnUpdate:   onUpd,
			OnDelete:   onDel,
		}
		tbl.ForeignKeys = append(tbl.ForeignKeys, fk)
		setFKDeferrable(tbl, fk, deferrable)
		return nil

	default:
		return fmt.Errorf("unsupported table constraint %q", item[pos].Val)
	}
}

func parseColumnDef(origSQL string, tbl *schema.Table, item []sqlcheck.Token) error {
	if !isIdentOrWord(item[0]) {
		return fmt.Errorf("expected column name, got %q", item[0].Val)
	}
	col := &schema.Column{
		Name: item[0].Val,
		Null: true,
	}
	pos := 1

	// Optional column type (0 or more words + optional (n[,m]))
	typeStart := pos
	for pos < len(item) && item[pos].Kind == sqlcheck.TokWord && !colConstraintKeywords[tokUpper(item[pos])] {
		pos++
	}
	if pos > typeStart {
		// Optional type arguments (e.g. VARCHAR(255) or DECIMAL(10, 2))
		typeEnd := pos - 1
		if pos < len(item) && item[pos].Kind == sqlcheck.TokPunct && item[pos].Val == "(" {
			closeIdx, err := matchParenToken(item, pos)
			if err != nil {
				return err
			}
			typeEnd = closeIdx
			pos = closeIdx + 1
		}
		col.Type = strings.TrimSpace(origSQL[item[typeStart].Start:item[typeEnd].End])
	}

	// Column constraints
	for pos < len(item) {
		var cName string
		if tokUpper(item[pos]) == "CONSTRAINT" {
			if pos+1 >= len(item) || !isIdentOrWord(item[pos+1]) {
				return fmt.Errorf("expected constraint name on column %q", col.Name)
			}
			cName = item[pos+1].Val
			pos += 2
			if pos >= len(item) {
				return fmt.Errorf("incomplete CONSTRAINT on column %q", col.Name)
			}
		}
		kw := tokUpper(item[pos])
		switch kw {
		case "NOT":
			if pos+1 >= len(item) || tokUpper(item[pos+1]) != "NULL" {
				return fmt.Errorf("expected NULL after NOT on column %q", col.Name)
			}
			col.Null = false
			pos += 2
			if pos < len(item) && tokUpper(item[pos]) == "ON" {
				return fmt.Errorf("ON CONFLICT not supported on NOT NULL")
			}
		case "NULL":
			col.Null = true
			pos++
		case "PRIMARY":
			if pos+1 >= len(item) || tokUpper(item[pos+1]) != "KEY" {
				return fmt.Errorf("expected KEY after PRIMARY on column %q", col.Name)
			}
			pos += 2
			if pos < len(item) && tokUpper(item[pos]) == "ASC" {
				pos++
			} else if pos < len(item) && tokUpper(item[pos]) == "DESC" {
				return fmt.Errorf("PRIMARY KEY DESC not supported")
			}
			if pos < len(item) && tokUpper(item[pos]) == "ON" {
				return fmt.Errorf("ON CONFLICT not supported on PRIMARY KEY")
			}
			if pos < len(item) && tokUpper(item[pos]) == "AUTOINCREMENT" {
				col.Identity = &schema.IdentitySpec{Generation: "AUTOINCREMENT"}
				pos++
			}
			tbl.PrimaryKey = &schema.PrimaryKey{Name: cName, Columns: []string{col.Name}}
		case "UNIQUE":
			pos++
			if pos < len(item) && tokUpper(item[pos]) == "ON" {
				return fmt.Errorf("ON CONFLICT not supported on UNIQUE")
			}
			tbl.Indexes = append(tbl.Indexes, &schema.Index{
				Name:       cName,
				Unique:     true,
				Parts:      []schema.IndexPart{{Column: col.Name}},
				Extensions: map[string]any{"sqlite.constraint": "unique"},
			})
		case "CHECK":
			pos++
			closeIdx, err := matchParenToken(item, pos)
			if err != nil {
				return err
			}
			expr := strings.TrimSpace(origSQL[item[pos].End:item[closeIdx].Start])
			tbl.Checks = append(tbl.Checks, &schema.Check{Name: cName, Expr: expr})
			pos = closeIdx + 1
		case "DEFAULT":
			pos++
			if pos >= len(item) {
				return fmt.Errorf("incomplete DEFAULT on column %q", col.Name)
			}
			if item[pos].Kind == sqlcheck.TokPunct && item[pos].Val == "(" {
				closeIdx, err := matchParenToken(item, pos)
				if err != nil {
					return err
				}
				col.Default = strings.TrimSpace(origSQL[item[pos].Start:item[closeIdx].End])
				pos = closeIdx + 1
			} else if item[pos].Kind == sqlcheck.TokPunct && (item[pos].Val == "-" || item[pos].Val == "+") && pos+1 < len(item) && item[pos+1].Kind == sqlcheck.TokNumber {
				col.Default = item[pos].Val + item[pos+1].Raw
				pos += 2
			} else {
				col.Default = item[pos].Raw
				pos++
			}
		case "COLLATE":
			if pos+1 >= len(item) || !isIdentOrWord(item[pos+1]) {
				return fmt.Errorf("expected collation name on column %q", col.Name)
			}
			col.Collation = strings.ToUpper(item[pos+1].Val)
			pos += 2
		case "REFERENCES":
			refTbl, refCols, onDel, onUpd, deferrable, nextPos, err := parseFKClauses(item, pos+1)
			if err != nil {
				return err
			}
			fk := &schema.ForeignKey{
				Name:       cName,
				Columns:    []string{col.Name},
				RefTable:   refTbl,
				RefColumns: refCols,
				OnUpdate:   onUpd,
				OnDelete:   onDel,
			}
			tbl.ForeignKeys = append(tbl.ForeignKeys, fk)
			setFKDeferrable(tbl, fk, deferrable)
			pos = nextPos
		case "GENERATED":
			if pos+2 >= len(item) || tokUpper(item[pos+1]) != "ALWAYS" || tokUpper(item[pos+2]) != "AS" {
				return fmt.Errorf("expected GENERATED ALWAYS AS on column %q", col.Name)
			}
			pos += 3
			closeIdx, err := matchParenToken(item, pos)
			if err != nil {
				return err
			}
			expr := strings.TrimSpace(origSQL[item[pos].End:item[closeIdx].Start])
			pos = closeIdx + 1
			genType := "VIRTUAL"
			if pos < len(item) && (tokUpper(item[pos]) == "STORED" || tokUpper(item[pos]) == "VIRTUAL") {
				genType = tokUpper(item[pos])
				pos++
			}
			col.Generated = &schema.GeneratedSpec{Expr: expr, Type: genType}
		case "AS":
			pos++
			closeIdx, err := matchParenToken(item, pos)
			if err != nil {
				return err
			}
			expr := strings.TrimSpace(origSQL[item[pos].End:item[closeIdx].Start])
			pos = closeIdx + 1
			genType := "VIRTUAL"
			if pos < len(item) && (tokUpper(item[pos]) == "STORED" || tokUpper(item[pos]) == "VIRTUAL") {
				genType = tokUpper(item[pos])
				pos++
			}
			col.Generated = &schema.GeneratedSpec{Expr: expr, Type: genType}
		default:
			return fmt.Errorf("unsupported column constraint %q on column %q", item[pos].Val, col.Name)
		}
	}

	tbl.Columns = append(tbl.Columns, col)
	return nil
}

// parseSQLiteCreateIndex parses a SQLite CREATE [UNIQUE] INDEX statement into *schema.Index (Parte B1 + B6).
func parseSQLiteCreateIndex(origSQL string) (tblName string, idx *schema.Index, err error) {
	toks, err := sqlcheck.Tokenize("sqlite", origSQL)
	if err != nil {
		return "", nil, fmt.Errorf("tokenize CREATE INDEX: %w", err)
	}
	for len(toks) > 0 && toks[len(toks)-1].Kind == sqlcheck.TokPunct && toks[len(toks)-1].Val == ";" {
		toks = toks[:len(toks)-1]
	}
	if len(toks) < 6 || tokUpper(toks[0]) != "CREATE" {
		return "", nil, fmt.Errorf("not a CREATE INDEX statement")
	}
	pos := 1
	unique := false
	if pos < len(toks) && tokUpper(toks[pos]) == "UNIQUE" {
		unique = true
		pos++
	}
	if pos >= len(toks) || tokUpper(toks[pos]) != "INDEX" {
		return "", nil, fmt.Errorf("expected INDEX keyword")
	}
	pos++
	if pos+2 < len(toks) && tokUpper(toks[pos]) == "IF" && tokUpper(toks[pos+1]) == "NOT" && tokUpper(toks[pos+2]) == "EXISTS" {
		pos += 3
	}
	if pos >= len(toks) || !isIdentOrWord(toks[pos]) {
		return "", nil, fmt.Errorf("expected index name")
	}
	idxName := toks[pos].Val
	pos++
	if pos+1 < len(toks) && toks[pos].Kind == sqlcheck.TokPunct && toks[pos].Val == "." && isIdentOrWord(toks[pos+1]) {
		idxName = toks[pos+1].Val
		pos += 2
	}
	if pos >= len(toks) || tokUpper(toks[pos]) != "ON" {
		return "", nil, fmt.Errorf("expected ON in CREATE INDEX")
	}
	pos++
	if pos >= len(toks) || !isIdentOrWord(toks[pos]) {
		return "", nil, fmt.Errorf("expected table name in CREATE INDEX")
	}
	tblName = toks[pos].Val
	pos++
	closeIdx, err := matchParenToken(toks, pos)
	if err != nil {
		return "", nil, err
	}
	var parts []schema.IndexPart
	for _, p := range splitTopLevelCommas(toks[pos+1 : closeIdx]) {
		ip, err := parseIndexPartTokens(origSQL, p)
		if err != nil {
			return "", nil, err
		}
		parts = append(parts, ip)
	}
	pos = closeIdx + 1
	var whereExpr string
	if pos < len(toks) {
		if tokUpper(toks[pos]) != "WHERE" || pos+1 >= len(toks) {
			return "", nil, fmt.Errorf("unsupported trailing clause in CREATE INDEX: %q", toks[pos].Val)
		}
		whereExpr = strings.TrimSpace(origSQL[toks[pos+1].Start:toks[len(toks)-1].End])
	}
	return tblName, &schema.Index{
		Name:   idxName,
		Unique: unique,
		Parts:  parts,
		Where:  whereExpr,
	}, nil
}
