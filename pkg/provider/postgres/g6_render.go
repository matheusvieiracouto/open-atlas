package postgres

import (
	"fmt"
	"strings"

	"stratum/pkg/diff"
	"stratum/pkg/plan"
	"stratum/pkg/provider"
	"stratum/pkg/schema"
	"stratum/pkg/sqlcheck"
)

func quotePGString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func validateNoNul(label string, vals ...string) error {
	for _, v := range vals {
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("%w: %s contains NUL byte", sqlcheck.ErrUnsafeSQLFragment, label)
		}
	}
	return nil
}

func validatePGFuncArgs(kind, args string) error {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return nil
	}
	if err := validateNoNul("function args", trimmed); err != nil {
		return err
	}
	toks, err := sqlcheck.Tokenize("postgres", trimmed)
	if err != nil {
		return fmt.Errorf("%w: invalid function args: %v", sqlcheck.ErrUnsafeSQLFragment, err)
	}
	depth := 0
	for _, tok := range toks {
		if tok.Kind == sqlcheck.TokPunct && tok.Val == ";" {
			return fmt.Errorf("%w: semicolon in function args", sqlcheck.ErrUnsafeSQLFragment)
		}
		switch tok.Val {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return fmt.Errorf("%w: unbalanced parenthesis in function args", sqlcheck.ErrUnsafeSQLFragment)
			}
		}
	}
	if depth != 0 {
		return fmt.Errorf("%w: unclosed parenthesis in function args", sqlcheck.ErrUnsafeSQLFragment)
	}
	if err := sqlcheck.CheckSingleStatement("postgres", "DROP "+kind+" _s._f("+trimmed+")"); err != nil {
		return fmt.Errorf("function args: %w", err)
	}
	return nil
}

func validatePGCreateRoutine(kind, def string) error {
	if err := sqlcheck.CheckSingleStatement("postgres", def); err != nil {
		return err
	}
	toks, err := sqlcheck.Tokenize("postgres", def)
	if err != nil {
		return fmt.Errorf("%w: %v", sqlcheck.ErrUnsafeSQLFragment, err)
	}
	var words []string
	for _, tok := range toks {
		if tok.Kind == sqlcheck.TokWord {
			words = append(words, strings.ToUpper(tok.Val))
			if len(words) == 4 {
				break
			}
		}
	}
	want := strings.ToUpper(kind)
	valid := (len(words) >= 2 && words[0] == "CREATE" && words[1] == want) ||
		(len(words) >= 4 && words[0] == "CREATE" && words[1] == "OR" && words[2] == "REPLACE" && words[3] == want)
	if !valid {
		return fmt.Errorf("%w: definition must start with CREATE [OR REPLACE] %s", sqlcheck.ErrUnsafeSQLFragment, want)
	}
	return nil
}

func validatePGCreateTrigger(def string) error {
	if err := sqlcheck.CheckSingleStatement("postgres", def); err != nil {
		return err
	}
	toks, err := sqlcheck.Tokenize("postgres", def)
	if err != nil {
		return fmt.Errorf("%w: %v", sqlcheck.ErrUnsafeSQLFragment, err)
	}
	var words []string
	for _, tok := range toks {
		if tok.Kind == sqlcheck.TokWord {
			words = append(words, strings.ToUpper(tok.Val))
			if len(words) == 5 {
				break
			}
		}
	}
	valid := (len(words) >= 2 && words[0] == "CREATE" && words[1] == "TRIGGER") ||
		(len(words) >= 4 && words[0] == "CREATE" && words[1] == "OR" && words[2] == "REPLACE" && words[3] == "TRIGGER")
	if !valid {
		return fmt.Errorf("%w: trigger definition must start with CREATE [OR REPLACE] TRIGGER", sqlcheck.ErrUnsafeSQLFragment)
	}
	return nil
}

