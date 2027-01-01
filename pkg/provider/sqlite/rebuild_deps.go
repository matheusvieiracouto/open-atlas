package sqlite

import (
	"fmt"
	"sort"
	"strings"

	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

// dependentViewsForRebuild finds all views in fromRealm (that persist unchanged in toRealm)
// which depend directly or transitively on tableName — computing the transitive closure over
// ALL views in fromRealm (including views that are themselves modified) so an unchanged view
// depending on a modified view over tableName is never missed.
// Returns:
//   - dropOrder: reverse topological order (dependent views dropped before base views)
//   - createOrder: topological order (base views recreated before dependent views)
func dependentViewsForRebuild(fromRealm, toRealm *schema.Realm, tableName string) (dropOrder, createOrder []*schema.View, err error) {
	if fromRealm == nil || toRealm == nil {
		return nil, nil, nil
	}
	toViews := make(map[string]*schema.View)
	for _, sc := range toRealm.Schemas {
		for _, v := range sc.Views {
			toViews[strings.ToLower(v.Name)] = v
		}
	}

	unchanged := make(map[string]*schema.View)
	allDeps := make(map[string][]string)
	for _, sc := range fromRealm.Schemas {
		for _, fv := range sc.Views {
			key := strings.ToLower(fv.Name)
			toks, tErr := sqlcheck.Tokenize("sqlite", fv.Definition)
			if tErr != nil {
				return nil, nil, fmt.Errorf("tokenize view %q: %w", fv.Name, tErr)
			}
			allDeps[key] = extractViewDeps(toks)
			if tv, ok := toViews[key]; ok && normalizeSQLiteBody(fv.Definition) == normalizeSQLiteBody(tv.Definition) {
				unchanged[key] = tv
			}
		}
	}

	// Compute transitive closure over ALL views in fromRealm.
	target := strings.ToLower(tableName)
	affected := make(map[string]bool)
	changed := true
	for changed {
		changed = false
		for vName, vDeps := range allDeps {
			if affected[vName] {
				continue
			}
			for _, d := range vDeps {
				dl := strings.ToLower(d)
				if dl == target || affected[dl] {
					affected[vName] = true
					changed = true
					break
				}
			}
		}
	}

	var list []*schema.View
	for vName := range affected {
		if v, ok := unchanged[vName]; ok {
			list = append(list, v)
		}
	}
	if len(list) == 0 {
		return nil, nil, nil
	}
	sort.Slice(list, func(i, j int) bool {
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})
	ordered, err := sortViewsTopo(list)
	if err != nil {
		return nil, nil, err
	}
	rev := make([]*schema.View, len(ordered))
	for i := range ordered {
		rev[i] = ordered[len(ordered)-1-i]
	}
	return rev, ordered, nil
}

// externalTriggersReferencingTable finds all triggers attached to OTHER tables
// (tbl.Name != tableName) in fromRealm that persist unchanged in toRealm and whose body
// references tableName (SQL-08C). Dropping and recreating them during a 12-step rebuild
// guarantees SQLite re-validates their references against the rebuilt table.
func externalTriggersReferencingTable(fromRealm, toRealm *schema.Realm, tableName string) ([]*schema.Trigger, error) {
	if fromRealm == nil || toRealm == nil {
		return nil, nil
	}
	target := strings.ToLower(tableName)
	toTriggers := make(map[string]*schema.Trigger)
	for _, sc := range toRealm.Schemas {
		for _, tbl := range sc.Tables {
			if strings.EqualFold(tbl.Name, tableName) {
				continue
			}
			for _, trg := range tbl.Triggers {
				toTriggers[strings.ToLower(tbl.Name)+"."+strings.ToLower(trg.Name)] = trg
			}
		}
	}

	var out []*schema.Trigger
	for _, sc := range fromRealm.Schemas {
		for _, tbl := range sc.Tables {
			if strings.EqualFold(tbl.Name, tableName) {
				continue
			}
			for _, ftrg := range tbl.Triggers {
				key := strings.ToLower(tbl.Name) + "." + strings.ToLower(ftrg.Name)
				ttrg, ok := toTriggers[key]
				if !ok {
					continue
				}
				if normalizeSQLiteBody(ftrg.Definition) != normalizeSQLiteBody(ttrg.Definition) {
					continue
				}
				refs, err := triggerBodyReferencesTable(ttrg.Definition, target)
				if err != nil {
					return nil, fmt.Errorf("sqlite: analisar trigger externo %q em %q: %w", ttrg.Name, tbl.Name, err)
				}
				if refs {
					out = append(out, ttrg)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !strings.EqualFold(out[i].Table, out[j].Table) {
			return strings.ToLower(out[i].Table) < strings.ToLower(out[j].Table)
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func triggerBodyReferencesTable(body, targetLower string) (bool, error) {
	toks, err := sqlcheck.Tokenize("sqlite", body)
	if err != nil {
		return false, err
	}
	// Reuse extractViewDeps for FROM / JOIN / comma-join references (with CTE exclusion).
	for _, dep := range extractViewDeps(toks) {
		if strings.EqualFold(dep, targetLower) {
			return true, nil
		}
	}
	// Also check DML write targets: INSERT [OR ...] INTO <tbl>, REPLACE INTO <tbl>, UPDATE [OR ...] <tbl>
	for i := 0; i < len(toks); i++ {
		if toks[i].Kind != sqlcheck.TokWord {
			continue
		}
		w := strings.ToUpper(toks[i].Val)
		j := i + 1
		switch w {
		case "INTO":
			// INSERT INTO / REPLACE INTO
		case "UPDATE":
			if j+1 < len(toks) && tokIsWord(toks[j], "OR") {
				j += 2
			}
		default:
			continue
		}
		if j >= len(toks) {
			continue
		}
		// Handle schema.table
		if j+2 < len(toks) && toks[j+1].Kind == sqlcheck.TokPunct && toks[j+1].Val == "." {
			j += 2
		}
		if toks[j].Kind == sqlcheck.TokWord || toks[j].Kind == sqlcheck.TokIdent {
			if strings.EqualFold(toks[j].Val, targetLower) {
				return true, nil
			}
		}
	}
	return false, nil
}
