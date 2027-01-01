package diff

import (
	"fmt"
	"sort"
	"strings"

	"stratum/pkg/plan"
	"stratum/pkg/schema"
)

// Extended ChangeKind values for PostgreSQL advanced schema objects (G6).
// Defined here without modifying the frozen pkg/plan contract.
const (
	ChangeAddEnum                 plan.ChangeKind = "add_enum"
	ChangeAlterEnumAddValue       plan.ChangeKind = "alter_enum_add_value"
	ChangeDropEnum                plan.ChangeKind = "drop_enum"
	ChangeAddMaterializedView     plan.ChangeKind = "add_materialized_view"
	ChangeDropMaterializedView    plan.ChangeKind = "drop_materialized_view"
	ChangeAddFunction             plan.ChangeKind = "add_function"
	ChangeDropFunction            plan.ChangeKind = "drop_function"
	ChangeAddProcedure            plan.ChangeKind = "add_procedure"
	ChangeDropProcedure           plan.ChangeKind = "drop_procedure"
	ChangeAddSequence             plan.ChangeKind = "add_sequence"
	ChangeAlterSequence           plan.ChangeKind = "alter_sequence"
	ChangeDropSequence            plan.ChangeKind = "drop_sequence"
	ChangeAddExtension            plan.ChangeKind = "add_extension"
	ChangeAlterExtension          plan.ChangeKind = "alter_extension"
	ChangeDropExtension           plan.ChangeKind = "drop_extension"
	ChangeEnableRLS               plan.ChangeKind = "enable_rls"
	ChangeDisableRLS              plan.ChangeKind = "disable_rls"
	ChangeAddRLSPolicy            plan.ChangeKind = "add_rls_policy"
	ChangeDropRLSPolicy           plan.ChangeKind = "drop_rls_policy"
	ChangeAddRole                 plan.ChangeKind = "add_role"
	ChangeAlterRole               plan.ChangeKind = "alter_role"
	ChangeDropRole                plan.ChangeKind = "drop_role"
	ChangeAlterConstraintEnforced plan.ChangeKind = "alter_constraint_enforced"
)

// ConstraintEnforceChange is the payload for ChangeAlterConstraintEnforced (PG-13B).
type ConstraintEnforceChange struct {
	Kind     string // "foreign_key" | "check"
	Name     string
	Enforced bool
}

// EnumValueAdd represents a single value to insert into an existing PostgreSQL ENUM via ALTER TYPE ADD VALUE.
type EnumValueAdd struct {
	Value  string
	Before string // empty means append at end
}

// EnumAddValues is the payload for ChangeAlterEnumAddValue (PG-08B).
type EnumAddValues struct {
	Enum *schema.EnumType
	Adds []EnumValueAdd
}

// computeEnumAdds checks whether fromVals is an ordered subsequence of toVals.
// If so, it returns the exact sequence of ALTER TYPE ... ADD VALUE operations
// (with optional BEFORE target) that transforms fromVals into toVals without
// dropping and recreating the enum type.
func computeEnumAdds(fromVals, toVals []string) ([]EnumValueAdd, bool) {
	if len(toVals) <= len(fromVals) {
		return nil, false
	}
	seen := make(map[string]bool, len(toVals))
	for _, v := range toVals {
		if seen[v] {
			return nil, false
		}
		seen[v] = true
	}
	fi := 0
	var adds []EnumValueAdd
	for ti := 0; ti < len(toVals); ti++ {
		if fi < len(fromVals) && toVals[ti] == fromVals[fi] {
			fi++
			continue
		}
		before := ""
		if fi < len(fromVals) {
			before = fromVals[fi]
		}
		adds = append(adds, EnumValueAdd{Value: toVals[ti], Before: before})
	}
	if fi != len(fromVals) {
		return nil, false
	}
	return adds, len(adds) > 0
}

