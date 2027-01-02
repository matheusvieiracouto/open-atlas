// Package diff implements the single canonical owner of schema diffing and
// plan generation (REQ-DIF-001, REQ-DIF-002).
package diff

import (
	"cmp"
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

// DefaultEngine implements diff comparison and plan generation.
type DefaultEngine struct{}

// NewEngine creates a DefaultEngine.
func NewEngine() *DefaultEngine {
	return &DefaultEngine{}
}

// Compare computes deterministic structural changes between from and to.
// General Rule (G1.3 Item 1):
//  1. Refuse nil ToState and any UnsupportedObjects fail-closed.
//  2. Normalize both sides (deep clone, strip Pos, normalize types/defaults via hooks, canonical sort).
//  3. Index unnamed or duplicate-named FKs/Indexes/Triggers by their full canonical definition.
//  4. ALWAYS apply computed changes to a copy of normalized `from`, re-normalize, and verify
//     equality with normalized `to`. Any leftover difference returns ErrUnhandledDifference.
func (e *DefaultEngine) Compare(
	_ context.Context,
	from, to *schema.Realm,
	hooks provider.DiffHooks,
	caps plan.Capabilities,
) ([]plan.Change, error) {
	if to == nil {
		return nil, fmt.Errorf("%w: target state (ToState) is nil; refusing to emit destructive drops", provider.ErrDestructiveBlocked)
	}
	if err := checkUnsupported(from); err != nil {
		return nil, err
	}
	if err := checkUnsupported(to); err != nil {
		return nil, err
	}
	if err := validateRealmUTF8(from); err != nil {
		return nil, err
	}
	if err := validateRealmUTF8(to); err != nil {
		return nil, err
	}

	origFrom := from
	if origFrom == nil {
		origFrom = &schema.Realm{}
	}
	origTo := to
	if origTo == nil {
		origTo = &schema.Realm{}
	}
	normFrom, err := normalizeRealm(origFrom, hooks)
	if err != nil {
		return nil, err
	}
	normTo, err := normalizeRealm(origTo, hooks)
	if err != nil {
		return nil, err
	}

	// Fast-path: identical normalized realms emit zero changes (after checking unhandled objects).
	if equalNoPos(normFrom, normTo) {
		for _, sc := range normFrom.Schemas {
			if err := checkUnhandledSchemaObjects(sc.Name, sc, caps); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}

	ci := isCaseInsensitive(hooks)
	fromSchemas := indexSchemas(normFrom)
	toSchemas := indexSchemas(normTo)
	origFromSchemas := indexSchemasCI(origFrom, ci)
	origToSchemas := indexSchemasCI(origTo, ci)

	var changes []plan.Change
	for _, sname := range unionSortedKeys(fromSchemas, toSchemas) {
		fs := fromSchemas[sname]
		ts := toSchemas[sname]
		ofs := origFromSchemas[sname]
		ots := origToSchemas[sname]
		if fs == nil && ts != nil {
			if err := checkUnhandledSchemaObjects(sname, ts, caps); err != nil {
				return nil, err
			}
			origTables := indexTablesCI(ots.Tables, ci)
			if caps.SupportsSchemas && sname != "" && sname != "public" && sname != "main" {
				changes = append(changes, plan.Change{
					Kind:       plan.ChangeAddSchema,
					Schema:     sname,
					ObjectName: sname,
					Payload:    ots,
				})
			}
			if caps.SupportsSchemas {
				preAdds, _ := diffSchemaPreTableObjects(sname, nil, ts, nil, ots, ci)
				changes = append(changes, preAdds...)
			}
			for _, tbl := range topoSortTables(ts.Tables, false, ci) {
				payloadTbl := tbl
				if ot := origTables[tbl.Name]; ot != nil {
					payloadTbl = ot
				}
				changes = append(changes, plan.Change{
					Kind:       plan.ChangeAddTable,
					Schema:     sname,
					ObjectName: tbl.Name,
					Payload:    payloadTbl,
				})
			}
			origViews := indexViewsCI(ots.Views, ci)
			for _, v := range topoSortViews(ts.Views, false, ci) {
				payloadV := v
				if ov := origViews[v.Name]; ov != nil {
					payloadV = ov
				}
				changes = append(changes, plan.Change{
					Kind:       plan.ChangeAddView,
					Schema:     sname,
					ObjectName: v.Name,
					Payload:    payloadV,
				})
			}
			if caps.SupportsSchemas {
				changes = append(changes, diffSchemaMaterializedViews(sname, nil, ts, nil, ots, ci)...)
			}
			continue
		}
		if fs != nil && ts == nil {
			if err := checkUnhandledSchemaObjects(sname, fs, caps); err != nil {
				return nil, err
			}
			if caps.SupportsSchemas {
				changes = append(changes, diffSchemaMaterializedViews(sname, fs, nil, ofs, nil, ci)...)
			}
			for _, v := range topoSortViews(fs.Views, true, ci) {
				changes = append(changes, plan.Change{
					Kind:        plan.ChangeDropView,
					Schema:      sname,
					ObjectName:  v.Name,
					Destructive: true,
					Payload:     v,
				})
			}
			for _, tbl := range topoSortTables(fs.Tables, true, ci) {
				changes = append(changes, plan.Change{
					Kind:        plan.ChangeDropTable,
					Schema:      sname,
					ObjectName:  tbl.Name,
					Destructive: true,
					Payload:     tbl,
				})
			}
			if caps.SupportsSchemas {
				_, postDrops := diffSchemaPreTableObjects(sname, fs, nil, ofs, nil, ci)
				changes = append(changes, postDrops...)
			}
			if caps.SupportsSchemas && sname != "" && sname != "public" && sname != "main" {
				changes = append(changes, plan.Change{
					Kind:        plan.ChangeDropSchema,
					Schema:      sname,
					ObjectName:  sname,
					Destructive: true,
					Payload:     fs,
				})
			}
			continue
		}

		if err := checkUnhandledSchemaObjects(sname, fs, caps); err != nil {
			return nil, err
		}
		if err := checkUnhandledSchemaObjects(sname, ts, caps); err != nil {
			return nil, err
		}
		var postDrops []plan.Change
		if caps.SupportsSchemas {
			var preAdds []plan.Change
			preAdds, postDrops = diffSchemaPreTableObjects(sname, fs, ts, ofs, ots, ci)
			changes = append(changes, preAdds...)
		}

		// Compare views: emit DROP VIEW before table changes, and CREATE VIEW after table changes
		// so views referencing newly created/altered tables succeed and dropped tables are not blocked.
		var postTableViewAdds []plan.Change
		var postTableMVAdds []plan.Change
		if caps.SupportsSchemas {
			for _, mvCh := range diffSchemaMaterializedViews(sname, fs, ts, ofs, ots, ci) {
				if mvCh.Kind == ChangeDropMaterializedView {
					changes = append(changes, mvCh)
				} else {
					postTableMVAdds = append(postTableMVAdds, mvCh)
				}
			}
		}
		fromViews := indexViews(fs.Views)
		toViews := indexViews(ts.Views)
		var origFromViews, origToViews map[string]*schema.View
		if ofs != nil {
			origFromViews = indexViewsCI(ofs.Views, ci)
		}
		if ots != nil {
			origToViews = indexViewsCI(ots.Views, ci)
		}
		var dropViewObjs []*schema.View
		var addViewObjs []*schema.View
		dropViewPayloads := make(map[string]*schema.View)
		addViewPayloads := make(map[string]*schema.View)
		for _, vname := range unionSortedKeys(fromViews, toViews) {
			fv, tv := fromViews[vname], toViews[vname]
			pfv, ptv := fv, tv
			if ov := origFromViews[vname]; ov != nil {
				pfv = ov
			}
			if ov := origToViews[vname]; ov != nil {
				ptv = ov
			}
			switch {
			case fv == nil && tv != nil:
				addViewObjs = append(addViewObjs, tv)
				addViewPayloads[tv.Name] = ptv
			case fv != nil && tv == nil:
				dropViewObjs = append(dropViewObjs, fv)
				dropViewPayloads[fv.Name] = pfv
			case !equalNoPos(fv, tv):
				dropViewObjs = append(dropViewObjs, fv)
				dropViewPayloads[fv.Name] = pfv
				addViewObjs = append(addViewObjs, tv)
				addViewPayloads[tv.Name] = ptv
			}
		}
		for _, fv := range topoSortViews(dropViewObjs, true, ci) {
			changes = append(changes, plan.Change{
				Kind:        plan.ChangeDropView,
				Schema:      sname,
				ObjectName:  fv.Name,
				Destructive: true,
				Payload:     dropViewPayloads[fv.Name],
			})
		}
		for _, tv := range topoSortViews(addViewObjs, false, ci) {
			postTableViewAdds = append(postTableViewAdds, plan.Change{
				Kind:       plan.ChangeAddView,
				Schema:     sname,
				ObjectName: tv.Name,
				Payload:    addViewPayloads[tv.Name],
			})
		}

		// Compare tables
		fromTables := indexTables(fs.Tables)
		toTables := indexTables(ts.Tables)
		var origFromTables, origToTables map[string]*schema.Table
		if ofs != nil {
			origFromTables = indexTablesCI(ofs.Tables, ci)
		}
		if ots != nil {
			origToTables = indexTablesCI(ots.Tables, ci)
		}
		// Emit added tables in FK topological order (parents before children)
		// and dropped tables in reverse FK topological order (children before parents).
		var addedTblObjs, droppedTblObjs []*schema.Table
		for _, tname := range unionSortedKeys(fromTables, toTables) {
			ft, tt := fromTables[tname], toTables[tname]
			if ft == nil && tt != nil {
				addedTblObjs = append(addedTblObjs, tt)
			} else if ft != nil && tt == nil {
				droppedTblObjs = append(droppedTblObjs, ft)
			}
		}
		for _, tt := range topoSortTables(addedTblObjs, false, ci) {
			payloadTbl := tt
			if ott := origToTables[tt.Name]; ott != nil {
				payloadTbl = ott
			}
			changes = append(changes, plan.Change{
				Kind:       plan.ChangeAddTable,
				Schema:     sname,
				ObjectName: tt.Name,
				Payload:    payloadTbl,
			})
		}
		for _, ft := range topoSortTables(droppedTblObjs, true, ci) {
			payloadTbl := ft
			if oft := origFromTables[ft.Name]; oft != nil {
				payloadTbl = oft
			}
			changes = append(changes, plan.Change{
				Kind:        plan.ChangeDropTable,
				Schema:      sname,
				ObjectName:  ft.Name,
				Destructive: true,
				Payload:     payloadTbl,
			})
		}
		for _, tname := range unionSortedKeys(fromTables, toTables) {
			ft := fromTables[tname]
			tt := toTables[tname]
			oft := origFromTables[tname]
			ott := origToTables[tname]
			if ft == nil || tt == nil {
				continue
			}
			if equalNoPos(ft, tt) {
				continue
			}

			// Partition spec changes on PostgreSQL cannot be done via ALTER TABLE; recreate destructively.
			if caps.SupportsSchemas && !equalNoPos(ft.Partition, tt.Partition) {
				pFrom, pTo := ft, tt
				if oft != nil {
					pFrom = oft
				}
				if ott != nil {
					pTo = ott
				}
				changes = append(changes,
					plan.Change{Kind: plan.ChangeDropTable, Schema: sname, ObjectName: tname, Destructive: true, Payload: pFrom},
					plan.Change{Kind: plan.ChangeAddTable, Schema: sname, ObjectName: tname, Payload: pTo},
				)
				continue
			}

			// Table exists in both: check if dialect requires full table rebuild.
			if hooks != nil {
				if rebuild, reason := hooks.NeedsTableRebuild(ft, tt, caps); rebuild {
					destructive := isRebuildDestructive(ft, tt)
					pFrom, pTo := ft, tt
					if oft != nil {
						pFrom = oft
					}
					if ott != nil {
						pTo = ott
					}
					changes = append(changes, plan.Change{
						Kind:        plan.ChangeRebuildTable,
						Schema:      sname,
						ObjectName:  tname,
						Reason:      reason,
						Destructive: destructive,
						Payload:     [2]*schema.Table{pFrom, pTo},
					})
					continue
				}
			}

			// Compare columns: emit ADD COLUMN in declared order of `to` (A1),
			// then DROP / MODIFY in deterministic order using original column payloads.
			fromCols := indexColumns(ft.Columns)
			toCols := indexColumns(tt.Columns)
			var origFromCols, origToCols map[string]*schema.Column
			if oft != nil {
				origFromCols = indexColumnsCI(oft.Columns, ci)
			}
			if ott != nil {
				origToCols = indexColumnsCI(ott.Columns, ci)
			}
			// 1) Added columns in declared order of ott.Columns (fallback tt.Columns)
			declaredToCols := tt.Columns
			if ott != nil {
				declaredToCols = ott.Columns
			}
			for _, oc := range declaredToCols {
				if fromCols[normID(oc.Name, ci)] == nil && toCols[normID(oc.Name, ci)] != nil {
					changes = append(changes, plan.Change{
						Kind:       plan.ChangeAddColumn,
						Schema:     sname,
						ParentName: tname,
						ObjectName: oc.Name,
						Payload:    oc,
					})
				}
			}
			// 2) Dropped and modified columns in deterministic order
			for _, cname := range unionSortedKeys(fromCols, toCols) {
				fc := fromCols[cname]
				tc := toCols[cname]
				if fc != nil && tc == nil {
					pCol := fc
					if oc := origFromCols[cname]; oc != nil {
						pCol = oc
					}
					changes = append(changes, plan.Change{
						Kind:        plan.ChangeDropColumn,
						Schema:      sname,
						ParentName:  tname,
						ObjectName:  cname,
						Destructive: true,
						Payload:     pCol,
					})
				} else if fc != nil && tc != nil {
					changed, reason, err := columnModified(fc, tc, hooks)
					if err != nil {
						return nil, err
					}
					if changed {
						pFrom, pTo := fc, tc
						if oc := origFromCols[cname]; oc != nil {
							pFrom = oc
						}
						if oc := origToCols[cname]; oc != nil {
							pTo = oc
						}
						changes = append(changes, plan.Change{
							Kind:       plan.ChangeModifyColumn,
							Schema:     sname,
							ParentName: tname,
							ObjectName: cname,
							Reason:     reason,
							Payload:    [2]*schema.Column{pFrom, pTo},
						})
					}
				}
			}

			// Compare Indexes (canonical key handles unnamed/duplicate names)
			fromIdxs := indexIndexes(ft.Indexes)
			toIdxs := indexIndexes(tt.Indexes)
			for _, ikey := range unionSortedKeys(fromIdxs, toIdxs) {
				fi, ti := fromIdxs[ikey], toIdxs[ikey]
				switch {
				case fi == nil && ti != nil:
					changes = append(changes, plan.Change{
						Kind:       plan.ChangeAddIndex,
						Schema:     sname,
						ParentName: tname,
						ObjectName: ti.Name,
						Payload:    ti,
					})
				case fi != nil && ti == nil:
					changes = append(changes, plan.Change{
						Kind:        plan.ChangeDropIndex,
						Schema:      sname,
						ParentName:  tname,
						ObjectName:  fi.Name,
						Destructive: true,
						Payload:     fi,
					})
				case !equalNoPos(fi, ti):
					changes = append(changes, plan.Change{
						Kind:        plan.ChangeDropIndex,
						Schema:      sname,
						ParentName:  tname,
						ObjectName:  fi.Name,
						Destructive: true,
						Payload:     fi,
					}, plan.Change{
						Kind:       plan.ChangeAddIndex,
						Schema:     sname,
						ParentName: tname,
						ObjectName: ti.Name,
						Payload:    ti,
					})
				}
			}

			// Compare ForeignKeys (canonical key handles unnamed/duplicate names!)
			fromFKs := indexFKs(ft.ForeignKeys)
			toFKs := indexFKs(tt.ForeignKeys)
			for _, fkey := range unionSortedKeys(fromFKs, toFKs) {
				ff, tf := fromFKs[fkey], toFKs[fkey]
				switch {
				case ff == nil && tf != nil:
					changes = append(changes, plan.Change{
						Kind:       plan.ChangeAddForeignKey,
						Schema:     sname,
						ParentName: tname,
						ObjectName: tf.Name,
						Payload:    tf,
					})
				case ff != nil && tf == nil:
					changes = append(changes, plan.Change{
						Kind:        plan.ChangeDropFK,
						Schema:      sname,
						ParentName:  tname,
						ObjectName:  ff.Name,
						Destructive: true,
						Payload:     ff,
					})
				case !equalNoPos(ff, tf):
					ffCopy, tfCopy := *ff, *tf
					ffCopy.NotEnforce = false
					tfCopy.NotEnforce = false
					// Emitted when SupportsSchemas is true; dialect renderers targeting engines < PG 18 must reject ChangeAlterConstraintEnforced.
					if caps.SupportsSchemas && tf.Name != "" && equalNoPos(&ffCopy, &tfCopy) {
						changes = append(changes, plan.Change{
							Kind:       ChangeAlterConstraintEnforced,
							Schema:     sname,
							ParentName: tname,
							ObjectName: tf.Name,
							Payload: ConstraintEnforceChange{
								Kind:     "foreign_key",
								Name:     tf.Name,
								Enforced: !tf.NotEnforce,
							},
						})
					} else {
						changes = append(changes, plan.Change{
							Kind:        plan.ChangeDropFK,
							Schema:      sname,
							ParentName:  tname,
							ObjectName:  ff.Name,
							Destructive: true,
							Payload:     ff,
						}, plan.Change{
							Kind:       plan.ChangeAddForeignKey,
							Schema:     sname,
							ParentName: tname,
							ObjectName: tf.Name,
							Payload:    tf,
						})
					}
				}
			}

			// Compare Checks (using ChangeModifyTable with [2]*schema.Check{from, to} so pkg/plan stays frozen)
			fromChks := indexChecks(ft.Checks)
			toChks := indexChecks(tt.Checks)
			for _, ckey := range unionSortedKeys(fromChks, toChks) {
				fc, tc := fromChks[ckey], toChks[ckey]
				switch {
				case fc == nil && tc != nil:
					changes = append(changes, plan.Change{
						Kind:       plan.ChangeModifyTable,
						Schema:     sname,
						ParentName: tname,
						ObjectName: tc.Name,
						Payload:    [2]*schema.Check{nil, tc},
					})
				case fc != nil && tc == nil:
					changes = append(changes, plan.Change{
						Kind:        plan.ChangeModifyTable,
						Schema:      sname,
						ParentName:  tname,
						ObjectName:  fc.Name,
						Destructive: true,
						Payload:     [2]*schema.Check{fc, nil},
					})
				case !equalNoPos(fc, tc):
					fcCopy, tcCopy := *fc, *tc
					fcCopy.NotEnforce = false
					tcCopy.NotEnforce = false
					// Emitted when SupportsSchemas is true; dialect renderers targeting engines < PG 18 must reject ChangeAlterConstraintEnforced.
					if caps.SupportsSchemas && tc.Name != "" && equalNoPos(&fcCopy, &tcCopy) {
						changes = append(changes, plan.Change{
							Kind:       ChangeAlterConstraintEnforced,
							Schema:     sname,
							ParentName: tname,
							ObjectName: tc.Name,
							Payload: ConstraintEnforceChange{
								Kind:     "check",
								Name:     tc.Name,
								Enforced: !tc.NotEnforce,
							},
						})
					} else {
						changes = append(changes, plan.Change{
							Kind:        plan.ChangeModifyTable,
							Schema:      sname,
							ParentName:  tname,
							ObjectName:  tc.Name,
							Destructive: true,
							Payload:     [2]*schema.Check{fc, tc},
						})
					}
				}
			}

			// Compare Triggers (canonical key handles unnamed/duplicate names)
			fromTrgs := indexTriggers(ft.Triggers)
			toTrgs := indexTriggers(tt.Triggers)
			var origFromTrgs, origToTrgs map[string]*schema.Trigger
			if oft != nil {
				origFromTrgs = indexTriggersCI(oft.Triggers, ci)
			}
			if ott != nil {
				origToTrgs = indexTriggersCI(ott.Triggers, ci)
			}
			for _, trkey := range unionSortedKeys(fromTrgs, toTrgs) {
				ftr, ttr := fromTrgs[trkey], toTrgs[trkey]
				pftr, pttr := ftr, ttr
				if ftr != nil && !strings.HasPrefix(trkey, "def:") {
					if otr := origFromTrgs[normID(ftr.Name, ci)]; otr != nil {
						pftr = otr
					}
				}
				if ttr != nil && !strings.HasPrefix(trkey, "def:") {
					if otr := origToTrgs[normID(ttr.Name, ci)]; otr != nil {
						pttr = otr
					}
				}
				switch {
				case ftr == nil && ttr != nil:
					changes = append(changes, plan.Change{
						Kind:       plan.ChangeAddTrigger,
						Schema:     sname,
						ParentName: tname,
						ObjectName: ttr.Name,
						Payload:    pttr,
					})
				case ftr != nil && ttr == nil:
					changes = append(changes, plan.Change{
						Kind:        plan.ChangeDropTrigger,
						Schema:      sname,
						ParentName:  tname,
						ObjectName:  ftr.Name,
						Destructive: true,
						Payload:     pftr,
					})
				case !equalNoPos(ftr, ttr):
					changes = append(changes, plan.Change{
						Kind:        plan.ChangeDropTrigger,
						Schema:      sname,
						ParentName:  tname,
						ObjectName:  ftr.Name,
						Destructive: true,
						Payload:     pftr,
					}, plan.Change{
						Kind:       plan.ChangeAddTrigger,
						Schema:     sname,
						ParentName: tname,
						ObjectName: ttr.Name,
						Payload:    pttr,
					})
				}
			}
			if caps.SupportsSchemas {
				changes = append(changes, diffTableRLS(sname, tname, ft, tt, oft, ott, ci)...)
			}
		}
		changes = append(changes, postTableViewAdds...)
		if caps.SupportsSchemas {
			changes = append(changes, postTableMVAdds...)
			changes = append(changes, postDrops...)
		}
	}

	if caps.ClusterGlobalObjects {
		changes = append(changes, diffRealmRoles(normFrom, normTo, origFrom, origTo, ci)...)
	}

	// ALWAYS-ON SAFETY NET (G1.3 Item 1 + Parte A1):
	if err := verifyNormalizedDiff(normFrom, normTo, changes, hooks); err != nil {
		return nil, err
	}

	return changes, nil
}

func verifyNormalizedDiff(normFrom, normTo *schema.Realm, changes []plan.Change, hooks provider.DiffHooks) error {
	if len(changes) == 0 {
		if !equalNoPos(normFrom, normTo) {
			path := firstDiffPath(reflect.ValueOf(normFrom), reflect.ValueOf(normTo), "Realm")
			return fmt.Errorf("%w: %s", provider.ErrUnhandledDifference, path)
		}
		return nil
	}
	sim, err := applyChangesToCopy(normFrom, changes, isCaseInsensitive(hooks))
	if err != nil {
		return err
	}
	normSim, err := normalizeRealm(sim, hooks)
	if err != nil {
		return err
	}
	if !equalNoPos(normSim, normTo) {
		path := firstDiffPath(reflect.ValueOf(normSim), reflect.ValueOf(normTo), "Realm")
		return fmt.Errorf("%w: %s", provider.ErrUnhandledDifference, path)
	}
	return nil
}

func cloneRealm(r *schema.Realm) (*schema.Realm, error) {
	return cloneRealmTyped(r)
}

type caseInsensitiveHooks interface {
	CaseInsensitiveIdentifiers() bool
}

type sqlNormalizerHooks interface {
	NormalizeSQL(raw string) string
}

func isCaseInsensitive(hooks provider.DiffHooks) bool {
	if ci, ok := hooks.(caseInsensitiveHooks); ok {
		return ci.CaseInsensitiveIdentifiers()
	}
	return false
}

func normID(name string, ci bool) string {
	if ci {
		return strings.ToLower(name)
	}
	return name
}

func normalizeRealm(r *schema.Realm, hooks provider.DiffHooks) (*schema.Realm, error) {
	out, err := cloneRealmTypedNoPos(r)
	if err != nil {
		return nil, err
	}
	return normalizeRealmInPlaceNoPos(out, hooks)
}

func normalizeRealmInPlace(out *schema.Realm, hooks provider.DiffHooks) (*schema.Realm, error) {
	stripPosTyped(out)
	return normalizeRealmInPlaceNoPos(out, hooks)
}

func normalizeRealmInPlaceNoPos(out *schema.Realm, hooks provider.DiffHooks) (*schema.Realm, error) {
	ci := isCaseInsensitive(hooks)
	for _, sc := range out.Schemas {
		for _, tbl := range sc.Tables {
			if tbl.Partition != nil {
				tbl.Partition.Strategy = strings.ToUpper(strings.TrimSpace(tbl.Partition.Strategy))
				for i, pt := range tbl.Partition.Parts {
					tbl.Partition.Parts[i] = strings.TrimSpace(pt)
				}
			}
		}
	}
	if ci {
		for _, r := range out.Roles {
			if r != nil {
				r.Name = strings.ToLower(r.Name)
			}
		}
		for _, sc := range out.Schemas {
			sc.Name = strings.ToLower(sc.Name)
			for _, en := range sc.Enums {
				en.Name = strings.ToLower(en.Name)
			}
			for _, mv := range sc.MaterializedViews {
				mv.Name = strings.ToLower(mv.Name)
				for _, ix := range mv.Indexes {
					ix.Name = strings.ToLower(ix.Name)
				}
			}
			for _, fn := range sc.Functions {
				fn.Name = strings.ToLower(fn.Name)
			}
			for _, pr := range sc.Procedures {
				pr.Name = strings.ToLower(pr.Name)
			}
			for _, sq := range sc.Sequences {
				sq.Name = strings.ToLower(sq.Name)
			}
			for _, ex := range sc.DBExtensions {
				ex.Name = strings.ToLower(ex.Name)
			}
			for _, v := range sc.Views {
				v.Name = strings.ToLower(v.Name)
			}
			for _, tbl := range sc.Tables {
				tbl.Schema = strings.ToLower(tbl.Schema)
				tbl.Name = strings.ToLower(tbl.Name)
				for _, col := range tbl.Columns {
					col.Name = strings.ToLower(col.Name)
				}
				if tbl.PrimaryKey != nil {
					tbl.PrimaryKey.Name = strings.ToLower(tbl.PrimaryKey.Name)
					for i, c := range tbl.PrimaryKey.Columns {
						tbl.PrimaryKey.Columns[i] = strings.ToLower(c)
					}
				}
				for _, ix := range tbl.Indexes {
					ix.Name = strings.ToLower(ix.Name)
					for i := range ix.Parts {
						if ix.Parts[i].Column != "" {
							ix.Parts[i].Column = strings.ToLower(ix.Parts[i].Column)
						}
					}
				}
				for _, fk := range tbl.ForeignKeys {
					fk.Name = strings.ToLower(fk.Name)
					fk.RefSchema = strings.ToLower(fk.RefSchema)
					fk.RefTable = strings.ToLower(fk.RefTable)
					for i, c := range fk.Columns {
						fk.Columns[i] = strings.ToLower(c)
					}
					for i, c := range fk.RefColumns {
						fk.RefColumns[i] = strings.ToLower(c)
					}
				}
				for _, chk := range tbl.Checks {
					chk.Name = strings.ToLower(chk.Name)
				}
				for _, pol := range tbl.RLSPolicies {
					pol.Name = strings.ToLower(pol.Name)
					for i, rn := range pol.Roles {
						if !strings.EqualFold(strings.TrimSpace(rn), "PUBLIC") {
							pol.Roles[i] = strings.ToLower(strings.TrimSpace(rn))
						}
					}
				}
				for _, trg := range tbl.Triggers {
					trg.Name = strings.ToLower(trg.Name)
					trg.Schema = strings.ToLower(trg.Schema)
					trg.Table = strings.ToLower(trg.Table)
					trg.Timing = strings.ToUpper(strings.TrimSpace(trg.Timing))
					for i, ev := range trg.Events {
						trg.Events[i] = strings.ToUpper(strings.Join(strings.Fields(ev), " "))
					}
				}
			}
		}
	}

	// Filter nil entries and sort roles and schemas by name
	if len(out.Roles) > 0 {
		filtered := out.Roles[:0]
		for _, r := range out.Roles {
			if r != nil {
				filtered = append(filtered, r)
			}
		}
		out.Roles = filtered
		if len(out.Roles) > 1 {
			slices.SortFunc(out.Roles, func(a, b *schema.Role) int { return cmp.Compare(a.Name, b.Name) })
		}
	}
	if len(out.Schemas) > 1 {
		slices.SortFunc(out.Schemas, func(a, b *schema.Schema) int { return cmp.Compare(a.Name, b.Name) })
	}
	sqlNorm, hasSQLNorm := hooks.(sqlNormalizerHooks)
	for _, sc := range out.Schemas {
		if len(sc.Tables) > 1 {
			slices.SortFunc(sc.Tables, func(a, b *schema.Table) int { return cmp.Compare(a.Name, b.Name) })
		}
		if len(sc.Views) > 1 {
			slices.SortFunc(sc.Views, func(a, b *schema.View) int { return cmp.Compare(a.Name, b.Name) })
		}
		sortPGAdvancedSchema(sc)
		for _, v := range sc.Views {
			if hasSQLNorm && v.Definition != "" {
				v.Definition = sqlNorm.NormalizeSQL(v.Definition)
			}
			if ci {
				v.Schema = strings.ToLower(v.Schema)
				for i, d := range v.Deps {
					v.Deps[i] = strings.ToLower(d)
				}
				sort.Strings(v.Deps)
			}
		}
		for _, tbl := range sc.Tables {
			// Normalize column types & defaults via hooks when available
			for _, col := range tbl.Columns {
				if hooks != nil {
					if col.Type != "" || ci {
						nt, err := hooks.NormalizeType(col.Type)
						if err != nil {
							return nil, err
						}
						col.Type = nt
					}
					if col.Default != "" {
						nd, err := hooks.NormalizeDefault(col.Default)
						if err != nil {
							return nil, err
						}
						col.Default = nd
					}
					if col.Generated != nil {
						if ng, err := hooks.NormalizeDefault(col.Generated.Expr); err == nil {
							col.Generated.Expr = ng
						}
					}
				}
				if col.Collation != "" {
					col.Collation = strings.ToUpper(strings.TrimSpace(col.Collation))
				}
				if col.Generated != nil {
					gt := strings.ToUpper(strings.TrimSpace(col.Generated.Type))
					if gt == "" {
						gt = "VIRTUAL"
					}
					col.Generated.Type = gt
				}
			}
			for _, chk := range tbl.Checks {
				if hooks != nil && chk.Expr != "" {
					if ne, err := hooks.NormalizeDefault(chk.Expr); err == nil {
						chk.Expr = ne
					}
				}
			}
			for _, trg := range tbl.Triggers {
				trg.Timing = strings.ToUpper(strings.TrimSpace(trg.Timing))
				for i, ev := range trg.Events {
					trg.Events[i] = strings.ToUpper(strings.Join(strings.Fields(ev), " "))
				}
				if hasSQLNorm && trg.Definition != "" {
					trg.Definition = sqlNorm.NormalizeSQL(trg.Definition)
				}
			}
			if ci {
				for _, fk := range tbl.ForeignKeys {
					if isAllDigits(fk.Name) {
						fk.Name = ""
					}
					fk.OnUpdate = normalizeFKActionDiff(fk.OnUpdate)
					fk.OnDelete = normalizeFKActionDiff(fk.OnDelete)
				}
				for _, ix := range tbl.Indexes {
					if ix.Unique {
						isInline := false
						if ix.Extensions != nil {
							if uc, _ := ix.Extensions["sqlite.constraint"].(string); uc == "unique" {
								isInline = true
							}
						}
						if isInline || strings.HasPrefix(ix.Name, "sqlite_autoindex_") {
							ix.Name = ""
							if ix.Extensions == nil {
								ix.Extensions = make(map[string]any)
							}
							ix.Extensions["sqlite.constraint"] = "unique"
						}
					}
				}
				if tbl.Extensions != nil {
					if rawDef, ok := tbl.Extensions["sqlite.fk_deferrable"]; ok {
						normDef := make(map[string]any)
						switch dm := rawDef.(type) {
						case map[string]any:
							for k, v := range dm {
								normDef[normalizeFKDeferKey(k)] = v
							}
						case map[string]string:
							for k, v := range dm {
								normDef[normalizeFKDeferKey(k)] = v
							}
						}
						if len(normDef) > 0 {
							tbl.Extensions["sqlite.fk_deferrable"] = normDef
						}
					}
				}
			}
			// Sort columns canonically by name so column ordering differences don't cause false mismatches
			// while still detecting any column addition/removal/modification.
			if len(tbl.Columns) > 1 {
				slices.SortFunc(tbl.Columns, func(a, b *schema.Column) int { return cmp.Compare(a.Name, b.Name) })
			}
			sortByCanonicalKey(tbl.Indexes, func(ix *schema.Index) string { return canonicalJSON(ix) })
			sortByCanonicalKey(tbl.ForeignKeys, func(fk *schema.ForeignKey) string { return canonicalJSON(fk) })
			for _, pol := range tbl.RLSPolicies {
				pol.Command = strings.ToUpper(strings.TrimSpace(pol.Command))
				if pol.Command == "" {
					pol.Command = "ALL"
				}
				if len(pol.Roles) == 0 {
					pol.Roles = []string{"PUBLIC"}
				} else {
					for i, r := range pol.Roles {
						r = strings.TrimSpace(r)
						if strings.EqualFold(r, "PUBLIC") {
							r = "PUBLIC"
						}
						pol.Roles[i] = r
					}
					sort.Strings(pol.Roles)
				}
				pol.Using = strings.TrimSpace(pol.Using)
				pol.WithCheck = strings.TrimSpace(pol.WithCheck)
			}
			if len(tbl.RLSPolicies) > 1 {
				slices.SortFunc(tbl.RLSPolicies, func(a, b *schema.RLSPolicy) int { return cmp.Compare(a.Name, b.Name) })
			}
			sortByCanonicalKey(tbl.Checks, func(c *schema.Check) string { return canonicalJSON(c) })
			sortByCanonicalKey(tbl.Triggers, func(tr *schema.Trigger) string { return canonicalJSON(tr) })
		}
	}
	return out, nil
}

func stripPosRecursive(v reflect.Value) {
	if !v.IsValid() {
		return
	}
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		stripPosRecursive(v.Elem())
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			stripPosRecursive(v.Index(i))
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() {
				continue
			}
			f := v.Field(i)
			if sf.Name == "Pos" && f.CanSet() {
				f.Set(reflect.Zero(f.Type()))
				continue
			}
			stripPosRecursive(f)
		}
	}
}

