package sqlite

import (
	"fmt"
	"sort"
	"strings"

	"stratum/pkg/plan"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

// parseSQLiteCreateView parses a SQLite CREATE VIEW statement from sqlite_schema.sql
// into a schema.View, extracting optional column aliases (in Extensions["sqlite.view_columns"])
// and the SELECT definition body.
func parseSQLiteCreateView(schemaName, name, rawSQL string) (*schema.View, error) {
	toks, err := sqlcheck.Tokenize("sqlite", rawSQL)
	if err != nil {
		return nil, fmt.Errorf("view %q: tokenize: %w", name, err)
	}
	if len(toks) < 4 {
		return nil, fmt.Errorf("view %q: DDL muito curta", name)
	}
	i := 0
	if !tokIsWord(toks[i], "CREATE") {
		return nil, fmt.Errorf("view %q: esperado CREATE", name)
	}
	i++
	if i < len(toks) && (tokIsWord(toks[i], "TEMP") || tokIsWord(toks[i], "TEMPORARY")) {
		i++
	}
	if i >= len(toks) || !tokIsWord(toks[i], "VIEW") {
		return nil, fmt.Errorf("view %q: esperado VIEW", name)
	}
	i++
	if i+2 < len(toks) && tokIsWord(toks[i], "IF") && tokIsWord(toks[i+1], "NOT") && tokIsWord(toks[i+2], "EXISTS") {
		i += 3
	}
	// Skip [schema.]view_name
	if i >= len(toks) {
		return nil, fmt.Errorf("view %q: nome ausente", name)
	}
	i++
	if i+1 < len(toks) && toks[i].Kind == sqlcheck.TokPunct && toks[i].Val == "." {
		i += 2
	}

	// Optional column list: (col1, col2, ...)
	var viewCols []string
	if i < len(toks) && toks[i].Kind == sqlcheck.TokPunct && toks[i].Val == "(" {
		closeIdx, mErr := matchParenToken(toks, i)
		if mErr != nil {
			return nil, fmt.Errorf("view %q: lista de colunas desbalanceada: %w", name, mErr)
		}
		for j := i + 1; j < closeIdx; j++ {
			if toks[j].Kind == sqlcheck.TokPunct && toks[j].Val == "," {
				continue
			}
			viewCols = append(viewCols, toks[j].Val)
		}
		i = closeIdx + 1
	}

	if i >= len(toks) || !tokIsWord(toks[i], "AS") {
		return nil, fmt.Errorf("view %q: esperado AS antes do SELECT", name)
	}
	i++
	if i >= len(toks) {
		return nil, fmt.Errorf("view %q: corpo SELECT vazio", name)
	}
	body := strings.TrimSpace(rawSQL[toks[i].Start:])
	body = strings.TrimRight(body, " \t\r\n;")
	if body == "" {
		return nil, fmt.Errorf("view %q: corpo SELECT vazio", name)
	}

	v := &schema.View{
		Name:       name,
		Schema:     schemaName,
		Definition: body,
	}
	if len(viewCols) > 0 {
		v.Extensions = map[string]any{
			"sqlite.view_columns": viewCols,
		}
	}
	return v, nil
}

// isFromClauseTerminator returns true if a keyword terminates a FROM comma-join list.
func isFromClauseTerminator(tk sqlcheck.Token) bool {
	if tk.Kind != sqlcheck.TokWord {
		return false
	}
	switch strings.ToUpper(tk.Val) {
	case "WHERE", "JOIN", "LEFT", "RIGHT", "FULL", "INNER", "OUTER", "CROSS", "NATURAL",
		"GROUP", "ORDER", "HAVING", "LIMIT", "OFFSET", "UNION", "EXCEPT", "INTERSECT",
		"WINDOW", "VALUES", "ON", "USING", "SET", "INTO", "RETURNING":
		return true
	}
	return false
}

// extractViewDeps scans SELECT tokens for FROM/JOIN relation references
// (including comma-joins like `FROM a, b`), excluding CTE names declared in WITH [RECURSIVE] clauses.
func extractViewDeps(toks []sqlcheck.Token) []string {
	ctes := make(map[string]bool)
	// Collect CTE names declared in WITH [RECURSIVE] <cte> [(...)] AS (...)
	for i := 0; i < len(toks); i++ {
		if !tokIsWord(toks[i], "WITH") {
			continue
		}
		j := i + 1
		if j < len(toks) && tokIsWord(toks[j], "RECURSIVE") {
			j++
		}
		for j < len(toks) {
			if toks[j].Kind != sqlcheck.TokWord && toks[j].Kind != sqlcheck.TokIdent {
				break
			}
			cteName := strings.ToLower(toks[j].Val)
			j++
			// Optional CTE column list (...)
			if j < len(toks) && toks[j].Kind == sqlcheck.TokPunct && toks[j].Val == "(" {
				if closeIdx, err := matchParenToken(toks, j); err == nil {
					j = closeIdx + 1
				} else {
					break
				}
			}
			if j >= len(toks) || !tokIsWord(toks[j], "AS") {
				break
			}
			j++
			// Optional MATERIALIZED / NOT MATERIALIZED
			if j < len(toks) && tokIsWord(toks[j], "NOT") {
				j++
			}
			if j < len(toks) && tokIsWord(toks[j], "MATERIALIZED") {
				j++
			}
			if j >= len(toks) || toks[j].Kind != sqlcheck.TokPunct || toks[j].Val != "(" {
				break
			}
			ctes[cteName] = true
			closeIdx, err := matchParenToken(toks, j)
			if err != nil {
				break
			}
			j = closeIdx + 1
			if j < len(toks) && toks[j].Kind == sqlcheck.TokPunct && toks[j].Val == "," {
				j++
				continue
			}
			break
		}
	}

	seen := make(map[string]bool)
	var deps []string
	recordRef := func(ref string) {
		low := strings.ToLower(ref)
		if ctes[low] || seen[low] {
			return
		}
		seen[low] = true
		deps = append(deps, ref)
	}

	// parseTableRef parses `[schema.]rel` starting at idx, records it if not a subquery,
	// and returns the next token index after the relation name (and optional table-valued function args).
	parseTableRef := func(idx int) int {
		if idx >= len(toks) {
			return idx
		}
		// Subquery: (SELECT ...) — skip to matching ')' so outer comma-join loop continues cleanly;
		// inner FROM/JOIN inside the subquery will be visited by the main outer loop.
		if toks[idx].Kind == sqlcheck.TokPunct && toks[idx].Val == "(" {
			if closeIdx, err := matchParenToken(toks, idx); err == nil {
				return closeIdx + 1
			}
			return idx + 1
		}
		if toks[idx].Kind != sqlcheck.TokWord && toks[idx].Kind != sqlcheck.TokIdent {
			return idx
		}
		ref := toks[idx].Val
		next := idx + 1
		// Handle schema.relation
		if next+1 < len(toks) && toks[next].Kind == sqlcheck.TokPunct && toks[next].Val == "." {
			if toks[next+1].Kind == sqlcheck.TokWord || toks[next+1].Kind == sqlcheck.TokIdent {
				ref = toks[next+1].Val
				next += 2
			}
		}
		// If followed by '(', it's a table-valued function call like json_each(...)
		if next < len(toks) && toks[next].Kind == sqlcheck.TokPunct && toks[next].Val == "(" {
			if closeIdx, err := matchParenToken(toks, next); err == nil {
				return closeIdx + 1
			}
			return next + 1
		}
		recordRef(ref)
		return next
	}

	for i := 0; i+1 < len(toks); i++ {
		if tokIsWord(toks[i], "JOIN") {
			parseTableRef(i + 1)
			continue
		}
		if !tokIsWord(toks[i], "FROM") {
			continue
		}
		j := parseTableRef(i + 1)
		// Handle comma-joins: FROM a [AS x], b [y], (SELECT ...) sub, c
		for j < len(toks) {
			if toks[j].Kind == sqlcheck.TokPunct && (toks[j].Val == ")" || toks[j].Val == ";") {
				break
			}
			if isFromClauseTerminator(toks[j]) {
				break
			}
			// Optional alias: [AS] alias
			if tokIsWord(toks[j], "AS") {
				j += 2
				continue
			}
			if toks[j].Kind == sqlcheck.TokPunct && toks[j].Val == "," {
				j = parseTableRef(j + 1)
				continue
			}
			// Optional INDEXED BY <name> / NOT INDEXED
			if tokIsWord(toks[j], "NOT") && j+1 < len(toks) && tokIsWord(toks[j+1], "INDEXED") {
				j += 2
				continue
			}
			if tokIsWord(toks[j], "INDEXED") && j+2 < len(toks) && tokIsWord(toks[j+1], "BY") {
				j += 3
				continue
			}
			// Bare alias token (ident or non-terminator word)
			if toks[j].Kind == sqlcheck.TokWord || toks[j].Kind == sqlcheck.TokIdent {
				j++
				continue
			}
			break
		}
	}
	sort.Strings(deps)
	return deps
}

// parseSQLiteCreateTrigger parses a SQLite CREATE TRIGGER statement from sqlite_schema.sql
// into a schema.Trigger.
func parseSQLiteCreateTrigger(schemaName, name, tblName, rawSQL string) (*schema.Trigger, error) {
	toks, err := sqlcheck.Tokenize("sqlite", rawSQL)
	if err != nil {
		return nil, fmt.Errorf("trigger %q: tokenize: %w", name, err)
	}
	if len(toks) < 6 {
		return nil, fmt.Errorf("trigger %q: DDL muito curta", name)
	}
	i := 0
	if !tokIsWord(toks[i], "CREATE") {
		return nil, fmt.Errorf("trigger %q: esperado CREATE", name)
	}
	i++
	if i < len(toks) && (tokIsWord(toks[i], "TEMP") || tokIsWord(toks[i], "TEMPORARY")) {
		i++
	}
	if i >= len(toks) || !tokIsWord(toks[i], "TRIGGER") {
		return nil, fmt.Errorf("trigger %q: esperado TRIGGER", name)
	}
	i++
	if i+2 < len(toks) && tokIsWord(toks[i], "IF") && tokIsWord(toks[i+1], "NOT") && tokIsWord(toks[i+2], "EXISTS") {
		i += 3
	}
	// Skip [schema.]trigger_name
	if i >= len(toks) {
		return nil, fmt.Errorf("trigger %q: nome ausente", name)
	}
	i++
	if i+1 < len(toks) && toks[i].Kind == sqlcheck.TokPunct && toks[i].Val == "." {
		i += 2
	}

	// Timing: BEFORE | AFTER | INSTEAD OF (default in SQLite is BEFORE)
	timing := "BEFORE"
	if i < len(toks) {
		if tokIsWord(toks[i], "BEFORE") {
			timing = "BEFORE"
			i++
		} else if tokIsWord(toks[i], "AFTER") {
			timing = "AFTER"
			i++
		} else if tokIsWord(toks[i], "INSTEAD") && i+1 < len(toks) && tokIsWord(toks[i+1], "OF") {
			timing = "INSTEAD OF"
			i += 2
		}
	}

	// Event: INSERT | DELETE | UPDATE [OF col1, col2, ...]
	if i >= len(toks) {
		return nil, fmt.Errorf("trigger %q: evento ausente", name)
	}
	eventStart := toks[i].Start
	var eventName string
	if tokIsWord(toks[i], "INSERT") || tokIsWord(toks[i], "DELETE") {
		eventName = strings.ToUpper(toks[i].Val)
		i++
	} else if tokIsWord(toks[i], "UPDATE") {
		i++
		if i < len(toks) && tokIsWord(toks[i], "OF") {
			i++
			var cols []string
			for i < len(toks) && !tokIsWord(toks[i], "ON") {
				if toks[i].Kind == sqlcheck.TokPunct && toks[i].Val == "," {
					i++
					continue
				}
				cols = append(cols, toks[i].Val)
				i++
			}
			if i >= len(toks) {
				return nil, fmt.Errorf("trigger %q: esperado ON após UPDATE OF", name)
			}
			if len(cols) > 0 {
				eventName = "UPDATE OF " + strings.Join(cols, ", ")
			} else {
				eventName = strings.TrimSpace(rawSQL[eventStart:toks[i].Start])
			}
		} else {
			eventName = "UPDATE"
		}
	} else {
		return nil, fmt.Errorf("trigger %q: evento inesperado %q", name, toks[i].Val)
	}

	if i >= len(toks) || !tokIsWord(toks[i], "ON") {
		return nil, fmt.Errorf("trigger %q: esperado ON", name)
	}
	i++
	if i >= len(toks) {
		return nil, fmt.Errorf("trigger %q: nome da tabela após ON ausente", name)
	}
	targetTbl := toks[i].Val
	i++
	if i+1 < len(toks) && toks[i].Kind == sqlcheck.TokPunct && toks[i].Val == "." {
		targetTbl = toks[i+1].Val
		i += 2
	}
	if tblName == "" {
		tblName = targetTbl
	}
	if i >= len(toks) {
		return nil, fmt.Errorf("trigger %q: corpo BEGIN...END ausente", name)
	}

	// Validate BEGIN...END using tokens (tolerating trailing SQL comments after END).
	bodyToks := toks[i:]
	for len(bodyToks) > 0 && bodyToks[len(bodyToks)-1].Kind == sqlcheck.TokPunct && bodyToks[len(bodyToks)-1].Val == ";" {
		bodyToks = bodyToks[:len(bodyToks)-1]
	}
	if len(bodyToks) < 2 {
		return nil, fmt.Errorf("trigger %q: corpo BEGIN...END inválido", name)
	}
	hasBegin := false
	for _, tk := range bodyToks {
		if tokIsWord(tk, "BEGIN") {
			hasBegin = true
			break
		}
	}
	if !hasBegin || !tokIsWord(bodyToks[len(bodyToks)-1], "END") {
		return nil, fmt.Errorf("trigger %q: corpo BEGIN...END inválido", name)
	}

	// Trim slice to end at the final END token so trailing comments/semicolons don't leak.
	lastEnd := bodyToks[len(bodyToks)-1].End
	body := strings.TrimSpace(rawSQL[toks[i].Start:lastEnd])
	if body == "" {
		return nil, fmt.Errorf("trigger %q: corpo BEGIN...END inválido", name)
	}

	return &schema.Trigger{
		Name:       name,
		Schema:     schemaName,
		Table:      tblName,
		Timing:     timing,
		Events:     []string{eventName},
		Definition: body,
	}, nil
}

// validateSQLiteTriggerEvent validates a SQLite trigger event string using the tokenizer:
// only INSERT, DELETE, UPDATE, or UPDATE OF <ident>(, <ident>)* are allowed.
func validateSQLiteTriggerEvent(ev string) (string, error) {
	if strings.ContainsRune(ev, 0) {
		return "", fmt.Errorf("%w: trigger event contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	toks, err := sqlcheck.Tokenize("sqlite", ev)
	if err != nil || len(toks) == 0 {
		return "", fmt.Errorf("%w: trigger event inválido %q", sqlcheck.ErrUnsafeSQLFragment, ev)
	}
	if len(toks) == 1 && (tokIsWord(toks[0], "INSERT") || tokIsWord(toks[0], "DELETE") || tokIsWord(toks[0], "UPDATE")) {
		return strings.ToUpper(toks[0].Val), nil
	}
	if len(toks) >= 3 && tokIsWord(toks[0], "UPDATE") && tokIsWord(toks[1], "OF") {
		var cols []string
		expectCol := true
		for j := 2; j < len(toks); j++ {
			tk := toks[j]
			if expectCol {
				if tk.Kind != sqlcheck.TokWord && tk.Kind != sqlcheck.TokIdent {
					return "", fmt.Errorf("%w: coluna inválida em UPDATE OF: %q", sqlcheck.ErrUnsafeSQLFragment, ev)
				}
				cols = append(cols, quoteIdent(tk.Val))
				expectCol = false
			} else {
				if tk.Kind != sqlcheck.TokPunct || tk.Val != "," {
					return "", fmt.Errorf("%w: separador inválido em UPDATE OF: %q", sqlcheck.ErrUnsafeSQLFragment, ev)
				}
				expectCol = true
			}
		}
		if expectCol || len(cols) == 0 {
			return "", fmt.Errorf("%w: lista de colunas incompleta em UPDATE OF: %q", sqlcheck.ErrUnsafeSQLFragment, ev)
		}
		return "UPDATE OF " + strings.Join(cols, ", "), nil
	}
	return "", fmt.Errorf("%w: evento de trigger não suportado %q", sqlcheck.ErrUnsafeSQLFragment, ev)
}

// validateSQLiteTriggerBody verifies that a trigger body has balanced BEGIN...END
// (accounting for nested CASE...END), no semicolons outside BEGIN...END, and zero
// trailing tokens after the closing END (preventing statement injection).
func validateSQLiteTriggerBody(def string) error {
	if strings.ContainsRune(def, 0) {
		return fmt.Errorf("%w: trigger body contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	toks, err := sqlcheck.Tokenize("sqlite", def)
	if err != nil || len(toks) == 0 {
		return fmt.Errorf("%w: trigger body inválido", sqlcheck.ErrUnsafeSQLFragment)
	}
	beginIdx := -1
	for i, tk := range toks {
		if tk.Kind == sqlcheck.TokPunct && tk.Val == ";" {
			return fmt.Errorf("%w: ponto-e-vírgula fora do bloco BEGIN...END do trigger", sqlcheck.ErrUnsafeSQLFragment)
		}
		if tokIsWord(tk, "BEGIN") {
			beginIdx = i
			break
		}
	}
	if beginIdx < 0 {
		return fmt.Errorf("%w: corpo de trigger sem bloco BEGIN...END", sqlcheck.ErrUnsafeSQLFragment)
	}
	depth := 1
	endIdx := -1
	for i := beginIdx + 1; i < len(toks); i++ {
		if tokIsWord(toks[i], "CASE") || tokIsWord(toks[i], "BEGIN") {
			depth++
		} else if tokIsWord(toks[i], "END") {
			depth--
			if depth == 0 {
				endIdx = i
				break
			}
		}
	}
	if endIdx < 0 || depth != 0 {
		return fmt.Errorf("%w: bloco BEGIN...END desbalanceado no trigger", sqlcheck.ErrUnsafeSQLFragment)
	}
	if endIdx != len(toks)-1 {
		return fmt.Errorf("%w: tokens extras após END no corpo do trigger", sqlcheck.ErrUnsafeSQLFragment)
	}
	return nil
}

// buildCreateViewSQL renders a SQLite CREATE VIEW statement.
func buildCreateViewSQL(v *schema.View) (string, error) {
	if v == nil || strings.TrimSpace(v.Name) == "" {
		return "", fmt.Errorf("sqlite: view sem nome")
	}
	if strings.ContainsRune(v.Name, 0) || strings.ContainsRune(v.Definition, 0) {
		return "", fmt.Errorf("%w: view contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	def := strings.TrimRight(strings.TrimSpace(v.Definition), " \t\r\n;")
	if def == "" {
		return "", fmt.Errorf("sqlite: view %q com definição vazia", v.Name)
	}
	toks, err := sqlcheck.Tokenize("sqlite", def)
	if err != nil || len(toks) == 0 {
		return "", fmt.Errorf("%w: definição de view %q inválida", sqlcheck.ErrUnsafeSQLFragment, v.Name)
	}
	for _, tk := range toks {
		if tk.Kind == sqlcheck.TokPunct && tk.Val == ";" {
			return "", fmt.Errorf("%w: definição da view %q contém múltiplos statements (';')", sqlcheck.ErrUnsafeSQLFragment, v.Name)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE VIEW %s", quoteIdent(v.Name))
	if cols := getViewColumns(v); len(cols) > 0 {
		qcols := make([]string, len(cols))
		for i, c := range cols {
			if strings.ContainsRune(c, 0) {
				return "", fmt.Errorf("%w: view column contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
			}
			qcols[i] = quoteIdent(c)
		}
		fmt.Fprintf(&b, " (%s)", strings.Join(qcols, ", "))
	}
	sep := ";"
	if allToks, tErr := sqlcheck.TokenizeAll("sqlite", def); tErr == nil && len(allToks) > 0 {
		last := allToks[len(allToks)-1]
		if last.Kind == sqlcheck.TokComment && strings.HasPrefix(strings.TrimSpace(last.Val), "--") {
			sep = "\n;"
		}
	}
	fmt.Fprintf(&b, " AS %s%s", def, sep)
	return b.String(), nil
}

func getViewColumns(v *schema.View) []string {
	if v == nil || v.Extensions == nil {
		return nil
	}
	switch raw := v.Extensions["sqlite.view_columns"].(type) {
	case []string:
		return raw
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func buildDropViewSQL(name string) string {
	return fmt.Sprintf("DROP VIEW %s;", quoteIdent(name))
}

// buildCreateTriggerSQL renders a SQLite CREATE TRIGGER statement.
func buildCreateTriggerSQL(trg *schema.Trigger) (string, error) {
	if trg == nil || strings.TrimSpace(trg.Name) == "" {
		return "", fmt.Errorf("sqlite: trigger sem nome")
	}
	if strings.ContainsRune(trg.Name, 0) || strings.ContainsRune(trg.Table, 0) {
		return "", fmt.Errorf("%w: trigger identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	timing := strings.ToUpper(strings.TrimSpace(trg.Timing))
	if timing == "" {
		timing = "BEFORE"
	}
	switch timing {
	case "BEFORE", "AFTER", "INSTEAD OF":
	default:
		return "", fmt.Errorf("sqlite: trigger %q timing inválido %q", trg.Name, trg.Timing)
	}
	if len(trg.Events) != 1 || strings.TrimSpace(trg.Events[0]) == "" {
		return "", fmt.Errorf("sqlite: trigger %q deve ter exatamente 1 evento (INSERT/UPDATE/DELETE)", trg.Name)
	}
	safeEvent, err := validateSQLiteTriggerEvent(trg.Events[0])
	if err != nil {
		return "", fmt.Errorf("sqlite: trigger %q: %w", trg.Name, err)
	}
	def := strings.TrimRight(strings.TrimSpace(trg.Definition), " \t\r\n;")
	if def == "" {
		return "", fmt.Errorf("sqlite: trigger %q com corpo vazio", trg.Name)
	}
	if err := validateSQLiteTriggerBody(def); err != nil {
		return "", fmt.Errorf("sqlite: trigger %q: %w", trg.Name, err)
	}
	return fmt.Sprintf("CREATE TRIGGER %s %s %s ON %s %s;",
		quoteIdent(trg.Name), timing, safeEvent, quoteIdent(trg.Table), def), nil
}

func buildDropTriggerSQL(name string) string {
	return fmt.Sprintf("DROP TRIGGER %s;", quoteIdent(name))
}

// sortViewsTopo performs a deterministic Kahn topological sort on views using v.Deps
// (and dynamically extracted FROM/JOIN dependencies from v.Definition), returning an error on cycles
// including single-view self-cycles.
func sortViewsTopo(views []*schema.View) ([]*schema.View, error) {
	if len(views) == 0 {
		return views, nil
	}
	byLower := make(map[string]*schema.View, len(views))
	inDeg := make(map[string]int, len(views))
	adj := make(map[string][]string, len(views))
	for _, v := range views {
		lk := strings.ToLower(v.Name)
		byLower[lk] = v
		inDeg[lk] = 0
	}
	for _, v := range views {
		lk := strings.ToLower(v.Name)
		deps := v.Deps
		if len(deps) == 0 && strings.TrimSpace(v.Definition) != "" {
			if toks, err := sqlcheck.Tokenize("sqlite", v.Definition); err == nil {
				deps = extractViewDeps(toks)
			}
		}
		seenDep := make(map[string]bool)
		for _, d := range deps {
			dl := strings.ToLower(d)
			if dl == lk {
				return nil, fmt.Errorf("sqlite: ciclo de dependência detectado na view %q", v.Name)
			}
			if _, isView := byLower[dl]; isView && !seenDep[dl] {
				seenDep[dl] = true
				adj[dl] = append(adj[dl], lk)
				inDeg[lk]++
			}
		}
	}
	var ready []string
	for lk, deg := range inDeg {
		if deg == 0 {
			ready = append(ready, lk)
		}
	}
	sort.Strings(ready)

	out := make([]*schema.View, 0, len(views))
	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		out = append(out, byLower[cur])
		for _, nxt := range adj[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				ready = append(ready, nxt)
				sort.Strings(ready)
			}
		}
	}
	if len(out) != len(views) {
		var cyclic []string
		for lk, deg := range inDeg {
			if deg > 0 {
				cyclic = append(cyclic, byLower[lk].Name)
			}
		}
		sort.Strings(cyclic)
		return nil, fmt.Errorf("sqlite: ciclo de dependência detectado entre views: %s", strings.Join(cyclic, ", "))
	}
	return out, nil
}

// normalizeSQLiteBody normalizes a SQLite view/trigger SQL body by tokenizing and
// collapsing whitespace and identifier/keyword casing so semantically identical definitions match.
func normalizeSQLiteBody(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), " \t\r\n;")
	toks, err := sqlcheck.Tokenize("sqlite", s)
	if err != nil || len(toks) == 0 {
		return strings.Join(strings.Fields(s), " ")
	}
	parts := make([]string, 0, len(toks))
	for _, tk := range toks {
		switch tk.Kind {
		case sqlcheck.TokWord, sqlcheck.TokIdent:
			parts = append(parts, strings.ToLower(tk.Val))
		default:
			parts = append(parts, tk.Val)
		}
	}
	return strings.Join(parts, " ")
}

func (hooks) NormalizeSQL(raw string) string {
	return normalizeSQLiteBody(raw)
}

// orderSQLiteChangesWithViews orders view drops (reverse topological) and view adds
// (topological via Kahn's algorithm) relative to table operations so views never fail
// on missing dependencies, and rejects cyclic view dependencies fail-closed.
func orderSQLiteChangesWithViews(changes []plan.Change) ([]plan.Change, error) {
	var dropViews, addViews, other []plan.Change
	for _, ch := range changes {
		switch ch.Kind {
		case plan.ChangeDropView:
			dropViews = append(dropViews, ch)
		case plan.ChangeAddView:
			addViews = append(addViews, ch)
		default:
			other = append(other, ch)
		}
	}
	if len(dropViews) == 0 && len(addViews) == 0 {
		return changes, nil
	}
	if len(addViews) >= 1 {
		vs := make([]*schema.View, 0, len(addViews))
		byLower := make(map[string]plan.Change, len(addViews))
		for _, ch := range addViews {
			if v, ok := ch.Payload.(*schema.View); ok && v != nil {
				vs = append(vs, v)
				byLower[strings.ToLower(v.Name)] = ch
			}
		}
		sorted, err := sortViewsTopo(vs)
		if err != nil {
			return nil, err
		}
		reordered := make([]plan.Change, 0, len(sorted))
		for _, v := range sorted {
			reordered = append(reordered, byLower[strings.ToLower(v.Name)])
		}
		addViews = reordered
	}
	if len(dropViews) > 1 {
		vs := make([]*schema.View, 0, len(dropViews))
		byLower := make(map[string]plan.Change, len(dropViews))
		for _, ch := range dropViews {
			if v, ok := ch.Payload.(*schema.View); ok && v != nil {
				vs = append(vs, v)
				byLower[strings.ToLower(v.Name)] = ch
			}
		}
		if len(vs) == len(dropViews) {
			if sorted, err := sortViewsTopo(vs); err == nil {
				reordered := make([]plan.Change, 0, len(sorted))
				for i := len(sorted) - 1; i >= 0; i-- {
					reordered = append(reordered, byLower[strings.ToLower(sorted[i].Name)])
				}
				dropViews = reordered
			}
		}
	}
	out := make([]plan.Change, 0, len(changes))
	out = append(out, dropViews...)
	out = append(out, other...)
	out = append(out, addViews...)
	return out, nil
}

func tokIsWord(tk sqlcheck.Token, word string) bool {
	return tk.Kind == sqlcheck.TokWord && strings.EqualFold(tk.Val, word)
}