func formatPartitionClause(part *schema.PartitionSpec) (string, error) {
	if part == nil {
		return "", nil
	}
	strat := strings.ToUpper(strings.TrimSpace(part.Strategy))
	switch strat {
	case "RANGE", "LIST", "HASH":
	default:
		return "", fmt.Errorf("%w: unsupported partition strategy %q (allowed: RANGE, LIST, HASH)", sqlcheck.ErrUnsafeSQLFragment, part.Strategy)
	}
	if len(part.Parts) == 0 {
		return "", fmt.Errorf("postgres: PARTITION BY %s requires at least one key expression or column", strat)
	}
	rendered := make([]string, 0, len(part.Parts))
	for _, raw := range part.Parts {
		p := strings.TrimSpace(raw)
		if p == "" {
			return "", fmt.Errorf("postgres: empty partition key part")
		}
		if err := validateNoNul("partition key", p); err != nil {
			return "", err
		}
		if err := sqlcheck.ValidateExpr("PARTITION_KEY", p); err != nil {
			return "", fmt.Errorf("partition key %q: %w", p, err)
		}
		rendered = append(rendered, p)
	}
	return fmt.Sprintf(" PARTITION BY %s (%s)", strat, strings.Join(rendered, ", ")), nil
}

// renderG6Change renders SQL operations for PostgreSQL Gate G6 schema objects.
// Returns (ops, handled, err).
func renderG6Change(idx int, sc string, ch plan.Change, opts plan.PlanOptions) ([]plan.Operation, bool, error) {
	switch ch.Kind {
	case diff.ChangeAddEnum:
		e, ok := ch.Payload.(*schema.EnumType)
		if !ok || e == nil || strings.TrimSpace(e.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_enum %q", ch.ObjectName)
		}
		if err := validateNoNul("enum", sc, e.Name); err != nil {
			return nil, true, err
		}
		vals := make([]string, len(e.Values))
		for i, v := range e.Values {
			if err := validateNoNul("enum value", v); err != nil {
				return nil, true, err
			}
			vals[i] = quotePGString(v)
		}
		stmt := fmt.Sprintf("CREATE TYPE %s.%s AS ENUM (%s);", quoteIdent(sc), quoteIdent(e.Name), strings.Join(vals, ", "))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addenum_%s", idx+1, e.Name),
			Description: fmt.Sprintf("CREATE TYPE %s.%s AS ENUM", sc, e.Name),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP TYPE IF EXISTS %s.%s;", quoteIdent(sc), quoteIdent(e.Name)),
		}}, true, nil

	case diff.ChangeAlterEnumAddValue:
		ev, ok := ch.Payload.(diff.EnumAddValues)
		if !ok || ev.Enum == nil || len(ev.Adds) == 0 {
			return nil, true, fmt.Errorf("postgres: invalid payload for alter_enum_add_value %q", ch.ObjectName)
		}
		if err := validateNoNul("enum", sc, ev.Enum.Name); err != nil {
			return nil, true, err
		}
		ops := make([]plan.Operation, 0, len(ev.Adds))
		for aIdx, add := range ev.Adds {
			if err := validateNoNul("enum add value", add.Value, add.Before); err != nil {
				return nil, true, err
			}
			var stmt string
			if add.Before != "" {
				stmt = fmt.Sprintf("ALTER TYPE %s.%s ADD VALUE IF NOT EXISTS %s BEFORE %s;",
					quoteIdent(sc), quoteIdent(ev.Enum.Name), quotePGString(add.Value), quotePGString(add.Before))
			} else {
				stmt = fmt.Sprintf("ALTER TYPE %s.%s ADD VALUE IF NOT EXISTS %s;",
					quoteIdent(sc), quoteIdent(ev.Enum.Name), quotePGString(add.Value))
			}
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_alterenum_%d_%s", idx+1, aIdx+1, ev.Enum.Name),
				Description: fmt.Sprintf("ALTER TYPE %s.%s ADD VALUE %s", sc, ev.Enum.Name, quotePGString(add.Value)),
				SQL:         stmt,
				DisplaySQL:  stmt,
			})
		}
		return ops, true, nil

	case diff.ChangeDropEnum:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop enum %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
		}
		if err := validateNoNul("drop enum", sc, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("DROP TYPE %s.%s;", quoteIdent(sc), quoteIdent(ch.ObjectName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_dropenum_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("DROP TYPE %s.%s", sc, ch.ObjectName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case plan.ChangeAddView:
		v, ok := ch.Payload.(*schema.View)
		if !ok || v == nil || strings.TrimSpace(v.Name) == "" || strings.TrimSpace(v.Definition) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_view %q", ch.ObjectName)
		}
		if err := validateNoNul("view", sc, v.Name, v.Definition); err != nil {
			return nil, true, err
		}
		def := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v.Definition), ";"))
		if err := sqlcheck.CheckSingleStatement("postgres", "CREATE VIEW _v AS "+def); err != nil {
			return nil, true, fmt.Errorf("view %q: %w", v.Name, err)
		}
		stmt := fmt.Sprintf("CREATE VIEW %s.%s AS %s;", quoteIdent(sc), quoteIdent(v.Name), def)
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addview_%s", idx+1, v.Name),
			Description: fmt.Sprintf("CREATE VIEW %s.%s", sc, v.Name),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP VIEW IF EXISTS %s.%s;", quoteIdent(sc), quoteIdent(v.Name)),
		}}, true, nil

	case plan.ChangeDropView:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop view %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
		}
		if err := validateNoNul("drop view", sc, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("DROP VIEW %s.%s;", quoteIdent(sc), quoteIdent(ch.ObjectName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_dropview_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("DROP VIEW %s.%s", sc, ch.ObjectName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeAddMaterializedView:
		mv, ok := ch.Payload.(*schema.MaterializedView)
		if !ok || mv == nil || strings.TrimSpace(mv.Name) == "" || strings.TrimSpace(mv.Definition) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_materialized_view %q", ch.ObjectName)
		}
		if err := validateNoNul("materialized view", sc, mv.Name, mv.Definition); err != nil {
			return nil, true, err
		}
		def := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(mv.Definition), ";"))
		if err := sqlcheck.CheckSingleStatement("postgres", "CREATE MATERIALIZED VIEW _mv AS "+def); err != nil {
			return nil, true, fmt.Errorf("materialized view %q: %w", mv.Name, err)
		}
		stmt := fmt.Sprintf("CREATE MATERIALIZED VIEW %s.%s AS %s;", quoteIdent(sc), quoteIdent(mv.Name), def)
		ops := []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addmatview_%s", idx+1, mv.Name),
			Description: fmt.Sprintf("CREATE MATERIALIZED VIEW %s.%s", sc, mv.Name),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP MATERIALIZED VIEW IF EXISTS %s.%s;", quoteIdent(sc), quoteIdent(mv.Name)),
		}}
		for iIdx, ix := range mv.Indexes {
			ixSQL, err := buildCreateIndexSQL(sc, mv.Name, ix, false)
			if err != nil {
				return nil, true, err
			}
			ops = append(ops, plan.Operation{
				ID:          fmt.Sprintf("op_%03d_mvidx_%d_%s", idx+1, iIdx+1, ix.Name),
				Description: fmt.Sprintf("CREATE INDEX %s.%s", sc, ix.Name),
				SQL:         ixSQL,
				DisplaySQL:  ixSQL,
				ReverseSQL:  fmt.Sprintf("DROP INDEX IF EXISTS %s.%s;", quoteIdent(sc), quoteIdent(ix.Name)),
			})
		}
		return ops, true, nil

	case diff.ChangeDropMaterializedView:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop materialized view %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
		}
		if err := validateNoNul("drop materialized view", sc, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("DROP MATERIALIZED VIEW %s.%s;", quoteIdent(sc), quoteIdent(ch.ObjectName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_dropmatview_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("DROP MATERIALIZED VIEW %s.%s", sc, ch.ObjectName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeAddFunction:
		fn, ok := ch.Payload.(*schema.Function)
		if !ok || fn == nil || strings.TrimSpace(fn.Name) == "" || strings.TrimSpace(fn.Definition) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_function %q", ch.ObjectName)
		}
		if err := validateNoNul("function", sc, fn.Name, fn.Args, fn.Definition); err != nil {
			return nil, true, err
		}
		if err := validatePGFuncArgs("FUNCTION", fn.Args); err != nil {
			return nil, true, fmt.Errorf("function %q: %w", fn.Name, err)
		}
		def := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(fn.Definition), ";"))
		if err := validatePGCreateRoutine("FUNCTION", def); err != nil {
			return nil, true, fmt.Errorf("function %q: %w", fn.Name, err)
		}
		stmt := def + ";"
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addfn_%s", idx+1, fn.Name),
			Description: fmt.Sprintf("CREATE FUNCTION %s.%s(%s)", sc, fn.Name, fn.Args),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP FUNCTION IF EXISTS %s.%s(%s);", quoteIdent(sc), quoteIdent(fn.Name), strings.TrimSpace(fn.Args)),
		}}, true, nil

	case diff.ChangeDropFunction:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop function %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
		}
		fn, ok := ch.Payload.(*schema.Function)
		if !ok || fn == nil {
			return nil, true, fmt.Errorf("postgres: invalid payload for drop_function %q", ch.ObjectName)
		}
		if err := validateNoNul("drop function", sc, fn.Name, fn.Args); err != nil {
			return nil, true, err
		}
		if err := validatePGFuncArgs("FUNCTION", fn.Args); err != nil {
			return nil, true, fmt.Errorf("drop function %q: %w", fn.Name, err)
		}
		stmt := fmt.Sprintf("DROP FUNCTION %s.%s(%s);", quoteIdent(sc), quoteIdent(fn.Name), strings.TrimSpace(fn.Args))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_dropfn_%s", idx+1, fn.Name),
			Description: fmt.Sprintf("DROP FUNCTION %s.%s(%s)", sc, fn.Name, fn.Args),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeAddProcedure:
		pr, ok := ch.Payload.(*schema.Procedure)
		if !ok || pr == nil || strings.TrimSpace(pr.Name) == "" || strings.TrimSpace(pr.Definition) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_procedure %q", ch.ObjectName)
		}
		if err := validateNoNul("procedure", sc, pr.Name, pr.Args, pr.Definition); err != nil {
			return nil, true, err
		}
		if err := validatePGFuncArgs("PROCEDURE", pr.Args); err != nil {
			return nil, true, fmt.Errorf("procedure %q: %w", pr.Name, err)
		}
		def := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(pr.Definition), ";"))
		if err := validatePGCreateRoutine("PROCEDURE", def); err != nil {
			return nil, true, fmt.Errorf("procedure %q: %w", pr.Name, err)
		}
		stmt := def + ";"
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addproc_%s", idx+1, pr.Name),
			Description: fmt.Sprintf("CREATE PROCEDURE %s.%s(%s)", sc, pr.Name, pr.Args),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP PROCEDURE IF EXISTS %s.%s(%s);", quoteIdent(sc), quoteIdent(pr.Name), strings.TrimSpace(pr.Args)),
		}}, true, nil

	case diff.ChangeDropProcedure:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop procedure %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
		}
		pr, ok := ch.Payload.(*schema.Procedure)
		if !ok || pr == nil {
			return nil, true, fmt.Errorf("postgres: invalid payload for drop_procedure %q", ch.ObjectName)
		}
		if err := validateNoNul("drop procedure", sc, pr.Name, pr.Args); err != nil {
			return nil, true, err
		}
		if err := validatePGFuncArgs("PROCEDURE", pr.Args); err != nil {
			return nil, true, fmt.Errorf("drop procedure %q: %w", pr.Name, err)
		}
		stmt := fmt.Sprintf("DROP PROCEDURE %s.%s(%s);", quoteIdent(sc), quoteIdent(pr.Name), strings.TrimSpace(pr.Args))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_dropproc_%s", idx+1, pr.Name),
			Description: fmt.Sprintf("DROP PROCEDURE %s.%s(%s)", sc, pr.Name, pr.Args),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case plan.ChangeAddTrigger:
		tr, ok := ch.Payload.(*schema.Trigger)
		if !ok || tr == nil || strings.TrimSpace(tr.Name) == "" || strings.TrimSpace(tr.Definition) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_trigger %q", ch.ObjectName)
		}
		tblName := tr.Table
		if tblName == "" {
			tblName = ch.ParentName
		}
		if err := validateNoNul("trigger", sc, tblName, tr.Name, tr.Definition); err != nil {
			return nil, true, err
		}
		def := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(tr.Definition), ";"))
		if err := validatePGCreateTrigger(def); err != nil {
			return nil, true, fmt.Errorf("trigger %q: %w", tr.Name, err)
		}
		stmt := def + ";"
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addtrig_%s", idx+1, tr.Name),
			Description: fmt.Sprintf("CREATE TRIGGER %s ON %s.%s", tr.Name, sc, tblName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s.%s;", quoteIdent(tr.Name), quoteIdent(sc), quoteIdent(tblName)),
		}}, true, nil

	case plan.ChangeDropTrigger:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop trigger %s on %s.%s", provider.ErrDestructiveBlocked, ch.ObjectName, sc, ch.ParentName)
		}
		tblName := ch.ParentName
		if tr, ok := ch.Payload.(*schema.Trigger); ok && tr != nil && tr.Table != "" {
			tblName = tr.Table
		}
		if err := validateNoNul("drop trigger", sc, tblName, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("DROP TRIGGER %s ON %s.%s;", quoteIdent(ch.ObjectName), quoteIdent(sc), quoteIdent(tblName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_droptrig_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("DROP TRIGGER %s ON %s.%s", ch.ObjectName, sc, tblName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeAddSequence:
		seq, ok := ch.Payload.(*schema.Sequence)
		if !ok || seq == nil || strings.TrimSpace(seq.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_sequence %q", ch.ObjectName)
		}
		if err := validateNoNul("sequence", sc, seq.Name); err != nil {
			return nil, true, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "CREATE SEQUENCE %s.%s", quoteIdent(sc), quoteIdent(seq.Name))
		if seq.Increment != 0 {
			fmt.Fprintf(&b, " INCREMENT BY %d", seq.Increment)
		}
		if seq.MinValue != nil {
			fmt.Fprintf(&b, " MINVALUE %d", *seq.MinValue)
		}
		if seq.MaxValue != nil {
			fmt.Fprintf(&b, " MAXVALUE %d", *seq.MaxValue)
		}
		if seq.Start != 0 {
			fmt.Fprintf(&b, " START WITH %d", seq.Start)
		}
		if seq.Cache > 0 {
			fmt.Fprintf(&b, " CACHE %d", seq.Cache)
		}
		if seq.Cycle {
			b.WriteString(" CYCLE")
		} else {
			b.WriteString(" NO CYCLE")
		}
		b.WriteByte(';')
		stmt := b.String()
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addseq_%s", idx+1, seq.Name),
			Description: fmt.Sprintf("CREATE SEQUENCE %s.%s", sc, seq.Name),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP SEQUENCE IF EXISTS %s.%s;", quoteIdent(sc), quoteIdent(seq.Name)),
		}}, true, nil

	case diff.ChangeAlterSequence:
		seq, ok := ch.Payload.(*schema.Sequence)
		if !ok || seq == nil || strings.TrimSpace(seq.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for alter_sequence %q", ch.ObjectName)
		}
		if err := validateNoNul("alter sequence", sc, seq.Name); err != nil {
			return nil, true, err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "ALTER SEQUENCE %s.%s", quoteIdent(sc), quoteIdent(seq.Name))
		if seq.Increment != 0 {
			fmt.Fprintf(&b, " INCREMENT BY %d", seq.Increment)
		}
		if seq.MinValue != nil {
			fmt.Fprintf(&b, " MINVALUE %d", *seq.MinValue)
		} else {
			b.WriteString(" NO MINVALUE")
		}
		if seq.MaxValue != nil {
			fmt.Fprintf(&b, " MAXVALUE %d", *seq.MaxValue)
		} else {
			b.WriteString(" NO MAXVALUE")
		}
		if seq.Start != 0 {
			fmt.Fprintf(&b, " START WITH %d", seq.Start)
		}
		if seq.Cache > 0 {
			fmt.Fprintf(&b, " CACHE %d", seq.Cache)
		}
		if seq.Cycle {
			b.WriteString(" CYCLE")
		} else {
			b.WriteString(" NO CYCLE")
		}
		b.WriteByte(';')
		stmt := b.String()
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_alterseq_%s", idx+1, seq.Name),
			Description: fmt.Sprintf("ALTER SEQUENCE %s.%s", sc, seq.Name),
			SQL:         stmt,
			DisplaySQL:  stmt,
		}}, true, nil

	case diff.ChangeDropSequence:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop sequence %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
		}
		if err := validateNoNul("drop sequence", sc, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("DROP SEQUENCE %s.%s;", quoteIdent(sc), quoteIdent(ch.ObjectName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_dropseq_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("DROP SEQUENCE %s.%s", sc, ch.ObjectName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeAddExtension:
		ext, ok := ch.Payload.(*schema.DBExtension)
		if !ok || ext == nil || strings.TrimSpace(ext.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_extension %q", ch.ObjectName)
		}
		if err := validateNoNul("extension", sc, ext.Name, ext.Version); err != nil {
			return nil, true, err
		}
		var stmt string
		if strings.TrimSpace(ext.Version) != "" {
			stmt = fmt.Sprintf("CREATE EXTENSION %s WITH SCHEMA %s VERSION %s;",
				quoteIdent(ext.Name), quoteIdent(sc), quotePGString(strings.TrimSpace(ext.Version)))
		} else {
			stmt = fmt.Sprintf("CREATE EXTENSION %s WITH SCHEMA %s;",
				quoteIdent(ext.Name), quoteIdent(sc))
		}
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addext_%s", idx+1, ext.Name),
			Description: fmt.Sprintf("CREATE EXTENSION %s WITH SCHEMA %s", ext.Name, sc),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP EXTENSION IF EXISTS %s;", quoteIdent(ext.Name)),
		}}, true, nil

	case diff.ChangeAlterExtension:
		ext, ok := ch.Payload.(*schema.DBExtension)
		if !ok || ext == nil || strings.TrimSpace(ext.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for alter_extension %q", ch.ObjectName)
		}
		if err := validateNoNul("alter extension", sc, ext.Name, ext.Version); err != nil {
			return nil, true, err
		}
		var stmt string
		if strings.TrimSpace(ext.Version) != "" {
			stmt = fmt.Sprintf("ALTER EXTENSION %s UPDATE TO %s;", quoteIdent(ext.Name), quotePGString(strings.TrimSpace(ext.Version)))
		} else {
			stmt = fmt.Sprintf("ALTER EXTENSION %s UPDATE;", quoteIdent(ext.Name))
		}
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_alterext_%s", idx+1, ext.Name),
			Description: fmt.Sprintf("ALTER EXTENSION %s UPDATE", ext.Name),
			SQL:         stmt,
			DisplaySQL:  stmt,
		}}, true, nil

	case diff.ChangeDropExtension:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop extension %s", provider.ErrDestructiveBlocked, ch.ObjectName)
		}
		if err := validateNoNul("drop extension", sc, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("DROP EXTENSION %s;", quoteIdent(ch.ObjectName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_dropext_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("DROP EXTENSION %s", ch.ObjectName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeEnableRLS:
		if err := validateNoNul("enable rls", sc, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("ALTER TABLE %s.%s ENABLE ROW LEVEL SECURITY;", quoteIdent(sc), quoteIdent(ch.ObjectName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_enablerls_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("ENABLE ROW LEVEL SECURITY ON %s.%s", sc, ch.ObjectName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("ALTER TABLE %s.%s DISABLE ROW LEVEL SECURITY;", quoteIdent(sc), quoteIdent(ch.ObjectName)),
		}}, true, nil

	case diff.ChangeDisableRLS:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: disable row level security on %s.%s", provider.ErrDestructiveBlocked, sc, ch.ObjectName)
		}
		if err := validateNoNul("disable rls", sc, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("ALTER TABLE %s.%s DISABLE ROW LEVEL SECURITY;", quoteIdent(sc), quoteIdent(ch.ObjectName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_disablerls_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("DISABLE ROW LEVEL SECURITY ON %s.%s", sc, ch.ObjectName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeAddRLSPolicy:
		pol, ok := ch.Payload.(*schema.RLSPolicy)
		if !ok || pol == nil || strings.TrimSpace(pol.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_rls_policy %q", ch.ObjectName)
		}
		stmt, err := buildCreateRLSPolicySQL(sc, ch.ParentName, pol)
		if err != nil {
			return nil, true, err
		}
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_addpol_%s_%s", idx+1, ch.ParentName, pol.Name),
			Description: fmt.Sprintf("CREATE POLICY %s ON %s.%s", pol.Name, sc, ch.ParentName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  fmt.Sprintf("DROP POLICY IF EXISTS %s ON %s.%s;", quoteIdent(pol.Name), quoteIdent(sc), quoteIdent(ch.ParentName)),
		}}, true, nil

	case diff.ChangeDropRLSPolicy:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop rls policy %s on %s.%s", provider.ErrDestructiveBlocked, ch.ObjectName, sc, ch.ParentName)
		}
		if err := validateNoNul("drop rls policy", sc, ch.ParentName, ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("DROP POLICY %s ON %s.%s;", quoteIdent(ch.ObjectName), quoteIdent(sc), quoteIdent(ch.ParentName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_droppol_%s_%s", idx+1, ch.ParentName, ch.ObjectName),
			Description: fmt.Sprintf("DROP POLICY %s ON %s.%s", ch.ObjectName, sc, ch.ParentName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeAddRole:
		r, ok := ch.Payload.(*schema.Role)
		if !ok || r == nil || strings.TrimSpace(r.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for add_role %q", ch.ObjectName)
		}
		op, err := BuildCreateRoleWithSCRAM(r, "")
		if err != nil {
			return nil, true, err
		}
		op.ID = fmt.Sprintf("op_%03d_addrole_%s", idx+1, r.Name)
		return []plan.Operation{op}, true, nil

	case diff.ChangeAlterRole:
		r, ok := ch.Payload.(*schema.Role)
		if !ok || r == nil || strings.TrimSpace(r.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for alter_role %q", ch.ObjectName)
		}
		if err := validateNoNul("alter role", r.Name); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("ALTER ROLE %s WITH %s;", quoteIdent(r.Name), formatRoleAttributes(r))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_alterrole_%s", idx+1, r.Name),
			Description: fmt.Sprintf("ALTER ROLE %s", r.Name),
			SQL:         stmt,
			DisplaySQL:  stmt,
		}}, true, nil

	case diff.ChangeDropRole:
		if !opts.AllowDestructive {
			return nil, true, fmt.Errorf("%w: drop role %s", provider.ErrDestructiveBlocked, ch.ObjectName)
		}
		if err := validateNoNul("drop role", ch.ObjectName); err != nil {
			return nil, true, err
		}
		stmt := fmt.Sprintf("DROP ROLE %s;", quoteIdent(ch.ObjectName))
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_droprole_%s", idx+1, ch.ObjectName),
			Description: fmt.Sprintf("DROP ROLE %s", ch.ObjectName),
			SQL:         stmt,
			DisplaySQL:  stmt,
			Destructive: true,
		}}, true, nil

	case diff.ChangeAlterConstraintEnforced:
		ce, ok := ch.Payload.(diff.ConstraintEnforceChange)
		if !ok || strings.TrimSpace(ce.Name) == "" {
			return nil, true, fmt.Errorf("postgres: invalid payload for alter_constraint_enforced %q", ch.ObjectName)
		}
		if err := validateNoNul("alter constraint enforced", sc, ch.ParentName, ce.Name); err != nil {
			return nil, true, err
		}
		mode := "NOT ENFORCED"
		revMode := "ENFORCED"
		if ce.Enforced {
			mode = "ENFORCED"
			revMode = "NOT ENFORCED"
		}
		stmt := fmt.Sprintf("ALTER TABLE %s.%s ALTER CONSTRAINT %s %s;",
			quoteIdent(sc), quoteIdent(ch.ParentName), quoteIdent(ce.Name), mode)
		rev := fmt.Sprintf("ALTER TABLE %s.%s ALTER CONSTRAINT %s %s;",
			quoteIdent(sc), quoteIdent(ch.ParentName), quoteIdent(ce.Name), revMode)
		return []plan.Operation{{
			ID:          fmt.Sprintf("op_%03d_altercon_%s_%s", idx+1, ch.ParentName, ce.Name),
			Description: fmt.Sprintf("ALTER CONSTRAINT %s.%s.%s %s", sc, ch.ParentName, ce.Name, mode),
			SQL:         stmt,
			DisplaySQL:  stmt,
			ReverseSQL:  rev,
		}}, true, nil
	}

	return nil, false, nil
}

func buildCreateRLSPolicySQL(sc, tblName string, pol *schema.RLSPolicy) (string, error) {
	if err := validateNoNul("rls policy", sc, tblName, pol.Name, pol.Using, pol.WithCheck); err != nil {
		return "", err
	}
	cmd := strings.ToUpper(strings.TrimSpace(pol.Command))
	if cmd == "" {
		cmd = "ALL"
	}
	switch cmd {
	case "ALL", "SELECT", "INSERT", "UPDATE", "DELETE":
	default:
		return "", fmt.Errorf("%w: unsupported RLS policy command %q", sqlcheck.ErrUnsafeSQLFragment, pol.Command)
	}
	mode := "RESTRICTIVE"
	if pol.Permissive {
		mode = "PERMISSIVE"
	}
	var roleClauses []string
	if len(pol.Roles) == 0 {
		roleClauses = []string{"PUBLIC"}
	} else {
		for _, r := range pol.Roles {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			if err := validateNoNul("rls role", r); err != nil {
				return "", err
			}
			if strings.EqualFold(r, "PUBLIC") {
				roleClauses = append(roleClauses, "PUBLIC")
			} else {
				roleClauses = append(roleClauses, quoteIdent(r))
			}
		}
		if len(roleClauses) == 0 {
			roleClauses = []string{"PUBLIC"}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE POLICY %s ON %s.%s AS %s FOR %s TO %s",
		quoteIdent(pol.Name), quoteIdent(sc), quoteIdent(tblName), mode, cmd, strings.Join(roleClauses, ", "))
	if u := strings.TrimSpace(pol.Using); u != "" {
		if err := sqlcheck.ValidateExpr("WHERE", u); err != nil {
			return "", fmt.Errorf("rls policy %q USING: %w", pol.Name, err)
		}
		fmt.Fprintf(&b, " USING (%s)", u)
	}
	if wc := strings.TrimSpace(pol.WithCheck); wc != "" {
		if err := sqlcheck.ValidateExpr("WHERE", wc); err != nil {
			return "", fmt.Errorf("rls policy %q WITH CHECK: %w", pol.Name, err)
		}
		fmt.Fprintf(&b, " WITH CHECK (%s)", wc)
	}
	b.WriteByte(';')
	return b.String(), nil
}
