package cli

import (
	"encoding/csv"
	"fmt"
	"path"
	"regexp"
	"strings"

	"stratum/pkg/config"
	"stratum/pkg/schema"
)

var reExcludeType = regexp.MustCompile(`\[type=([a-zA-Z_|]+)\]$`)

type filterPattern struct {
	raw   string
	parts []string        // 1..3 glob segments
	types map[string]bool // nil means any applicable type
}

var validFilterTypes = map[string]bool{
	"schema":  true,
	"table":   true,
	"view":    true,
	"trigger": true,
	"column":  true,
	"index":   true,
	"fk":      true,
	"check":   true,
}

func splitDotPattern(p string) ([]string, error) {
	var parts []string
	if !strings.ContainsRune(p, '"') {
		parts = strings.Split(p, ".")
	} else {
		r := csv.NewReader(strings.NewReader(p))
		r.Comma = '.'
		r.LazyQuotes = true
		var err error
		parts, err = r.Read()
		if err != nil {
			return nil, err
		}
	}
	if len(parts) == 0 || len(parts) > 3 {
		return nil, fmt.Errorf("padrão deve ter 1 a 3 segmentos separados por '.' (recebido %d)", len(parts))
	}
	for _, seg := range parts {
		if strings.TrimSpace(seg) == "" {
			return nil, fmt.Errorf("padrão contém segmento vazio em %q", p)
		}
	}
	return parts, nil
}

func parseFilterPatterns(flagName string, raw []string) ([]filterPattern, error) {
	out := make([]filterPattern, 0, len(raw))
	for _, item := range raw {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		var types map[string]bool
		if m := reExcludeType.FindStringSubmatch(s); len(m) == 2 {
			types = make(map[string]bool)
			for _, tk := range strings.Split(strings.ToLower(m[1]), "|") {
				tk = strings.TrimSpace(tk)
				if !validFilterTypes[tk] {
					return nil, fmt.Errorf("tipo inválido %q em %s %q (válidos: schema, table, view, trigger, column, index, fk, check)", tk, flagName, item)
				}
				types[tk] = true
			}
			s = strings.TrimSuffix(s, m[0])
		}
		parts, err := splitDotPattern(s)
		if err != nil {
			return nil, fmt.Errorf("padrão inválido em %s %q: %w", flagName, item, err)
		}
		for _, seg := range parts {
			if _, err := path.Match(seg, ""); err != nil {
				return nil, fmt.Errorf("padrão glob inválido em %s %q: %w", flagName, item, err)
			}
		}
		out = append(out, filterPattern{raw: item, parts: parts, types: types})
	}
	return out, nil
}

func (fp filterPattern) allowsType(t string) bool {
	if len(fp.types) == 0 {
		return true
	}
	return fp.types[t]
}

func globMatch(pattern, name string) bool {
	if !strings.ContainsAny(pattern, "*?[\\") {
		return pattern == name
	}
	ok, err := path.Match(pattern, name)
	return err == nil && ok
}

func (fp filterPattern) matchesSchema(schemaName string) bool {
	if len(fp.parts) == 1 && fp.types["schema"] {
		return globMatch(fp.parts[0], schemaName)
	}
	return false
}

func (fp filterPattern) matchesTable(schemaName, tableName string) bool {
	if !fp.allowsType("table") {
		return false
	}
	switch len(fp.parts) {
	case 1:
		// If explicitly typed as schema/column/index/fk/check, do not match table.
		if len(fp.types) > 0 && !fp.types["table"] {
			return false
		}
		return globMatch(fp.parts[0], tableName)
	case 2:
		// 2-part pattern "schema.table" matches a table ONLY when explicitly [type=table]
		// or when part[0] is the schema name (e.g. "main.users") and not a wildcard for table.col.
		if fp.types["table"] {
			return globMatch(fp.parts[0], schemaName) && globMatch(fp.parts[1], tableName)
		}
		if strings.EqualFold(fp.parts[0], schemaName) && !strings.ContainsAny(fp.parts[0], "*?[") {
			return globMatch(fp.parts[1], tableName)
		}
		return false
	default:
		return false
	}
}

