package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

func formatPGTriggerDefWithEnabled(def, enabled string) string {
	clean := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(def), ";"))
	switch strings.ToUpper(strings.TrimSpace(enabled)) {
	case "", "O":
		return clean
	case "D":
		return clean + " /* DISABLE TRIGGER */"
	case "R":
		return clean + " /* ENABLE REPLICA TRIGGER */"
	case "A":
		return clean + " /* ENABLE ALWAYS TRIGGER */"
	default:
		return clean + " /* tgenabled=" + enabled + " */"
	}
}

// inspectG6SchemaObjects inspects first-class PostgreSQL G6 schema objects:
// Enums (PG-08A/B), Views (PG-09A), Materialized Views (PG-09B), Triggers (PG-09C),
// Functions (PG-09D), Procedures (PG-09E), Sequences (PG-09F), Extensions (PG-10A),
// and Partitioned Table specs (PG-10B).
func (s *session) inspectG6SchemaObjects(ctx context.Context, name string, sc *schema.Schema, tblMap map[string]*schema.Table) error {
	// Pipeline all 8 independent catalog queries in 1 network round-trip via pgx.Batch (PQ-PROV-03).
	batch := &pgx.Batch{}
	// 1. Enums (PG-08A / PG-08B)
	batch.Queue(`
		SELECT t.typname, e.enumlabel
		FROM pg_catalog.pg_type t
		JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
		JOIN pg_catalog.pg_enum e ON e.enumtypid = t.oid
		WHERE n.nspname = $1
		  AND t.typtype = 'e'
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e'
		  )
		ORDER BY t.typname, e.enumsortorder`, name)
	// 2 & 3. Views (PG-09A) and Materialized Views (PG-09B)
	batch.Queue(`
		SELECT c.relkind::text, c.relname, pg_catalog.pg_get_viewdef(c.oid, false)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind IN ('v', 'm')
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e'
		  )
		ORDER BY c.relkind, c.relname`, name)
	// 4 & 5. Functions (PG-09D) and Procedures (PG-09E)
	batch.Queue(`
		SELECT
			p.prokind::text,
			p.proname,
			pg_catalog.pg_get_function_identity_arguments(p.oid),
			CASE WHEN p.prokind = 'f' THEN pg_catalog.pg_get_function_result(p.oid) ELSE '' END,
			l.lanname,
			pg_catalog.pg_get_functiondef(p.oid)
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		JOIN pg_catalog.pg_language l ON l.oid = p.prolang
		WHERE n.nspname = $1
		  AND p.prokind IN ('f', 'p')
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e'
		  )
		ORDER BY p.prokind, p.proname, pg_catalog.pg_get_function_identity_arguments(p.oid)`, name)
	// 6. Triggers (PG-09C) including tgenabled state (BUG-PROV-10)
	batch.Queue(`
		SELECT
			c.relname,
			tg.tgname,
			tg.tgtype::int,
			tg.tgenabled::text,
			pg_catalog.pg_get_triggerdef(tg.oid)
		FROM pg_catalog.pg_trigger tg
		JOIN pg_catalog.pg_class c ON c.oid = tg.tgrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind IN ('r', 'p')
		  AND NOT tg.tgisinternal
		  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_trigger'::regclass AND d.objid = tg.oid AND d.deptype = 'e'
		  )
		ORDER BY c.relname, tg.tgname`, name, s.revSchema)
	// 7. Standalone Sequences (PG-09F)
	batch.Queue(`
		SELECT
			c.relname,
			seq.seqstart,
			seq.seqincrement,
			seq.seqmin,
			seq.seqmax,
			seq.seqcache,
			seq.seqcycle
		FROM pg_catalog.pg_sequence seq
		JOIN pg_catalog.pg_class c ON c.oid = seq.seqrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_class'::regclass
			  AND d.objid = c.oid
			  AND d.deptype IN ('e', 'a', 'i')
		  )
		ORDER BY c.relname`, name)
	// 8. Extensions (PG-10A)
	batch.Queue(`
		SELECT ext.extname, ext.extversion
		FROM pg_catalog.pg_extension ext
		JOIN pg_catalog.pg_namespace n ON n.oid = ext.extnamespace
		WHERE n.nspname = $1
		  AND ext.extname != 'plpgsql'
		ORDER BY ext.extname`, name)
	// 9. Partitioned Table specs (PG-10B)
	batch.Queue(`
		SELECT
			c.relname,
			pt.partstrat::text,
			pg_catalog.pg_get_partkeydef(c.oid)
		FROM pg_catalog.pg_partitioned_table pt
		JOIN pg_catalog.pg_class c ON c.oid = pt.partrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind = 'p'
		ORDER BY c.relname`, name)
	// 10. Row-Level Security Policies (PG-10C)
	batch.Queue(`
		SELECT
			c.relname,
			pol.polname,
			pol.polcmd::text,
			pol.polpermissive,
			COALESCE(ARRAY(
				SELECT CASE WHEN r = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(r) END
				FROM unnest(pol.polroles) AS r
			), ARRAY[]::text[]),
			COALESCE(pg_catalog.pg_get_expr(pol.polqual, pol.polrelid), ''),
			COALESCE(pg_catalog.pg_get_expr(pol.polwithcheck, pol.polrelid), '')
		FROM pg_catalog.pg_policy pol
		JOIN pg_catalog.pg_class c ON c.oid = pol.polrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind IN ('r', 'p')
		  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
		ORDER BY c.relname, pol.polname`, name, s.revSchema)

	br := s.auxConn.SendBatch(ctx, batch)
	defer br.Close()

	// 1. Enums
	enumRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("postgres: inspect enums in %q: %w", name, err)
	}
	enumMap := map[string]*schema.EnumType{}
	for enumRows.Next() {
		var tname, label string
		if err := enumRows.Scan(&tname, &label); err != nil {
			enumRows.Close()
			return err
		}
		e, ok := enumMap[tname]
		if !ok {
			e = &schema.EnumType{Name: tname, Schema: name}
			enumMap[tname] = e
			sc.Enums = append(sc.Enums, e)
		}
		e.Values = append(e.Values, label)
	}
	if err := enumRows.Err(); err != nil {
		enumRows.Close()
		return err
	}
	enumRows.Close()

	// 2 & 3. Views and Materialized Views
	viewRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("postgres: inspect views/mviews in %q: %w", name, err)
	}
	for viewRows.Next() {
		var relkind, vname, vdef string
		if err := viewRows.Scan(&relkind, &vname, &vdef); err != nil {
			viewRows.Close()
			return err
		}
		def := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(vdef), ";"))
		if relkind == "m" {
			sc.MaterializedViews = append(sc.MaterializedViews, &schema.MaterializedView{
				Name:       vname,
				Schema:     name,
				Definition: def,
			})
		} else {
			sc.Views = append(sc.Views, &schema.View{
				Name:       vname,
				Schema:     name,
				Definition: def,
			})
		}
	}
	if err := viewRows.Err(); err != nil {
		viewRows.Close()
		return err
	}
	viewRows.Close()

	// 4 & 5. Functions and Procedures
	fnRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("postgres: inspect routines in %q: %w", name, err)
	}
	for fnRows.Next() {
		var prokind, rname, args, retType, lang, rdef string
		if err := fnRows.Scan(&prokind, &rname, &args, &retType, &lang, &rdef); err != nil {
			fnRows.Close()
			return err
		}
		def := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rdef), ";"))
		if prokind == "p" {
			sc.Procedures = append(sc.Procedures, &schema.Procedure{
				Name:       rname,
				Schema:     name,
				Args:       strings.TrimSpace(args),
				Language:   strings.TrimSpace(lang),
				Definition: def,
			})
		} else {
			sc.Functions = append(sc.Functions, &schema.Function{
				Name:       rname,
				Schema:     name,
				Args:       strings.TrimSpace(args),
				ReturnType: strings.TrimSpace(retType),
				Language:   strings.TrimSpace(lang),
				Definition: def,
			})
		}
	}
	if err := fnRows.Err(); err != nil {
		fnRows.Close()
		return err
	}
	fnRows.Close()

	// 6. Triggers
	trigRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("postgres: inspect triggers in %q: %w", name, err)
	}
	for trigRows.Next() {
		var relName, tgName, tgEnabled, tgDef string
		var tgType int
		if err := trigRows.Scan(&relName, &tgName, &tgType, &tgEnabled, &tgDef); err != nil {
			trigRows.Close()
			return err
		}
		timing := "AFTER"
		if (tgType & 2) != 0 {
			timing = "BEFORE"
		} else if (tgType & 64) != 0 {
			timing = "INSTEAD OF"
		}
		var events []string
		if (tgType & 4) != 0 {
			events = append(events, "INSERT")
		}
		if (tgType & 8) != 0 {
			events = append(events, "DELETE")
		}
		if (tgType & 16) != 0 {
			events = append(events, "UPDATE")
		}
		if (tgType & 32) != 0 {
			events = append(events, "TRUNCATE")
		}
		if tbl, ok := tblMap[relName]; ok {
			tbl.Triggers = append(tbl.Triggers, &schema.Trigger{
				Name:       tgName,
				Schema:     name,
				Table:      relName,
				Timing:     timing,
				Events:     events,
				Definition: formatPGTriggerDefWithEnabled(tgDef, tgEnabled),
			})
		}
	}
	if err := trigRows.Err(); err != nil {
		trigRows.Close()
		return err
	}
	trigRows.Close()

	// 7. Standalone Sequences
	seqRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("postgres: inspect sequences in %q: %w", name, err)
	}
	for seqRows.Next() {
		var seqName string
		var start, inc, minV, maxV, cache int64
		var cycle bool
		if err := seqRows.Scan(&seqName, &start, &inc, &minV, &maxV, &cache, &cycle); err != nil {
			seqRows.Close()
			return err
		}
		minCopy, maxCopy := minV, maxV
		sc.Sequences = append(sc.Sequences, &schema.Sequence{
			Name:      seqName,
			Schema:    name,
			Start:     start,
			Increment: inc,
			MinValue:  &minCopy,
			MaxValue:  &maxCopy,
			Cache:     cache,
			Cycle:     cycle,
		})
	}
	if err := seqRows.Err(); err != nil {
		seqRows.Close()
		return err
	}
	seqRows.Close()

	// 8. Extensions
	extRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("postgres: inspect extensions in %q: %w", name, err)
	}
	for extRows.Next() {
		var extName, extVer string
		if err := extRows.Scan(&extName, &extVer); err != nil {
			extRows.Close()
			return err
		}
		sc.DBExtensions = append(sc.DBExtensions, &schema.DBExtension{
			Name:    extName,
			Schema:  name,
			Version: extVer,
		})
	}
	if err := extRows.Err(); err != nil {
		extRows.Close()
		return err
	}
	extRows.Close()

	// 9. Partitioned Table specs
	partRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("postgres: inspect partitioned tables in %q: %w", name, err)
	}
	for partRows.Next() {
		var relName, stratCode, partDef string
		if err := partRows.Scan(&relName, &stratCode, &partDef); err != nil {
			partRows.Close()
			return err
		}
		var strat string
		switch stratCode {
		case "r":
			strat = "RANGE"
		case "l":
			strat = "LIST"
		case "h":
			strat = "HASH"
		default:
			strat = strings.ToUpper(stratCode)
		}
		parts := parsePartKeyDefParts(partDef)
		if tbl, ok := tblMap[relName]; ok {
			tbl.Partition = &schema.PartitionSpec{
				Strategy: strat,
				Parts:    parts,
			}
		}
	}
	if err := partRows.Err(); err != nil {
		partRows.Close()
		return err
	}
	partRows.Close()

	// 10. Row-Level Security Policies
	polRows, err := br.Query()
	if err != nil {
		return fmt.Errorf("postgres: inspect rls policies in %q: %w", name, err)
	}
	for polRows.Next() {
		var relName, polName, cmdCode, usingExpr, checkExpr string
		var permissive bool
		var roles []string
		if err := polRows.Scan(&relName, &polName, &cmdCode, &permissive, &roles, &usingExpr, &checkExpr); err != nil {
			polRows.Close()
			return err
		}
		var cmd string
		switch cmdCode {
		case "*":
			cmd = "ALL"
		case "r":
			cmd = "SELECT"
		case "a":
			cmd = "INSERT"
		case "w":
			cmd = "UPDATE"
		case "d":
			cmd = "DELETE"
		default:
			cmd = strings.ToUpper(cmdCode)
		}
		if len(roles) == 0 {
			roles = []string{"PUBLIC"}
		}
		if tbl, ok := tblMap[relName]; ok {
			tbl.RLSPolicies = append(tbl.RLSPolicies, &schema.RLSPolicy{
				Name:       polName,
				Command:    cmd,
				Roles:      roles,
				Using:      strings.TrimSpace(usingExpr),
				WithCheck:  strings.TrimSpace(checkExpr),
				Permissive: permissive,
			})
		}
	}
	if err := polRows.Err(); err != nil {
		polRows.Close()
		return err
	}
	polRows.Close()

	return br.Close()
}

