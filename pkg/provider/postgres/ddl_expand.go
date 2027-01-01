package postgres

import (
	"context"
	"fmt"
	"strings"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

func renderGroupsExpanded(_ context.Context, req plan.PlanRequest, concurrentIdx bool) ([]plan.PlanGroup, error) {
	pgMajor := parsePGMajorVersion(req.TargetIdentity.EngineVersion)
	type deferredFK struct {
		refKey string
		op     plan.Operation
	}
	futureRefTargetLastIdx := make(map[string]int)
	for i, ch := range req.Changes {
		cs := ch.Schema
		if cs == "" {
			cs = "public"
		}
		switch ch.Kind {
		case plan.ChangeAddTable:
			futureRefTargetLastIdx[strings.ToLower(cs+"."+ch.ObjectName)] = i
		case plan.ChangeAddIndex:
			if ix, ok := ch.Payload.(*schema.Index); ok && ix != nil && ix.Unique && ch.ParentName != "" {
				futureRefTargetLastIdx[strings.ToLower(cs+"."+ch.ParentName)] = i
			}
		}
	}
	var groups []plan.PlanGroup
	var curOps []plan.Operation
	var curWarnings []string
	var deferredFKOps []deferredFK
	sawNonTxGroup := false
	groupSeq := 0

	drainReadyFKs := func(curIdx int) {
		if len(deferredFKOps) == 0 {
			return
		}
		var stillDeferred []deferredFK
		for _, item := range deferredFKOps {
			if lastIdx, pendingLater := futureRefTargetLastIdx[item.refKey]; pendingLater && lastIdx >= curIdx {
				stillDeferred = append(stillDeferred, item)
			} else {
				curOps = append(curOps, item.op)
			}
		}
		deferredFKOps = stillDeferred
	}

	flushAtomic := func() {
		if len(curOps) == 0 {
			return
		}
		groupSeq++
		groups = append(groups, plan.PlanGroup{
			ID:         fmt.Sprintf("pg-atomic-%d", groupSeq),
			TxMode:     plan.TxModeAtomicTx,
			Warnings:   curWarnings,
			Operations: curOps,
		})
		curOps = nil
		curWarnings = nil
	}

	for idx, ch := range req.Changes {
		sc := ch.Schema
		if sc == "" {
			sc = "public"
		}
		switch ch.Kind {
		case plan.ChangeAddSchema:
			if strings.ContainsRune(sc, 0) {
				return nil, fmt.Errorf("%w: schema identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
			}
			stmt := fmt.Sprintf("CREATE SCHEMA %s;", quoteIdent(sc))
			curOps = append(curOps, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_create_schema_%s", idx+1, sc),
				Description: fmt.Sprintf("CREATE SCHEMA %s", sc),
				SQL:         stmt,
				DisplaySQL:  stmt,
				ReverseSQL:  fmt.Sprintf("DROP SCHEMA IF EXISTS %s;", quoteIdent(sc)),
			})

		case plan.ChangeDropSchema:
			if !req.Options.AllowDestructive {
				return nil, fmt.Errorf("%w: drop schema %s", provider.ErrDestructiveBlocked, sc)
			}
			stmt := fmt.Sprintf("DROP SCHEMA %s;", quoteIdent(sc))
			curOps = append(curOps, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_drop_schema_%s", idx+1, sc),
				Description: fmt.Sprintf("DROP SCHEMA %s", sc),
				SQL:         stmt,
				DisplaySQL:  stmt,
				Destructive: true,
			})

		case plan.ChangeAddTable:
			tbl, ok := ch.Payload.(*schema.Table)
			if !ok {
				return nil, fmt.Errorf("postgres: invalid payload for add_table %q", ch.ObjectName)
			}
			// Render CREATE TABLE without inline FKs and defer FKs to ALTER TABLE ADD CONSTRAINT
			// at the end of the plan so all referenced tables (and circular FKs) exist first.
			for _, c := range tbl.Columns {
				if err := checkPGColumnVersionSupport(pgMajor, c); err != nil {
					return nil, err
				}
			}
			if pgMajor > 0 && pgMajor < 18 {
				for _, fk := range tbl.ForeignKeys {
					if fk.NotEnforce {
						return nil, fmt.Errorf("%w: FK %q NOT ENFORCED requires PostgreSQL 18+ (target is %d)", provider.ErrUnsupportedObject, fk.Name, pgMajor)
					}
				}
				for _, chk := range tbl.Checks {
					if chk.NotEnforce {
						return nil, fmt.Errorf("%w: CHECK %q NOT ENFORCED requires PostgreSQL 18+ (target is %d)", provider.ErrUnsupportedObject, chk.Name, pgMajor)
					}
				}
			}
			tblNoFK := *tbl
			tblNoFK.ForeignKeys = nil
			stmt, err := buildCreateTableSQL(sc, &tblNoFK)
			if err != nil {
				return nil, err
			}
			curOps = append(curOps, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_create_%s", idx+1, tbl.Name),
				Description: fmt.Sprintf("CREATE TABLE %s.%s", sc, tbl.Name),
				SQL:         stmt,
				DisplaySQL:  stmt,
				ReverseSQL:  fmt.Sprintf("DROP TABLE IF EXISTS %s.%s;", quoteIdent(sc), quoteIdent(tbl.Name)),
			})
			for fIdx, fk := range tbl.ForeignKeys {
				fkClause, err := formatFKConstraint(sc, fk)
				if err != nil {
					return nil, err
				}
				fkStmt := fmt.Sprintf("ALTER TABLE %s.%s ADD %s;", quoteIdent(sc), quoteIdent(tbl.Name), fkClause)
				revFK := ""
				if strings.TrimSpace(fk.Name) != "" {
					revFK = fmt.Sprintf("ALTER TABLE %s.%s DROP CONSTRAINT IF EXISTS %s;", quoteIdent(sc), quoteIdent(tbl.Name), quoteIdent(fk.Name))
				}
				refSc := fk.RefSchema
				if refSc == "" {
					refSc = sc
				}
				deferredFKOps = append(deferredFKOps, deferredFK{
					refKey: strings.ToLower(refSc + "." + fk.RefTable),
					op: plan.Operation{
						ID:          fmt.Sprintf("op_%03d_fk_%d_%s_%s", idx+1, fIdx+1, tbl.Name, fk.Name),
						Description: fmt.Sprintf("ADD FK %s.%s.%s", sc, tbl.Name, fk.Name),
						SQL:         fkStmt,
						DisplaySQL:  fkStmt,
						ReverseSQL:  revFK,
					},
				})
			}
			for iIdx, ix := range tbl.Indexes {
				ixSQL, err := buildCreateIndexSQL(sc, tbl.Name, ix, false)
				if err != nil {
					return nil, err
				}
				curOps = append(curOps, plan.Operation{
					ID:          fmt.Sprintf("op_%03d_idx_%d_%s", idx+1, iIdx+1, ix.Name),
					Description: fmt.Sprintf("CREATE INDEX %s.%s", sc, ix.Name),
					SQL:         ixSQL,
					DisplaySQL:  ixSQL,
					ReverseSQL:  fmt.Sprintf("DROP INDEX IF EXISTS %s.%s;", quoteIdent(sc), quoteIdent(ix.Name)),
				})
			}
			for tIdx, tr := range tbl.Triggers {
				trOps, _, err := renderG6Change(idx, sc, plan.Change{
					Kind:       plan.ChangeAddTrigger,
					Schema:     sc,
					ParentName: tbl.Name,
					ObjectName: tr.Name,
					Payload:    tr,
				}, req.Options)
				if err != nil {
					return nil, err
				}
				for j := range trOps {
					trOps[j].ID = fmt.Sprintf("op_%03d_trig_%d_%s_%s", idx+1, tIdx+1, tbl.Name, tr.Name)
				}
				curOps = append(curOps, trOps...)
			}
			if tbl.RLSEnabled {
				rlsStmt := fmt.Sprintf("ALTER TABLE %s.%s ENABLE ROW LEVEL SECURITY;", quoteIdent(sc), quoteIdent(tbl.Name))
				curOps = append(curOps, plan.Operation{
					ID:          fmt.Sprintf("op_%03d_rls_%s", idx+1, tbl.Name),
					Description: fmt.Sprintf("ENABLE ROW LEVEL SECURITY ON %s.%s", sc, tbl.Name),
					SQL:         rlsStmt,
					DisplaySQL:  rlsStmt,
					ReverseSQL:  fmt.Sprintf("ALTER TABLE %s.%s DISABLE ROW LEVEL SECURITY;", quoteIdent(sc), quoteIdent(tbl.Name)),
				})
			}
			for pIdx, pol := range tbl.RLSPolicies {
				polSQL, err := buildCreateRLSPolicySQL(sc, tbl.Name, pol)
				if err != nil {
					return nil, err
				}
				curOps = append(curOps, plan.Operation{
					ID:          fmt.Sprintf("op_%03d_pol_%d_%s_%s", idx+1, pIdx+1, tbl.Name, pol.Name),
					Description: fmt.Sprintf("CREATE POLICY %s ON %s.%s", pol.Name, sc, tbl.Name),
					SQL:         polSQL,
					DisplaySQL:  polSQL,
					ReverseSQL:  fmt.Sprintf("DROP POLICY IF EXISTS %s ON %s.%s;", quoteIdent(pol.Name), quoteIdent(sc), quoteIdent(tbl.Name)),
				})
			}

		case plan.ChangeDropTable:
			if !req.Options.AllowDestructive {
				return nil, fmt.Errorf("%w: drop table %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
			}
			stmt := fmt.Sprintf("DROP TABLE %s.%s;", quoteIdent(sc), quoteIdent(ch.ObjectName))
			curOps = append(curOps, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_drop_%s", idx+1, ch.ObjectName),
				Description: fmt.Sprintf("DROP TABLE %s.%s", sc, ch.ObjectName),
				SQL:         stmt,
				DisplaySQL:  stmt,
				Destructive: true,
			})

		case plan.ChangeAddColumn:
			col, ok := ch.Payload.(*schema.Column)
			if !ok {
				return nil, fmt.Errorf("postgres: invalid payload for add_column %q", ch.ObjectName)
			}
			if err := checkPGColumnVersionSupport(pgMajor, col); err != nil {
				return nil, err
			}
			colDef, err := formatColDef(col)
			if err != nil {
				return nil, err
			}
			stmt := fmt.Sprintf("ALTER TABLE %s.%s ADD COLUMN %s;", quoteIdent(sc), quoteIdent(ch.ParentName), colDef)
			curOps = append(curOps, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_addcol_%s_%s", idx+1, ch.ParentName, col.Name),
				Description: fmt.Sprintf("ADD COLUMN %s.%s.%s", sc, ch.ParentName, col.Name),
				SQL:         stmt,
				DisplaySQL:  stmt,
			})

		case plan.ChangeDropColumn:
			if !req.Options.AllowDestructive {
				return nil, fmt.Errorf("%w: drop column %s.%s.%s", provider.ErrDestructiveBlocked, sc, ch.ParentName, ch.ObjectName)
			}
			stmt := fmt.Sprintf("ALTER TABLE %s.%s DROP COLUMN %s;", quoteIdent(sc), quoteIdent(ch.ParentName), quoteIdent(ch.ObjectName))
			curOps = append(curOps, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_dropcol_%s_%s", idx+1, ch.ParentName, ch.ObjectName),
				Description: fmt.Sprintf("DROP COLUMN %s.%s.%s", sc, ch.ParentName, ch.ObjectName),
				SQL:         stmt,
				DisplaySQL:  stmt,
				Destructive: true,
			})

		case plan.ChangeModifyColumn:
			pair, ok := ch.Payload.([2]*schema.Column)
			if !ok || pair[0] == nil || pair[1] == nil {
				return nil, fmt.Errorf("postgres: invalid payload for modify_column %q", ch.ObjectName)
			}
			if err := checkPGColumnVersionSupport(pgMajor, pair[1]); err != nil {
				return nil, err
			}
			if pgMajor > 0 && pgMajor < 17 && pair[0].Generated != nil && pair[1].Generated != nil &&
				strings.TrimSpace(pair[0].Generated.Expr) != strings.TrimSpace(pair[1].Generated.Expr) {
				return nil, fmt.Errorf("%w: ALTER COLUMN %q SET EXPRESSION requires PostgreSQL 17+ (target is %d)", provider.ErrUnsupportedObject, pair[1].Name, pgMajor)
			}
			stmts, err := buildAlterColumnSQL(sc, ch.ParentName, pair[0], pair[1])
			if err != nil {
				return nil, err
			}
			for sIdx, stmt := range stmts {
				curOps = append(curOps, plan.Operation{
					ID:          fmt.Sprintf("op_%03d_altercol_%d_%s_%s", idx+1, sIdx+1, ch.ParentName, pair[1].Name),
					Description: fmt.Sprintf("ALTER COLUMN %s.%s.%s", sc, ch.ParentName, pair[1].Name),
					SQL:         stmt,
					DisplaySQL:  stmt,
				})
			}

		case plan.ChangeAddIndex:
			ix, ok := ch.Payload.(*schema.Index)
			if !ok || ix == nil {
				return nil, fmt.Errorf("postgres: invalid payload for add_index %q", ch.ObjectName)
			}
			ixSQL, err := buildCreateIndexSQL(sc, ch.ParentName, ix, concurrentIdx)
			if err != nil {
				return nil, err
			}
			revSQL, err := buildDropIndexSQL(sc, ix.Name, concurrentIdx)
			if err != nil {
				return nil, err
			}
			op := plan.Operation{
				ID:          fmt.Sprintf("op_%03d_addidx_%s", idx+1, ix.Name),
				Description: fmt.Sprintf("CREATE INDEX %s.%s", sc, ix.Name),
				SQL:         ixSQL,
				DisplaySQL:  ixSQL,
				ReverseSQL:  revSQL,
			}
			if concurrentIdx {
				// PG-05: CONCURRENTLY cannot run inside a transaction; isolate in TxModeNone
				// with explicit SET/RESET statement_timeout guard to prevent partial invalid indexes (PG-06).
				drainReadyFKs(idx)
				flushAtomic()
				sawNonTxGroup = true
				groupSeq++
				groups = append(groups, plan.PlanGroup{
					ID:     fmt.Sprintf("pg-concurrent-%d", groupSeq),
					TxMode: plan.TxModeNone,
					Warnings: []string{
						"PG-05: CREATE INDEX CONCURRENTLY exige execução fora de transação (-- atlas:txmode none); statement_timeout é desabilitado temporariamente e restaurado ao final para evitar índice inválido (PG-06)",
					},
					Operations: []plan.Operation{
						{
							ID:          fmt.Sprintf("op_%03d_pg05_timeout_off_%s", idx+1, ix.Name),
							Description: "PG-05: disable statement_timeout for concurrent index build",
							SQL:         "SET statement_timeout = 0;",
							DisplaySQL:  "SET statement_timeout = 0;",
						},
						op,
						{
							ID:          fmt.Sprintf("op_%03d_pg05_timeout_reset_%s", idx+1, ix.Name),
							Description: "PG-05: restore statement_timeout after concurrent index build",
							SQL:         "RESET statement_timeout;",
							DisplaySQL:  "RESET statement_timeout;",
						},
					},
				})
			} else {
				curOps = append(curOps, op)
			}

		case plan.ChangeDropIndex:
			if !req.Options.AllowDestructive {
				return nil, fmt.Errorf("%w: drop index %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
			}
			dropSQL, err := buildDropIndexSQL(sc, ch.ObjectName, concurrentIdx)
			if err != nil {
				return nil, err
			}
			op := plan.Operation{
				ID:          fmt.Sprintf("op_%03d_dropidx_%s", idx+1, ch.ObjectName),
				Description: fmt.Sprintf("DROP INDEX %s.%s", sc, ch.ObjectName),
				SQL:         dropSQL,
				DisplaySQL:  dropSQL,
				Destructive: true,
			}
			if concurrentIdx {
				drainReadyFKs(idx)
				flushAtomic()
				sawNonTxGroup = true
				groupSeq++
				groups = append(groups, plan.PlanGroup{
					ID:     fmt.Sprintf("pg-concurrent-%d", groupSeq),
					TxMode: plan.TxModeNone,
					Warnings: []string{
						"PG-05: DROP INDEX CONCURRENTLY exige execução fora de transação (-- atlas:txmode none)",
					},
					Operations: []plan.Operation{op},
				})
			} else {
				curOps = append(curOps, op)
			}

		case plan.ChangeAddForeignKey:
			fk, ok := ch.Payload.(*schema.ForeignKey)
			if !ok || fk == nil {
				return nil, fmt.Errorf("postgres: invalid payload for add_foreign_key %q", ch.ObjectName)
			}
			if pgMajor > 0 && pgMajor < 18 && fk.NotEnforce {
				return nil, fmt.Errorf("%w: FK %q NOT ENFORCED requires PostgreSQL 18+ (target is %d)", provider.ErrUnsupportedObject, fk.Name, pgMajor)
			}
			fkClause, err := formatFKConstraint(sc, fk)
			if err != nil {
				return nil, err
			}
			stmt := fmt.Sprintf("ALTER TABLE %s.%s ADD %s;", quoteIdent(sc), quoteIdent(ch.ParentName), fkClause)
			// PG-13C: defer ADD FOREIGN KEY until after all CREATE TABLE / ADD INDEX statements
			// so forward Foreign Keys (including existing->new, cyclic, cross-schema, and partitioned targets) succeed.
			revFK := ""
			if strings.TrimSpace(fk.Name) != "" {
				revFK = fmt.Sprintf("ALTER TABLE %s.%s DROP CONSTRAINT IF EXISTS %s;", quoteIdent(sc), quoteIdent(ch.ParentName), quoteIdent(fk.Name))
			}
			refSc := fk.RefSchema
			if refSc == "" {
				refSc = sc
			}
			deferredFKOps = append(deferredFKOps, deferredFK{
				refKey: strings.ToLower(refSc + "." + fk.RefTable),
				op: plan.Operation{
					ID:          fmt.Sprintf("op_%03d_addfk_%s_%s", idx+1, ch.ParentName, fk.Name),
					Description: fmt.Sprintf("ADD FK %s.%s.%s", sc, ch.ParentName, fk.Name),
					SQL:         stmt,
					DisplaySQL:  stmt,
					ReverseSQL:  revFK,
				},
			})

		case plan.ChangeDropFK:
			if !req.Options.AllowDestructive {
				return nil, fmt.Errorf("%w: drop foreign key %s.%s.%s", provider.ErrDestructiveBlocked, sc, ch.ParentName, ch.ObjectName)
			}
			stmt := fmt.Sprintf("ALTER TABLE %s.%s DROP CONSTRAINT %s;", quoteIdent(sc), quoteIdent(ch.ParentName), quoteIdent(ch.ObjectName))
			curOps = append(curOps, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_dropfk_%s_%s", idx+1, ch.ParentName, ch.ObjectName),
				Description: fmt.Sprintf("DROP FK %s.%s.%s", sc, ch.ParentName, ch.ObjectName),
				SQL:         stmt,
				DisplaySQL:  stmt,
				Destructive: true,
			})

		case plan.ChangeModifyTable:
			// Used for table-level CHECK constraint additions/drops on existing PostgreSQL tables.
			pair, ok := ch.Payload.([2]*schema.Check)
			if !ok {
				return nil, fmt.Errorf("postgres: invalid payload for modify_table %q", ch.ObjectName)
			}
			if pair[0] != nil {
				if !req.Options.AllowDestructive {
					return nil, fmt.Errorf("%w: drop check %s.%s.%s", provider.ErrDestructiveBlocked, sc, ch.ParentName, pair[0].Name)
				}
				stmt := fmt.Sprintf("ALTER TABLE %s.%s DROP CONSTRAINT %s;", quoteIdent(sc), quoteIdent(ch.ParentName), quoteIdent(pair[0].Name))
				curOps = append(curOps, plan.Operation{
					ID:          fmt.Sprintf("op_%03d_dropchk_%s_%s", idx+1, ch.ParentName, pair[0].Name),
					Description: fmt.Sprintf("DROP CHECK %s.%s.%s", sc, ch.ParentName, pair[0].Name),
					SQL:         stmt,
					DisplaySQL:  stmt,
					Destructive: true,
				})
			}
			if pair[1] != nil {
				if pgMajor > 0 && pgMajor < 18 && pair[1].NotEnforce {
					return nil, fmt.Errorf("%w: CHECK %q NOT ENFORCED requires PostgreSQL 18+ (target is %d)", provider.ErrUnsupportedObject, pair[1].Name, pgMajor)
				}
				chkClause, err := formatCheckConstraint(pair[1])
				if err != nil {
					return nil, err
				}
				stmt := fmt.Sprintf("ALTER TABLE %s.%s ADD %s;", quoteIdent(sc), quoteIdent(ch.ParentName), chkClause)
				curOps = append(curOps, plan.Operation{
					ID:          fmt.Sprintf("op_%03d_addchk_%s_%s", idx+1, ch.ParentName, pair[1].Name),
					Description: fmt.Sprintf("ADD CHECK %s.%s.%s", sc, ch.ParentName, pair[1].Name),
					SQL:         stmt,
					DisplaySQL:  stmt,
				})
			}

		default:
			if ch.Kind == diff.ChangeAlterConstraintEnforced && pgMajor > 0 && pgMajor < 18 {
				return nil, fmt.Errorf("%w: ALTER CONSTRAINT %q ENFORCED/NOT ENFORCED requires PostgreSQL 18+ (target is %d)", provider.ErrUnsupportedObject, ch.ObjectName, pgMajor)
			}
			g6Ops, handled, err := renderG6Change(idx, sc, ch, req.Options)
			if err != nil {
				return nil, err
			}
			if !handled {
				return nil, fmt.Errorf("postgres renderer: unsupported change kind %q", ch.Kind)
			}
			if ch.Kind == diff.ChangeAlterEnumAddValue {
				// PG-08B: isolate ALTER TYPE ... ADD VALUE in TxModeNone so subsequent statements
				// in the same plan can safely reference the new enum value (avoids SQLSTATE 55P04).
				drainReadyFKs(idx)
				flushAtomic()
				sawNonTxGroup = true
				groupSeq++
				groups = append(groups, plan.PlanGroup{
					ID:     fmt.Sprintf("pg-enum-add-%d", groupSeq),
					TxMode: plan.TxModeNone,
					Warnings: []string{
						"PG-08B: ALTER TYPE ... ADD VALUE isolado fora de transação (-- atlas:txmode none) para permitir uso imediato do novo valor no mesmo plano sem SQLSTATE 55P04",
					},
					Operations: g6Ops,
				})
			} else {
				if ch.Kind == diff.ChangeAlterConstraintEnforced {
					if ce, ok := ch.Payload.(diff.ConstraintEnforceChange); ok {
						if ce.Enforced {
							curWarnings = append(curWarnings, fmt.Sprintf("PG-13B: ALTER CONSTRAINT %s.%s.%s ENFORCED valida todas as linhas existentes e adquire lock na tabela durante a validação", sc, ch.ParentName, ce.Name))
						} else {
							curWarnings = append(curWarnings, fmt.Sprintf("PG-13B: ALTER CONSTRAINT %s.%s.%s NOT ENFORCED desativa a verificação de integridade para novas linhas", sc, ch.ParentName, ce.Name))
						}
					}
				}
				curOps = append(curOps, g6Ops...)
			}
		}
	}

	// Drain deferred FKs only after all CREATE TABLE statements across the entire plan have been emitted.
	if len(deferredFKOps) > 0 {
		if sawNonTxGroup {
			curWarnings = append(curWarnings, "PG-13C: foreign keys diferidas executadas em grupo atômico separado após operações fora de transação (-- atlas:txmode none)")
		}
		for _, item := range deferredFKOps {
			curOps = append(curOps, item.op)
		}
	}
	flushAtomic()
	if len(groups) == 0 {
		groups = []plan.PlanGroup{{
			ID:     "pg-atomic-1",
			TxMode: plan.TxModeAtomicTx,
		}}
	}
	return groups, nil
}