func applyChangesToCopy(normFrom *schema.Realm, changes []plan.Change, ci bool) (*schema.Realm, error) {
	// normFrom is freshly owned by Compare and unused after verifyNormalizedDiff,
	// so mutating it in place avoids an extra full-realm clone (PQ-CORE-01).
	sim := normFrom
	if sim == nil {
		sim = &schema.Realm{}
	}

	schemaByKey := make(map[string]*schema.Schema, len(sim.Schemas)+4)
	tablesBySchema := make(map[*schema.Schema]map[string]*schema.Table, len(sim.Schemas)+4)
	for _, sc := range sim.Schemas {
		schemaByKey[normID(sc.Name, ci)] = sc
		tm := make(map[string]*schema.Table, len(sc.Tables))
		for _, tbl := range sc.Tables {
			tm[normID(tbl.Name, ci)] = tbl
		}
		tablesBySchema[sc] = tm
	}

	findSchema := func(name string) (*schema.Schema, int) {
		sc, ok := schemaByKey[normID(name, ci)]
		if !ok {
			return nil, -1
		}
		for i, s2 := range sim.Schemas {
			if s2 == sc {
				return sc, i
			}
		}
		return nil, -1
	}
	findSchemaPtr := func(name string) *schema.Schema {
		return schemaByKey[normID(name, ci)]
	}
	ensureSchema := func(name string) *schema.Schema {
		k := normID(name, ci)
		if sc, ok := schemaByKey[k]; ok {
			return sc
		}
		sc := &schema.Schema{Name: name}
		sim.Schemas = append(sim.Schemas, sc)
		schemaByKey[k] = sc
		tablesBySchema[sc] = make(map[string]*schema.Table)
		return sc
	}
	findTable := func(sc *schema.Schema, name string) (*schema.Table, int) {
		tm := tablesBySchema[sc]
		if tm == nil {
			return nil, -1
		}
		tbl, ok := tm[normID(name, ci)]
		if !ok {
			return nil, -1
		}
		for i, t2 := range sc.Tables {
			if t2 == tbl {
				return tbl, i
			}
		}
		return nil, -1
	}
	findTablePtr := func(sc *schema.Schema, name string) *schema.Table {
		if tm := tablesBySchema[sc]; tm != nil {
			return tm[normID(name, ci)]
		}
		return nil
	}
	_, _ = findSchemaPtr, findTablePtr

	for _, ch := range changes {
		switch ch.Kind {
		case plan.ChangeAddSchema:
			ensureSchema(ch.Schema)
		case plan.ChangeDropSchema:
			if sc, idx := findSchema(ch.Schema); idx >= 0 {
				sim.Schemas = append(sim.Schemas[:idx], sim.Schemas[idx+1:]...)
				delete(schemaByKey, normID(ch.Schema, ci))
				delete(tablesBySchema, sc)
			}
		case plan.ChangeAddTable:
			sc := ensureSchema(ch.Schema)
			if tbl, ok := ch.Payload.(*schema.Table); ok && tbl != nil {
				sc.Tables = append(sc.Tables, tbl)
				tablesBySchema[sc][normID(tbl.Name, ci)] = tbl
			}
		case plan.ChangeDropTable:
			if sc := findSchemaPtr(ch.Schema); sc != nil {
				if _, idx := findTable(sc, ch.ObjectName); idx >= 0 {
					sc.Tables = append(sc.Tables[:idx], sc.Tables[idx+1:]...)
					delete(tablesBySchema[sc], normID(ch.ObjectName, ci))
				}
			}
		case plan.ChangeRebuildTable:
			if sc := findSchemaPtr(ch.Schema); sc != nil {
				if pair, ok := ch.Payload.([2]*schema.Table); ok && pair[1] != nil {
					if _, idx := findTable(sc, ch.ObjectName); idx >= 0 {
						sc.Tables[idx] = pair[1]
						delete(tablesBySchema[sc], normID(ch.ObjectName, ci))
						tablesBySchema[sc][normID(pair[1].Name, ci)] = pair[1]
					}
				}
			}
		case plan.ChangeAddView:
			sc := ensureSchema(ch.Schema)
			if v, ok := ch.Payload.(*schema.View); ok && v != nil {
				sc.Views = append(sc.Views, v)
			}
		case plan.ChangeDropView:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				for i, v := range sc.Views {
					if normID(v.Name, ci) == normID(ch.ObjectName, ci) {
						sc.Views = append(sc.Views[:i], sc.Views[i+1:]...)
						break
					}
				}
			}
		case plan.ChangeAddColumn:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					if col, ok := ch.Payload.(*schema.Column); ok && col != nil {
						tbl.Columns = append(tbl.Columns, col)
					}
				}
			}
		case plan.ChangeDropColumn:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					for i, c := range tbl.Columns {
						if normID(c.Name, ci) == normID(ch.ObjectName, ci) {
							tbl.Columns = append(tbl.Columns[:i], tbl.Columns[i+1:]...)
							break
						}
					}
				}
			}
		case plan.ChangeModifyColumn:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					if pair, ok := ch.Payload.([2]*schema.Column); ok && pair[1] != nil {
						for i, c := range tbl.Columns {
							if normID(c.Name, ci) == normID(ch.ObjectName, ci) {
								tbl.Columns[i] = pair[1]
								break
							}
						}
					}
				}
			}
		case plan.ChangeAddIndex:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if ix, ok := ch.Payload.(*schema.Index); ok && ix != nil {
					if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
						tbl.Indexes = append(tbl.Indexes, ix)
					} else {
						for _, mv := range sc.MaterializedViews {
							if normID(mv.Name, ci) == normID(ch.ParentName, ci) {
								mv.Indexes = append(mv.Indexes, ix)
								break
							}
						}
					}
				}
			}
		case plan.ChangeDropIndex:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				wantIx, isIx := ch.Payload.(*schema.Index)
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					for i, ix := range tbl.Indexes {
						if (isIx && equalIndexNoPos(ix, wantIx)) || (!isIx && canonicalJSON(ix) == canonicalJSON(ch.Payload)) {
							tbl.Indexes = append(tbl.Indexes[:i], tbl.Indexes[i+1:]...)
							break
						}
					}
				} else {
					for _, mv := range sc.MaterializedViews {
						if normID(mv.Name, ci) == normID(ch.ParentName, ci) {
							for i, ix := range mv.Indexes {
								if (isIx && equalIndexNoPos(ix, wantIx)) || (!isIx && canonicalJSON(ix) == canonicalJSON(ch.Payload)) {
									mv.Indexes = append(mv.Indexes[:i], mv.Indexes[i+1:]...)
									break
								}
							}
							break
						}
					}
				}
			}
		case plan.ChangeAddForeignKey:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					if fk, ok := ch.Payload.(*schema.ForeignKey); ok && fk != nil {
						tbl.ForeignKeys = append(tbl.ForeignKeys, fk)
					}
				}
			}
		case plan.ChangeDropFK:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					wantFK, isFK := ch.Payload.(*schema.ForeignKey)
					for i, fk := range tbl.ForeignKeys {
						if (isFK && equalForeignKeyNoPos(fk, wantFK)) || (!isFK && canonicalJSON(fk) == canonicalJSON(ch.Payload)) {
							tbl.ForeignKeys = append(tbl.ForeignKeys[:i], tbl.ForeignKeys[i+1:]...)
							break
						}
					}
				}
			}
		case plan.ChangeModifyTable:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					if pair, ok := ch.Payload.([2]*schema.Check); ok {
						if pair[0] != nil {
							for i, c := range tbl.Checks {
								if equalCheckNoPos(c, pair[0]) {
									tbl.Checks = append(tbl.Checks[:i], tbl.Checks[i+1:]...)
									break
								}
							}
						}
						if pair[1] != nil {
							tbl.Checks = append(tbl.Checks, pair[1])
						}
					}
				}
			}
		case plan.ChangeAddTrigger:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					if trg, ok := ch.Payload.(*schema.Trigger); ok && trg != nil {
						tbl.Triggers = append(tbl.Triggers, trg)
					}
				}
			}
		case plan.ChangeDropTrigger:
			if sc, _ := findSchema(ch.Schema); sc != nil {
				if tbl, _ := findTable(sc, ch.ParentName); tbl != nil {
					wantName := normID(ch.ObjectName, ci)
					removed := false
					for i, trg := range tbl.Triggers {
						if normID(trg.Name, ci) == wantName {
							tbl.Triggers = append(tbl.Triggers[:i], tbl.Triggers[i+1:]...)
							removed = true
							break
						}
					}
					if !removed {
						wantTrg, isTrg := ch.Payload.(*schema.Trigger)
						for i, trg := range tbl.Triggers {
							if (isTrg && equalTriggerNoPos(trg, wantTrg)) || (!isTrg && canonicalJSON(trg) == canonicalJSON(ch.Payload)) {
								tbl.Triggers = append(tbl.Triggers[:i], tbl.Triggers[i+1:]...)
								break
							}
						}
					}
				}
			}
		default:
			if simulateRealmRoleChange(ch, sim, ci) {
				continue
			}
			var targetSc *schema.Schema
			switch ch.Kind {
			case ChangeAddEnum, ChangeAddMaterializedView, ChangeAddFunction, ChangeAddProcedure, ChangeAddSequence, ChangeAddExtension:
				targetSc = ensureSchema(ch.Schema)
			default:
				targetSc, _ = findSchema(ch.Schema)
			}
			simulatePGAdvancedChange(ch, targetSc, ci)
		}
	}

	// Remove empty schemas that have no tables/views/objects if they were emptied by dropping everything
	// ONLY when schemas were not explicitly kept in normTo? No — preserve schemas unless ChangeDropSchema ran,
	// except when SupportsSchemas==false and a schema became completely empty after dropping its tables/views.
	return sim, nil
}