// InspectRoles inspects non-system PostgreSQL roles (excluding pg_* predefined roles)
// for PG-11 role management without exposing password hashes in schema.Role.
func (s *session) InspectRoles(ctx context.Context) ([]*schema.Role, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.auxMu.Lock()
	defer s.auxMu.Unlock()
	if s.closed || s.auxConn == nil {
		return nil, fmt.Errorf("postgres: session is closed")
	}
	rows, err := s.auxConn.Query(ctx, `
		SELECT rolname, rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolinherit
		FROM pg_catalog.pg_roles
		WHERE rolname NOT LIKE 'pg_%'
		ORDER BY rolname`)
	if err != nil {
		return nil, fmt.Errorf("postgres: inspect roles: %w", err)
	}
	defer rows.Close()
	var out []*schema.Role
	for rows.Next() {
		var r schema.Role
		if err := rows.Scan(&r.Name, &r.Login, &r.Superuser, &r.CreateDB, &r.CreateRole, &r.Inherit); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

// parsePartKeyDefParts extracts the comma-separated partition key parts from
// pg_get_partkeydef(oid), respecting quotes, strings, and nested parentheses via sqlcheck.Tokenize.
func parsePartKeyDefParts(partDef string) []string {
	open := strings.IndexByte(partDef, '(')
	close := strings.LastIndexByte(partDef, ')')
	if open < 0 || close <= open {
		return nil
	}
	inner := strings.TrimSpace(partDef[open+1 : close])
	if inner == "" {
		return nil
	}
	toks, err := sqlcheck.Tokenize("postgres", inner)
	if err != nil {
		return []string{inner}
	}
	var out []string
	depth := 0
	start := 0
	for _, tok := range toks {
		if tok.Kind == sqlcheck.TokPunct {
			switch tok.Val {
			case "(":
				depth++
			case ")":
				if depth > 0 {
					depth--
				}
			case ",":
				if depth == 0 {
					if p := strings.TrimSpace(inner[start:tok.Start]); p != "" {
						out = append(out, p)
					}
					start = tok.End
				}
			}
		}
	}
	if p := strings.TrimSpace(inner[start:]); p != "" {
		out = append(out, p)
	}
	return out
}