func (fp filterPattern) matchesResource(schemaName, tableName, resName, resType string) bool {
	if !fp.allowsType(resType) {
		return false
	}
	switch len(fp.parts) {
	case 2:
		// If 2-part pattern targets schema.table (e.g. "main.users") without resource type,
		// do not misinterpret it as table.resource unless tableName actually equals schemaName.
		if len(fp.types) == 0 && strings.EqualFold(fp.parts[0], schemaName) && !strings.ContainsAny(fp.parts[0], "*?[") && !strings.EqualFold(tableName, schemaName) {
			return false
		}
		// table.resource (Atlas SQLite / single-schema convention: users.secret, users.s*, *.secret)
		return globMatch(fp.parts[0], tableName) && globMatch(fp.parts[1], resName)
	case 3:
		// schema.table.resource
		return globMatch(fp.parts[0], schemaName) && globMatch(fp.parts[1], tableName) && globMatch(fp.parts[2], resName)
	default:
		return false
	}
}

func matchesAnyTable(pats []filterPattern, schemaName, tableName string) bool {
	for _, p := range pats {
		if p.matchesTable(schemaName, tableName) {
			return true
		}
	}
	return false
}

func matchesAnyResource(pats []filterPattern, schemaName, tableName, resName, resType string) bool {
	for _, p := range pats {
		if p.matchesResource(schemaName, tableName, resName, resType) {
			return true
		}
	}
	return false
}

func hasResourcePatternForType(pats []filterPattern, resType string) bool {
	for _, p := range pats {
		if len(p.parts) >= 2 && p.allowsType(resType) {
			return true
		}
	}
	return false
}

func hasTableIncludePattern(pats []filterPattern, schemaName string) bool {
	for _, p := range pats {
		if len(p.parts) == 1 && p.allowsType("table") {
			return true
		}
		if len(p.parts) == 2 && p.types["table"] {
			return true
		}
		if len(p.parts) == 2 && len(p.types) == 0 && strings.EqualFold(p.parts[0], schemaName) && !strings.ContainsAny(p.parts[0], "*?[") {
			return true
		}
	}
	return false
}

func (fp filterPattern) matchesView(schemaName, viewName string) bool {
	if !fp.allowsType("view") {
		return false
	}
	switch len(fp.parts) {
	case 1:
		if len(fp.types) > 0 && !fp.types["view"] {
			return false
		}
		return globMatch(fp.parts[0], viewName)
	case 2:
		if fp.types["view"] {
			return globMatch(fp.parts[0], schemaName) && globMatch(fp.parts[1], viewName)
		}
		if strings.EqualFold(fp.parts[0], schemaName) && !strings.ContainsAny(fp.parts[0], "*?[") {
			return globMatch(fp.parts[1], viewName)
		}
		return false
	default:
		return false
	}
}

func matchesAnyView(pats []filterPattern, schemaName, viewName string) bool {
	for _, p := range pats {
		if p.matchesView(schemaName, viewName) {
			return true
		}
	}
	return false
}

func hasViewIncludePattern(pats []filterPattern, schemaName string) bool {
	for _, p := range pats {
		if len(p.parts) == 1 && p.allowsType("view") {
			return true
		}
		if len(p.parts) == 2 && p.types["view"] {
			return true
		}
		if len(p.parts) == 2 && len(p.types) == 0 && strings.EqualFold(p.parts[0], schemaName) && !strings.ContainsAny(p.parts[0], "*?[") {
			return true
		}
	}
	return false
}

func filterRealmStrict(r *schema.Realm, schemas, excludes, includes []string) (*schema.Realm, error) {
	return filterRealmStrictForDialect(r, "sqlite", schemas, excludes, includes)
}

