package d1

import (
	"fmt"
	"strings"

	"stratum/pkg/provider"
	"stratum/pkg/schema"
)

// IsInternalTable returns true for Cloudflare D1 internal tables (_cf_KV, d1_migrations),
// Atlas/Stratum revision tables, and SQLite system tables (D1-04A, D1-04B).
func IsInternalTable(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "_cf_kv" || lower == "d1_migrations" || lower == "atlas_schema_revisions" {
		return true
	}
	return strings.HasPrefix(lower, "sqlite_")
}

// CascadeRef describes a foreign key with a destructive ON DELETE action that
// makes a 12-step DROP TABLE rebuild unsafe on Cloudflare D1 (D1-02).
type CascadeRef struct {
	Direction string // "incoming" (child -> target) | "outgoing" (target -> parent)
	Table     string
	RefTable  string
	OnDelete  string
}

func isDestructiveOnDelete(action string) bool {
	a := strings.ToUpper(strings.TrimSpace(action))
	return a == "CASCADE" || a == "SET NULL" || a == "SET DEFAULT"
}

// FindCascadeRefsForRebuild inspects realm for any FK with ON DELETE CASCADE,
// SET NULL, or SET DEFAULT both incoming to targetTable and outgoing from targetTable (D1-02).
func FindCascadeRefsForRebuild(realm *schema.Realm, targetTable string) []CascadeRef {
	if realm == nil || strings.TrimSpace(targetTable) == "" {
		return nil
	}
	target := strings.ToLower(strings.TrimSpace(targetTable))
	var refs []CascadeRef
	for _, sc := range realm.Schemas {
		for _, tbl := range sc.Tables {
			tblLower := strings.ToLower(strings.TrimSpace(tbl.Name))
			for _, fk := range tbl.ForeignKeys {
				if !isDestructiveOnDelete(fk.OnDelete) {
					continue
				}
				refLower := strings.ToLower(strings.TrimSpace(fk.RefTable))
				if refLower == target {
					refs = append(refs, CascadeRef{
						Direction: "incoming",
						Table:     tbl.Name,
						RefTable:  fk.RefTable,
						OnDelete:  strings.ToUpper(strings.TrimSpace(fk.OnDelete)),
					})
				} else if tblLower == target {
					refs = append(refs, CascadeRef{
						Direction: "outgoing",
						Table:     tbl.Name,
						RefTable:  fk.RefTable,
						OnDelete:  strings.ToUpper(strings.TrimSpace(fk.OnDelete)),
					})
				}
			}
		}
	}
	return refs
}

// CheckRebuildSafe fails closed with provider.ErrRebuildBlockedByCascade whenever
// rebuilding targetTable on Cloudflare D1 could trigger an ON DELETE CASCADE / SET NULL / SET DEFAULT
// side effect during DROP TABLE (workers-sdk#5438 — PRAGMA defer_foreign_keys does not block it).
func CheckRebuildSafe(fromRealm, toRealm *schema.Realm, targetTable string) error {
	refs := FindCascadeRefsForRebuild(fromRealm, targetTable)
	seen := make(map[CascadeRef]bool, len(refs))
	for _, r := range refs {
		seen[r] = true
	}
	for _, r := range FindCascadeRefsForRebuild(toRealm, targetTable) {
		if !seen[r] {
			seen[r] = true
			refs = append(refs, r)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	parts := make([]string, 0, len(refs))
	for _, r := range refs {
		parts = append(parts, fmt.Sprintf("%s %s->%s (ON DELETE %s)", r.Direction, r.Table, r.RefTable, r.OnDelete))
	}
	return fmt.Errorf(
		"%w: rebuild da tabela %q bloqueado no Cloudflare D1 (D1-02 / workers-sdk#5438: PRAGMA defer_foreign_keys não impede disparo de cascata no DROP TABLE); FKs detectadas: [%s]. Use migração em duas etapas (nova tabela + backfill + troca explícita)",
		provider.ErrRebuildBlockedByCascade,
		targetTable,
		strings.Join(parts, "; "),
	)
}
