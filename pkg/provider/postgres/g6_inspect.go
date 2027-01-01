package postgres

import (
	"context"
	"fmt"
	"strings"

	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

// inspectG6SchemaObjects inspects first-class PostgreSQL G6 schema objects:
// Enums (PG-08A/B), Views (PG-09A), Materialized Views (PG-09B), Triggers (PG-09C),
// Functions (PG-09D), Procedures (PG-09E), Sequences (PG-09F), Extensions (PG-10A),
// and Partitioned Table specs (PG-10B).
func (s *session) inspectG6SchemaObjects(ctx context.Context, name string, sc *schema.Schema, tblMap map[string]*schema.Table) error {
	// 1. Enums (PG-08A / PG-08B)
	enumRows, err := s.auxConn.Query(ctx, `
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
	if err != nil {
		return fmt.Errorf("postgres: inspect enums in %q: %w", name, err)
	}
	defer enumRows.Close()
	enumMap := map[string]*schema.EnumType{}
	for enumRows.Next() {
		var tname, label string
		if err := enumRows.Scan(&tname, &label); err != nil {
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
		return err
	}

	// 2. Views (PG-09A)
	viewRows, err := s.auxConn.Query(ctx, `
		SELECT c.relname, pg_catalog.pg_get_viewdef(c.oid, false)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind = 'v'
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e'
		  )
		ORDER BY c.relname`, name)
	if err != nil {
		return fmt.Errorf("postgres: inspect views in %q: %w", name, err)
	}
	defer viewRows.Close()
	for viewRows.Next() {
		var vname, vdef string
		if err := viewRows.Scan(&vname, &vdef); err != nil {
			return err
		}
		sc.Views = append(sc.Views, &schema.View{
			Name:       vname,
			Schema:     name,
			Definition: strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(vdef), ";")),
		})
	}
	if err := viewRows.Err(); err != nil {
		return err
	}

	// 3. Materialized Views (PG-09B)
	mvRows, err := s.auxConn.Query(ctx, `
		SELECT c.relname, pg_catalog.pg_get_viewdef(c.oid, false)
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind = 'm'
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e'
		  )
		ORDER BY c.relname`, name)
	if err != nil {
		return fmt.Errorf("postgres: inspect materialized views in %q: %w", name, err)
	}
	defer mvRows.Close()
	for mvRows.Next() {
		var mvname, mvdef string
		if err := mvRows.Scan(&mvname, &mvdef); err != nil {
			return err
		}
		sc.MaterializedViews = append(sc.MaterializedViews, &schema.MaterializedView{
			Name:       mvname,
			Schema:     name,
			Definition: strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(mvdef), ";")),
		})
	}
	if err := mvRows.Err(); err != nil {
		return err
	}

	// 4. Functions (PG-09D): prokind = 'f' (ordinary functions, excluding extension-owned)
	fnRows, err := s.auxConn.Query(ctx, `
		SELECT
			p.proname,
			pg_catalog.pg_get_function_identity_arguments(p.oid),
			pg_catalog.pg_get_function_result(p.oid),
			l.lanname,
			pg_catalog.pg_get_functiondef(p.oid)
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		JOIN pg_catalog.pg_language l ON l.oid = p.prolang
		WHERE n.nspname = $1
		  AND p.prokind = 'f'
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e'
		  )
		ORDER BY p.proname, pg_catalog.pg_get_function_identity_arguments(p.oid)`, name)
	if err != nil {
		return fmt.Errorf("postgres: inspect functions in %q: %w", name, err)
	}
	defer fnRows.Close()
	for fnRows.Next() {
		var fname, args, retType, lang, fdef string
		if err := fnRows.Scan(&fname, &args, &retType, &lang, &fdef); err != nil {
			return err
		}
		sc.Functions = append(sc.Functions, &schema.Function{
			Name:       fname,
			Schema:     name,
			Args:       strings.TrimSpace(args),
			ReturnType: strings.TrimSpace(retType),
			Language:   strings.TrimSpace(lang),
			Definition: strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(fdef), ";")),
		})
	}
	if err := fnRows.Err(); err != nil {
		return err
	}

	// 5. Procedures (PG-09E): prokind = 'p' (excluding extension-owned)
	procRows, err := s.auxConn.Query(ctx, `
		SELECT
			p.proname,
			pg_catalog.pg_get_function_identity_arguments(p.oid),
			l.lanname,
			pg_catalog.pg_get_functiondef(p.oid)
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		JOIN pg_catalog.pg_language l ON l.oid = p.prolang
		WHERE n.nspname = $1
		  AND p.prokind = 'p'
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e'
		  )
		ORDER BY p.proname, pg_catalog.pg_get_function_identity_arguments(p.oid)`, name)
	if err != nil {
		return fmt.Errorf("postgres: inspect procedures in %q: %w", name, err)
	}
	defer procRows.Close()
	for procRows.Next() {
		var pname, args, lang, pdef string
		if err := procRows.Scan(&pname, &args, &lang, &pdef); err != nil {
			return err
		}
		sc.Procedures = append(sc.Procedures, &schema.Procedure{
			Name:       pname,
			Schema:     name,
			Args:       strings.TrimSpace(args),
			Language:   strings.TrimSpace(lang),
			Definition: strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(pdef), ";")),
		})
	}
	if err := procRows.Err(); err != nil {
		return err
	}

	// 6. Triggers (PG-09C): non-internal table triggers (excluding extension-owned)
	trigRows, err := s.auxConn.Query(ctx, `
		SELECT
			c.relname,
			tg.tgname,
			tg.tgtype::int,
			pg_catalog.pg_get_triggerdef(tg.oid)
		FROM pg_catalog.pg_trigger tg
		JOIN pg_catalog.pg_class c ON c.oid = tg.tgrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind IN ('r', 'p')
		  AND NOT tg.tgisinternal
		  AND tg.tgenabled = 'O' 
		  AND NOT (n.nspname = $2 AND c.relname = 'atlas_schema_revisions')
		  AND NOT EXISTS (
			SELECT 1 FROM pg_catalog.pg_depend d
			WHERE d.classid = 'pg_catalog.pg_trigger'::regclass AND d.objid = tg.oid AND d.deptype = 'e'
		  )
		ORDER BY c.relname, tg.tgname`, name, s.revSchema)
	if err != nil {
		return fmt.Errorf("postgres: inspect triggers in %q: %w", name, err)
	}
	defer trigRows.Close()
	for trigRows.Next() {
		var relName, tgName, tgDef string
		var tgType int
		if err := trigRows.Scan(&relName, &tgName, &tgType, &tgDef); err != nil {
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
				Definition: strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(tgDef), ";")),
			})
		}
	}
	if err := trigRows.Err(); err != nil {
		return err
	}

	// 7. Standalone Sequences (PG-09F): excluding extension-owned and column-owned (SERIAL/IDENTITY)
	seqRows, err := s.auxConn.Query(ctx, `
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
	if err != nil {
		return fmt.Errorf("postgres: inspect sequences in %q: %w", name, err)
	}
	defer seqRows.Close()
	for seqRows.Next() {
		var seqName string
		var start, inc, minV, maxV, cache int64
		var cycle bool
		if err := seqRows.Scan(&seqName, &start, &inc, &minV, &maxV, &cache, &cycle); err != nil {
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
		return err
	}

	// 8. Extensions (PG-10A): installed in this schema (excluding built-in plpgsql)
	extRows, err := s.auxConn.Query(ctx, `
		SELECT ext.extname, ext.extversion
		FROM pg_catalog.pg_extension ext
		JOIN pg_catalog.pg_namespace n ON n.oid = ext.extnamespace
		WHERE n.nspname = $1
		  AND ext.extname != 'plpgsql'
		ORDER BY ext.extname`, name)
	if err != nil {
		return fmt.Errorf("postgres: inspect extensions in %q: %w", name, err)
	}
	defer extRows.Close()
	for extRows.Next() {
		var extName, extVer string
		if err := extRows.Scan(&extName, &extVer); err != nil {
			return err
		}
		sc.DBExtensions = append(sc.DBExtensions, &schema.DBExtension{
			Name:    extName,
			Schema:  name,
			Version: extVer,
		})
	}
	if err := extRows.Err(); err != nil {
		return err
	}

	// 9. Partitioned Table specs (PG-10B): relkind = 'p' -> tbl.Partition
	partRows, err := s.auxConn.Query(ctx, `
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
	if err != nil {
		return fmt.Errorf("postgres: inspect partitioned tables in %q: %w", name, err)
	}
	defer partRows.Close()
	for partRows.Next() {
		var relName, stratCode, partDef string
		if err := partRows.Scan(&relName, &stratCode, &partDef); err != nil {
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
		return err
	}

	// 10. Row-Level Security Policies (PG-10C): pg_policy -> tbl.RLSPolicies
	polRows, err := s.auxConn.Query(ctx, `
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
	if err != nil {
		return fmt.Errorf("postgres: inspect rls policies in %q: %w", name, err)
	}
	defer polRows.Close()
	for polRows.Next() {
		var relName, polName, cmdCode, usingExpr, checkExpr string
		var permissive bool
		var roles []string
		if err := polRows.Scan(&relName, &polName, &cmdCode, &permissive, &roles, &usingExpr, &checkExpr); err != nil {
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
		return err
	}

	return nil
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