func filterRealmStrictForDialect(r *schema.Realm, dialect string, schemas, excludes, includes []string) (*schema.Realm, error) {
	ci := !strings.EqualFold(dialect, "postgres")
	normIdent := func(s string) string {
		if ci {
			return strings.ToLower(s)
		}
		return s
	}
	if r == nil {
		r = &schema.Realm{Schemas: []*schema.Schema{{Name: "main"}}}
	}
	if len(schemas) == 0 && len(excludes) == 0 && len(includes) == 0 {
		return r, nil
	}
	excPats, err := parseFilterPatterns("--exclude", excludes)
	if err != nil {
		return nil, err
	}
	incPats, err := parseFilterPatterns("--include", includes)
	if err != nil {
		return nil, err
	}

	// Validate --schema / env.schemas: every requested schema must exist.
	avail := make(map[string]bool, len(r.Schemas))
	availNames := make([]string, 0, len(r.Schemas))
	for _, sc := range r.Schemas {
		avail[strings.ToLower(sc.Name)] = true
		availNames = append(availNames, sc.Name)
	}
	schemaSet := make(map[string]bool, len(schemas))
	for _, s := range schemas {
		ls := strings.ToLower(strings.TrimSpace(s))
		if ls == "" {
			continue
		}
		if !avail[ls] {
			return nil, fmt.Errorf("schema %q não encontrado (disponíveis: %s)", s, strings.Join(availNames, ", "))
		}
		schemaSet[ls] = true
	}

	hasSchemaInc := false
	for _, ip := range incPats {
		if len(ip.parts) == 1 && ip.types["schema"] {
			hasSchemaInc = true
			break
		}
	}
	matchesSchemaInc := func(scName string) bool {
		if !hasSchemaInc {
			return true
		}
		for _, ip := range incPats {
			if ip.matchesSchema(scName) {
				return true
			}
		}
		return false
	}

	out := &schema.Realm{Roles: r.Roles, Extensions: r.Extensions, CustomObjects: r.CustomObjects}
	for _, uo := range r.UnsupportedObjects {
		scName := uo.Schema
		if scName == "" && len(r.Schemas) == 1 {
			scName = r.Schemas[0].Name
		}
		if len(schemaSet) > 0 && scName != "" && !schemaSet[strings.ToLower(scName)] {
			continue
		}
		if scName != "" && !matchesSchemaInc(scName) {
			continue
		}
		excludedSchema := false
		for _, ep := range excPats {
			if scName != "" && ep.matchesSchema(scName) {
				excludedSchema = true
				break
			}
		}
		if excludedSchema {
			continue
		}
		if hasTableIncludePattern(incPats, scName) && !matchesAnyTable(incPats, scName, uo.Name) {
			continue
		}
		if matchesAnyTable(excPats, scName, uo.Name) {
			continue
		}
		out.UnsupportedObjects = append(out.UnsupportedObjects, uo)
	}
	hasColInc := hasResourcePatternForType(incPats, "column")
	hasIdxInc := hasResourcePatternForType(incPats, "index")
	hasFKInc := hasResourcePatternForType(incPats, "fk")
	hasChkInc := hasResourcePatternForType(incPats, "check")
	hasTrgInc := hasResourcePatternForType(incPats, "trigger")

	// Track excluded tables and columns across the entire realm for cross-schema & cross-table FK cascading.
	removedTables := make(map[string]map[string]bool)
	removedCols := make(map[string]map[string]map[string]bool)
	markRemovedTable := func(scName, tblName string) {
		sk := normIdent(scName)
		if removedTables[sk] == nil {
			removedTables[sk] = make(map[string]bool)
		}
		removedTables[sk][normIdent(tblName)] = true
	}
	markRemovedCols := func(scName, tblName string, rem map[string]bool) {
		sk := normIdent(scName)
		if removedCols[sk] == nil {
			removedCols[sk] = make(map[string]map[string]bool)
		}
		removedCols[sk][normIdent(tblName)] = rem
	}
	for _, sc := range r.Schemas {
		if len(schemaSet) > 0 && !schemaSet[strings.ToLower(sc.Name)] {
			for _, tbl := range sc.Tables {
				markRemovedTable(sc.Name, tbl.Name)
			}
			continue
		}
		if !matchesSchemaInc(sc.Name) {
			for _, tbl := range sc.Tables {
				markRemovedTable(sc.Name, tbl.Name)
			}
			continue
		}
		excludedSchema := false
		for _, ep := range excPats {
			if ep.matchesSchema(sc.Name) {
				excludedSchema = true
				break
			}
		}
		if excludedSchema {
			for _, tbl := range sc.Tables {
				markRemovedTable(sc.Name, tbl.Name)
			}
			continue
		}
		nsc := &schema.Schema{
			Name:              sc.Name,
			Enums:             sc.Enums,
			MaterializedViews: sc.MaterializedViews,
			Functions:         sc.Functions,
			Procedures:        sc.Procedures,
			Sequences:         sc.Sequences,
			DBExtensions:      sc.DBExtensions,
			Extensions:        sc.Extensions,
			CustomObjects:     sc.CustomObjects,
			Pos:               sc.Pos,
		}
		hasTblInc := hasTableIncludePattern(incPats, sc.Name)
		hasViewInc := hasViewIncludePattern(incPats, sc.Name)
		for _, uo := range sc.UnsupportedObjects {
			if hasTblInc && !matchesAnyTable(incPats, sc.Name, uo.Name) {
				continue
			}
			if matchesAnyTable(excPats, sc.Name, uo.Name) {
				continue
			}
			nsc.UnsupportedObjects = append(nsc.UnsupportedObjects, uo)
		}
		for _, tbl := range sc.Tables {
			if hasTblInc && !matchesAnyTable(incPats, sc.Name, tbl.Name) {
				markRemovedTable(sc.Name, tbl.Name)
				continue
			}
			if matchesAnyTable(excPats, sc.Name, tbl.Name) {
				markRemovedTable(sc.Name, tbl.Name)
				continue
			}
			ntbl := cloneTableShallow(tbl)
			rem := make(map[string]bool)

			// Filter columns
			var cols []*schema.Column
			for _, col := range tbl.Columns {
				if hasColInc && !matchesAnyResource(incPats, sc.Name, tbl.Name, col.Name, "column") {
					rem[normIdent(col.Name)] = true
					continue
				}
				if matchesAnyResource(excPats, sc.Name, tbl.Name, col.Name, "column") {
					rem[normIdent(col.Name)] = true
					continue
				}
				cols = append(cols, col)
			}
			// If column include patterns removed every column of a non-empty table, exclude the empty table too.
			if len(tbl.Columns) > 0 && len(cols) == 0 && hasColInc {
				markRemovedTable(sc.Name, tbl.Name)
				continue
			}
			ntbl.Columns = cols
			if len(rem) > 0 {
				markRemovedCols(sc.Name, tbl.Name, rem)
			}

			// Filter primary key if any PK column was excluded
			if ntbl.PrimaryKey != nil && len(rem) > 0 {
				var pkCols []string
				for _, c := range ntbl.PrimaryKey.Columns {
					if !rem[normIdent(c)] {
						pkCols = append(pkCols, c)
					}
				}
				if len(pkCols) == 0 {
					ntbl.PrimaryKey = nil
				} else {
					cpPK := *ntbl.PrimaryKey
					cpPK.Columns = pkCols
					ntbl.PrimaryKey = &cpPK
				}
			}

			// Filter indexes (explicit match + cascade from removed columns)
			var idxs []*schema.Index
			for _, idx := range tbl.Indexes {
				if hasIdxInc && !matchesAnyResource(incPats, sc.Name, tbl.Name, idx.Name, "index") {
					continue
				}
				if matchesAnyResource(excPats, sc.Name, tbl.Name, idx.Name, "index") {
					continue
				}
				if indexUsesRemovedCol(idx, rem, ci) {
					continue
				}
				idxs = append(idxs, idx)
			}
			ntbl.Indexes = idxs

			// Filter foreign keys (explicit match + cascade from local removed columns)
			var fks []*schema.ForeignKey
			for _, fk := range tbl.ForeignKeys {
				if hasFKInc && !matchesAnyResource(incPats, sc.Name, tbl.Name, fk.Name, "fk") {
					continue
				}
				if matchesAnyResource(excPats, sc.Name, tbl.Name, fk.Name, "fk") {
					continue
				}
				if fkUsesRemovedCol(fk.Columns, rem, ci) {
					continue
				}
				fks = append(fks, fk)
			}
			ntbl.ForeignKeys = fks

			// Filter checks (explicit match + cascade from removed columns)
			var chks []*schema.Check
			for _, chk := range tbl.Checks {
				if hasChkInc && !matchesAnyResource(incPats, sc.Name, tbl.Name, chk.Name, "check") {
					continue
				}
				if matchesAnyResource(excPats, sc.Name, tbl.Name, chk.Name, "check") {
					continue
				}
				if checkUsesRemovedCol(chk.Expr, rem, ci) {
					continue
				}
				chks = append(chks, chk)
			}
			ntbl.Checks = chks

			// Filter triggers
			var trgs []*schema.Trigger
			for _, trg := range tbl.Triggers {
				if hasTrgInc && !matchesAnyResource(incPats, sc.Name, tbl.Name, trg.Name, "trigger") {
					continue
				}
				if matchesAnyResource(excPats, sc.Name, tbl.Name, trg.Name, "trigger") {
					continue
				}
				trgs = append(trgs, trg)
			}
			ntbl.Triggers = trgs

			nsc.Tables = append(nsc.Tables, ntbl)
		}

		// Preserve and filter views
		for _, v := range sc.Views {
			if hasViewInc && !matchesAnyView(incPats, sc.Name, v.Name) {
				continue
			}
			if matchesAnyView(excPats, sc.Name, v.Name) {
				continue
			}
			nsc.Views = append(nsc.Views, v)
		}

		out.Schemas = append(out.Schemas, nsc)
	}

	// Realm-wide FK cascade: remove FKs referencing an excluded table or excluded column (same or cross-schema).
	if len(removedTables) > 0 || len(removedCols) > 0 {
		for _, nsc := range out.Schemas {
			for _, tbl := range nsc.Tables {
				var kept []*schema.ForeignKey
				for _, fk := range tbl.ForeignKeys {
					refSchema := normIdent(fk.RefSchema)
					if refSchema == "" {
						refSchema = normIdent(nsc.Name)
					}
					refTbl := normIdent(fk.RefTable)
					if removedTables[refSchema][refTbl] {
						continue
					}
					if refRem := removedCols[refSchema][refTbl]; len(refRem) > 0 && fkUsesRemovedCol(fk.RefColumns, refRem, ci) {
						continue
					}
					kept = append(kept, fk)
				}
				tbl.ForeignKeys = kept
			}
		}
	}
	return out, nil
}

