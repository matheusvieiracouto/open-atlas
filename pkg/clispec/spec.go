// Package clispec is the single source of truth (B7) for Stratum's CLI commands,
// flags, defaults, exit codes, examples, unimplemented Atlas CE flags (with
// ac90f89c file:line origins and planned gates), and generated docs/help/llms/skill.
package clispec

//go:generate go run ../../cmd/gen-docs

import (
	"encoding/json"
	"fmt"
	"strings"
)

// FlagSpec defines one CLI flag.
type FlagSpec struct {
	Name        string `json:"name"`
	Short       string `json:"short,omitempty"`
	Type        string `json:"type"` // "string", "strings", "bool"
	Default     string `json:"default,omitempty"`
	Repeatable  bool   `json:"repeatable,omitempty"`
	Description string `json:"description"`
	AtlasOrigin string `json:"atlas_origin,omitempty"` // ac90f89c file:line
}

// ExampleSpec defines an executable CLI example verified by tests (B7).
type ExampleSpec struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Args        []string `json:"args"`
	ExpectExit  int      `json:"expect_exit"`
	ExpectSub   string   `json:"expect_substring,omitempty"`
}

// CommandSpec defines one CLI command.
type CommandSpec struct {
	Path        string        `json:"path"` // e.g. "schema inspect"
	Summary     string        `json:"summary"`
	Description string        `json:"description"`
	Usage       string        `json:"usage"`
	Flags       []FlagSpec    `json:"flags"`
	Examples    []ExampleSpec `json:"examples,omitempty"`
}

// PlannedFlagSpec documents an Atlas CE flag recognized by Stratum but scheduled for a future gate.
type PlannedFlagSpec struct {
	Flag        string `json:"flag"`
	Short       string `json:"short,omitempty"`
	Commands    string `json:"commands"`
	PlannedGate string `json:"planned_gate"`
	AtlasOrigin string `json:"atlas_origin"` // ac90f89c file:line
	Reason      string `json:"reason"`
}

// PlannedCommandSpec documents an Atlas CE command scheduled for a future gate.
type PlannedCommandSpec struct {
	Command     string `json:"command"`
	PlannedGate string `json:"planned_gate"`
	AtlasOrigin string `json:"atlas_origin"`
	Notes       string `json:"notes"`
}

// Spec is the complete single-source-of-truth CLI specification.
type Spec struct {
	Name            string               `json:"name"`
	AtlasBaseline   string               `json:"atlas_baseline"`
	DocsBaseline    string               `json:"docs_baseline"`
	GlobalFlags     []FlagSpec           `json:"global_flags"`
	Commands        []CommandSpec        `json:"commands"`
	PlannedFlags    []PlannedFlagSpec    `json:"planned_flags"`
	PlannedCommands []PlannedCommandSpec `json:"planned_commands"`
	ExitCodes       map[string]string    `json:"exit_codes"`
}

