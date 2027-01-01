package diff

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"

	"stratum/pkg/schema"
)

func writeLenStr(b *strings.Builder, s string) {
	b.WriteString(strconv.Itoa(len(s)))
	b.WriteByte(':')
	b.WriteString(s)
	b.WriteByte('|')
}

func writeBool(b *strings.Builder, v bool) {
	if v {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteByte('|')
}

func writeStrSlice(b *strings.Builder, ss []string) {
	b.WriteString(strconv.Itoa(len(ss)))
	b.WriteByte('[')
	for _, s := range ss {
		writeLenStr(b, s)
	}
	b.WriteByte(']')
}

func canonicalIndex(ix *schema.Index) string {
	if ix == nil {
		return "null"
	}
	var b strings.Builder
	b.Grow(64 + len(ix.Name) + len(ix.Where) + len(ix.Parts)*24)
	b.WriteString("IX|")
	writeLenStr(&b, ix.Name)
	writeBool(&b, ix.Unique)
	writeLenStr(&b, ix.Type)
	b.WriteString(strconv.Itoa(len(ix.Parts)))
	b.WriteByte('[')
	for _, p := range ix.Parts {
		writeLenStr(&b, p.Column)
		writeLenStr(&b, p.Expr)
		writeBool(&b, p.Desc)
		writeBool(&b, p.NullsLast)
		writeLenStr(&b, p.OpClass)
	}
	b.WriteByte(']')
	writeLenStr(&b, ix.Where)
	writeStrSlice(&b, ix.Include)
	writeBool(&b, ix.Invalid)
	if len(ix.Extensions) > 0 {
		extB, _ := json.Marshal(ix.Extensions)
		writeLenStr(&b, string(extB))
	}
	return b.String()
}

func canonicalForeignKey(fk *schema.ForeignKey) string {
	if fk == nil {
		return "null"
	}
	var b strings.Builder
	b.Grow(64 + len(fk.Name) + len(fk.RefTable) + len(fk.Columns)*16)
	b.WriteString("FK|")
	writeLenStr(&b, fk.Name)
	writeStrSlice(&b, fk.Columns)
	writeLenStr(&b, fk.RefSchema)
	writeLenStr(&b, fk.RefTable)
	writeStrSlice(&b, fk.RefColumns)
	writeLenStr(&b, fk.OnUpdate)
	writeLenStr(&b, fk.OnDelete)
	writeBool(&b, fk.NotValid)
	writeBool(&b, fk.NotEnforce)
	return b.String()
}

func canonicalCheck(c *schema.Check) string {
	if c == nil {
		return "null"
	}
	var b strings.Builder
	b.Grow(32 + len(c.Name) + len(c.Expr))
	b.WriteString("CK|")
	writeLenStr(&b, c.Name)
	writeLenStr(&b, c.Expr)
	writeBool(&b, c.NotValid)
	writeBool(&b, c.NotEnforce)
	return b.String()
}

func canonicalTrigger(tr *schema.Trigger) string {
	if tr == nil {
		return "null"
	}
	var b strings.Builder
	b.Grow(64 + len(tr.Name) + len(tr.Table) + len(tr.Definition))
	b.WriteString("TR|")
	writeLenStr(&b, tr.Name)
	writeLenStr(&b, tr.Schema)
	writeLenStr(&b, tr.Table)
	writeLenStr(&b, tr.Timing)
	writeStrSlice(&b, tr.Events)
	writeLenStr(&b, tr.Definition)
	return b.String()
}

// equalStrSlice treats nil and empty []string{} as semantically equivalent
// (matching firstDiffPath and JSON omitempty semantics).
func equalStrSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalExtMap(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			return false
		}
		if !equalNoPosReflect(reflect.ValueOf(av), reflect.ValueOf(bv)) {
			return false
		}
	}
	return true
}

func equalIdentityNoPos(a, b *schema.IdentitySpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Generation == b.Generation && a.Start == b.Start && a.Increment == b.Increment
}

func equalGeneratedNoPos(a, b *schema.GeneratedSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Expr == b.Expr && a.Type == b.Type
}

func equalPrimaryKeyNoPos(a, b *schema.PrimaryKey) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && equalStrSlice(a.Columns, b.Columns)
}