func cloneTableShallow(t *schema.Table) *schema.Table {
	cp := *t
	if t.Extensions != nil {
		cp.Extensions = make(map[string]any, len(t.Extensions))
		for k, v := range t.Extensions {
			cp.Extensions[k] = v
		}
	}
	return &cp
}

func indexUsesRemovedCol(idx *schema.Index, rem map[string]bool, ci bool) bool {
	if len(rem) == 0 {
		return false
	}
	for _, p := range idx.Parts {
		if p.Column == "" {
			continue
		}
		k := p.Column
		if ci {
			k = strings.ToLower(k)
		}
		if rem[k] {
			return true
		}
	}
	return false
}

func checkUsesRemovedCol(expr string, rem map[string]bool, ci bool) bool {
	match := func(id string) bool {
		if ci {
			return rem[strings.ToLower(id)]
		}
		return rem[id]
	}
	if len(rem) == 0 || strings.TrimSpace(expr) == "" {
		return false
	}
	// Scan SQL identifiers outside single-quoted string literals.
	inSingle := false
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(expr) && expr[i+1] == '\'' {
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			continue
		}
		if ch == '"' || ch == '`' {
			q := ch
			start := i + 1
			for i++; i < len(expr) && expr[i] != q; i++ {
			}
			if i > start && match(expr[start:i]) {
				return true
			}
			continue
		}
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
			start := i
			for i+1 < len(expr) && ((expr[i+1] >= 'a' && expr[i+1] <= 'z') || (expr[i+1] >= 'A' && expr[i+1] <= 'Z') || (expr[i+1] >= '0' && expr[i+1] <= '9') || expr[i+1] == '_') {
				i++
			}
			if match(expr[start:i+1]) {
				return true
			}
		}
	}
	return false
}