func canonicalJSON(v any) string {
	switch x := v.(type) {
	case *schema.Index:
		return canonicalIndex(x)
	case *schema.ForeignKey:
		return canonicalForeignKey(x)
	case *schema.Check:
		return canonicalCheck(x)
	case *schema.Trigger:
		return canonicalTrigger(x)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func columnModified(fc, tc *schema.Column, hooks provider.DiffHooks) (bool, string, error) {
	ft, tt := fc.Type, tc.Type
	fd, td := fc.Default, tc.Default
	if hooks != nil {
		var err error
		if ft, err = hooks.NormalizeType(ft); err != nil {
			return false, "", err
		}
		if tt, err = hooks.NormalizeType(tt); err != nil {
			return false, "", err
		}
		if fd, err = hooks.NormalizeDefault(fd); err != nil {
			return false, "", err
		}
		if td, err = hooks.NormalizeDefault(td); err != nil {
			return false, "", err
		}
	}
	if ft != tt {
		return true, fmt.Sprintf("type %q -> %q", ft, tt), nil
	}
	if fc.Null != tc.Null {
		return true, fmt.Sprintf("null %v -> %v", fc.Null, tc.Null), nil
	}
	if fd != td {
		return true, fmt.Sprintf("default %q -> %q", fd, td), nil
	}
	if !equalNoPos(fc.Identity, tc.Identity) {
		return true, "identity changed", nil
	}
	if !equalGenerated(fc.Generated, tc.Generated, hooks) {
		return true, "generated expression changed", nil
	}
	if !strings.EqualFold(strings.TrimSpace(fc.Collation), strings.TrimSpace(tc.Collation)) {
		return true, fmt.Sprintf("collation %q -> %q", fc.Collation, tc.Collation), nil
	}
	if fc.Comment != tc.Comment {
		return true, "comment changed", nil
	}
	if !equalNoPos(fc.Extensions, tc.Extensions) {
		return true, "extensions changed", nil
	}
	return false, "", nil
}

func equalGenerated(a, b *schema.GeneratedSpec, hooks provider.DiffHooks) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	at := strings.ToUpper(strings.TrimSpace(a.Type))
	if at == "" {
		at = "VIRTUAL"
	}
	bt := strings.ToUpper(strings.TrimSpace(b.Type))
	if bt == "" {
		bt = "VIRTUAL"
	}
	if at != bt {
		return false
	}
	ae, be := strings.TrimSpace(a.Expr), strings.TrimSpace(b.Expr)
	if ae == be {
		return true
	}
	if hooks != nil {
		if na, err := hooks.NormalizeDefault(ae); err == nil {
			ae = na
		}
		if nb, err := hooks.NormalizeDefault(be); err == nil {
			be = nb
		}
	}
	return ae == be
}

func equalNoPos(a, b any) bool {
	switch x := a.(type) {
	case *schema.Realm:
		y, ok := b.(*schema.Realm)
		return ok && equalRealmNoPos(x, y)
	case *schema.Schema:
		y, ok := b.(*schema.Schema)
		return ok && equalSchemaNoPos(x, y)
	case *schema.Table:
		y, ok := b.(*schema.Table)
		return ok && equalTableNoPos(x, y)
	case *schema.Column:
		y, ok := b.(*schema.Column)
		return ok && equalColumnNoPos(x, y)
	case *schema.PrimaryKey:
		y, ok := b.(*schema.PrimaryKey)
		return ok && equalPrimaryKeyNoPos(x, y)
	case *schema.Index:
		y, ok := b.(*schema.Index)
		return ok && equalIndexNoPos(x, y)
	case *schema.ForeignKey:
		y, ok := b.(*schema.ForeignKey)
		return ok && equalForeignKeyNoPos(x, y)
	case *schema.Check:
		y, ok := b.(*schema.Check)
		return ok && equalCheckNoPos(x, y)
	case *schema.Trigger:
		y, ok := b.(*schema.Trigger)
		return ok && equalTriggerNoPos(x, y)
	case *schema.View:
		y, ok := b.(*schema.View)
		return ok && equalViewNoPos(x, y)
	case *schema.MaterializedView:
		y, ok := b.(*schema.MaterializedView)
		return ok && equalMaterializedViewNoPos(x, y)
	case *schema.EnumType:
		y, ok := b.(*schema.EnumType)
		return ok && equalEnumNoPos(x, y)
	case *schema.Function:
		y, ok := b.(*schema.Function)
		return ok && equalFunctionNoPos(x, y)
	case *schema.Procedure:
		y, ok := b.(*schema.Procedure)
		return ok && equalProcedureNoPos(x, y)
	case *schema.Sequence:
		y, ok := b.(*schema.Sequence)
		return ok && equalSequenceNoPos(x, y)
	case *schema.DBExtension:
		y, ok := b.(*schema.DBExtension)
		return ok && equalDBExtensionNoPos(x, y)
	case *schema.PartitionSpec:
		y, ok := b.(*schema.PartitionSpec)
		return ok && equalPartitionNoPos(x, y)
	case *schema.RLSPolicy:
		y, ok := b.(*schema.RLSPolicy)
		return ok && equalRLSPolicyNoPos(x, y)
	case *schema.Role:
		y, ok := b.(*schema.Role)
		return ok && equalRoleNoPos(x, y)
	case *schema.IdentitySpec:
		y, ok := b.(*schema.IdentitySpec)
		return ok && equalIdentityNoPos(x, y)
	case *schema.GeneratedSpec:
		y, ok := b.(*schema.GeneratedSpec)
		return ok && equalGeneratedNoPos(x, y)
	case map[string]any:
		y, ok := b.(map[string]any)
		return ok && equalExtMap(x, y)
	default:
		return equalNoPosReflect(reflect.ValueOf(a), reflect.ValueOf(b))
	}
}

func firstDiffPath(a, b reflect.Value, path string) string {
	if !a.IsValid() && !b.IsValid() {
		return ""
	}
	if !a.IsValid() || !b.IsValid() {
		return path
	}
	if a.Type() != b.Type() {
		return path
	}
	switch a.Kind() {
	case reflect.Ptr:
		if a.IsNil() && b.IsNil() {
			return ""
		}
		if a.IsNil() || b.IsNil() {
			return path
		}
		return firstDiffPath(a.Elem(), b.Elem(), path)
	case reflect.Interface:
		if a.IsNil() && b.IsNil() {
			return ""
		}
		if a.IsNil() || b.IsNil() {
			return path
		}
		return firstDiffPath(a.Elem(), b.Elem(), path)
	case reflect.Struct:
		t := a.Type()
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() || sf.Name == "Pos" {
				continue
			}
			if d := firstDiffPath(a.Field(i), b.Field(i), path+"."+sf.Name); d != "" {
				return d
			}
		}
		return ""
	case reflect.Slice:
		if a.Len() == 0 && b.Len() == 0 {
			return ""
		}
		if a.Len() != b.Len() {
			return fmt.Sprintf("%s(len %d!=%d)", path, a.Len(), b.Len())
		}
		for i := 0; i < a.Len(); i++ {
			if d := firstDiffPath(a.Index(i), b.Index(i), fmt.Sprintf("%s[%d]", path, i)); d != "" {
				return d
			}
		}
		return ""
	case reflect.Map:
		if a.Len() == 0 && b.Len() == 0 {
			return ""
		}
		if a.Len() != b.Len() {
			return fmt.Sprintf("%s(maplen %d!=%d)", path, a.Len(), b.Len())
		}
		for _, k := range a.MapKeys() {
			bv := b.MapIndex(k)
			if !bv.IsValid() {
				return fmt.Sprintf("%s[%v]", path, k)
			}
			if d := firstDiffPath(a.MapIndex(k), bv, fmt.Sprintf("%s[%v]", path, k)); d != "" {
				return d
			}
		}
		return ""
	default:
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			return path
		}
		return ""
	}
}