// normalizeFuncArgs normalizes PostgreSQL function argument lists into canonical
// identity type signatures so that e.g. "a int, b varchar(20)" matches "integer, character varying".
func normalizeFuncArgs(args string) string {
	args = strings.TrimSpace(args)
	if args == "" {
		return ""
	}
	// Split by top-level commas (respecting parentheses and single-quoted string defaults)
	var parts []string
	depth := 0
	inSingle := false
	start := 0
	for i := 0; i < len(args); i++ {
		ch := args[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(args) && args[i+1] == '\'' {
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(args[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, strings.TrimSpace(args[start:]))

	normParts := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		// Strip DEFAULT ... (allowing ')' directly before DEFAULT) or = ...
		if idx := findDefaultKeywordIdx(part); idx >= 0 {
			part = strings.TrimSpace(part[:idx])
		} else if idx := strings.Index(part, "="); idx >= 0 {
			part = strings.TrimSpace(part[:idx])
		}
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		mode := ""
		switch strings.ToUpper(fields[0]) {
		case "IN":
			fields = fields[1:]
		case "INOUT", "VARIADIC":
			mode = strings.ToLower(fields[0]) + " "
			fields = fields[1:]
		case "OUT":
			// OUT parameters are not part of PostgreSQL function identity arguments.
			continue
		}
		if len(fields) == 0 {
			continue
		}
		// Strip length/precision modifiers like numeric(10, 2) or varchar(20) BEFORE splitting fields.
		rejoined := strings.Join(fields, " ")
		if paren := strings.Index(rejoined, "("); paren >= 0 {
			if closeP := strings.LastIndex(rejoined, ")"); closeP > paren {
				rejoined = strings.TrimSpace(rejoined[:paren] + rejoined[closeP+1:])
			}
		}
		fields = strings.Fields(rejoined)
		if len(fields) == 0 {
			continue
		}
		// Drop leading parameter name when present (unless tokens form a multi-word PG type like "double precision", "character varying", "time with time zone").
		if len(fields) >= 2 {
			f0 := strings.ToLower(fields[0])
			f1 := strings.ToLower(fields[1])
			isMultiWordType := (f0 == "double" && f1 == "precision") ||
				(f0 == "character" && f1 == "varying") ||
				(f0 == "bit" && f1 == "varying") ||
				((f0 == "time" || f0 == "timestamp") && (f1 == "with" || f1 == "without"))
			if !isMultiWordType {
				fields = fields[1:]
			}
		}
		typeStr := strings.ToLower(strings.Join(fields, " "))
		// Extract array suffix [] before alias normalization
		arraySuffix := ""
		for strings.HasSuffix(typeStr, "[]") {
			arraySuffix += "[]"
			typeStr = strings.TrimSpace(strings.TrimSuffix(typeStr, "[]"))
		}
		switch typeStr {
		case "int", "int4":
			typeStr = "integer"
		case "int2":
			typeStr = "smallint"
		case "int8":
			typeStr = "bigint"
		case "bool":
			typeStr = "boolean"
		case "varchar":
			typeStr = "character varying"
		case "char":
			typeStr = "character"
		case "float4":
			typeStr = "real"
		case "float8":
			typeStr = "double precision"
		case "decimal":
			typeStr = "numeric"
		case "timestamp":
			typeStr = "timestamp without time zone"
		case "time":
			typeStr = "time without time zone"
		case "timestamptz":
			typeStr = "timestamp with time zone"
		case "timetz":
			typeStr = "time with time zone"
		}
		normParts = append(normParts, mode+typeStr+arraySuffix)
	}
	return strings.Join(normParts, ", ")
}

func funcKey(name, args string) string {
	return name + "(" + normalizeFuncArgs(args) + ")"
}

// diffSchemaPreTableObjects returns changes that MUST run BEFORE table creation
// (extensions, enums, sequences, functions, procedures).
func diffSchemaPreTableObjects(sname string, fs, ts, ofs, ots *schema.Schema, ci bool) (preAdds []plan.Change, postDrops []plan.Change) {
	// 1. DBExtensions
	fromExts := map[string]*schema.DBExtension{}
	toExts := map[string]*schema.DBExtension{}
	origFromExts := map[string]*schema.DBExtension{}
	origToExts := map[string]*schema.DBExtension{}
	if fs != nil {
		for _, e := range fs.DBExtensions {
			fromExts[normID(e.Name, ci)] = e
		}
	}
	if ts != nil {
		for _, e := range ts.DBExtensions {
			toExts[normID(e.Name, ci)] = e
		}
	}
	if ofs != nil {
		for _, e := range ofs.DBExtensions {
			origFromExts[normID(e.Name, ci)] = e
		}
	}
	if ots != nil {
		for _, e := range ots.DBExtensions {
			origToExts[normID(e.Name, ci)] = e
		}
	}
	for _, k := range unionSortedKeys(fromExts, toExts) {
		fe, te := fromExts[k], toExts[k]
		pfe, pte := fe, te
		if ov := origFromExts[k]; ov != nil {
			pfe = ov
		}
		if ov := origToExts[k]; ov != nil {
			pte = ov
		}
		switch {
		case fe == nil && te != nil:
			preAdds = append(preAdds, plan.Change{Kind: ChangeAddExtension, Schema: sname, ObjectName: pte.Name, Payload: pte})
		case fe != nil && te == nil:
			postDrops = append(postDrops, plan.Change{Kind: ChangeDropExtension, Schema: sname, ObjectName: pfe.Name, Destructive: true, Payload: pfe})
		case !equalNoPos(fe, te):
			preAdds = append(preAdds, plan.Change{Kind: ChangeAlterExtension, Schema: sname, ObjectName: pte.Name, Payload: pte})
		}
	}

	// 2. Enums (PG-08A / PG-08B)
	fromEnums := map[string]*schema.EnumType{}
	toEnums := map[string]*schema.EnumType{}
	origFromEnums := map[string]*schema.EnumType{}
	origToEnums := map[string]*schema.EnumType{}
	if fs != nil {
		for _, e := range fs.Enums {
			fromEnums[normID(e.Name, ci)] = e
		}
	}
	if ts != nil {
		for _, e := range ts.Enums {
			toEnums[normID(e.Name, ci)] = e
		}
	}
	if ofs != nil {
		for _, e := range ofs.Enums {
			origFromEnums[normID(e.Name, ci)] = e
		}
	}
	if ots != nil {
		for _, e := range ots.Enums {
			origToEnums[normID(e.Name, ci)] = e
		}
	}
	for _, k := range unionSortedKeys(fromEnums, toEnums) {
		fe, te := fromEnums[k], toEnums[k]
		pfe, pte := fe, te
		if ov := origFromEnums[k]; ov != nil {
			pfe = ov
		}
		if ov := origToEnums[k]; ov != nil {
			pte = ov
		}
		switch {
		case fe == nil && te != nil:
			preAdds = append(preAdds, plan.Change{Kind: ChangeAddEnum, Schema: sname, ObjectName: pte.Name, Payload: pte})
		case fe != nil && te == nil:
			postDrops = append(postDrops, plan.Change{Kind: ChangeDropEnum, Schema: sname, ObjectName: pfe.Name, Destructive: true, Payload: pfe})
		case !equalNoPos(fe, te):
			if adds, ok := computeEnumAdds(fe.Values, te.Values); ok {
				preAdds = append(preAdds, plan.Change{
					Kind:       ChangeAlterEnumAddValue,
					Schema:     sname,
					ObjectName: pte.Name,
					Payload:    EnumAddValues{Enum: pte, Adds: adds},
				})
			} else {
				preAdds = append(preAdds,
					plan.Change{Kind: ChangeDropEnum, Schema: sname, ObjectName: pfe.Name, Destructive: true, Payload: pfe},
					plan.Change{Kind: ChangeAddEnum, Schema: sname, ObjectName: pte.Name, Payload: pte},
				)
			}
		}
	}

	// 3. Sequences (PG-09F)
	fromSeqs := map[string]*schema.Sequence{}
	toSeqs := map[string]*schema.Sequence{}
	origFromSeqs := map[string]*schema.Sequence{}
	origToSeqs := map[string]*schema.Sequence{}
	if fs != nil {
		for _, sq := range fs.Sequences {
			fromSeqs[normID(sq.Name, ci)] = sq
		}
	}
	if ts != nil {
		for _, sq := range ts.Sequences {
			toSeqs[normID(sq.Name, ci)] = sq
		}
	}
	if ofs != nil {
		for _, sq := range ofs.Sequences {
			origFromSeqs[normID(sq.Name, ci)] = sq
		}
	}
	if ots != nil {
		for _, sq := range ots.Sequences {
			origToSeqs[normID(sq.Name, ci)] = sq
		}
	}
	for _, k := range unionSortedKeys(fromSeqs, toSeqs) {
		fq, tq := fromSeqs[k], toSeqs[k]
		pfq, ptq := fq, tq
		if ov := origFromSeqs[k]; ov != nil {
			pfq = ov
		}
		if ov := origToSeqs[k]; ov != nil {
			ptq = ov
		}
		switch {
		case fq == nil && tq != nil:
			preAdds = append(preAdds, plan.Change{Kind: ChangeAddSequence, Schema: sname, ObjectName: ptq.Name, Payload: ptq})
		case fq != nil && tq == nil:
			postDrops = append(postDrops, plan.Change{Kind: ChangeDropSequence, Schema: sname, ObjectName: pfq.Name, Destructive: true, Payload: pfq})
		case !equalNoPos(fq, tq):
			preAdds = append(preAdds, plan.Change{Kind: ChangeAlterSequence, Schema: sname, ObjectName: ptq.Name, Payload: ptq})
		}
	}

	// 4. Functions (PG-09D)
	fromFns := map[string]*schema.Function{}
	toFns := map[string]*schema.Function{}
	origFromFns := map[string]*schema.Function{}
	origToFns := map[string]*schema.Function{}
	if fs != nil {
		for _, fn := range fs.Functions {
			fromFns[funcKey(normID(fn.Name, ci), fn.Args)] = fn
		}
	}
	if ts != nil {
		for _, fn := range ts.Functions {
			toFns[funcKey(normID(fn.Name, ci), fn.Args)] = fn
		}
	}
	if ofs != nil {
		for _, fn := range ofs.Functions {
			origFromFns[funcKey(normID(fn.Name, ci), fn.Args)] = fn
		}
	}
	if ots != nil {
		for _, fn := range ots.Functions {
			origToFns[funcKey(normID(fn.Name, ci), fn.Args)] = fn
		}
	}
	for _, k := range unionSortedKeys(fromFns, toFns) {
		ff, tf := fromFns[k], toFns[k]
		pff, ptf := ff, tf
		if ov := origFromFns[k]; ov != nil {
			pff = ov
		}
		if ov := origToFns[k]; ov != nil {
			ptf = ov
		}
		switch {
		case ff == nil && tf != nil:
			preAdds = append(preAdds, plan.Change{Kind: ChangeAddFunction, Schema: sname, ObjectName: ptf.Name, Payload: ptf})
		case ff != nil && tf == nil:
			postDrops = append(postDrops, plan.Change{Kind: ChangeDropFunction, Schema: sname, ObjectName: pff.Name, Destructive: true, Payload: pff})
		case !equalNoPos(ff, tf):
			preAdds = append(preAdds,
				plan.Change{Kind: ChangeDropFunction, Schema: sname, ObjectName: pff.Name, Destructive: true, Payload: pff},
				plan.Change{Kind: ChangeAddFunction, Schema: sname, ObjectName: ptf.Name, Payload: ptf},
			)
		}
	}

	// 5. Procedures (PG-09E)
	fromProcs := map[string]*schema.Procedure{}
	toProcs := map[string]*schema.Procedure{}
	origFromProcs := map[string]*schema.Procedure{}
	origToProcs := map[string]*schema.Procedure{}
	if fs != nil {
		for _, pr := range fs.Procedures {
			fromProcs[funcKey(normID(pr.Name, ci), pr.Args)] = pr
		}
	}
	if ts != nil {
		for _, pr := range ts.Procedures {
			toProcs[funcKey(normID(pr.Name, ci), pr.Args)] = pr
		}
	}
	if ofs != nil {
		for _, pr := range ofs.Procedures {
			origFromProcs[funcKey(normID(pr.Name, ci), pr.Args)] = pr
		}
	}
	if ots != nil {
		for _, pr := range ots.Procedures {
			origToProcs[funcKey(normID(pr.Name, ci), pr.Args)] = pr
		}
	}
	for _, k := range unionSortedKeys(fromProcs, toProcs) {
		fp, tp := fromProcs[k], toProcs[k]
		pfp, ptp := fp, tp
		if ov := origFromProcs[k]; ov != nil {
			pfp = ov
		}
		if ov := origToProcs[k]; ov != nil {
			ptp = ov
		}
		switch {
		case fp == nil && tp != nil:
			preAdds = append(preAdds, plan.Change{Kind: ChangeAddProcedure, Schema: sname, ObjectName: ptp.Name, Payload: ptp})
		case fp != nil && tp == nil:
			postDrops = append(postDrops, plan.Change{Kind: ChangeDropProcedure, Schema: sname, ObjectName: pfp.Name, Destructive: true, Payload: pfp})
		case !equalNoPos(fp, tp):
			preAdds = append(preAdds,
				plan.Change{Kind: ChangeDropProcedure, Schema: sname, ObjectName: pfp.Name, Destructive: true, Payload: pfp},
				plan.Change{Kind: ChangeAddProcedure, Schema: sname, ObjectName: ptp.Name, Payload: ptp},
			)
		}
	}

	// Reverse postDrops so dependents are dropped before dependencies
	// (procedures -> functions -> sequences -> enums -> extensions).
	for i, j := 0, len(postDrops)-1; i < j; i, j = i+1, j-1 {
		postDrops[i], postDrops[j] = postDrops[j], postDrops[i]
	}
	return preAdds, postDrops
}

// diffSchemaMaterializedViews compares MaterializedViews (PG-09B).
func diffSchemaMaterializedViews(sname string, fs, ts, ofs, ots *schema.Schema, ci bool) []plan.Change {
	fromMVs := map[string]*schema.MaterializedView{}
	toMVs := map[string]*schema.MaterializedView{}
	origFromMVs := map[string]*schema.MaterializedView{}
	origToMVs := map[string]*schema.MaterializedView{}
	if fs != nil {
		for _, mv := range fs.MaterializedViews {
			fromMVs[normID(mv.Name, ci)] = mv
		}
	}
	if ts != nil {
		for _, mv := range ts.MaterializedViews {
			toMVs[normID(mv.Name, ci)] = mv
		}
	}
	if ofs != nil {
		for _, mv := range ofs.MaterializedViews {
			origFromMVs[normID(mv.Name, ci)] = mv
		}
	}
	if ots != nil {
		for _, mv := range ots.MaterializedViews {
			origToMVs[normID(mv.Name, ci)] = mv
		}
	}
	var out []plan.Change
	for _, k := range unionSortedKeys(fromMVs, toMVs) {
		fmv, tmv := fromMVs[k], toMVs[k]
		pfmv, ptmv := fmv, tmv
		if ov := origFromMVs[k]; ov != nil {
			pfmv = ov
		}
		if ov := origToMVs[k]; ov != nil {
			ptmv = ov
		}
		switch {
		case fmv == nil && tmv != nil:
			out = append(out, plan.Change{Kind: ChangeAddMaterializedView, Schema: sname, ObjectName: ptmv.Name, Payload: ptmv})
		case fmv != nil && tmv == nil:
			out = append(out, plan.Change{Kind: ChangeDropMaterializedView, Schema: sname, ObjectName: pfmv.Name, Destructive: true, Payload: pfmv})
		case !equalNoPos(fmv, tmv):
			fCopy := *fmv
			tCopy := *tmv
			fCopy.Indexes = nil
			tCopy.Indexes = nil
			if equalNoPos(&fCopy, &tCopy) {
				// Only indexes on the materialized view changed; diff indexes in place without dropping the MV.
				fromIdx := indexIndexes(fmv.Indexes)
				toIdx := indexIndexes(tmv.Indexes)
				origFromIdx := indexIndexes(pfmv.Indexes)
				origToIdx := indexIndexes(ptmv.Indexes)
				if ci {
					origFromIdx = make(map[string]*schema.Index, len(pfmv.Indexes))
					for k, v := range indexIndexes(pfmv.Indexes) {
						origFromIdx[strings.ToLower(k)] = v
					}
					origToIdx = make(map[string]*schema.Index, len(ptmv.Indexes))
					for k, v := range indexIndexes(ptmv.Indexes) {
						origToIdx[strings.ToLower(k)] = v
					}
				}
				for _, ik := range unionSortedKeys(fromIdx, toIdx) {
					fix, tix := fromIdx[ik], toIdx[ik]
					pfix, ptix := fix, tix
					if ov := origFromIdx[ik]; ov != nil {
						pfix = ov
					}
					if ov := origToIdx[ik]; ov != nil {
						ptix = ov
					}
					switch {
					case fix == nil && tix != nil:
						out = append(out, plan.Change{Kind: plan.ChangeAddIndex, Schema: sname, ParentName: ptmv.Name, ObjectName: ptix.Name, Payload: ptix})
					case fix != nil && tix == nil:
						out = append(out, plan.Change{Kind: plan.ChangeDropIndex, Schema: sname, ParentName: pfmv.Name, ObjectName: pfix.Name, Destructive: true, Payload: fix})
					case !equalNoPos(fix, tix):
						out = append(out,
							plan.Change{Kind: plan.ChangeDropIndex, Schema: sname, ParentName: pfmv.Name, ObjectName: pfix.Name, Destructive: true, Payload: fix},
							plan.Change{Kind: plan.ChangeAddIndex, Schema: sname, ParentName: ptmv.Name, ObjectName: ptix.Name, Payload: ptix},
						)
					}
				}
			} else {
				out = append(out,
					plan.Change{Kind: ChangeDropMaterializedView, Schema: sname, ObjectName: pfmv.Name, Destructive: true, Payload: pfmv},
					plan.Change{Kind: ChangeAddMaterializedView, Schema: sname, ObjectName: ptmv.Name, Payload: ptmv},
				)
			}
		}
	}
	return out
}

func simulatePGAdvancedChange(ch plan.Change, sc *schema.Schema, ci bool) bool {
	if sc == nil {
		return false
	}
	switch ch.Kind {
	case ChangeAddEnum:
		if e, ok := ch.Payload.(*schema.EnumType); ok && e != nil {
			sc.Enums = append(sc.Enums, e)
		}
		return true
	case ChangeAlterEnumAddValue:
		if ev, ok := ch.Payload.(EnumAddValues); ok && ev.Enum != nil {
			for i, e := range sc.Enums {
				if normID(e.Name, ci) == normID(ev.Enum.Name, ci) {
					sc.Enums[i] = ev.Enum
					break
				}
			}
		}
		return true
	case ChangeDropEnum:
		for i, e := range sc.Enums {
			if normID(e.Name, ci) == normID(ch.ObjectName, ci) {
				sc.Enums = append(sc.Enums[:i], sc.Enums[i+1:]...)
				break
			}
		}
		return true
	case ChangeAddMaterializedView:
		if mv, ok := ch.Payload.(*schema.MaterializedView); ok && mv != nil {
			sc.MaterializedViews = append(sc.MaterializedViews, mv)
		}
		return true
	case ChangeDropMaterializedView:
		for i, mv := range sc.MaterializedViews {
			if normID(mv.Name, ci) == normID(ch.ObjectName, ci) {
				sc.MaterializedViews = append(sc.MaterializedViews[:i], sc.MaterializedViews[i+1:]...)
				break
			}
		}
		return true
	case ChangeAddFunction:
		if fn, ok := ch.Payload.(*schema.Function); ok && fn != nil {
			sc.Functions = append(sc.Functions, fn)
		}
		return true
	case ChangeDropFunction:
		if fn, ok := ch.Payload.(*schema.Function); ok && fn != nil {
			want := funcKey(normID(fn.Name, ci), fn.Args)
			for i, cur := range sc.Functions {
				if funcKey(normID(cur.Name, ci), cur.Args) == want {
					sc.Functions = append(sc.Functions[:i], sc.Functions[i+1:]...)
					break
				}
			}
		}
		return true
	case ChangeAddProcedure:
		if pr, ok := ch.Payload.(*schema.Procedure); ok && pr != nil {
			sc.Procedures = append(sc.Procedures, pr)
		}
		return true
	case ChangeDropProcedure:
		if pr, ok := ch.Payload.(*schema.Procedure); ok && pr != nil {
			want := funcKey(normID(pr.Name, ci), pr.Args)
			for i, cur := range sc.Procedures {
				if funcKey(normID(cur.Name, ci), cur.Args) == want {
					sc.Procedures = append(sc.Procedures[:i], sc.Procedures[i+1:]...)
					break
				}
			}
		}
		return true
	case ChangeAddSequence:
		if sq, ok := ch.Payload.(*schema.Sequence); ok && sq != nil {
			sc.Sequences = append(sc.Sequences, sq)
		}
		return true
	case ChangeAlterSequence:
		if sq, ok := ch.Payload.(*schema.Sequence); ok && sq != nil {
			for i, cur := range sc.Sequences {
				if normID(cur.Name, ci) == normID(sq.Name, ci) {
					sc.Sequences[i] = sq
					break
				}
			}
		}
		return true
	case ChangeDropSequence:
		for i, sq := range sc.Sequences {
			if normID(sq.Name, ci) == normID(ch.ObjectName, ci) {
				sc.Sequences = append(sc.Sequences[:i], sc.Sequences[i+1:]...)
				break
			}
		}
		return true
	case ChangeAddExtension:
		if ex, ok := ch.Payload.(*schema.DBExtension); ok && ex != nil {
			sc.DBExtensions = append(sc.DBExtensions, ex)
		}
		return true
	case ChangeAlterExtension:
		if ex, ok := ch.Payload.(*schema.DBExtension); ok && ex != nil {
			for i, cur := range sc.DBExtensions {
				if normID(cur.Name, ci) == normID(ex.Name, ci) {
					sc.DBExtensions[i] = ex
					break
				}
			}
		}
		return true
	case ChangeDropExtension:
		for i, ex := range sc.DBExtensions {
			if normID(ex.Name, ci) == normID(ch.ObjectName, ci) {
				sc.DBExtensions = append(sc.DBExtensions[:i], sc.DBExtensions[i+1:]...)
				break
			}
		}
		return true
	case ChangeEnableRLS:
		for _, tbl := range sc.Tables {
			if normID(tbl.Name, ci) == normID(ch.ObjectName, ci) {
				tbl.RLSEnabled = true
				break
			}
		}
		return true
	case ChangeDisableRLS:
		for _, tbl := range sc.Tables {
			if normID(tbl.Name, ci) == normID(ch.ObjectName, ci) {
				tbl.RLSEnabled = false
				break
			}
		}
		return true
	case ChangeAddRLSPolicy:
		if pol, ok := ch.Payload.(*schema.RLSPolicy); ok && pol != nil {
			for _, tbl := range sc.Tables {
				if normID(tbl.Name, ci) == normID(ch.ParentName, ci) {
					tbl.RLSPolicies = append(tbl.RLSPolicies, pol)
					break
				}
			}
		}
		return true
	case ChangeDropRLSPolicy:
		for _, tbl := range sc.Tables {
			if normID(tbl.Name, ci) == normID(ch.ParentName, ci) {
				for i, p := range tbl.RLSPolicies {
					if normID(p.Name, ci) == normID(ch.ObjectName, ci) {
						tbl.RLSPolicies = append(tbl.RLSPolicies[:i], tbl.RLSPolicies[i+1:]...)
						break
					}
				}
				break
			}
		}
		return true
	case ChangeAlterConstraintEnforced:
		ce, ok := ch.Payload.(ConstraintEnforceChange)
		if !ok {
			return false
		}
		for _, tbl := range sc.Tables {
			if normID(tbl.Name, ci) != normID(ch.ParentName, ci) {
				continue
			}
			if ce.Kind == "foreign_key" {
				for _, fk := range tbl.ForeignKeys {
					if normID(fk.Name, ci) == normID(ce.Name, ci) {
						fk.NotEnforce = !ce.Enforced
						break
					}
				}
			} else if ce.Kind == "check" {
				for _, chk := range tbl.Checks {
					if normID(chk.Name, ci) == normID(ce.Name, ci) {
						chk.NotEnforce = !ce.Enforced
						break
					}
				}
			}
			break
		}
		return true
	}
	return false
}

// diffTableRLS compares RLSEnabled and RLSPolicies on an existing table (PG-10C).
func diffTableRLS(sname, tname string, ft, tt, oft, ott *schema.Table, ci bool) []plan.Change {
	var out []plan.Change
	if ft.RLSEnabled != tt.RLSEnabled {
		if tt.RLSEnabled {
			out = append(out, plan.Change{
				Kind:       ChangeEnableRLS,
				Schema:     sname,
				ObjectName: tname,
			})
		} else {
			out = append(out, plan.Change{
				Kind:        ChangeDisableRLS,
				Schema:      sname,
				ObjectName:  tname,
				Destructive: true,
			})
		}
	}
	fromPols := map[string]*schema.RLSPolicy{}
	toPols := map[string]*schema.RLSPolicy{}
	origFromPols := map[string]*schema.RLSPolicy{}
	origToPols := map[string]*schema.RLSPolicy{}
	for _, p := range ft.RLSPolicies {
		fromPols[normID(p.Name, ci)] = p
	}
	for _, p := range tt.RLSPolicies {
		toPols[normID(p.Name, ci)] = p
	}
	if oft != nil {
		for _, p := range oft.RLSPolicies {
			origFromPols[normID(p.Name, ci)] = p
		}
	}
	if ott != nil {
		for _, p := range ott.RLSPolicies {
			origToPols[normID(p.Name, ci)] = p
		}
	}
	for _, k := range unionSortedKeys(fromPols, toPols) {
		fp, tp := fromPols[k], toPols[k]
		pfp, ptp := fp, tp
		if ov := origFromPols[k]; ov != nil {
			pfp = ov
		}
		if ov := origToPols[k]; ov != nil {
			ptp = ov
		}
		switch {
		case fp == nil && tp != nil:
			out = append(out, plan.Change{
				Kind:       ChangeAddRLSPolicy,
				Schema:     sname,
				ParentName: tname,
				ObjectName: ptp.Name,
				Payload:    ptp,
			})
		case fp != nil && tp == nil:
			out = append(out, plan.Change{
				Kind:        ChangeDropRLSPolicy,
				Schema:      sname,
				ParentName:  tname,
				ObjectName:  pfp.Name,
				Destructive: true,
				Payload:     pfp,
			})
		case !equalNoPos(fp, tp):
			out = append(out,
				plan.Change{
					Kind:        ChangeDropRLSPolicy,
					Schema:      sname,
					ParentName:  tname,
					ObjectName:  pfp.Name,
					Destructive: true,
					Payload:     pfp,
				},
				plan.Change{
					Kind:       ChangeAddRLSPolicy,
					Schema:     sname,
					ParentName: tname,
					ObjectName: ptp.Name,
					Payload:    ptp,
				},
			)
		}
	}
	return out
}

// diffRealmRoles compares cluster-global roles when caps.ClusterGlobalObjects is true (PG-11).
func diffRealmRoles(from, to, origFrom, origTo *schema.Realm, ci bool) []plan.Change {
	fromRoles := map[string]*schema.Role{}
	toRoles := map[string]*schema.Role{}
	origFromRoles := map[string]*schema.Role{}
	origToRoles := map[string]*schema.Role{}
	if from != nil {
		for _, r := range from.Roles {
			fromRoles[normID(r.Name, ci)] = r
		}
	}
	if to != nil {
		for _, r := range to.Roles {
			toRoles[normID(r.Name, ci)] = r
		}
	}
	if origFrom != nil {
		for _, r := range origFrom.Roles {
			origFromRoles[normID(r.Name, ci)] = r
		}
	}
	if origTo != nil {
		for _, r := range origTo.Roles {
			origToRoles[normID(r.Name, ci)] = r
		}
	}
	var out []plan.Change
	for _, k := range unionSortedKeys(fromRoles, toRoles) {
		fr, tr := fromRoles[k], toRoles[k]
		pfr, ptr := fr, tr
		if ov := origFromRoles[k]; ov != nil {
			pfr = ov
		}
		if ov := origToRoles[k]; ov != nil {
			ptr = ov
		}
		switch {
		case fr == nil && tr != nil:
			out = append(out, plan.Change{Kind: ChangeAddRole, ObjectName: ptr.Name, Payload: ptr})
		case fr != nil && tr == nil:
			out = append(out, plan.Change{Kind: ChangeDropRole, ObjectName: pfr.Name, Destructive: true, Payload: pfr})
		case !equalNoPos(fr, tr):
			out = append(out, plan.Change{Kind: ChangeAlterRole, ObjectName: ptr.Name, Payload: ptr})
		}
	}
	return out
}

func simulateRealmRoleChange(ch plan.Change, sim *schema.Realm, ci bool) bool {
	switch ch.Kind {
	case ChangeAddRole:
		if r, ok := ch.Payload.(*schema.Role); ok && r != nil {
			sim.Roles = append(sim.Roles, r)
		}
		return true
	case ChangeAlterRole:
		if r, ok := ch.Payload.(*schema.Role); ok && r != nil {
			for i, cur := range sim.Roles {
				if normID(cur.Name, ci) == normID(r.Name, ci) {
					sim.Roles[i] = r
					break
				}
			}
		}
		return true
	case ChangeDropRole:
		for i, cur := range sim.Roles {
			if normID(cur.Name, ci) == normID(ch.ObjectName, ci) {
				sim.Roles = append(sim.Roles[:i], sim.Roles[i+1:]...)
				break
			}
		}
		return true
	}
	return false
}

func sortPGAdvancedSchema(sc *schema.Schema) {
	if sc == nil {
		return
	}
	sort.Slice(sc.Enums, func(i, j int) bool { return sc.Enums[i].Name < sc.Enums[j].Name })
	sort.Slice(sc.MaterializedViews, func(i, j int) bool { return sc.MaterializedViews[i].Name < sc.MaterializedViews[j].Name })
	sortByCanonicalKey(sc.Functions, func(fn *schema.Function) string { return funcKey(fn.Name, fn.Args) })
	sortByCanonicalKey(sc.Procedures, func(pr *schema.Procedure) string { return funcKey(pr.Name, pr.Args) })
	sort.Slice(sc.Sequences, func(i, j int) bool { return sc.Sequences[i].Name < sc.Sequences[j].Name })
	sort.Slice(sc.DBExtensions, func(i, j int) bool { return sc.DBExtensions[i].Name < sc.DBExtensions[j].Name })
}

func isDestructivePGAdvanced(kind plan.ChangeKind) bool {
	switch kind {
	case ChangeDropEnum, ChangeDropMaterializedView, ChangeDropFunction, ChangeDropProcedure, ChangeDropSequence, ChangeDropExtension, ChangeDisableRLS, ChangeDropRLSPolicy, ChangeDropRole:
		return true
	default:
		return false
	}
}

var _ = fmt.Sprintf

func findDefaultKeywordIdx(part string) int {
	upper := strings.ToUpper(part)
	const kw = "DEFAULT"
	for off := 0; off+len(kw) <= len(upper); {
		i := strings.Index(upper[off:], kw)
		if i < 0 {
			return -1
		}
		abs := off + i
		prevOK := abs == 0 || upper[abs-1] == ' ' || upper[abs-1] == '\t' || upper[abs-1] == '\n' || upper[abs-1] == ')'
		after := abs + len(kw)
		nextOK := after == len(upper) || upper[after] == ' ' || upper[after] == '\t' || upper[after] == '\n' || upper[after] == '(' || upper[after] == '\''
		if prevOK && nextOK {
			return abs
		}
		off = abs + 1
	}
	return -1
}