func fkUsesRemovedCol(cols []string, rem map[string]bool, ci bool) bool {
	if len(rem) == 0 {
		return false
	}
	for _, c := range cols {
		k := c
		if ci {
			k = strings.ToLower(k)
		}
		if rem[k] {
			return true
		}
	}
	return false
}

// applyDiffSkipPolicy enforces atlas.hcl diff { skip { ... } } and rejects unsupported
// SQLite diff options (such as concurrent_index) instead of silently ignoring them.
func applyDiffSkipPolicy(dialect string, fromRealm, toRealm *schema.Realm, dc config.DiffConfig) error {
	if dc.ConcurrentIdx && !strings.EqualFold(dialect, "postgres") {
		return fmt.Errorf("diff.concurrent_index não é suportado no dialeto %q", dialect)
	}
	if !dc.SkipDropSchema && !dc.SkipDropTable && !dc.SkipDropColumn && !dc.SkipDropIndex && !dc.SkipDropFK {
		return nil
	}
	if fromRealm == nil || toRealm == nil {
		return nil
	}

	toSchemas := make(map[string]*schema.Schema, len(toRealm.Schemas))
	for _, sc := range toRealm.Schemas {
		toSchemas[strings.ToLower(sc.Name)] = sc
	}

	for _, fsc := range fromRealm.Schemas {
		tsc, ok := toSchemas[strings.ToLower(fsc.Name)]
		if !ok {
			if dc.SkipDropSchema {
				toRealm.Schemas = append(toRealm.Schemas, fsc)
				toSchemas[strings.ToLower(fsc.Name)] = fsc
			}
			continue
		}
		toTables := make(map[string]*schema.Table, len(tsc.Tables))
		for _, t := range tsc.Tables {
			toTables[strings.ToLower(t.Name)] = t
		}
		for _, ft := range fsc.Tables {
			tt, ok := toTables[strings.ToLower(ft.Name)]
			if !ok {
				if dc.SkipDropTable {
					tsc.Tables = append(tsc.Tables, ft)
					toTables[strings.ToLower(ft.Name)] = ft
				}
				continue
			}
			if dc.SkipDropColumn {
				toCols := make(map[string]bool, len(tt.Columns))
				for _, c := range tt.Columns {
					toCols[strings.ToLower(c.Name)] = true
				}
				for _, fc := range ft.Columns {
					if !toCols[strings.ToLower(fc.Name)] {
						tt.Columns = append(tt.Columns, fc)
						toCols[strings.ToLower(fc.Name)] = true
					}
				}
			}
			if dc.SkipDropIndex {
				toIdxs := make(map[string]bool, len(tt.Indexes))
				for _, ix := range tt.Indexes {
					toIdxs[strings.ToLower(ix.Name)] = true
				}
				for _, fix := range ft.Indexes {
					if !toIdxs[strings.ToLower(fix.Name)] {
						tt.Indexes = append(tt.Indexes, fix)
						toIdxs[strings.ToLower(fix.Name)] = true
					}
				}
			}
			if dc.SkipDropFK {
				toFKs := make(map[string]bool, len(tt.ForeignKeys))
				for _, fk := range tt.ForeignKeys {
					toFKs[fkSignature(fk)] = true
				}
				var tm map[string]string
				for _, ffk := range ft.ForeignKeys {
					sig := fkSignature(ffk)
					if !toFKs[sig] {
						tt.ForeignKeys = append(tt.ForeignKeys, ffk)
						toFKs[sig] = true
						// Copy deferrable metadata if present on fromTable (supporting map[string]string and map[string]any)
						if def := getFKDeferrableFromExt(ft.Extensions, sig); def != "" {
							if tm == nil {
								if tt.Extensions == nil {
									tt.Extensions = make(map[string]any)
								}
								tm = cloneStringMapFromExt(tt.Extensions["sqlite.fk_deferrable"])
							}
							tm[sig] = def
						}
					}
				}
				if tm != nil {
					tt.Extensions["sqlite.fk_deferrable"] = tm
				}
			}
		}
	}
	return nil
}

func fkSignature(fk *schema.ForeignKey) string {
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

func getFKDeferrableFromExt(ext map[string]any, sig string) string {
	if ext == nil {
		return ""
	}
	switch fm := ext["sqlite.fk_deferrable"].(type) {
	case map[string]string:
		return fm[sig]
	case map[string]any:
		if s, ok := fm[sig].(string); ok {
			return s
		}
	}
	return ""
}

func cloneStringMapFromExt(raw any) map[string]string {
	out := make(map[string]string)
	switch m := raw.(type) {
	case map[string]string:
		for k, v := range m {
			out[k] = v
		}
	case map[string]any:
		for k, v := range m {
			if s, ok := v.(string); ok {
				out[k] = s
			}
		}
	}
	return out
}