// GeneratePlan orchestrates diffing (when req.Changes is nil), calls the provider's
// PlanRenderer, attaches metadata, and computes the deterministic PlanHash.
func (e *DefaultEngine) GeneratePlan(
	ctx context.Context,
	req plan.PlanRequest,
	hooks provider.DiffHooks,
	renderer provider.PlanRenderer,
) (*plan.ExecutionPlan, error) {
	if renderer == nil {
		return nil, fmt.Errorf("diff: PlanRenderer is required")
	}
	if req.ToState == nil {
		return nil, fmt.Errorf("%w: target state (ToState) is nil; refusing to emit destructive drops", provider.ErrDestructiveBlocked)
	}
	changesProvided := req.Changes != nil
	if !changesProvided {
		changes, err := e.Compare(ctx, req.FromState, req.ToState, hooks, req.TargetIdentity.Capabilities)
		if err != nil {
			return nil, err
		}
		req.Changes = changes
	} else {
		if err := checkUnsupported(req.FromState); err != nil {
			return nil, err
		}
		if err := checkUnsupported(req.ToState); err != nil {
			return nil, err
		}
	}

	if !req.Options.AllowDestructive {
		for _, ch := range req.Changes {
			dest := ch.Destructive || isDestructiveKind(ch.Kind)
			if !dest && ch.Kind == plan.ChangeModifyTable {
				if pair, ok := ch.Payload.([2]*schema.Check); ok && pair[0] != nil {
					dest = true
				}
			}
			if dest {
				return nil, fmt.Errorf("%w: %s %s.%s", provider.ErrDestructiveBlocked, ch.Kind, ch.Schema, ch.ObjectName)
			}
		}
	}

	if changesProvided {
		normFrom, err := normalizeRealm(req.FromState, hooks)
		if err != nil {
			return nil, err
		}
		normTo, err := normalizeRealm(req.ToState, hooks)
		if err != nil {
			return nil, err
		}
		if err := verifyNormalizedDiff(normFrom, normTo, req.Changes, hooks); err != nil {
			return nil, err
		}
	}

	groups, err := renderer.RenderGroups(ctx, req)
	if err != nil {
		return nil, err
	}
	if renameWarnings := detectPossibleRenames(req.Changes, hooks); len(renameWarnings) > 0 && len(groups) > 0 {
		groups[0].Warnings = append(groups[0].Warnings, renameWarnings...)
	}

	fromHash, err := plan.HashState(req.FromState)
	if err != nil {
		return nil, err
	}
	toHash, err := plan.HashState(req.ToState)
	if err != nil {
		return nil, err
	}

	ep := &plan.ExecutionPlan{
		SchemaVersion:   "1",
		ToolVersion:     req.ToolVersion,
		TargetIdentity:  req.TargetIdentity,
		FromStateHash:   fromHash,
		ToStateHash:     toHash,
		DesiredStateRef: req.DesiredStateRef,
		Options:         req.Options,
		BackupSpec:      req.BackupSpec,
		LintReport:      req.LintReport,
		Groups:          groups,
	}

	h, err := plan.ComputeHash(ep)
	if err != nil {
		return nil, err
	}
	ep.PlanHash = h
	return ep, nil
}

