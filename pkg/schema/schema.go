// Package schema defines the dialect-neutral database schema AST and extension registry.
// It has zero dependencies on other stratum packages to guarantee an acyclic import graph.
package schema

import (
	"fmt"
	"sync"
)

// SourcePos tracks the origin of a schema element (e.g. HCL file/line or -- atlas:pos).
type SourcePos struct {
	Filename string `json:"filename,omitempty"`
	Start    int    `json:"start,omitempty"`
	End      int    `json:"end,omitempty"`
}

// ExtensionCodec validates and canonicalizes engine-specific extensions (e.g. MySQL, SQL Server, ClickHouse).
type ExtensionCodec interface {
	Key() string
	Validate(value any) error
}

var (
	extMu     sync.RWMutex
	extCodecs = map[string]ExtensionCodec{}
)

// RegisterExtensionCodec registers a codec for engine-specific schema extensions without changing core types.
func RegisterExtensionCodec(codec ExtensionCodec) error {
	if codec == nil || codec.Key() == "" {
		return fmt.Errorf("schema: extension codec and key must be non-empty")
	}
	extMu.Lock()
	defer extMu.Unlock()
	if _, exists := extCodecs[codec.Key()]; exists {
		return fmt.Errorf("schema: extension codec %q already registered", codec.Key())
	}
	extCodecs[codec.Key()] = codec
	return nil
}

// LookupExtensionCodec returns a registered extension codec by key.
func LookupExtensionCodec(key string) (ExtensionCodec, bool) {
	extMu.RLock()
	defer extMu.RUnlock()
	c, ok := extCodecs[key]
	return c, ok
}

// Realm is the top-level inspected or desired database state.
type Realm struct {
	Schemas            []*Schema           `json:"schemas,omitempty"`
	Roles              []*Role             `json:"roles,omitempty"`
	Extensions         map[string]any      `json:"extensions,omitempty"`
	CustomObjects      []CustomObject      `json:"custom_objects,omitempty"`
	UnsupportedObjects []UnsupportedObject `json:"unsupported_objects,omitempty"`
}

// Schema represents a namespace/schema (or default namespace in engines without schemas).
type Schema struct {
	Name               string              `json:"name"`
	Tables             []*Table            `json:"tables,omitempty"`
	Views              []*View             `json:"views,omitempty"`
	MaterializedViews  []*MaterializedView `json:"materialized_views,omitempty"`
	Enums              []*EnumType         `json:"enums,omitempty"`
	Functions          []*Function         `json:"functions,omitempty"`
	Procedures         []*Procedure        `json:"procedures,omitempty"`
	Sequences          []*Sequence         `json:"sequences,omitempty"`
	DBExtensions       []*DBExtension      `json:"db_extensions,omitempty"`
	Extensions         map[string]any      `json:"extensions,omitempty"`
	CustomObjects      []CustomObject      `json:"custom_objects,omitempty"`
	UnsupportedObjects []UnsupportedObject `json:"unsupported_objects,omitempty"`
	Pos                *SourcePos          `json:"pos,omitempty"`
}

// Table represents a relational table.
type Table struct {
	Name         string         `json:"name"`
	Schema       string         `json:"schema,omitempty"`
	Columns      []*Column      `json:"columns,omitempty"`
	PrimaryKey   *PrimaryKey    `json:"primary_key,omitempty"`
	Indexes      []*Index       `json:"indexes,omitempty"`
	ForeignKeys  []*ForeignKey  `json:"foreign_keys,omitempty"`
	Checks       []*Check       `json:"checks,omitempty"`
	Triggers     []*Trigger     `json:"triggers,omitempty"`
	Partition    *PartitionSpec `json:"partition,omitempty"`
	RLSEnabled   bool           `json:"rls_enabled,omitempty"`
	RLSPolicies  []*RLSPolicy   `json:"rls_policies,omitempty"`
	WithoutRowID bool           `json:"without_rowid,omitempty"`
	Strict       bool           `json:"strict,omitempty"`
	Comment      string         `json:"comment,omitempty"`
	Extensions   map[string]any `json:"extensions,omitempty"`
	Pos          *SourcePos     `json:"pos,omitempty"`
}