// DefaultSpec returns Stratum's authoritative CLI specification.
func DefaultSpec() Spec {
	return Spec{
		Name:          "stratum",
		AtlasBaseline: "github.com/ariga/atlas@ac90f89c",
		DocsBaseline:  "github.com/ariga/atlas@95f59591",
		GlobalFlags: []FlagSpec{
			{Name: "--config", Short: "-c", Type: "string", Default: "file://atlas.hcl", Description: "select config (project) file using URL format", AtlasOrigin: "cmd/atlas/internal/cmdapi/cmdapi.go:96"},
			{Name: "--env", Type: "string", Description: "set which env profile (.env.<profile> and/or atlas.hcl env) to use", AtlasOrigin: "cmd/atlas/internal/cmdapi/cmdapi.go:97"},
			{Name: "--env-file", Type: "strings", Repeatable: true, Description: "load environment variables from an explicit .env file (repeatable)", AtlasOrigin: "stratum-extension"},
			{Name: "--no-dotenv", Type: "bool", Default: "false", Description: "disable automatic .env / .env.<profile> file loading", AtlasOrigin: "stratum-extension"},
			{Name: "--var", Type: "strings", Repeatable: true, Description: "input variables (<name>=<value>)", AtlasOrigin: "cmd/atlas/internal/cmdapi/cmdapi.go:98"},
			{Name: "--detailed-exit-codes", Type: "bool", Default: "false", Description: "enable granular exit codes (0=ok, 1=error, 2=lint, 3=drift, 4=safety block)", AtlasOrigin: "stratum-extension (ADR-006)"},
			{Name: "--help", Short: "-h", Type: "bool", Default: "false", Description: "show help for command", AtlasOrigin: "cmd/atlas/internal/cmdapi/cmdapi.go:100"},
		},
		Commands: []CommandSpec{
			{
				Path:        "schema inspect",
				Summary:     "Inspect a schema from SQLite, PostgreSQL 15-19, libSQL, Cloudflare D1, Turso, HCL/SQL file, directory, or external_schema",
				Description: "Connects to a SQLite, PostgreSQL 15-19, libSQL, Cloudflare D1, or Turso database or loads a schema source (file://*.hcl, file://*.sql, directory, or data.external_schema) including SQLite VIEW/TRIGGER and PostgreSQL FK/CHECK/INDEX, and prints the schema in HCL (default), SQL, JSON, or a Go template format. Read-only.",
				Usage:       "stratum schema inspect [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "[sqlite://path|postgres://...|postgresql://...|libsql://...|d1://...|turso://...|file://schema.hcl|file://schema.sql] select a resource using URL format", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:244"},
					{Name: "--dev-url", Type: "string", Description: "[sqlite://file?mode=memory|postgres://.../empty_dev] empty dev database strictly distinct from target (PG-02/PG-03/PG-04)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:245"},
					{Name: "--schema", Short: "-s", Type: "strings", Repeatable: true, Description: "set schema names (default: main)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:246"},
					{Name: "--exclude", Type: "strings", Repeatable: true, Description: "list of glob patterns used to exclude resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:247"},
					{Name: "--include", Type: "strings", Repeatable: true, Description: "list of glob patterns used to include resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:248"},
					{Name: "--format", Type: "string", Default: "hcl", Description: "output format: hcl, sql, json, or Go template (e.g. '{{ sql . }}')", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:249"},
				},
			},
			{
				Path:        "schema diff",
				Summary:     "Calculate SQL diff between two schema states across SQLite, PostgreSQL 15-19, libSQL, D1, or Turso (read/plan only)",
				Description: "Reads two SQLite or PostgreSQL 15-19 schema states (--from and --to), computes the deterministic diff (native ALTER TABLE or 12-step rebuild in SQLite with VIEW/TRIGGER topo sort; ALTER TABLE/COLUMN/FK/CHECK/INDEX and optional CONCURRENTLY PG-05 in PostgreSQL; never guessing renames), and prints the SQL plan without modifying any database.",
				Usage:       "stratum schema diff [flags]",
				Flags: []FlagSpec{
					{Name: "--from", Short: "-f", Type: "strings", Repeatable: true, Description: "current state URL(s) (sqlite://, postgres://, postgresql://, libsql://, d1://, turso://, file://*.hcl, file://*.sql, dir)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:180"},
					{Name: "--to", Type: "strings", Repeatable: true, Description: "desired state URL(s) (sqlite://, postgres://, postgresql://, libsql://, d1://, turso://, file://*.hcl, file://*.sql, dir)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:181"},
					{Name: "--dev-url", Type: "string", Description: "[sqlite://file?mode=memory|postgres://.../empty_dev] empty dev database strictly distinct from target (PG-02/PG-03/PG-04)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:182"},
					{Name: "--schema", Short: "-s", Type: "strings", Repeatable: true, Description: "set schema names (default: main)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:183"},
					{Name: "--exclude", Type: "strings", Repeatable: true, Description: "list of glob patterns used to exclude resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:184"},
					{Name: "--include", Type: "strings", Repeatable: true, Description: "list of glob patterns used to include resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:185"},
					{Name: "--format", Type: "string", Default: "sql", Description: "output format: sql, json, or Go template (e.g. '{{ sql . }}')", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:186"},
				},
			},
			{
				Path:        "schema fmt",
				Summary:     "Format HCL schema files in place (or verify with --check)",
				Description: "Formats one or more HCL files or directories canonically in place after validating HCL syntax. Pass --check in CI to fail without modifying files if any file is not formatted.",
				Usage:       "stratum schema fmt [--check] [path ...]",
				Flags: []FlagSpec{
					{Name: "--check", Type: "bool", Default: "false", Description: "check if HCL files are canonically formatted without modifying them", AtlasOrigin: "stratum-extension"},
				},
			},
			{
				Path:        "schema apply",
				Summary:     "Apply a desired schema state directly to SQLite, PostgreSQL 15-19, libSQL, Cloudflare D1, or Turso",
				Description: "Computes an ExecutionPlan between the live database (--url) and desired state (--to), enforces --auto-approve, destructive guards, --expect-plan-hash, exclusive lock, and pre-apply SQLite backup, then applies the plan.",
				Usage:       "stratum schema apply --url <db> --to <schema> [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "[sqlite://path|postgres://...|postgresql://...|libsql://...|d1://...|turso://...] target database URL", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:114"},
					{Name: "--to", Type: "strings", Repeatable: true, Description: "desired state URL(s) (file://*.hcl, file://*.sql, dir, external://)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:115"},
					{Name: "--dev-url", Type: "string", Description: "clean dev database URL strictly distinct from target", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:116"},
					{Name: "--auto-approve", Type: "bool", Default: "false", Description: "apply changes without interactive confirmation", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:118"},
					{Name: "--dry-run", Type: "bool", Default: "false", Description: "print planned SQL and PlanHash without mutating the database", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:117"},
					{Name: "--allow-destructive", Type: "bool", Default: "false", Description: "explicitly allow destructive DDL operations (DROP TABLE/COLUMN)", AtlasOrigin: "stratum-extension (REQ-PLN-003)"},
					{Name: "--allow-lossy-cast", Type: "bool", Default: "false", Description: "explicitly allow lossy type conversions during SQLite table rebuild", AtlasOrigin: "stratum-extension (REQ-SQL-005)"},
					{Name: "--expect-plan-hash", Type: "string", Description: "abort before mutating target if computed PlanHash does not match", AtlasOrigin: "stratum-extension (REQ-PLN-003)"},
					{Name: "--no-backup", Type: "bool", Default: "false", Description: "skip automatic pre-apply SQLite VACUUM INTO backup", AtlasOrigin: "stratum-extension (REQ-BAK-001)"},
					{Name: "--allow-attach", Type: "bool", Default: "false", Description: "allow SQLite ATTACH DATABASE on the migration connection", AtlasOrigin: "stratum-extension (REQ-SQL-004)"},
					{Name: "--lock-timeout", Type: "string", Default: "10s", Description: "exclusive lock acquisition timeout", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:121"},
					{Name: "--schema", Short: "-s", Type: "strings", Repeatable: true, Description: "set schema names", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:119"},
					{Name: "--exclude", Type: "strings", Repeatable: true, Description: "glob patterns to exclude resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:120"},
					{Name: "--include", Type: "strings", Repeatable: true, Description: "glob patterns to include resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:120"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:122"},
				},
			},
			{
				Path:        "schema clean",
				Summary:     "Drop all schema objects from a database with approval guard",
				Description: "Inspects the target database, plans safe dependency-ordered DROP statements, and executes them only with --auto-approve (or previews with --dry-run).",
				Usage:       "stratum schema clean --url <db> --auto-approve [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "[sqlite://path|postgres://...|postgresql://...|libsql://...|d1://...|turso://...] target database URL", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:158"},
					{Name: "--auto-approve", Type: "bool", Default: "false", Description: "confirm destructive clean without interactive prompt", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:159"},
					{Name: "--dry-run", Type: "bool", Default: "false", Description: "preview DROP statements without modifying the database", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:160"},
					{Name: "--no-backup", Type: "bool", Default: "false", Description: "skip automatic pre-clean SQLite VACUUM INTO backup", AtlasOrigin: "stratum-extension (REQ-BAK-001)"},
					{Name: "--schema", Short: "-s", Type: "strings", Repeatable: true, Description: "restrict clean to specific schema names", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:161"},
					{Name: "--lock-timeout", Type: "string", Default: "10s", Description: "exclusive lock acquisition timeout", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:162"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:163"},
				},
			},
			{
				Path:        "schema test",
				Summary:     "Validate a declarative schema and run *.test.hcl schema tests",
				Description: "Loads and validates the desired schema on an isolated dev/sandbox database and executes any *.test.hcl test \"schema\" blocks.",
				Usage:       "stratum schema test [paths...] --url <schema> [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "schema source URL (file://*.hcl, file://*.sql, dir)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:340"},
					{Name: "--to", Type: "strings", Repeatable: true, Description: "additional desired schema URL(s)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:341"},
					{Name: "--dev-url", Type: "string", Description: "clean dev database URL (SQLite defaults to :memory:)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:342"},
					{Name: "--run", Type: "string", Description: "run only test cases whose name matches substring", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:343"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:344"},
				},
			},
			{
				Path:        "schema plan",
				Summary:     "Generate, save, or inspect a deterministic pre-approved schema execution plan",
				Description: "Computes a deterministic ExecutionPlan with PlanHash from --from/--url to --to, optionally writes it to --out, or verifies and displays a saved plan via --plan.",
				Usage:       "stratum schema plan --from <uri> --to <uri> [flags]",
				Flags: []FlagSpec{
					{Name: "--from", Short: "-f", Type: "strings", Repeatable: true, Description: "current state URL(s)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:290"},
					{Name: "--url", Short: "-u", Type: "string", Description: "alias for --from targeting a live database", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:290"},
					{Name: "--to", Type: "strings", Repeatable: true, Description: "desired state URL(s)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:291"},
					{Name: "--dev-url", Type: "string", Description: "clean dev database URL", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:292"},
					{Name: "--plan", Type: "string", Description: "path to an existing saved JSON ExecutionPlan to verify and inspect", AtlasOrigin: "stratum-extension (REQ-PLN-001)"},
					{Name: "--out", Type: "string", Description: "write serialized ExecutionPlan JSON to file", AtlasOrigin: "stratum-extension (REQ-PLN-001)"},
					{Name: "--allow-destructive", Type: "bool", Default: "false", Description: "allow destructive operations in plan", AtlasOrigin: "stratum-extension (REQ-PLN-001)"},
					{Name: "--allow-lossy-cast", Type: "bool", Default: "false", Description: "allow lossy column type casts in plan", AtlasOrigin: "stratum-extension (REQ-PLN-001)"},
					{Name: "--no-backup", Type: "bool", Default: "false", Description: "match schema apply --no-backup option in PlanHash", AtlasOrigin: "stratum-extension (REQ-BAK-001)"},
					{Name: "--allow-attach", Type: "bool", Default: "false", Description: "match schema apply --allow-attach option in PlanHash", AtlasOrigin: "stratum-extension (REQ-PLN-001)"},
					{Name: "--schema", Short: "-s", Type: "strings", Repeatable: true, Description: "restrict plan to specific schema names", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:293"},
					{Name: "--exclude", Type: "strings", Repeatable: true, Description: "glob patterns to exclude resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:294"},
					{Name: "--include", Type: "strings", Repeatable: true, Description: "glob patterns to include resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:295"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:296"},
				},
			},
			{
				Path:        "migrate diff",
				Summary:     "Generate a versioned SQL migration file and update atlas.sum",
				Description: "Replays existing migrations in --dir on a sandboxed dev database, computes the diff against --to (HCL/SQL/DB/external_schema), writes a new timestamped .sql migration file, and updates atlas.sum atomically.",
				Usage:       "stratum migrate diff [name] [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "select migration directory using URL format (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--to", Type: "strings", Repeatable: true, Description: "desired state URL(s) (file://*.hcl, file://*.sql, sqlite://, postgres://, postgresql://, libsql://, d1://, turso://, external://)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:239"},
					{Name: "--dev-url", Type: "string", Description: "[sqlite://file?mode=memory|postgres://.../empty_dev] empty dev database strictly distinct from target (PG-02/PG-03/PG-04)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:238"},
					{Name: "--dry-run", Type: "bool", Default: "false", Description: "print planned migration SQL without writing files", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:115"},
					{Name: "--qualifier", Type: "string", Description: "qualify tables with custom qualifier when working on a single schema", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:242"},
					{Name: "--schema", Short: "-s", Type: "strings", Repeatable: true, Description: "set schema names (default: main)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:241"},
					{Name: "--exclude", Type: "strings", Repeatable: true, Description: "list of glob patterns used to exclude resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:243"},
					{Name: "--include", Type: "strings", Repeatable: true, Description: "list of glob patterns used to include resources", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:244"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:245"},
					{Name: "--export-wrangler", Type: "bool", Default: "false", Description: "export sequential ./migrations/*.sql files compatible with wrangler d1 migrations apply (D1-05)", AtlasOrigin: "stratum-extension (REQ-D1-003)"},
					{Name: "--wrangler-dir", Type: "string", Default: "./migrations", Description: "destination directory for --export-wrangler (default ./migrations)", AtlasOrigin: "stratum-extension (REQ-D1-003)"},
				},
			},
			{
				Path:        "migrate new",
				Summary:     "Create a new empty versioned SQL migration file and update atlas.sum",
				Description: "Creates a new empty timestamped .sql migration file (<version>[_<name>].sql) in --dir and updates atlas.sum atomically.",
				Usage:       "stratum migrate new [name] [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "select migration directory using URL format (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
				},
			},
			{
				Path:        "migrate hash",
				Summary:     "Recalculate atlas.sum checksum file for a migration directory",
				Description: "Computes the Atlas CE-compatible cumulative SHA-256 checksum (atlas.sum) for all *.sql files in --dir and writes it atomically.",
				Usage:       "stratum migrate hash [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "select migration directory using URL format (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
				},
			},
			{
				Path:        "migrate validate",
				Summary:     "Validate atlas.sum integrity, MIG-15 rules, and replay migrations",
				Description: "Verifies atlas.sum checksums (with CRLF and Git merge-conflict diagnostics), enforces MIG-15 (no manual transaction control without -- atlas:txmode none), and replays all migrations in a sandboxed dev database.",
				Usage:       "stratum migrate validate [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "select migration directory using URL format (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--dev-url", Type: "string", Description: "[sqlite://file?mode=memory|postgres://.../empty_dev] empty dev database for replay validation (PG-02/PG-03/PG-04)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:238"},
				},
			},
			{
				Path:        "migrate status",
				Summary:     "Inspect migration status (applied vs pending) without mutating the database",
				Description: "Reads atlas_schema_revisions (read-only; never creates the table on clean databases) and compares against the validated local migration directory.",
				Usage:       "stratum migrate status [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "[sqlite://path|postgres://...|postgresql://...|libsql://...|d1://...|turso://...] target database URL", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:107"},
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "select migration directory using URL format (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--revisions-schema", Type: "string", Description: "schema where atlas_schema_revisions resides (PostgreSQL)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:112"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:315"},
				},
			},
			{
				Path:        "migrate apply",
				Summary:     "Apply pending versioned SQL migrations to SQLite, PostgreSQL 15-19, libSQL, Cloudflare D1, or Turso",
				Description: "Validates atlas.sum, acquires an exclusive database lock, enforces clean-database protection (unless --allow-dirty or --baseline), and applies pending migrations with atomic or resumable non-transactional checkpoints.",
				Usage:       "stratum migrate apply [count] [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "[sqlite://path|postgres://...|postgresql://...|libsql://...|d1://...|turso://...] target database URL", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:107"},
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "select migration directory using URL format (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--revisions-schema", Type: "string", Description: "schema where atlas_schema_revisions resides (PostgreSQL)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:112"},
					{Name: "--allow-dirty", Type: "bool", Default: "false", Description: "allow applying migrations to a non-empty database without revisions", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:113"},
					{Name: "--lock-timeout", Type: "string", Default: "10s", Description: "exclusive lock acquisition timeout (e.g. 10s)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:114"},
					{Name: "--dry-run", Type: "bool", Default: "false", Description: "print pending migrations without modifying the database", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:115"},
					{Name: "--tx-mode", Type: "string", Default: "file", Description: "transaction mode per file: file or none", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:116"},
					{Name: "--exec-order", Type: "string", Default: "linear", Description: "execution order: linear, linear-skip, or non-linear", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:117"},
					{Name: "--baseline", Type: "string", Description: "start migration history from the specified version", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:118"},
					{Name: "--expect-plan-hash", Type: "string", Description: "abort before mutating target if computed ExecutionPlan PlanHash does not match (CI safety guard)", AtlasOrigin: "stratum-extension (REQ-PLN-003)"},
					{Name: "--allow-attach", Type: "bool", Default: "false", Description: "allow SQLite ATTACH DATABASE on the migration connection (blocked by default via authorizer)", AtlasOrigin: "stratum-extension (REQ-SQL-004)"},
					{Name: "--no-backup", Type: "bool", Default: "false", Description: "skip automatic pre-migration SQLite VACUUM INTO backup", AtlasOrigin: "stratum-extension (REQ-BAK-001)"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate set",
				Summary:     "Set the current version in atlas_schema_revisions (baseline/resolved/reset)",
				Description: "Manually sets the revision table to a baseline/resolved version from --dir, or clears all revision entries when no version is given.",
				Usage:       "stratum migrate set [version] --url <db> --dir <file://migrations> [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "target database URL", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:390"},
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "migration directory URL (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:391"},
					{Name: "--revisions-schema", Type: "string", Description: "schema where atlas_schema_revisions resides (PostgreSQL)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:112"},
					{Name: "--lock-timeout", Type: "string", Default: "10s", Description: "exclusive lock acquisition timeout", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:113"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate import",
				Summary:     "Import migrations from Flyway, Goose, golang-migrate, or Prisma into a Stratum directory",
				Description: "Converts migration files from --from (--dir-format flyway|goose|golang-migrate|prisma) into Stratum/Atlas SQL files in --dir and generates atlas.sum.",
				Usage:       "stratum migrate import --from <dir> --dir <dest> --dir-format <format> [flags]",
				Flags: []FlagSpec{
					{Name: "--from", Short: "-f", Type: "string", Description: "source migration directory path or file:// URL", AtlasOrigin: "stratum-extension (CLI-19B)"},
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "destination Stratum migration directory (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--dir-format", Type: "string", Description: "source format: flyway, goose, golang-migrate, or prisma", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:109"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate lint",
				Summary:     "Analyze migration files for destructive and data-dependent changes",
				Description: "Validates atlas.sum and runs DS101-DS104 (destructive) and DD101-DD103 (data-dependent) analyzers with --atlas:nolint suppression and --atlas:pos source-location reporting.",
				Usage:       "stratum migrate lint [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "select migration directory using URL format (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--dev-url", Type: "string", Description: "optional dev database URL used to detect SQL dialect", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:238"},
					{Name: "--latest", Type: "string", Default: "0", Description: "run analysis on the latest N migration files (0 = all)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:428"},
					{Name: "--git-dir", Type: "string", Description: "path to git repository root for incremental lint", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:429"},
					{Name: "--git-base", Type: "string", Description: "git base revision/branch for incremental lint", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:430"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:431"},
				},
			},
			{
				Path:        "migrate drift",
				Summary:     "Detect schema drift between live database and applied migration history",
				Description: "Replays applied migration files on a clean dev/sandbox database and compares the expected schema against the live target, returning ExitDrift (3) with --detailed-exit-codes when drift is found.",
				Usage:       "stratum migrate drift --url <db> --dir <file://migrations> [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "target database URL to check for drift", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:111"},
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "migration directory URL (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--dev-url", Type: "string", Description: "clean dev database URL (required for PostgreSQL; SQLite defaults to :memory:)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:110"},
					{Name: "--revisions-schema", Type: "string", Description: "schema where atlas_schema_revisions resides (PostgreSQL)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:112"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate test",
				Summary:     "Replay and test migration files and *.test.hcl assertions",
				Description: "Validates atlas.sum, replays all migrations cleanly on an isolated dev/sandbox database, and executes any *.test.hcl migrate test blocks.",
				Usage:       "stratum migrate test --dir <file://migrations> [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "migration directory URL (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--dev-url", Type: "string", Description: "clean dev database URL (SQLite defaults to :memory:)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:110"},
					{Name: "--run", Type: "string", Description: "run only test cases whose name matches substring", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:225"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate down",
				Summary:     "Revert one or more applied migration revisions safely",
				Description: "Computes the target schema state by replaying remaining migrations on a dev/sandbox DB, plans the reverse DDL, enforces --auto-approve (or --dry-run), creates a SQLite backup, executes the revert, and removes reverted rows from atlas_schema_revisions.",
				Usage:       "stratum migrate down [count] --url <db> --dir <file://migrations> [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "target database URL", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:284"},
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "migration directory URL (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--dev-url", Type: "string", Description: "clean dev database URL (SQLite defaults to :memory:)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:285"},
					{Name: "--to-version", Type: "string", Description: "revert all revisions strictly newer than this version", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:286"},
					{Name: "--auto-approve", Type: "bool", Default: "false", Description: "confirm destructive revert without interactive prompt", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:287"},
					{Name: "--dry-run", Type: "bool", Default: "false", Description: "preview reverse DDL without modifying the database", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:288"},
					{Name: "--no-backup", Type: "bool", Default: "false", Description: "skip automatic pre-revert SQLite VACUUM INTO backup", AtlasOrigin: "stratum-extension (REQ-BAK-001)"},
					{Name: "--revisions-schema", Type: "string", Description: "schema where atlas_schema_revisions resides (PostgreSQL)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:112"},
					{Name: "--lock-timeout", Type: "string", Default: "10s", Description: "exclusive lock acquisition timeout", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:114"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate checkpoint",
				Summary:     "Consolidate migration history into a checkpoint file",
				Description: "Replays all migrations in --dir on a dev/sandbox DB, writes a consolidated -- atlas:checkpoint SQL file, and updates atlas.sum atomically.",
				Usage:       "stratum migrate checkpoint --dir <file://migrations> [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "migration directory URL (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--dev-url", Type: "string", Description: "clean dev database URL (SQLite defaults to :memory:)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:110"},
					{Name: "--tag", Type: "string", Default: "checkpoint", Description: "descriptive tag suffix for the checkpoint filename", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:350"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate rebase",
				Summary:     "Re-timestamp migration files cleanly and recalculate atlas.sum",
				Description: "Renames one or more migration files in --dir to fresh strictly increasing versions after the latest migration and updates atlas.sum atomically.",
				Usage:       "stratum migrate rebase <version>... --dir <file://migrations> [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "migration directory URL (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate edit",
				Summary:     "Edit a migration file with $EDITOR and recalculate atlas.sum",
				Description: "Opens the specified (or latest) migration file in $EDITOR/$VISUAL and recalculates atlas.sum atomically upon success.",
				Usage:       "stratum migrate edit [version] --dir <file://migrations> [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "migration directory URL (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "migrate rm",
				Summary:     "Remove unapplied migration file(s) and recalculate atlas.sum",
				Description: "Deletes the specified (or latest) migration file(s) from --dir after verifying none are applied when --url is given, then updates atlas.sum atomically.",
				Usage:       "stratum migrate rm [version...] --dir <file://migrations> [flags]",
				Flags: []FlagSpec{
					{Name: "--dir", Type: "string", Default: "file://migrations", Description: "migration directory URL (local file:// only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:108"},
					{Name: "--url", Short: "-u", Type: "string", Description: "optional target database URL to block removing already-applied revisions", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:107"},
					{Name: "--revisions-schema", Type: "string", Description: "schema where atlas_schema_revisions resides (PostgreSQL)", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:112"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:146"},
				},
			},
			{
				Path:        "restore",
				Summary:     "Restore a local SQLite database via SQLite Online Backup API (NewRestore)",
				Description: "Safely restores a local SQLite database from a verified backup file using SQLite's Online Backup API (WAL-safe, even with active readers).",
				Usage:       "stratum restore --url sqlite://app.db --from <backup.db> [flags]",
				Flags: []FlagSpec{
					{Name: "--url", Short: "-u", Type: "string", Description: "target local SQLite database URL", AtlasOrigin: "stratum-extension (REQ-BAK-002)"},
					{Name: "--from", Short: "-f", Type: "string", Description: "path to the source SQLite backup file", AtlasOrigin: "stratum-extension (REQ-BAK-002)"},
					{Name: "--lock-timeout", Type: "string", Default: "10s", Description: "exclusive lock acquisition timeout", AtlasOrigin: "stratum-extension (REQ-BAK-002)"},
					{Name: "--format", Type: "string", Default: "text", Description: "output format: text or json", AtlasOrigin: "stratum-extension (REQ-BAK-002)"},
				},
			},
			{
				Path:        "version",
				Summary:     "Print the Stratum CLI version",
				Description: "Prints the current Stratum version string.",
				Usage:       "stratum version",
			},
		},
		// 12 remaining Atlas CE flags recognized so Stratum reports "ainda não suportada" with planned gate
		// and exact Atlas CE ac90f89c file:line origin.
		PlannedFlags: []PlannedFlagSpec{
			{Flag: "--web", Short: "-w", Commands: "schema inspect", PlannedGate: "fora de escopo (local-only)", AtlasOrigin: "cmd/atlas/internal/cmdapi/schema.go:250", Reason: "Visualização web interativa Atlas Cloud não faz parte do núcleo local"},
			{Flag: "--edit", Commands: "migrate diff, schema apply", PlannedGate: "G2.2", AtlasOrigin: "cmd/atlas/internal/cmdapi/migrate.go:240", Reason: "Edição interativa de plano/migration"},
			{Flag: "--context", Commands: "migrate apply, schema apply", PlannedGate: "G2.2", AtlasOrigin: "cmd/atlas/internal/cmdapi/cmdapi.go:104", Reason: "Metadados de contexto de execução"},
			{Flag: "--log", Commands: "global", PlannedGate: "G2.2", AtlasOrigin: "cmd/atlas/internal/cmdapi/cmdapi.go:102", Reason: "Formato de log estruturado"},
			{Flag: "--no-color", Commands: "global", PlannedGate: "G2.2", AtlasOrigin: "cmd/atlas/internal/cmdapi/cmdapi.go:103", Reason: "Desabilitar cores ANSI (Stratum já emite texto limpo)"},
			{Flag: "--verbose", Commands: "global", PlannedGate: "G2.2", AtlasOrigin: "cmd/atlas/internal/cmdapi/cmdapi.go:105", Reason: "Logs detalhados de diagnóstico"},
		},
		PlannedCommands: []PlannedCommandSpec{},
		ExitCodes: map[string]string{
			"0": "sucesso (compatível com Atlas CE)",
			"1": "erro geral (padrão compatível com Atlas CE)",
			"2": "erro de lint (apenas com --detailed-exit-codes)",
			"3": "drift detectado (apenas com --detailed-exit-codes)",
			"4": "bloqueio de segurança (apenas com --detailed-exit-codes)",
		},
	}
}

// FindPlannedFlag checks if flagName is one of the known-but-unimplemented Atlas CE flags.
func (s Spec) FindPlannedFlag(flagName string) (PlannedFlagSpec, bool) {
	for _, pf := range s.PlannedFlags {
		if pf.Flag == flagName || (pf.Short != "" && pf.Short == flagName) {
			return pf, true
		}
	}
	return PlannedFlagSpec{}, false
}

// FindPlannedCommand checks if cmdPath is a known-but-unimplemented Atlas CE command.
func (s Spec) FindPlannedCommand(cmdPath string) (PlannedCommandSpec, bool) {
	for _, pc := range s.PlannedCommands {
		if pc.Command == cmdPath {
			return pc, true
		}
	}
	return PlannedCommandSpec{}, false
}

// RenderHelp renders CLI --help output directly from Spec (single source of truth).
func (s Spec) RenderHelp(version, cmdPath string) string {
	var b strings.Builder
	if cmdPath == "" || cmdPath == "root" {
		fmt.Fprintf(&b, "stratum %s — 100%% local schema-as-code CLI (SQLite & PostgreSQL 15-19)\n\n", version)
		b.WriteString("Usage:\n  stratum <command> [flags]\n\nCommands:\n")
		for _, c := range s.Commands {
			fmt.Fprintf(&b, "  %-18s %s\n", c.Path, c.Summary)
		}
		b.WriteString("\nGlobal Flags:\n")
		for _, f := range s.GlobalFlags {
			fmt.Fprintf(&b, "  %s\n", formatFlagLine(f))
		}
		return b.String()
	}
	if cmdPath == "schema" {
		b.WriteString("Manage SQLite and PostgreSQL schemas (local-only).\n\nUsage:\n  stratum schema <subcommand> [flags]\n\nSubcommands:\n")
		for _, c := range s.Commands {
			if strings.HasPrefix(c.Path, "schema ") {
				fmt.Fprintf(&b, "  %-18s %s\n", strings.TrimPrefix(c.Path, "schema "), c.Summary)
			}
		}
		return b.String()
	}
	if cmdPath == "migrate" {
		b.WriteString("Manage versioned SQL migration directories (SQLite & PostgreSQL).\n\nUsage:\n  stratum migrate <subcommand> [flags]\n\nSubcommands:\n")
		for _, c := range s.Commands {
			if strings.HasPrefix(c.Path, "migrate ") {
				fmt.Fprintf(&b, "  %-18s %s\n", strings.TrimPrefix(c.Path, "migrate "), c.Summary)
			}
		}
		return b.String()
	}
	for _, c := range s.Commands {
		if c.Path == cmdPath {
			fmt.Fprintf(&b, "%s\n\nUsage:\n  %s\n\nFlags:\n", c.Description, c.Usage)
			for _, f := range c.Flags {
				fmt.Fprintf(&b, "  %s\n", formatFlagLine(f))
			}
			b.WriteString("\nGlobal Flags:\n")
			for _, f := range s.GlobalFlags {
				fmt.Fprintf(&b, "  %s\n", formatFlagLine(f))
			}
			return b.String()
		}
	}
	return s.RenderHelp(version, "root")
}

func formatFlagLine(f FlagSpec) string {
	left := f.Name
	if f.Short != "" {
		left = f.Short + ", " + f.Name
	}
	if f.Type != "bool" {
		left += " " + f.Type
	}
	desc := f.Description
	if f.Default != "" && f.Type != "bool" {
		desc += fmt.Sprintf(" (default %q)", f.Default)
	}
	return fmt.Sprintf("%-26s %s", left, desc)
}

// RenderReferenceJSON returns deterministic JSON for docs/reference/reference.json.
func (s Spec) RenderReferenceJSON() ([]byte, error) {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// RenderReferenceMarkdown generates docs/reference/cli.md from Spec.
func (s Spec) RenderReferenceMarkdown() string {
	var b strings.Builder
	b.WriteString("<!-- GENERATED BY pkg/clispec — DO NOT EDIT MANUALLY -->\n")
	b.WriteString("# Referência da CLI do Stratum\n\n")
	fmt.Fprintf(&b, "Baseline Atlas CE: `%s` | Docs: `%s`\n\n", s.AtlasBaseline, s.DocsBaseline)
	b.WriteString("## Comandos Disponíveis (SQLite & PostgreSQL 15-19 — 100% local)\n\n")
	for _, c := range s.Commands {
		fmt.Fprintf(&b, "### `stratum %s`\n\n%s\n\n```\n%s\n```\n\n", c.Path, c.Description, c.Usage)
		if len(c.Flags) > 0 {
			b.WriteString("| Flag | Curta | Tipo | Padrão | Descrição | Origem Atlas CE |\n| --- | --- | --- | --- | --- | --- |\n")
			for _, f := range c.Flags {
				fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | %s | `%s` |\n", f.Name, f.Short, f.Type, f.Default, f.Description, f.AtlasOrigin)
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("## Flags Globais\n\n| Flag | Curta | Tipo | Padrão | Descrição | Origem Atlas CE |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, f := range s.GlobalFlags {
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | %s | `%s` |\n", f.Name, f.Short, f.Type, f.Default, f.Description, f.AtlasOrigin)
	}
	b.WriteString("\n## Códigos de Saída\n\n")
	for _, k := range []string{"0", "1", "2", "3", "4"} {
		fmt.Fprintf(&b, "- `%s`: %s\n", k, s.ExitCodes[k])
	}
	return b.String()
}

// RenderLLMsTxt generates llms.txt from Spec.
func (s Spec) RenderLLMsTxt() string {
	var b strings.Builder
	b.WriteString("# Stratum — Local-First Schema-as-Code CLI\n\n")
	b.WriteString("> 100% local SQLite and PostgreSQL 15-19 schema inspection, HCL round-trip, SQL diff planning, and versioned migration directory workflows (migrate diff/hash/validate) compatible with Atlas CE (ac90f89c).\n\n")
	b.WriteString("## Commands\n")
	for _, c := range s.Commands {
		fmt.Fprintf(&b, "- `stratum %s`: %s\n", c.Path, c.Summary)
	}
	b.WriteString("\n## Documentation\n")
	b.WriteString("- [CLI Reference](docs/reference/cli.md)\n")
	b.WriteString("- [Vindo do Atlas](docs/guides/vindo-do-atlas.md)\n")
	b.WriteString("- [Matriz de Compatibilidade CE](docs/compat/compat-matrix.md)\n")
	b.WriteString("- [Divergências](docs/compat/DIVERGENCIAS.md)\n")
	return b.String()
}

// RenderSkillMD generates skills/stratum/SKILL.md from Spec.
func (s Spec) RenderSkillMD() string {
	var b strings.Builder
	b.WriteString("---\nname: stratum\ndescription: Local-first SQLite and PostgreSQL 15-19 schema inspection, diff planning, and versioned migrations CLI compatible with Atlas CE (ac90f89c).\n---\n\n")
	b.WriteString("<!-- GENERATED BY pkg/clispec — DO NOT EDIT MANUALLY -->\n")
	b.WriteString("# Stratum CLI Skill\n\n")
	b.WriteString("Use `stratum` for 100% local SQLite and PostgreSQL 15-19 schema inspection (`schema inspect`), SQL diff planning (`schema diff`), and versioned migration workflows (`migrate diff`, `migrate hash`, `migrate validate`).\n\n")
	b.WriteString("## Supported Commands\n\n")
	for _, c := range s.Commands {
		fmt.Fprintf(&b, "- `%s` — %s\n", c.Usage, c.Summary)
	}
	b.WriteString("\n## Safety Guarantees\n")
	b.WriteString("- `--dev-url` is verified empty and physically distinct from targets (resolving symlinks, hardlinks, relative paths, and query params); Stratum never wipes a database it did not create.\n")
	b.WriteString("- Stratum never guesses column renames; it emits a warning when a drop+add looks like a rename.\n")
	b.WriteString("- Atlas Cloud blocks (`cloud`, `data \"remote_dir\"`) and `atlas://` URLs are explicitly rejected.\n")
	return b.String()
}

// RenderCompatMatrixMD generates docs/compat/compat-matrix.md including all 21 missing CE flags and file:line origins.
func (s Spec) RenderCompatMatrixMD() string {
	var b strings.Builder
	b.WriteString("<!-- GENERATED BY pkg/clispec — DO NOT EDIT MANUALLY -->\n")
	b.WriteString("# Matriz de Compatibilidade Atlas CE (`ac90f89c`)\n\n")
	b.WriteString("## 1. Comandos e Flags Implementados (SQLite & PostgreSQL 15-19)\n\n")
	b.WriteString("| Comando | Flag | Curta | Padrão | Origem Atlas CE (`ac90f89c`) |\n| --- | --- | --- | --- | --- |\n")
	for _, c := range s.Commands {
		for _, f := range c.Flags {
			fmt.Fprintf(&b, "| `stratum %s` | `%s` | `%s` | `%s` | `%s` |\n", c.Path, f.Name, f.Short, f.Default, f.AtlasOrigin)
		}
	}
	fmt.Fprintf(&b, "\n## 2. As %d Flags do Atlas CE Ainda Não Suportadas (com Gate Previsto e Origem `ac90f89c`)\n\n", len(s.PlannedFlags))
	b.WriteString("| # | Flag | Curta | Comandos CE | Gate Previsto | Origem Atlas CE (`ac90f89c`) | Motivo |\n| ---: | --- | --- | --- | --- | --- | --- |\n")
	for i, pf := range s.PlannedFlags {
		fmt.Fprintf(&b, "| %d | `%s` | `%s` | `%s` | %s | `%s` | %s |\n", i+1, pf.Flag, pf.Short, pf.Commands, pf.PlannedGate, pf.AtlasOrigin, pf.Reason)
	}
	b.WriteString("\n## 3. Comandos do Atlas CE Previstos para Gates Futuros\n\n")
	b.WriteString("| Comando | Gate Previsto | Origem Atlas CE (`ac90f89c`) | Observação |\n| --- | --- | --- | --- |\n")
	for _, pc := range s.PlannedCommands {
		fmt.Fprintf(&b, "| `atlas %s` | %s | `%s` | %s |\n", pc.Command, pc.PlannedGate, pc.AtlasOrigin, pc.Notes)
	}
	return b.String()
}
