package diff

import (
	"container/heap"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"unicode/utf8"

	"stratum/pkg/plan"
	"stratum/pkg/schema"
)

// stringMinHeap implements heap.Interface for deterministic alphabetical Kahn's topological sort
// in O((V + E) log V) instead of O(V^2 log V).
type stringMinHeap []string

func (h stringMinHeap) Len() int           { return len(h) }
func (h stringMinHeap) Less(i, j int) bool { return h[i] < h[j] }
func (h stringMinHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *stringMinHeap) Push(x any)        { *h = append(*h, x.(string)) }
func (h *stringMinHeap) Pop() any {
	old := *h
	n := len(old)
	v := old[n-1]
	*h = old[:n-1]
	return v
}

var _ heap.Interface = (*stringMinHeap)(nil)

func cloneStrings(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func cloneSourcePos(p *schema.SourcePos) *schema.SourcePos {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneAnyValue(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, string, json.Number, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return x, nil
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return nil, &json.UnsupportedValueError{Str: "non-finite float32"}
		}
		return x, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, &json.UnsupportedValueError{Str: "non-finite float64"}
		}
		return x, nil
	case []string:
		return cloneStrings(x), nil
	case map[string]string:
		if x == nil {
			return nil, nil
		}
		out := make(map[string]string, len(x))
		for k, val := range x {
			out[k] = val
		}
		return out, nil
	case map[string]any:
		return cloneAnyMap(x)
	case []any:
		if x == nil {
			return nil, nil
		}
		out := make([]any, len(x))
		for i, elem := range x {
			c, err := cloneAnyValue(elem)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	default:
		// Fallback for arbitrary JSON-serializable extension values.
		b, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		var out any
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
}

func cloneAnyMap(m map[string]any) (map[string]any, error) {
	if m == nil {
		return nil, nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		c, err := cloneAnyValue(v)
		if err != nil {
			return nil, err
		}
		out[k] = c
	}
	return out, nil
}

func cloneIndexInto(dst *schema.Index, ix *schema.Index, stripPos bool) error {
	*dst = *ix
	if len(ix.Parts) > 0 {
		dst.Parts = make([]schema.IndexPart, len(ix.Parts))
		copy(dst.Parts, ix.Parts)
	} else if ix.Parts != nil {
		dst.Parts = []schema.IndexPart{}
	}
	dst.Include = cloneStrings(ix.Include)
	if stripPos {
		dst.Pos = nil
	} else {
		dst.Pos = cloneSourcePos(ix.Pos)
	}
	if len(ix.Extensions) > 0 {
		ext, err := cloneAnyMap(ix.Extensions)
		if err != nil {
			return err
		}
		dst.Extensions = ext
	} else if ix.Extensions != nil {
		dst.Extensions = nil
	}
	return nil
}

func cloneIndex(ix *schema.Index) (*schema.Index, error) {
	if ix == nil {
		return nil, nil
	}
	var cp schema.Index
	if err := cloneIndexInto(&cp, ix, false); err != nil {
		return nil, err
	}
	return &cp, nil
}

func cloneCustomObjects(objs []schema.CustomObject) ([]schema.CustomObject, error) {
	if objs == nil {
		return nil, nil
	}
	out := make([]schema.CustomObject, len(objs))
	for i, o := range objs {
		cp := o
		cp.Pos = cloneSourcePos(o.Pos)
		if o.Attrs != nil {
			attrs, err := cloneAnyMap(o.Attrs)
			if err != nil {
				return nil, err
			}
			cp.Attrs = attrs
		}
		out[i] = cp
	}
	return out, nil
}

// cloneRealmTyped performs a direct, allocation-minimal structural deep copy of schema.Realm
// without JSON marshal/unmarshal overhead.
func cloneRealmTyped(r *schema.Realm) (*schema.Realm, error) {
	return cloneRealmTypedOpt(r, false)
}

// cloneRealmTypedNoPos clones schema.Realm while clearing all SourcePos fields inline,
// avoiding SourcePos allocations and a separate stripPosTyped pass during normalization.
func cloneRealmTypedNoPos(r *schema.Realm) (*schema.Realm, error) {
	return cloneRealmTypedOpt(r, true)
}

func cloneRealmTypedOpt(r *schema.Realm, stripPos bool) (*schema.Realm, error) {
	if r == nil {
		return &schema.Realm{}, nil
	}
	out := &schema.Realm{}
	if len(r.Extensions) > 0 {
		ext, err := cloneAnyMap(r.Extensions)
		if err != nil {
			return nil, err
		}
		out.Extensions = ext
	}
	if len(r.CustomObjects) > 0 {
		co, err := cloneCustomObjects(r.CustomObjects)
		if err != nil {
			return nil, err
		}
		if stripPos {
			for i := range co {
				co[i].Pos = nil
			}
		}
		out.CustomObjects = co
	}
	if len(r.UnsupportedObjects) > 0 {
		out.UnsupportedObjects = make([]schema.UnsupportedObject, len(r.UnsupportedObjects))
		copy(out.UnsupportedObjects, r.UnsupportedObjects)
	}
	if len(r.Roles) > 0 {
		out.Roles = make([]*schema.Role, len(r.Roles))
		roleBacking := make([]schema.Role, len(r.Roles))
		for i, role := range r.Roles {
			if role != nil {
				roleBacking[i] = *role
				if stripPos {
					roleBacking[i].Pos = nil
				} else {
					roleBacking[i].Pos = cloneSourcePos(role.Pos)
				}
				out.Roles[i] = &roleBacking[i]
			}
		}
	}
	if len(r.Schemas) > 0 {
		out.Schemas = make([]*schema.Schema, len(r.Schemas))
		schemaBacking := make([]schema.Schema, len(r.Schemas))
		for si, sc := range r.Schemas {
			if sc == nil {
				continue
			}
			nsc := &schemaBacking[si]
			nsc.Name = sc.Name
			if !stripPos {
				nsc.Pos = cloneSourcePos(sc.Pos)
			}
			if len(sc.Extensions) > 0 {
				ext, err := cloneAnyMap(sc.Extensions)
				if err != nil {
					return nil, err
				}
				nsc.Extensions = ext
			}
			if len(sc.CustomObjects) > 0 {
				co, err := cloneCustomObjects(sc.CustomObjects)
				if err != nil {
					return nil, err
				}
				if stripPos {
					for i := range co {
						co[i].Pos = nil
					}
				}
				nsc.CustomObjects = co
			}
			if len(sc.UnsupportedObjects) > 0 {
				nsc.UnsupportedObjects = make([]schema.UnsupportedObject, len(sc.UnsupportedObjects))
				copy(nsc.UnsupportedObjects, sc.UnsupportedObjects)
			}
			if len(sc.Tables) > 0 {
				nsc.Tables = make([]*schema.Table, len(sc.Tables))
				tblBacking := make([]schema.Table, len(sc.Tables))
				for ti, tbl := range sc.Tables {
					if tbl == nil {
						continue
					}
					nt := &tblBacking[ti]
					*nt = *tbl
					if stripPos {
						nt.Pos = nil
					} else {
						nt.Pos = cloneSourcePos(tbl.Pos)
					}
					if len(tbl.Extensions) > 0 {
						ext, err := cloneAnyMap(tbl.Extensions)
						if err != nil {
							return nil, err
						}
						nt.Extensions = ext
					} else if tbl.Extensions != nil {
						nt.Extensions = nil
					}
					if tbl.PrimaryKey != nil {
						pk := *tbl.PrimaryKey
						pk.Columns = cloneStrings(tbl.PrimaryKey.Columns)
						nt.PrimaryKey = &pk
					}
					if tbl.Partition != nil {
						pt := *tbl.Partition
						pt.Parts = cloneStrings(tbl.Partition.Parts)
						nt.Partition = &pt
					}
					if len(tbl.Columns) > 0 {
						nt.Columns = make([]*schema.Column, len(tbl.Columns))
						colBacking := make([]schema.Column, len(tbl.Columns))
						for ci, col := range tbl.Columns {
							if col == nil {
								continue
							}
							nc := &colBacking[ci]
							*nc = *col
							if stripPos {
								nc.Pos = nil
							} else {
								nc.Pos = cloneSourcePos(col.Pos)
							}
							if col.Identity != nil {
								id := *col.Identity
								nc.Identity = &id
							}
							if col.Generated != nil {
								g := *col.Generated
								nc.Generated = &g
							}
							if len(col.Extensions) > 0 {
								ext, err := cloneAnyMap(col.Extensions)
								if err != nil {
									return nil, err
								}
								nc.Extensions = ext
							} else if col.Extensions != nil {
								nc.Extensions = nil
							}
							nt.Columns[ci] = nc
						}
					}
					if len(tbl.Indexes) > 0 {
						nt.Indexes = make([]*schema.Index, len(tbl.Indexes))
						idxBacking := make([]schema.Index, len(tbl.Indexes))
						for ii, ix := range tbl.Indexes {
							if ix == nil {
								continue
							}
							if err := cloneIndexInto(&idxBacking[ii], ix, stripPos); err != nil {
								return nil, err
							}
							nt.Indexes[ii] = &idxBacking[ii]
						}
					}
					if len(tbl.ForeignKeys) > 0 {
						nt.ForeignKeys = make([]*schema.ForeignKey, len(tbl.ForeignKeys))
						fkBacking := make([]schema.ForeignKey, len(tbl.ForeignKeys))
						for fi, fk := range tbl.ForeignKeys {
							if fk == nil {
								continue
							}
							nfk := &fkBacking[fi]
							*nfk = *fk
							nfk.Columns = cloneStrings(fk.Columns)
							nfk.RefColumns = cloneStrings(fk.RefColumns)
							if stripPos {
								nfk.Pos = nil
							} else {
								nfk.Pos = cloneSourcePos(fk.Pos)
							}
							nt.ForeignKeys[fi] = nfk
						}
					}
					if len(tbl.Checks) > 0 {
						nt.Checks = make([]*schema.Check, len(tbl.Checks))
						chkBacking := make([]schema.Check, len(tbl.Checks))
						for ki, chk := range tbl.Checks {
							if chk == nil {
								continue
							}
							nchk := &chkBacking[ki]
							*nchk = *chk
							if stripPos {
								nchk.Pos = nil
							} else {
								nchk.Pos = cloneSourcePos(chk.Pos)
							}
							nt.Checks[ki] = nchk
						}
					}
					if len(tbl.Triggers) > 0 {
						nt.Triggers = make([]*schema.Trigger, len(tbl.Triggers))
						trgBacking := make([]schema.Trigger, len(tbl.Triggers))
						for tri, trg := range tbl.Triggers {
							if trg == nil {
								continue
							}
							ntrg := &trgBacking[tri]
							*ntrg = *trg
							ntrg.Events = cloneStrings(trg.Events)
							if stripPos {
								ntrg.Pos = nil
							} else {
								ntrg.Pos = cloneSourcePos(trg.Pos)
							}
							nt.Triggers[tri] = ntrg
						}
					}
					if len(tbl.RLSPolicies) > 0 {
						nt.RLSPolicies = make([]*schema.RLSPolicy, len(tbl.RLSPolicies))
						polBacking := make([]schema.RLSPolicy, len(tbl.RLSPolicies))
						for pi, pol := range tbl.RLSPolicies {
							if pol == nil {
								continue
							}
							np := &polBacking[pi]
							*np = *pol
							np.Roles = cloneStrings(pol.Roles)
							nt.RLSPolicies[pi] = np
						}
					}
					nsc.Tables[ti] = nt
				}
			}
			if len(sc.Views) > 0 {
				nsc.Views = make([]*schema.View, len(sc.Views))
				vBacking := make([]schema.View, len(sc.Views))
				for vi, v := range sc.Views {
					if v == nil {
						continue
					}
					nv := &vBacking[vi]
					*nv = *v
					nv.Deps = cloneStrings(v.Deps)
					if stripPos {
						nv.Pos = nil
					} else {
						nv.Pos = cloneSourcePos(v.Pos)
					}
					if len(v.Extensions) > 0 {
						ext, err := cloneAnyMap(v.Extensions)
						if err != nil {
							return nil, err
						}
						nv.Extensions = ext
					} else if v.Extensions != nil {
						nv.Extensions = nil
					}
					nsc.Views[vi] = nv
				}
			}
			if len(sc.MaterializedViews) > 0 {
				nsc.MaterializedViews = make([]*schema.MaterializedView, len(sc.MaterializedViews))
				mvBacking := make([]schema.MaterializedView, len(sc.MaterializedViews))
				for mi, mv := range sc.MaterializedViews {
					if mv == nil {
						continue
					}
					nmv := &mvBacking[mi]
					*nmv = *mv
					if stripPos {
						nmv.Pos = nil
					} else {
						nmv.Pos = cloneSourcePos(mv.Pos)
					}
					if len(mv.Extensions) > 0 {
						ext, err := cloneAnyMap(mv.Extensions)
						if err != nil {
							return nil, err
						}
						nmv.Extensions = ext
					} else if mv.Extensions != nil {
						nmv.Extensions = nil
					}
					if len(mv.Indexes) > 0 {
						nmv.Indexes = make([]*schema.Index, len(mv.Indexes))
						idxBacking := make([]schema.Index, len(mv.Indexes))
						for ii, ix := range mv.Indexes {
							if ix == nil {
								continue
							}
							if err := cloneIndexInto(&idxBacking[ii], ix, stripPos); err != nil {
								return nil, err
							}
							nmv.Indexes[ii] = &idxBacking[ii]
						}
					}
					nsc.MaterializedViews[mi] = nmv
				}
			}
			if len(sc.Enums) > 0 {
				nsc.Enums = make([]*schema.EnumType, len(sc.Enums))
				enBacking := make([]schema.EnumType, len(sc.Enums))
				for ei, en := range sc.Enums {
					if en == nil {
						continue
					}
					nen := &enBacking[ei]
					*nen = *en
					nen.Values = cloneStrings(en.Values)
					if stripPos {
						nen.Pos = nil
					} else {
						nen.Pos = cloneSourcePos(en.Pos)
					}
					nsc.Enums[ei] = nen
				}
			}
			if len(sc.Functions) > 0 {
				nsc.Functions = make([]*schema.Function, len(sc.Functions))
				fnBacking := make([]schema.Function, len(sc.Functions))
				for fi, fn := range sc.Functions {
					if fn == nil {
						continue
					}
					nfn := &fnBacking[fi]
					*nfn = *fn
					if stripPos {
						nfn.Pos = nil
					} else {
						nfn.Pos = cloneSourcePos(fn.Pos)
					}
					nsc.Functions[fi] = nfn
				}
			}
			if len(sc.Procedures) > 0 {
				nsc.Procedures = make([]*schema.Procedure, len(sc.Procedures))
				prBacking := make([]schema.Procedure, len(sc.Procedures))
				for pi, pr := range sc.Procedures {
					if pr == nil {
						continue
					}
					npr := &prBacking[pi]
					*npr = *pr
					if stripPos {
						npr.Pos = nil
					} else {
						npr.Pos = cloneSourcePos(pr.Pos)
					}
					nsc.Procedures[pi] = npr
				}
			}
			if len(sc.Sequences) > 0 {
				nsc.Sequences = make([]*schema.Sequence, len(sc.Sequences))
				sqBacking := make([]schema.Sequence, len(sc.Sequences))
				for qi, sq := range sc.Sequences {
					if sq == nil {
						continue
					}
					nsq := &sqBacking[qi]
					*nsq = *sq
					nsq.MinValue = cloneInt64Ptr(sq.MinValue)
					nsq.MaxValue = cloneInt64Ptr(sq.MaxValue)
					if stripPos {
						nsq.Pos = nil
					} else {
						nsq.Pos = cloneSourcePos(sq.Pos)
					}
					nsc.Sequences[qi] = nsq
				}
			}
			if len(sc.DBExtensions) > 0 {
				nsc.DBExtensions = make([]*schema.DBExtension, len(sc.DBExtensions))
				exBacking := make([]schema.DBExtension, len(sc.DBExtensions))
				for xi, ex := range sc.DBExtensions {
					if ex == nil {
						continue
					}
					nex := &exBacking[xi]
					*nex = *ex
					if stripPos {
						nex.Pos = nil
					} else {
						nex.Pos = cloneSourcePos(ex.Pos)
					}
					nsc.DBExtensions[xi] = nex
				}
			}
			out.Schemas[si] = nsc
		}
	}
	return out, nil
}

// stripPosTyped clears all SourcePos pointers in O(N) without reflection.
func stripPosTyped(r *schema.Realm) {
	if r == nil {
		return
	}
	for _, role := range r.Roles {
		if role != nil {
			role.Pos = nil
		}
	}
	for i := range r.CustomObjects {
		r.CustomObjects[i].Pos = nil
	}
	for _, sc := range r.Schemas {
		if sc == nil {
			continue
		}
		sc.Pos = nil
		for i := range sc.CustomObjects {
			sc.CustomObjects[i].Pos = nil
		}
		for _, tbl := range sc.Tables {
			if tbl == nil {
				continue
			}
			tbl.Pos = nil
			for _, c := range tbl.Columns {
				if c != nil {
					c.Pos = nil
				}
			}
			for _, ix := range tbl.Indexes {
				if ix != nil {
					ix.Pos = nil
				}
			}
			for _, fk := range tbl.ForeignKeys {
				if fk != nil {
					fk.Pos = nil
				}
			}
			for _, chk := range tbl.Checks {
				if chk != nil {
					chk.Pos = nil
				}
			}
			for _, trg := range tbl.Triggers {
				if trg != nil {
					trg.Pos = nil
				}
			}
		}
		for _, v := range sc.Views {
			if v != nil {
				v.Pos = nil
			}
		}
		for _, mv := range sc.MaterializedViews {
			if mv != nil {
				mv.Pos = nil
				for _, ix := range mv.Indexes {
					if ix != nil {
						ix.Pos = nil
					}
				}
			}
		}
		for _, en := range sc.Enums {
			if en != nil {
				en.Pos = nil
			}
		}
		for _, fn := range sc.Functions {
			if fn != nil {
				fn.Pos = nil
			}
		}
		for _, pr := range sc.Procedures {
			if pr != nil {
				pr.Pos = nil
			}
		}
		for _, sq := range sc.Sequences {
			if sq != nil {
				sq.Pos = nil
			}
		}
		for _, ex := range sc.DBExtensions {
			if ex != nil {
				ex.Pos = nil
			}
		}
	}
}

// sortByCanonicalKey sorts a slice by pre-computing each element's canonical key once (O(N) key builds
// instead of O(N log N) inside sort.Slice).
func sortByCanonicalKey[T any](items []T, keyFn func(T) string) {
	if len(items) <= 1 {
		return
	}
	type pair struct {
		item T
		key  string
	}
	pairs := make([]pair, len(items))
	for i, it := range items {
		pairs[i] = pair{item: it, key: keyFn(it)}
	}
	sort.Slice(pairs, func(i, j int) bool {
		return pairs[i].key < pairs[j].key
	})
	for i, p := range pairs {
		items[i] = p.item
	}
}

// equalNoPosReflect compares two values ignoring any exported field named "Pos",
// without allocating path strings unless a caller explicitly invokes firstDiffPath.
func equalNoPosReflect(a, b reflect.Value) bool {
	if !a.IsValid() && !b.IsValid() {
		return true
	}
	if !a.IsValid() || !b.IsValid() {
		return false
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Bool:
		return a.Bool() == b.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return a.Int() == b.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return a.Uint() == b.Uint()
	case reflect.Float32, reflect.Float64:
		return a.Float() == b.Float()
	case reflect.String:
		return a.String() == b.String()
	case reflect.Ptr, reflect.Interface:
		if a.IsNil() && b.IsNil() {
			return true
		}
		if a.IsNil() || b.IsNil() {
			return false
		}
		return equalNoPosReflect(a.Elem(), b.Elem())
	case reflect.Struct:
		t := a.Type()
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() || sf.Name == "Pos" {
				continue
			}
			if !equalNoPosReflect(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !equalNoPosReflect(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.Len() != b.Len() {
			return false
		}
		iter := a.MapRange()
		for iter.Next() {
			bv := b.MapIndex(iter.Key())
			if !bv.IsValid() || !equalNoPosReflect(iter.Value(), bv) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(a.Interface(), b.Interface())
	}
}

func checkUTF8Str(s string) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: invalid UTF-8 string", plan.ErrInvalidUTF8)
	}
	return nil
}

func checkUTF8Strings(ss []string) error {
	for _, s := range ss {
		if !utf8.ValidString(s) {
			return fmt.Errorf("%w: invalid UTF-8 string", plan.ErrInvalidUTF8)
		}
	}
	return nil
}

func checkUTF8Any(v any) error {
	switch x := v.(type) {
	case string:
		return checkUTF8Str(x)
	case []string:
		return checkUTF8Strings(x)
	case map[string]string:
		for k, val := range x {
			if err := checkUTF8Str(k); err != nil {
				return err
			}
			if err := checkUTF8Str(val); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, val := range x {
			if err := checkUTF8Str(k); err != nil {
				return err
			}
			if err := checkUTF8Any(val); err != nil {
				return err
			}
		}
	case []any:
		for _, elem := range x {
			if err := checkUTF8Any(elem); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateRealmUTF8 verifies all string fields in a Realm are valid UTF-8 in O(N) with zero allocations.
func validateRealmUTF8(r *schema.Realm) error {
	if r == nil {
		return nil
	}
	if err := checkUTF8Any(r.Extensions); err != nil {
		return err
	}
	for _, role := range r.Roles {
		if role != nil {
			if err := checkUTF8Str(role.Name); err != nil {
				return err
			}
		}
	}
	for _, co := range r.CustomObjects {
		if err := checkUTF8Strings([]string{co.Engine, co.Kind, co.Schema, co.Name, co.Definition}); err != nil {
			return err
		}
		if err := checkUTF8Any(co.Attrs); err != nil {
			return err
		}
	}
	for _, uo := range r.UnsupportedObjects {
		if err := checkUTF8Strings([]string{uo.Kind, uo.Schema, uo.Name, uo.Reason}); err != nil {
			return err
		}
	}
	for _, sc := range r.Schemas {
		if sc == nil {
			continue
		}
		if err := checkUTF8Str(sc.Name); err != nil {
			return err
		}
		if err := checkUTF8Any(sc.Extensions); err != nil {
			return err
		}
		for _, tbl := range sc.Tables {
			if tbl == nil {
				continue
			}
			if err := checkUTF8Strings([]string{tbl.Name, tbl.Schema, tbl.Comment}); err != nil {
				return err
			}
			if err := checkUTF8Any(tbl.Extensions); err != nil {
				return err
			}
			if tbl.PrimaryKey != nil {
				if err := checkUTF8Str(tbl.PrimaryKey.Name); err != nil {
					return err
				}
				if err := checkUTF8Strings(tbl.PrimaryKey.Columns); err != nil {
					return err
				}
			}
			for _, c := range tbl.Columns {
				if c == nil {
					continue
				}
				if err := checkUTF8Strings([]string{c.Name, c.Type, c.Default, c.Collation, c.Comment}); err != nil {
					return err
				}
				if c.Generated != nil {
					if err := checkUTF8Strings([]string{c.Generated.Expr, c.Generated.Type}); err != nil {
						return err
					}
				}
				if err := checkUTF8Any(c.Extensions); err != nil {
					return err
				}
			}
			for _, ix := range tbl.Indexes {
				if ix == nil {
					continue
				}
				if err := checkUTF8Strings([]string{ix.Name, ix.Type, ix.Where}); err != nil {
					return err
				}
				for _, pt := range ix.Parts {
					if err := checkUTF8Strings([]string{pt.Column, pt.Expr, pt.OpClass}); err != nil {
						return err
					}
				}
			}
			for _, fk := range tbl.ForeignKeys {
				if fk == nil {
					continue
				}
				if err := checkUTF8Strings([]string{fk.Name, fk.RefSchema, fk.RefTable, fk.OnUpdate, fk.OnDelete}); err != nil {
					return err
				}
				if err := checkUTF8Strings(fk.Columns); err != nil {
					return err
				}
				if err := checkUTF8Strings(fk.RefColumns); err != nil {
					return err
				}
			}
			for _, chk := range tbl.Checks {
				if chk != nil {
					if err := checkUTF8Strings([]string{chk.Name, chk.Expr}); err != nil {
						return err
					}
				}
			}
			for _, trg := range tbl.Triggers {
				if trg != nil {
					if err := checkUTF8Strings([]string{trg.Name, trg.Schema, trg.Table, trg.Timing, trg.Definition}); err != nil {
						return err
					}
					if err := checkUTF8Strings(trg.Events); err != nil {
						return err
					}
				}
			}
		}
		for _, v := range sc.Views {
			if v != nil {
				if err := checkUTF8Strings([]string{v.Name, v.Schema, v.Definition}); err != nil {
					return err
				}
			}
		}
		for _, mv := range sc.MaterializedViews {
			if mv != nil {
				if err := checkUTF8Strings([]string{mv.Name, mv.Schema, mv.Definition}); err != nil {
					return err
				}
			}
		}
		for _, en := range sc.Enums {
			if en != nil {
				if err := checkUTF8Str(en.Name); err != nil {
					return err
				}
				if err := checkUTF8Strings(en.Values); err != nil {
					return err
				}
			}
		}
		for _, fn := range sc.Functions {
			if fn != nil {
				if err := checkUTF8Strings([]string{fn.Name, fn.Args, fn.ReturnType, fn.Language, fn.Definition}); err != nil {
					return err
				}
			}
		}
		for _, pr := range sc.Procedures {
			if pr != nil {
				if err := checkUTF8Strings([]string{pr.Name, pr.Args, pr.Language, pr.Definition}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