func buildAlterColumnSQL(sc, tblName string, from, to *schema.Column) ([]string, error) {
	if strings.ContainsRune(to.Name, 0) {
		return nil, fmt.Errorf("%w: column identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	if to.Collation != "" || to.Identity != nil || to.Comment != "" {
		return nil, fmt.Errorf("%w: ALTER COLUMN %q with unsupported metadata", provider.ErrUnsupportedObject, to.Name)
	}
	fromNN, err := colNotNullConstraintName(from)
	if err != nil {
		return nil, err
	}
	toNN, err := colNotNullConstraintName(to)
	if err != nil {
		return nil, err
	}
	var actions []string
	var h hooks
	fromType, err := h.NormalizeType(from.Type)
	if err != nil {
		return nil, fmt.Errorf("column %q source type: %w", from.Name, err)
	}
	toType, err := h.NormalizeType(to.Type)
	if err != nil {
		return nil, fmt.Errorf("column %q target type: %w", to.Name, err)
	}
	droppedDefaultBeforeType := false
	if fromType != toType {
		if err := sqlcheck.ValidateTypeForDialect("postgres", to.Type); err != nil {
			return nil, fmt.Errorf("column %q: %w", to.Name, err)
		}
		// Drop old default BEFORE changing type when default is also changing, so PG doesn't
		// fail trying to cast the old default expression to the new type.
		if strings.TrimSpace(from.Default) != "" && strings.TrimSpace(from.Default) != strings.TrimSpace(to.Default) {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s DROP DEFAULT", quoteIdent(to.Name)))
			droppedDefaultBeforeType = true
		}
		actions = append(actions, fmt.Sprintf("ALTER COLUMN %s TYPE %s", quoteIdent(to.Name), strings.TrimSpace(to.Type)))
	}
	// PG-12A: GENERATED column expression changes
	switch {
	case from.Generated == nil && to.Generated != nil:
		return nil, fmt.Errorf("%w: ALTER COLUMN %q cannot convert normal column to GENERATED in-place", provider.ErrUnsupportedObject, to.Name)
	case from.Generated != nil && to.Generated == nil:
		if !strings.EqualFold(strings.TrimSpace(from.Generated.Type), "STORED") {
			return nil, fmt.Errorf("%w: ALTER COLUMN %q DROP EXPRESSION is only supported for STORED generated columns in PostgreSQL", provider.ErrUnsupportedObject, to.Name)
		}
		actions = append(actions, fmt.Sprintf("ALTER COLUMN %s DROP EXPRESSION", quoteIdent(to.Name)))
	case from.Generated != nil && to.Generated != nil:
		ft := strings.ToUpper(strings.TrimSpace(from.Generated.Type))
		if ft == "" {
			ft = "VIRTUAL"
		}
		tt := strings.ToUpper(strings.TrimSpace(to.Generated.Type))
		if tt == "" {
			tt = "VIRTUAL"
		}
		if ft != tt {
			return nil, fmt.Errorf("%w: ALTER COLUMN %q cannot change GENERATED storage type %s -> %s in-place", provider.ErrUnsupportedObject, to.Name, ft, tt)
		}
		if strings.TrimSpace(from.Generated.Expr) != strings.TrimSpace(to.Generated.Expr) {
			expr := strings.TrimSpace(to.Generated.Expr)
			if err := validateNoNul("generated expr", expr); err != nil {
				return nil, err
			}
			if err := sqlcheck.ValidateExpr("GENERATED", expr); err != nil {
				return nil, fmt.Errorf("column %q generated expr: %w", to.Name, err)
			}
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s SET EXPRESSION AS (%s)", quoteIdent(to.Name), expr))
		}
	}
	// PG-12B: NOT NULL and custom-named NOT NULL constraint transitions
	if from.Null != to.Null || fromNN != toNN {
		if !from.Null && (to.Null || fromNN != toNN) {
			if fromNN != "" {
				actions = append(actions, fmt.Sprintf("DROP CONSTRAINT %s", quoteIdent(fromNN)))
			} else {
				actions = append(actions, fmt.Sprintf("ALTER COLUMN %s DROP NOT NULL", quoteIdent(to.Name)))
			}
		}
		if !to.Null && (from.Null || fromNN != toNN) {
			if toNN != "" {
				actions = append(actions, fmt.Sprintf("ADD CONSTRAINT %s NOT NULL %s", quoteIdent(toNN), quoteIdent(to.Name)))
			} else {
				actions = append(actions, fmt.Sprintf("ALTER COLUMN %s SET NOT NULL", quoteIdent(to.Name)))
			}
		}
	}
	if strings.TrimSpace(from.Default) != strings.TrimSpace(to.Default) {
		if strings.TrimSpace(to.Default) == "" {
			if !droppedDefaultBeforeType {
				actions = append(actions, fmt.Sprintf("ALTER COLUMN %s DROP DEFAULT", quoteIdent(to.Name)))
			}
		} else {
			rendDef, err := sqlcheck.ValidateDefault("postgres", to.Default)
			if err != nil {
				return nil, fmt.Errorf("column %q: %w", to.Name, err)
			}
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s SET DEFAULT %s", quoteIdent(to.Name), rendDef))
		}
	}
	if len(actions) == 0 {
		return nil, nil
	}
	stmt := fmt.Sprintf("ALTER TABLE %s.%s %s;", quoteIdent(sc), quoteIdent(tblName), strings.Join(actions, ", "))
	return []string{stmt}, nil
}

func formatFKConstraint(defaultSchema string, fk *schema.ForeignKey) (string, error) {
	if fk == nil || len(fk.Columns) == 0 || fk.RefTable == "" || len(fk.RefColumns) == 0 {
		return "", fmt.Errorf("postgres: foreign key incompleta %+v", fk)
	}
	if strings.ContainsRune(fk.Name, 0) || strings.ContainsRune(fk.RefTable, 0) || strings.ContainsRune(fk.RefSchema, 0) {
		return "", fmt.Errorf("%w: FK identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	qCols := make([]string, len(fk.Columns))
	for i, c := range fk.Columns {
		if strings.ContainsRune(c, 0) {
			return "", fmt.Errorf("%w: FK column contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
		}
		qCols[i] = quoteIdent(c)
	}
	qRefCols := make([]string, len(fk.RefColumns))
	for i, c := range fk.RefColumns {
		if strings.ContainsRune(c, 0) {
			return "", fmt.Errorf("%w: FK ref column contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
		}
		qRefCols[i] = quoteIdent(c)
	}
	refSc := fk.RefSchema
	if refSc == "" {
		refSc = defaultSchema
	}
	var b strings.Builder
	if fk.Name != "" {
		fmt.Fprintf(&b, "CONSTRAINT %s ", quoteIdent(fk.Name))
	}
	fmt.Fprintf(&b, "FOREIGN KEY (%s) REFERENCES %s.%s (%s)",
		strings.Join(qCols, ", "), quoteIdent(refSc), quoteIdent(fk.RefTable), strings.Join(qRefCols, ", "))
	if act := normalizePGAction(fk.OnDelete); act != "" && act != "NO ACTION" {
		fmt.Fprintf(&b, " ON DELETE %s", act)
	}
	if act := normalizePGAction(fk.OnUpdate); act != "" && act != "NO ACTION" {
		fmt.Fprintf(&b, " ON UPDATE %s", act)
	}
	if fk.NotEnforce {
		b.WriteString(" NOT ENFORCED")
	}
	return b.String(), nil
}

func normalizePGAction(act string) string {
	switch strings.ToUpper(strings.TrimSpace(act)) {
	case "", "NO ACTION", "A":
		return "NO ACTION"
	case "RESTRICT", "R":
		return "RESTRICT"
	case "CASCADE", "C":
		return "CASCADE"
	case "SET NULL", "N":
		return "SET NULL"
	case "SET DEFAULT", "D":
		return "SET DEFAULT"
	default:
		return ""
	}
}

func formatCheckConstraint(chk *schema.Check) (string, error) {
	if chk == nil || strings.TrimSpace(chk.Expr) == "" {
		return "", fmt.Errorf("postgres: CHECK constraint com expressão vazia")
	}
	if strings.ContainsRune(chk.Name, 0) || strings.ContainsRune(chk.Expr, 0) {
		return "", fmt.Errorf("%w: CHECK contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	expr := strings.TrimSpace(chk.Expr)
	if err := sqlcheck.ValidateExpr("GENERATED", expr); err != nil {
		return "", fmt.Errorf("check %q: %w", chk.Name, err)
	}
	suf := ""
	if chk.NotEnforce {
		suf = " NOT ENFORCED"
	}
	if chk.Name != "" {
		return fmt.Sprintf("CONSTRAINT %s CHECK (%s)%s", quoteIdent(chk.Name), expr, suf), nil
	}
	return fmt.Sprintf("CHECK (%s)%s", expr, suf), nil
}

func buildCreateIndexSQL(sc, tblName string, ix *schema.Index, concurrent bool) (string, error) {
	if ix == nil || strings.TrimSpace(ix.Name) == "" {
		return "", fmt.Errorf("postgres: índice sem nome")
	}
	if strings.ContainsRune(ix.Name, 0) || strings.ContainsRune(tblName, 0) || strings.ContainsRune(sc, 0) {
		return "", fmt.Errorf("%w: index identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	if len(ix.Parts) == 0 {
		return "", fmt.Errorf("postgres: índice %q sem colunas ou expressões", ix.Name)
	}
	parts := make([]string, 0, len(ix.Parts))
	for _, p := range ix.Parts {
		var seg string
		if p.Expr != "" {
			safeExpr := strings.TrimSpace(p.Expr)
			if err := sqlcheck.ValidateExpr("INDEX_PART", safeExpr); err != nil {
				return "", fmt.Errorf("index %q expr: %w", ix.Name, err)
			}
			seg = "(" + safeExpr + ")"
		} else {
			if strings.ContainsRune(p.Column, 0) {
				return "", fmt.Errorf("%w: index column contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
			}
			seg = quoteIdent(p.Column)
		}
		if p.Desc {
			if m := strings.ToLower(strings.TrimSpace(ix.Type)); m != "" && m != "btree" {
				return "", fmt.Errorf("%w: DESC ordering is only supported on btree indexes (got %q on %q)", provider.ErrUnsupportedObject, ix.Type, ix.Name)
			}
			seg += " DESC"
		}
		parts = append(parts, seg)
	}
	var b strings.Builder
	b.WriteString("CREATE ")
	if ix.Unique {
		b.WriteString("UNIQUE ")
	}
	b.WriteString("INDEX ")
	if concurrent {
		b.WriteString("CONCURRENTLY ")
	}
	fmt.Fprintf(&b, "%s ON %s.%s", quoteIdent(ix.Name), quoteIdent(sc), quoteIdent(tblName))
	if m := strings.ToLower(strings.TrimSpace(ix.Type)); m != "" && m != "btree" {
		switch m {
		case "hash", "gist", "spgist", "gin", "brin":
			fmt.Fprintf(&b, " USING %s", m)
		default:
			return "", fmt.Errorf("%w: método de índice PostgreSQL não suportado %q", sqlcheck.ErrUnsafeSQLFragment, ix.Type)
		}
	}
	fmt.Fprintf(&b, " (%s)", strings.Join(parts, ", "))
	if strings.TrimSpace(ix.Where) != "" {
		safeWhere := strings.TrimSpace(ix.Where)
		if err := sqlcheck.ValidateExpr("WHERE", safeWhere); err != nil {
			return "", fmt.Errorf("index %q WHERE: %w", ix.Name, err)
		}
		fmt.Fprintf(&b, " WHERE (%s)", safeWhere)
	}
	b.WriteByte(';')
	return b.String(), nil
}

func buildDropIndexSQL(sc, name string, concurrent bool) (string, error) {
	if strings.ContainsRune(sc, 0) || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("%w: drop index identifier contains NUL byte", sqlcheck.ErrUnsafeSQLFragment)
	}
	if concurrent {
		return fmt.Sprintf("DROP INDEX CONCURRENTLY %s.%s;", quoteIdent(sc), quoteIdent(name)), nil
	}
	return fmt.Sprintf("DROP INDEX %s.%s;", quoteIdent(sc), quoteIdent(name)), nil
}