// Column represents a table column.
type Column struct {
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	Null       bool           `json:"null"`
	Default    string         `json:"default,omitempty"`
	Identity   *IdentitySpec  `json:"identity,omitempty"`
	Generated  *GeneratedSpec `json:"generated,omitempty"`
	Collation  string         `json:"collation,omitempty"`
	Comment    string         `json:"comment,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`
	Pos        *SourcePos     `json:"pos,omitempty"`
}

// IdentitySpec describes an auto-increment or GENERATED AS IDENTITY column.
type IdentitySpec struct {
	Generation string `json:"generation"` // "ALWAYS" | "BY DEFAULT" | "AUTOINCREMENT"
	Start      int64  `json:"start,omitempty"`
	Increment  int64  `json:"increment,omitempty"`
}

// GeneratedSpec describes a VIRTUAL or STORED generated column.
type GeneratedSpec struct {
	Expr string `json:"expr"`
	Type string `json:"type"` // "VIRTUAL" | "STORED"
}

// PrimaryKey represents a table primary key.
type PrimaryKey struct {
	Name    string   `json:"name,omitempty"`
	Columns []string `json:"columns"`
}

// IndexPart represents a column or expression inside an index.
type IndexPart struct {
	Column    string `json:"column,omitempty"`
	Expr      string `json:"expr,omitempty"`
	Desc      bool   `json:"desc,omitempty"`
	NullsLast bool   `json:"nulls_last,omitempty"`
	OpClass   string `json:"op_class,omitempty"`
}

// Index represents a secondary or unique index.
type Index struct {
	Name       string         `json:"name"`
	Unique     bool           `json:"unique,omitempty"`
	Type       string         `json:"type,omitempty"` // "BTREE", "GIN", "GIST", etc.
	Parts      []IndexPart    `json:"parts"`
	Where      string         `json:"where,omitempty"`
	Include    []string       `json:"include,omitempty"`
	Invalid    bool           `json:"invalid,omitempty"` // PG pg_index.indisvalid == false
	Extensions map[string]any `json:"extensions,omitempty"`
	Pos        *SourcePos     `json:"pos,omitempty"`
}

// ForeignKey represents a referential constraint.
type ForeignKey struct {
	Name       string     `json:"name,omitempty"`
	Columns    []string   `json:"columns"`
	RefSchema  string     `json:"ref_schema,omitempty"`
	RefTable   string     `json:"ref_table"`
	RefColumns []string   `json:"ref_columns"`
	OnUpdate   string     `json:"on_update,omitempty"`
	OnDelete   string     `json:"on_delete,omitempty"`
	NotValid   bool       `json:"not_valid,omitempty"`
	NotEnforce bool       `json:"not_enforced,omitempty"`
	Pos        *SourcePos `json:"pos,omitempty"`
}

// Check represents a CHECK constraint.
type Check struct {
	Name       string     `json:"name,omitempty"`
	Expr       string     `json:"expr"`
	NotValid   bool       `json:"not_valid,omitempty"`
	NotEnforce bool       `json:"not_enforced,omitempty"`
	Pos        *SourcePos `json:"pos,omitempty"`
}

// View represents a SQL view.
type View struct {
	Name       string         `json:"name"`
	Schema     string         `json:"schema,omitempty"`
	Definition string         `json:"definition"`
	Deps       []string       `json:"deps,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`
	Pos        *SourcePos     `json:"pos,omitempty"`
}

// MaterializedView represents a materialized view.
type MaterializedView struct {
	Name       string         `json:"name"`
	Schema     string         `json:"schema,omitempty"`
	Definition string         `json:"definition"`
	Indexes    []*Index       `json:"indexes,omitempty"`
	Extensions map[string]any `json:"extensions,omitempty"`
	Pos        *SourcePos     `json:"pos,omitempty"`
}

// Trigger represents a table or view trigger.
type Trigger struct {
	Name       string     `json:"name"`
	Schema     string     `json:"schema,omitempty"`
	Table      string     `json:"table"`
	Timing     string     `json:"timing"` // BEFORE, AFTER, INSTEAD OF
	Events     []string   `json:"events"` // INSERT, UPDATE, DELETE
	Definition string     `json:"definition"`
	Pos        *SourcePos `json:"pos,omitempty"`
}