func equalIndexNoPos(a, b *schema.Index) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Name != b.Name || a.Unique != b.Unique || a.Type != b.Type || a.Where != b.Where || a.Invalid != b.Invalid {
		return false
	}
	if len(a.Parts) != len(b.Parts) {
		return false
	}
	for i := range a.Parts {
		if a.Parts[i] != b.Parts[i] {
			return false
		}
	}
	if !equalStrSlice(a.Include, b.Include) {
		return false
	}
	return equalExtMap(a.Extensions, b.Extensions)
}

func equalForeignKeyNoPos(a, b *schema.ForeignKey) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name &&
		a.RefSchema == b.RefSchema &&
		a.RefTable == b.RefTable &&
		a.OnUpdate == b.OnUpdate &&
		a.OnDelete == b.OnDelete &&
		a.NotValid == b.NotValid &&
		a.NotEnforce == b.NotEnforce &&
		equalStrSlice(a.Columns, b.Columns) &&
		equalStrSlice(a.RefColumns, b.RefColumns)
}

func equalCheckNoPos(a, b *schema.Check) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Expr == b.Expr && a.NotValid == b.NotValid && a.NotEnforce == b.NotEnforce
}

func equalTriggerNoPos(a, b *schema.Trigger) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Schema == b.Schema && a.Table == b.Table &&
		a.Timing == b.Timing && a.Definition == b.Definition && equalStrSlice(a.Events, b.Events)
}

func equalViewNoPos(a, b *schema.View) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Schema == b.Schema && a.Definition == b.Definition &&
		equalStrSlice(a.Deps, b.Deps) && equalExtMap(a.Extensions, b.Extensions)
}

func equalMaterializedViewNoPos(a, b *schema.MaterializedView) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Name != b.Name || a.Schema != b.Schema || a.Definition != b.Definition || len(a.Indexes) != len(b.Indexes) {
		return false
	}
	for i := range a.Indexes {
		if !equalIndexNoPos(a.Indexes[i], b.Indexes[i]) {
			return false
		}
	}
	return equalExtMap(a.Extensions, b.Extensions)
}

func equalEnumNoPos(a, b *schema.EnumType) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Schema == b.Schema && equalStrSlice(a.Values, b.Values)
}

func equalFunctionNoPos(a, b *schema.Function) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Schema == b.Schema && a.Args == b.Args &&
		a.ReturnType == b.ReturnType && a.Language == b.Language && a.Definition == b.Definition
}

func equalProcedureNoPos(a, b *schema.Procedure) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Schema == b.Schema && a.Args == b.Args &&
		a.Language == b.Language && a.Definition == b.Definition
}

func equalSequenceNoPos(a, b *schema.Sequence) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Schema == b.Schema && a.Start == b.Start &&
		a.Increment == b.Increment && equalInt64Ptr(a.MinValue, b.MinValue) &&
		equalInt64Ptr(a.MaxValue, b.MaxValue) && a.Cache == b.Cache && a.Cycle == b.Cycle
}

func equalDBExtensionNoPos(a, b *schema.DBExtension) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Schema == b.Schema && a.Version == b.Version
}

func equalPartitionNoPos(a, b *schema.PartitionSpec) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Strategy == b.Strategy && equalStrSlice(a.Parts, b.Parts)
}

func equalRLSPolicyNoPos(a, b *schema.RLSPolicy) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Command == b.Command && a.Using == b.Using &&
		a.WithCheck == b.WithCheck && a.Permissive == b.Permissive && equalStrSlice(a.Roles, b.Roles)
}

func equalRoleNoPos(a, b *schema.Role) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Login == b.Login && a.Superuser == b.Superuser &&
		a.CreateDB == b.CreateDB && a.CreateRole == b.CreateRole && a.Inherit == b.Inherit
}

func equalCustomObjectsNoPos(a, b []schema.CustomObject) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Engine != b[i].Engine || a[i].Kind != b[i].Kind || a[i].Schema != b[i].Schema ||
			a[i].Name != b[i].Name || a[i].Definition != b[i].Definition || !equalExtMap(a[i].Attrs, b[i].Attrs) {
			return false
		}
	}
	return true
}

func equalUnsupportedObjectsNoPos(a, b []schema.UnsupportedObject) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalColumnNoPos(a, b *schema.Column) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.Type == b.Type && a.Null == b.Null &&
		a.Default == b.Default && a.Collation == b.Collation && a.Comment == b.Comment &&
		equalIdentityNoPos(a.Identity, b.Identity) &&
		equalGeneratedNoPos(a.Generated, b.Generated) &&
		equalExtMap(a.Extensions, b.Extensions)
}