func checkUnsupported(r *schema.Realm) error {
	if r == nil {
		return nil
	}
	if len(r.UnsupportedObjects) > 0 {
		u := r.UnsupportedObjects[0]
		return fmt.Errorf("%w: %s %s (%s)", provider.ErrUnsupportedObject, u.Kind, u.Name, u.Reason)
	}
	for _, sc := range r.Schemas {
		if len(sc.UnsupportedObjects) > 0 {
			u := sc.UnsupportedObjects[0]
			return fmt.Errorf("%w: %s %s.%s (%s)", provider.ErrUnsupportedObject, u.Kind, sc.Name, u.Name, u.Reason)
		}
	}
	return nil
}

func indexSchemas(r *schema.Realm) map[string]*schema.Schema {
	out := make(map[string]*schema.Schema)
	if r == nil {
		return out
	}
	for _, s := range r.Schemas {
		out[s.Name] = s
	}
	return out
}

func indexTables(tables []*schema.Table) map[string]*schema.Table {
	out := make(map[string]*schema.Table, len(tables))
	for _, t := range tables {
		out[t.Name] = t
	}
	return out
}

func indexColumns(cols []*schema.Column) map[string]*schema.Column {
	out := make(map[string]*schema.Column, len(cols))
	for _, c := range cols {
		out[c.Name] = c
	}
	return out
}