// EnumType represents a named enum type (e.g. PostgreSQL CREATE TYPE ... AS ENUM).
type EnumType struct {
	Name   string     `json:"name"`
	Schema string     `json:"schema,omitempty"`
	Values []string   `json:"values"`
	Pos    *SourcePos `json:"pos,omitempty"`
}

// Function represents a stored function.
type Function struct {
	Name       string     `json:"name"`
	Schema     string     `json:"schema,omitempty"`
	Args       string     `json:"args,omitempty"`
	ReturnType string     `json:"return_type,omitempty"`
	Language   string     `json:"language,omitempty"`
	Definition string     `json:"definition"`
	Pos        *SourcePos `json:"pos,omitempty"`
}

// Procedure represents a stored procedure.
type Procedure struct {
	Name       string     `json:"name"`
	Schema     string     `json:"schema,omitempty"`
	Args       string     `json:"args,omitempty"`
	Language   string     `json:"language,omitempty"`
	Definition string     `json:"definition"`
	Pos        *SourcePos `json:"pos,omitempty"`
}

// Sequence represents a database sequence.
type Sequence struct {
	Name      string     `json:"name"`
	Schema    string     `json:"schema,omitempty"`
	Start     int64      `json:"start,omitempty"`
	Increment int64      `json:"increment,omitempty"`
	MinValue  *int64     `json:"min_value,omitempty"`
	MaxValue  *int64     `json:"max_value,omitempty"`
	Cache     int64      `json:"cache,omitempty"`
	Cycle     bool       `json:"cycle,omitempty"`
	Pos       *SourcePos `json:"pos,omitempty"`
}

// DBExtension represents an installed database extension (e.g. pg_trgm, uuid-ossp).
type DBExtension struct {
	Name    string     `json:"name"`
	Schema  string     `json:"schema,omitempty"`
	Version string     `json:"version,omitempty"`
	Pos     *SourcePos `json:"pos,omitempty"`
}

// PartitionSpec describes table partitioning metadata.
type PartitionSpec struct {
	Strategy string   `json:"strategy"` // RANGE, LIST, HASH
	Parts    []string `json:"parts"`
}

// RLSPolicy represents a Row-Level Security policy.
type RLSPolicy struct {
	Name       string   `json:"name"`
	Command    string   `json:"command,omitempty"` // ALL, SELECT, INSERT, UPDATE, DELETE
	Roles      []string `json:"roles,omitempty"`
	Using      string   `json:"using,omitempty"`
	WithCheck  string   `json:"with_check,omitempty"`
	Permissive bool     `json:"permissive"`
}

// Role represents a cluster-global database role (never holds plaintext passwords).
type Role struct {
	Name       string     `json:"name"`
	Login      bool       `json:"login,omitempty"`
	Superuser  bool       `json:"superuser,omitempty"`
	CreateDB   bool       `json:"createdb,omitempty"`
	CreateRole bool       `json:"createrole,omitempty"`
	Inherit    bool       `json:"inherit,omitempty"`
	Pos        *SourcePos `json:"pos,omitempty"`
}

// CustomObject stores first-class objects for future engines (e.g. ClickHouse MergeTree, SQL Server Synonyms)
// without modifying the core schema package.
type CustomObject struct {
	Engine     string         `json:"engine"`
	Kind       string         `json:"kind"`
	Schema     string         `json:"schema,omitempty"`
	Name       string         `json:"name"`
	Definition string         `json:"definition,omitempty"`
	Attrs      map[string]any `json:"attrs,omitempty"`
	Pos        *SourcePos     `json:"pos,omitempty"`
}

// UnsupportedObject marks a database object that the inspector detected but cannot safely diff.
// Per REQ-DIF-003, encountering an UnsupportedObject MUST fail closed and NEVER emit DROP.
type UnsupportedObject struct {
	Kind   string `json:"kind"` // e.g. "virtual_table", "unknown_extension_object"
	Schema string `json:"schema,omitempty"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}