func equalTableNoPos(a, b *schema.Table) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Name != b.Name || a.Schema != b.Schema || a.RLSEnabled != b.RLSEnabled ||
		a.WithoutRowID != b.WithoutRowID || a.Strict != b.Strict || a.Comment != b.Comment {
		return false
	}
	if len(a.Columns) != len(b.Columns) || len(a.Indexes) != len(b.Indexes) ||
		len(a.ForeignKeys) != len(b.ForeignKeys) || len(a.Checks) != len(b.Checks) ||
		len(a.Triggers) != len(b.Triggers) || len(a.RLSPolicies) != len(b.RLSPolicies) {
		return false
	}
	if !equalPrimaryKeyNoPos(a.PrimaryKey, b.PrimaryKey) || !equalPartitionNoPos(a.Partition, b.Partition) {
		return false
	}
	for i := range a.Columns {
		if !equalColumnNoPos(a.Columns[i], b.Columns[i]) {
			return false
		}
	}
	for i := range a.Indexes {
		if !equalIndexNoPos(a.Indexes[i], b.Indexes[i]) {
			return false
		}
	}
	for i := range a.ForeignKeys {
		if !equalForeignKeyNoPos(a.ForeignKeys[i], b.ForeignKeys[i]) {
			return false
		}
	}
	for i := range a.Checks {
		if !equalCheckNoPos(a.Checks[i], b.Checks[i]) {
			return false
		}
	}
	for i := range a.Triggers {
		if !equalTriggerNoPos(a.Triggers[i], b.Triggers[i]) {
			return false
		}
	}
	for i := range a.RLSPolicies {
		if !equalRLSPolicyNoPos(a.RLSPolicies[i], b.RLSPolicies[i]) {
			return false
		}
	}
	return equalExtMap(a.Extensions, b.Extensions)
}

func equalSchemaNoPos(a, b *schema.Schema) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Name != b.Name || len(a.Tables) != len(b.Tables) || len(a.Views) != len(b.Views) ||
		len(a.MaterializedViews) != len(b.MaterializedViews) || len(a.Enums) != len(b.Enums) ||
		len(a.Functions) != len(b.Functions) || len(a.Procedures) != len(b.Procedures) ||
		len(a.Sequences) != len(b.Sequences) || len(a.DBExtensions) != len(b.DBExtensions) {
		return false
	}
	for i := range a.Tables {
		if !equalTableNoPos(a.Tables[i], b.Tables[i]) {
			return false
		}
	}
	for i := range a.Views {
		if !equalViewNoPos(a.Views[i], b.Views[i]) {
			return false
		}
	}
	for i := range a.MaterializedViews {
		if !equalMaterializedViewNoPos(a.MaterializedViews[i], b.MaterializedViews[i]) {
			return false
		}
	}
	for i := range a.Enums {
		if !equalEnumNoPos(a.Enums[i], b.Enums[i]) {
			return false
		}
	}
	for i := range a.Functions {
		if !equalFunctionNoPos(a.Functions[i], b.Functions[i]) {
			return false
		}
	}
	for i := range a.Procedures {
		if !equalProcedureNoPos(a.Procedures[i], b.Procedures[i]) {
			return false
		}
	}
	for i := range a.Sequences {
		if !equalSequenceNoPos(a.Sequences[i], b.Sequences[i]) {
			return false
		}
	}
	for i := range a.DBExtensions {
		if !equalDBExtensionNoPos(a.DBExtensions[i], b.DBExtensions[i]) {
			return false
		}
	}
	return equalExtMap(a.Extensions, b.Extensions) &&
		equalCustomObjectsNoPos(a.CustomObjects, b.CustomObjects) &&
		equalUnsupportedObjectsNoPos(a.UnsupportedObjects, b.UnsupportedObjects)
}

func equalRealmNoPos(a, b *schema.Realm) bool {
	if a == nil || b == nil {
		return a == b
	}
	if len(a.Schemas) != len(b.Schemas) || len(a.Roles) != len(b.Roles) {
		return false
	}
	for i := range a.Schemas {
		if !equalSchemaNoPos(a.Schemas[i], b.Schemas[i]) {
			return false
		}
	}
	for i := range a.Roles {
		if !equalRoleNoPos(a.Roles[i], b.Roles[i]) {
			return false
		}
	}
	return equalExtMap(a.Extensions, b.Extensions) &&
		equalCustomObjectsNoPos(a.CustomObjects, b.CustomObjects) &&
		equalUnsupportedObjectsNoPos(a.UnsupportedObjects, b.UnsupportedObjects)
}