func indexSchemasCI(r *schema.Realm, ci bool) map[string]*schema.Schema {
	m := make(map[string]*schema.Schema)
	if r == nil {
		return m
	}
	for _, sc := range r.Schemas {
		m[normID(sc.Name, ci)] = sc
	}
	return m
}

func indexTablesCI(tables []*schema.Table, ci bool) map[string]*schema.Table {
	m := make(map[string]*schema.Table, len(tables))
	for _, t := range tables {
		m[normID(t.Name, ci)] = t
	}
	return m
}

func indexColumnsCI(cols []*schema.Column, ci bool) map[string]*schema.Column {
	m := make(map[string]*schema.Column, len(cols))
	for _, c := range cols {
		m[normID(c.Name, ci)] = c
	}
	return m
}

func indexViews(views []*schema.View) map[string]*schema.View {
	out := make(map[string]*schema.View, len(views))
	for _, v := range views {
		out[v.Name] = v
	}
	return out
}

func indexIndexes(idxs []*schema.Index) map[string]*schema.Index {
	counts := make(map[string]int, len(idxs))
	for _, ix := range idxs {
		counts[ix.Name]++
	}
	out := make(map[string]*schema.Index, len(idxs))
	for _, ix := range idxs {
		key := ix.Name
		if key == "" || counts[key] > 1 {
			key = "def:" + canonicalJSON(ix)
		}
		out[key] = ix
	}
	return out
}

func indexFKs(fks []*schema.ForeignKey) map[string]*schema.ForeignKey {
	counts := make(map[string]int, len(fks))
	for _, fk := range fks {
		counts[fk.Name]++
	}
	out := make(map[string]*schema.ForeignKey, len(fks))
	for _, fk := range fks {
		key := fk.Name
		if key == "" || counts[key] > 1 {
			key = "def:" + canonicalJSON(fk)
		}
		out[key] = fk
	}
	return out
}

func indexTriggers(trgs []*schema.Trigger) map[string]*schema.Trigger {
	counts := make(map[string]int, len(trgs))
	for _, tr := range trgs {
		counts[tr.Name]++
	}
	out := make(map[string]*schema.Trigger, len(trgs))
	for _, tr := range trgs {
		key := tr.Name
		if key == "" || counts[key] > 1 {
			key = "def:" + canonicalJSON(tr)
		}
		out[key] = tr
	}
	return out
}

func sortedTables(tables []*schema.Table) []*schema.Table {
	cp := make([]*schema.Table, len(tables))
	copy(cp, tables)
	sort.Slice(cp, func(i, j int) bool { return cp[i].Name < cp[j].Name })
	return cp
}

func unionSortedKeys[V any](a, b map[string]V) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	for k := range a {
		seen[k] = struct{}{}
	}
	for k := range b {
		seen[k] = struct{}{}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func isDestructiveKind(k plan.ChangeKind) bool {
	switch k {
	case plan.ChangeDropSchema,
		plan.ChangeDropTable,
		plan.ChangeDropColumn,
		plan.ChangeDropView,
		plan.ChangeDropIndex,
		plan.ChangeDropFK,
		plan.ChangeDropTrigger:
		return true
	default:
		return isDestructivePGAdvanced(k)
	}
}

func sortedViews(in []*schema.View) []*schema.View {
	out := make([]*schema.View, len(in))
	copy(out, in)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func checkUnhandledSchemaObjects(sname string, sc *schema.Schema, caps plan.Capabilities) error {
	if !caps.SupportsSchemas {
		if len(sc.MaterializedViews) > 0 || len(sc.Enums) > 0 || len(sc.Functions) > 0 ||
			len(sc.Procedures) > 0 || len(sc.Sequences) > 0 || len(sc.DBExtensions) > 0 {
			return fmt.Errorf("%w: schema %q contains schema objects unsupported by this dialect", provider.ErrUnhandledDifference, sname)
		}
	}
	if len(sc.CustomObjects) > 0 || len(sc.Extensions) > 0 {
		return fmt.Errorf("%w: schema %q contains unmodeled custom/extension objects", provider.ErrUnhandledDifference, sname)
	}
	return nil
}

// detectPossibleRenames emits advisory warnings when a table both drops and adds columns
// with compatible normalized types. Stratum never guesses renames (B2).
func detectPossibleRenames(changes []plan.Change, hooks provider.DiffHooks) []string {
	type colInfo struct {
		name     string
		normType string
	}
	dropped := make(map[string][]colInfo)
	added := make(map[string][]colInfo)
	normType := func(t string) string {
		if hooks != nil {
			if nt, err := hooks.NormalizeType(t); err == nil {
				return nt
			}
		}
		return t
	}
	ci := isCaseInsensitive(hooks)
	canon := func(s string) string {
		if ci {
			return strings.ToLower(s)
		}
		return s
	}
	for _, ch := range changes {
		key := canon(ch.Schema) + "." + canon(ch.ParentName)
		switch ch.Kind {
		case plan.ChangeDropColumn:
			if col, ok := ch.Payload.(*schema.Column); ok && col != nil {
				dropped[key] = append(dropped[key], colInfo{name: col.Name, normType: normType(col.Type)})
			}
		case plan.ChangeAddColumn:
			if col, ok := ch.Payload.(*schema.Column); ok && col != nil {
				added[key] = append(added[key], colInfo{name: col.Name, normType: normType(col.Type)})
			}
		case plan.ChangeRebuildTable:
			if pair, ok := ch.Payload.([2]*schema.Table); ok && pair[0] != nil && pair[1] != nil {
				tkey := canon(ch.Schema) + "." + canon(ch.ObjectName)
				fromMap := make(map[string]*schema.Column, len(pair[0].Columns))
				for _, c := range pair[0].Columns {
					fromMap[canon(c.Name)] = c
				}
				toMap := make(map[string]*schema.Column, len(pair[1].Columns))
				for _, c := range pair[1].Columns {
					toMap[canon(c.Name)] = c
				}
				for _, fc := range pair[0].Columns {
					if _, exists := toMap[canon(fc.Name)]; !exists {
						dropped[tkey] = append(dropped[tkey], colInfo{name: fc.Name, normType: normType(fc.Type)})
					}
				}
				for _, tc := range pair[1].Columns {
					if _, exists := fromMap[canon(tc.Name)]; !exists {
						added[tkey] = append(added[tkey], colInfo{name: tc.Name, normType: normType(tc.Type)})
					}
				}
			}
		}
	}
	var keys []string
	for k := range dropped {
		if len(added[k]) > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var warnings []string
	for _, k := range keys {
		for _, dc := range dropped[k] {
			for _, ac := range added[k] {
				if dc.normType == ac.normType {
					warnings = append(warnings, fmt.Sprintf(
						"possible column rename on %s: dropped %q and added %q (compatible type %q); Stratum does not guess renames — review before applying",
						k, dc.name, ac.name, dc.normType,
					))
				}
			}
		}
	}
	return warnings
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeFKActionDiff(act string) string {
	u := strings.ToUpper(strings.TrimSpace(act))
	u = strings.ReplaceAll(u, "_", " ")
	if u == "" || u == "NO ACTION" {
		return ""
	}
	return u
}

func normalizeFKDeferKey(k string) string {
	lk := strings.ToLower(k)
	if idx := strings.IndexByte(lk, '|'); idx >= 0 {
		prefix := lk[:idx]
		if isAllDigits(prefix) {
			return lk[idx:]
		}
	}
	return lk
}

func indexViewsCI(vs []*schema.View, ci bool) map[string]*schema.View {
	m := make(map[string]*schema.View, len(vs))
	for _, v := range vs {
		m[normID(v.Name, ci)] = v
	}
	return m
}

func indexTriggersCI(trgs []*schema.Trigger, ci bool) map[string]*schema.Trigger {
	m := make(map[string]*schema.Trigger, len(trgs))
	for _, t := range trgs {
		m[normID(t.Name, ci)] = t
	}
	return m
}

func indexChecks(chks []*schema.Check) map[string]*schema.Check {
	m := make(map[string]*schema.Check, len(chks))
	nameCount := make(map[string]int, len(chks))
	for _, c := range chks {
		if c.Name != "" {
			nameCount[c.Name]++
		}
	}
	for _, c := range chks {
		if c.Name != "" && nameCount[c.Name] == 1 {
			m["name:"+c.Name] = c
		} else {
			m["def:"+canonicalJSON(c)] = c
		}
	}
	return m
}

func isRebuildDestructive(ft, tt *schema.Table) bool {
	toCols := indexColumns(tt.Columns)
	for _, fc := range ft.Columns {
		if _, ok := toCols[fc.Name]; !ok {
			return true
		}
	}
	if ft.PrimaryKey != nil && !equalNoPos(ft.PrimaryKey, tt.PrimaryKey) {
		return true
	}
	toFKs := indexFKs(tt.ForeignKeys)
	for k, ffk := range indexFKs(ft.ForeignKeys) {
		if tfk, ok := toFKs[k]; !ok || !equalNoPos(ffk, tfk) {
			return true
		}
	}
	toChecks := indexChecks(tt.Checks)
	for k, fchk := range indexChecks(ft.Checks) {
		if tchk, ok := toChecks[k]; !ok || !equalNoPos(fchk, tchk) {
			return true
		}
	}
	toIdx := indexIndexes(tt.Indexes)
	for k, fix := range indexIndexes(ft.Indexes) {
		if fix.Unique {
			if tix, ok := toIdx[k]; !ok || !equalNoPos(fix, tix) {
				return true
			}
		}
	}
	toTrgs := indexTriggers(tt.Triggers)
	for k := range indexTriggers(ft.Triggers) {
		if _, ok := toTrgs[k]; !ok {
			return true
		}
	}
	return false
}

// topoSortTables orders tables by foreign key dependencies with deterministic
// alphabetical tie-breaking. When reverse is false (ADD TABLE), parents precede
// children; when reverse is true (DROP TABLE), children precede parents.
func topoSortTables(tables []*schema.Table, reverse, ci bool) []*schema.Table {
	if len(tables) <= 1 {
		return sortedTables(tables)
	}
	base := sortedTables(tables)
	byName := make(map[string]*schema.Table, len(base))
	for _, t := range base {
		byName[normID(t.Name, ci)] = t
	}
	inDeg := make(map[string]int, len(base))
	adj := make(map[string][]string, len(base))
	for _, t := range base {
		k := normID(t.Name, ci)
		inDeg[k] = 0
	}
	for _, t := range base {
		child := normID(t.Name, ci)
		seenDep := make(map[string]bool)
		for _, fk := range t.ForeignKeys {
			parent := normID(fk.RefTable, ci)
			if parent == "" || parent == child || seenDep[parent] {
				continue
			}
			if _, ok := byName[parent]; !ok {
				continue
			}
			seenDep[parent] = true
			if !reverse {
				adj[parent] = append(adj[parent], child)
				inDeg[child]++
			} else {
				adj[child] = append(adj[child], parent)
				inDeg[parent]++
			}
		}
	}
	ready := make(stringMinHeap, 0, len(base))
	for _, t := range base {
		k := normID(t.Name, ci)
		if inDeg[k] == 0 {
			ready = append(ready, k)
		}
	}
	heap.Init(&ready)
	out := make([]*schema.Table, 0, len(base))
	emitted := make(map[string]bool, len(base))
	for len(ready) > 0 {
		cur := heap.Pop(&ready).(string)
		if emitted[cur] {
			continue
		}
		emitted[cur] = true
		out = append(out, byName[cur])
		for _, nxt := range adj[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				heap.Push(&ready, nxt)
			}
		}
	}
	if len(out) < len(base) {
		for _, t := range base {
			k := normID(t.Name, ci)
			if !emitted[k] {
				out = append(out, t)
			}
		}
	}
	return out
}

// topoSortViews orders views by View.Deps with deterministic alphabetical tie-breaking.
// When reverse is false (ADD VIEW), referenced views precede dependent views;
// when reverse is true (DROP VIEW), dependent views precede referenced views.
func topoSortViews(views []*schema.View, reverse, ci bool) []*schema.View {
	if len(views) <= 1 {
		return sortedViews(views)
	}
	base := sortedViews(views)
	byName := make(map[string]*schema.View, len(base))
	for _, v := range base {
		byName[normID(v.Name, ci)] = v
	}
	inDeg := make(map[string]int, len(base))
	adj := make(map[string][]string, len(base))
	for _, v := range base {
		inDeg[normID(v.Name, ci)] = 0
	}
	for _, v := range base {
		child := normID(v.Name, ci)
		seenDep := make(map[string]bool)
		for _, dep := range v.Deps {
			parent := dep
			if idx := strings.LastIndex(parent, "."); idx >= 0 {
				parent = parent[idx+1:]
			}
			parent = normID(parent, ci)
			if parent == "" || parent == child || seenDep[parent] {
				continue
			}
			if _, ok := byName[parent]; !ok {
				continue
			}
			seenDep[parent] = true
			if !reverse {
				adj[parent] = append(adj[parent], child)
				inDeg[child]++
			} else {
				adj[child] = append(adj[child], parent)
				inDeg[parent]++
			}
		}
	}
	ready := make(stringMinHeap, 0, len(base))
	for _, v := range base {
		k := normID(v.Name, ci)
		if inDeg[k] == 0 {
			ready = append(ready, k)
		}
	}
	heap.Init(&ready)
	out := make([]*schema.View, 0, len(base))
	emitted := make(map[string]bool, len(base))
	for len(ready) > 0 {
		cur := heap.Pop(&ready).(string)
		if emitted[cur] {
			continue
		}
		emitted[cur] = true
		out = append(out, byName[cur])
		for _, nxt := range adj[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				heap.Push(&ready, nxt)
			}
		}
	}
	if len(out) < len(base) {
		for _, v := range base {
			k := normID(v.Name, ci)
			if !emitted[k] {
				out = append(out, v)
			}
		}
	}
	return out
}
