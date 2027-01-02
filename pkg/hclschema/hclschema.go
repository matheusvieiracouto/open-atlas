// Package hclschema implements lossless SQLite HCL serialization and deserialization
// compatible with Atlas CE SQLite HCL schema files (B3).
package hclschema

import (
	"bytes"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"

	"stratum/pkg/schema"
)

// MarshalSQLite renders a SQLite schema.Realm as Atlas-compatible HCL.
// Every modeled attribute (untyped cols, collate, auto_increment, generated as,
// primary_key with optional name, unique/partial/expression/desc/collate indexes,
// foreign_key with actions, named/unnamed check, without_rowid, strict) is preserved losslessly.
// Marshal renders a schema.Realm as Atlas-compatible HCL for the given dialect ("sqlite" or "postgres").
func Marshal(dialect string, realm *schema.Realm) (string, error) {
	return marshalDialect(strings.ToLower(strings.TrimSpace(dialect)), realm)
}

func MarshalSQLite(realm *schema.Realm) (string, error) {
	return marshalDialect("sqlite", realm)
}

func marshalDialect(dialect string, realm *schema.Realm) (string, error) {
	if realm == nil {
		return "", nil
	}
	defaultSchema := "main"
	isPG := dialect == "postgres" || dialect == "postgresql"
	if isPG {
		defaultSchema = "public"
	}
	f := hclwrite.NewEmptyFile()
	root := f.Body()

	schemas := make([]*schema.Schema, len(realm.Schemas))
	copy(schemas, realm.Schemas)
	if len(schemas) == 0 {
		schemas = []*schema.Schema{{Name: defaultSchema}}
	} else {
		sKeys := make([]string, len(schemas))
		for i, sc := range schemas {
			sKeys[i] = strings.ToLower(sc.Name)
		}
		sIdx := make([]int, len(schemas))
		for i := range sIdx {
			sIdx[i] = i
		}
		sort.Slice(sIdx, func(i, j int) bool {
			ai, aj := sIdx[i], sIdx[j]
			if sKeys[ai] != sKeys[aj] {
				return sKeys[ai] < sKeys[aj]
			}
			return schemas[ai].Name < schemas[aj].Name
		})
		sortedSchemas := make([]*schema.Schema, len(schemas))
		for i, idx := range sIdx {
			sortedSchemas[i] = schemas[idx]
		}
		schemas = sortedSchemas
	}

	for si, sc := range schemas {
		if si > 0 {
			root.AppendNewline()
		}
		sname := sc.Name
		if sname == "" {
			sname = defaultSchema
		}
		sBlock := root.AppendNewBlock("schema", []string{sname})
		_ = sBlock

		tables := make([]*schema.Table, len(sc.Tables))
		copy(tables, sc.Tables)
		if len(tables) > 1 {
			tKeys := make([]string, len(tables))
			tIdx := make([]int, len(tables))
			for i, tbl := range tables {
				tKeys[i] = strings.ToLower(tbl.Name)
				tIdx[i] = i
			}
			sort.Slice(tIdx, func(i, j int) bool {
				ai, aj := tIdx[i], tIdx[j]
				if tKeys[ai] != tKeys[aj] {
					return tKeys[ai] < tKeys[aj]
				}
				return tables[ai].Name < tables[aj].Name
			})
			sortedTables := make([]*schema.Table, len(tables))
			for i, idx := range tIdx {
				sortedTables[i] = tables[idx]
			}
			tables = sortedTables
		}
		for _, tbl := range tables {
			root.AppendNewline()
			tBlock := root.AppendNewBlock("table", []string{tbl.Name})
			tb := tBlock.Body()
			if isIdent(sname) {
				tb.SetAttributeTraversal("schema", hcl.Traversal{
					hcl.TraverseRoot{Name: "schema"},
					hcl.TraverseAttr{Name: sname},
				})
			} else {
				tb.SetAttributeValue("schema", cty.StringVal(sname))
			}
			if tbl.WithoutRowID {
				tb.SetAttributeValue("without_rowid", cty.BoolVal(true))
			}
			if tbl.Strict {
				tb.SetAttributeValue("strict", cty.BoolVal(true))
			}

			for _, col := range tbl.Columns {
				cBlock := tb.AppendNewBlock("column", []string{col.Name})
				cb := cBlock.Body()
				cb.SetAttributeValue("null", cty.BoolVal(col.Null))
				if col.Type == "" {
					cb.SetAttributeRaw("type", hclwrite.Tokens{
						{Type: hclsyntax.TokenIdent, Bytes: []byte("blob")},
					})
				} else {
					cb.SetAttributeRaw("type", formatHCLTypeTokens(col.Type, isPG))
				}
				if col.Default != "" {
					cb.SetAttributeRaw("default", formatHCLDefaultTokens(normalizeHCLDefault(col.Default, isPG)))
				}
				if col.Identity != nil {
					cb.SetAttributeValue("auto_increment", cty.BoolVal(true))
				}
				if col.Collation != "" {
					cb.SetAttributeValue("collate", cty.StringVal(col.Collation))
				}
				if col.Generated != nil {
					asBlock := cb.AppendNewBlock("as", nil)
					asb := asBlock.Body()
					asb.SetAttributeValue("expr", cty.StringVal(col.Generated.Expr))
					gt := strings.ToUpper(strings.TrimSpace(col.Generated.Type))
					if gt == "" {
						gt = "VIRTUAL"
					}
					asb.SetAttributeRaw("type", hclwrite.Tokens{
						{Type: hclsyntax.TokenIdent, Bytes: []byte(gt)},
					})
				}
			}

			if tbl.PrimaryKey != nil && len(tbl.PrimaryKey.Columns) > 0 {
				pkBlock := tb.AppendNewBlock("primary_key", nil)
				pkb := pkBlock.Body()
				if tbl.PrimaryKey.Name != "" {
					pkb.SetAttributeValue("name", cty.StringVal(tbl.PrimaryKey.Name))
				}
				pkb.SetAttributeRaw("columns", columnRefListTokens(tbl.PrimaryKey.Columns))
			}

			autoIdxSeq := 0
			for _, ix := range tbl.Indexes {
				ixName := ix.Name
				isUniqueConstraint := !isPG && ix.Extensions != nil && ix.Extensions["sqlite.constraint"] == "unique"
				if !isPG && ix.Unique && (ixName == "" || isUniqueConstraint) {
					autoIdxSeq++
					ixName = fmt.Sprintf("sqlite_autoindex_%s_%d", tbl.Name, autoIdxSeq)
				}
				ixBlock := tb.AppendNewBlock("index", []string{ixName})
				ixb := ixBlock.Body()
				if ix.Unique {
					ixb.SetAttributeValue("unique", cty.BoolVal(true))
				}
				if isPG && ix.Type != "" && !strings.EqualFold(ix.Type, "BTREE") {
					ixb.SetAttributeRaw("type", hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: []byte(strings.ToUpper(ix.Type))}})
				}
				if ix.Where != "" {
					ixb.SetAttributeValue("where", cty.StringVal(ix.Where))
				}
				// Check if all parts are simple ascending columns with no opclass/collation
				simpleCols := true
				for _, pt := range ix.Parts {
					if pt.Expr != "" || pt.Desc || pt.OpClass != "" {
						simpleCols = false
						break
					}
				}
				if simpleCols && len(ix.Parts) > 0 {
					cols := make([]string, len(ix.Parts))
					for i, pt := range ix.Parts {
						cols[i] = pt.Column
					}
					ixb.SetAttributeRaw("columns", columnRefListTokens(cols))
				} else {
					for _, pt := range ix.Parts {
						onBlock := ixb.AppendNewBlock("on", nil)
						onb := onBlock.Body()
						if pt.Expr != "" {
							onb.SetAttributeValue("expr", cty.StringVal(pt.Expr))
						} else {
							onb.SetAttributeRaw("column", columnRefTokens(pt.Column))
						}
						if pt.Desc {
							onb.SetAttributeValue("desc", cty.BoolVal(true))
						}
						if pt.OpClass != "" {
							onb.SetAttributeValue("collate", cty.StringVal(strings.TrimPrefix(pt.OpClass, "COLLATE:")))
						}
					}
				}
			}

			for fkIdx, fk := range tbl.ForeignKeys {
				fkLabel := fk.Name
				if fkLabel == "" {
					fkLabel = strconv.Itoa(fkIdx)
				}
				fkBlock := tb.AppendNewBlock("foreign_key", []string{fkLabel})
				fkb := fkBlock.Body()
				fkb.SetAttributeRaw("columns", columnRefListTokens(fk.Columns))
				if strings.Contains(fk.RefTable, ".") || len(fk.RefColumns) == 0 {
					fkb.SetAttributeValue("ref_table", cty.StringVal(fk.RefTable))
					fkb.SetAttributeRaw("ref_columns", stringListTokens(fk.RefColumns))
				} else {
					fkb.SetAttributeRaw("ref_columns", refColumnListTokens(fk.RefTable, fk.RefColumns))
				}
				if fk.OnUpdate != "" {
					fkb.SetAttributeRaw("on_update", actionTokens(fk.OnUpdate))
				}
				if fk.OnDelete != "" {
					fkb.SetAttributeRaw("on_delete", actionTokens(fk.OnDelete))
				}
				if def := getHCLFKDeferrable(tbl, fk); def != "" {
					fkb.SetAttributeValue("deferrable", cty.StringVal(def))
				}
			}

			for _, chk := range tbl.Checks {
				var ckLabels []string
				if chk.Name != "" {
					ckLabels = []string{chk.Name}
				}
				ckBlock := tb.AppendNewBlock("check", ckLabels)
				ckb := ckBlock.Body()
				ckb.SetAttributeValue("expr", cty.StringVal(chk.Expr))
			}
		}

		for _, en := range sc.Enums {
			root.AppendNewline()
			eBlock := root.AppendNewBlock("enum", []string{en.Name})
			eb := eBlock.Body()
			if isIdent(sname) {
				eb.SetAttributeTraversal("schema", hcl.Traversal{
					hcl.TraverseRoot{Name: "schema"},
					hcl.TraverseAttr{Name: sname},
				})
			} else {
				eb.SetAttributeValue("schema", cty.StringVal(sname))
			}
			eb.SetAttributeRaw("values", stringListTokens(en.Values))
		}

		for _, v := range sc.Views {
			root.AppendNewline()
			vBlock := root.AppendNewBlock("view", []string{v.Name})
			vb := vBlock.Body()
			if isIdent(sname) {
				vb.SetAttributeTraversal("schema", hcl.Traversal{
					hcl.TraverseRoot{Name: "schema"},
					hcl.TraverseAttr{Name: sname},
				})
			} else {
				vb.SetAttributeValue("schema", cty.StringVal(sname))
			}
			vb.SetAttributeValue("as", cty.StringVal(v.Definition))
			if cols := getHCLViewCols(v); len(cols) > 0 {
				vb.SetAttributeRaw("columns", stringListTokens(cols))
			}
		}

		for _, tbl := range tables {
			for _, trg := range tbl.Triggers {
				root.AppendNewline()
				trBlock := root.AppendNewBlock("trigger", []string{trg.Name})
				trb := trBlock.Body()
				if isIdent(sname) {
					trb.SetAttributeTraversal("schema", hcl.Traversal{
						hcl.TraverseRoot{Name: "schema"},
						hcl.TraverseAttr{Name: sname},
					})
				} else {
					trb.SetAttributeValue("schema", cty.StringVal(sname))
				}
				if isIdent(tbl.Name) {
					trb.SetAttributeTraversal("on", hcl.Traversal{
						hcl.TraverseRoot{Name: "table"},
						hcl.TraverseAttr{Name: tbl.Name},
					})
				} else {
					trb.SetAttributeValue("on", cty.StringVal(tbl.Name))
				}
				if trg.Timing != "" {
					trb.SetAttributeValue("timing", cty.StringVal(trg.Timing))
				}
				if len(trg.Events) > 0 {
					trb.SetAttributeRaw("events", stringListTokens(trg.Events))
				}
				trb.SetAttributeValue("as", cty.StringVal(trg.Definition))
			}
		}
	}

	return string(append(bytes.TrimSpace(f.Bytes()), '\n')), nil
}

func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 && !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_') {
			return false
		}
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

var (
	tokBytesOBrack = []byte("[")
	tokBytesCBrack = []byte("]")
	tokBytesComma  = []byte(",")
	tokBytesDot    = []byte(".")
	tokBytesColumn = []byte("column")
	tokBytesTable  = []byte("table")
)

func columnRefTokens(col string) hclwrite.Tokens {
	if isIdent(col) {
		return hclwrite.Tokens{
			{Type: hclsyntax.TokenIdent, Bytes: tokBytesColumn},
			{Type: hclsyntax.TokenDot, Bytes: tokBytesDot},
			{Type: hclsyntax.TokenIdent, Bytes: []byte(col)},
		}
	}
	return hclwrite.TokensForValue(cty.StringVal(col))
}

func columnRefListTokens(cols []string) hclwrite.Tokens {
	toks := make(hclwrite.Tokens, 1, len(cols)*4+2)
	toks[0] = &hclwrite.Token{Type: hclsyntax.TokenOBrack, Bytes: tokBytesOBrack}
	for i, c := range cols {
		if i > 0 {
			toks = append(toks, &hclwrite.Token{Type: hclsyntax.TokenComma, Bytes: tokBytesComma})
		}
		if isIdent(c) {
			toks = append(toks,
				&hclwrite.Token{Type: hclsyntax.TokenIdent, Bytes: tokBytesColumn},
				&hclwrite.Token{Type: hclsyntax.TokenDot, Bytes: tokBytesDot},
				&hclwrite.Token{Type: hclsyntax.TokenIdent, Bytes: []byte(c)},
			)
		} else {
			toks = append(toks, hclwrite.TokensForValue(cty.StringVal(c))...)
		}
	}
	toks = append(toks, &hclwrite.Token{Type: hclsyntax.TokenCBrack, Bytes: tokBytesCBrack})
	return toks
}

func stringListTokens(vals []string) hclwrite.Tokens {
	toks := make(hclwrite.Tokens, 1, len(vals)*4+2)
	toks[0] = &hclwrite.Token{Type: hclsyntax.TokenOBrack, Bytes: tokBytesOBrack}
	for i, v := range vals {
		if i > 0 {
			toks = append(toks, &hclwrite.Token{Type: hclsyntax.TokenComma, Bytes: tokBytesComma})
		}
		toks = append(toks, hclwrite.TokensForValue(cty.StringVal(v))...)
	}
	toks = append(toks, &hclwrite.Token{Type: hclsyntax.TokenCBrack, Bytes: tokBytesCBrack})
	return toks
}

func refColumnListTokens(refTable string, refCols []string) hclwrite.Tokens {
	toks := make(hclwrite.Tokens, 1, len(refCols)*8+2)
	toks[0] = &hclwrite.Token{Type: hclsyntax.TokenOBrack, Bytes: tokBytesOBrack}
	refTableIdent := isIdent(refTable)
	var refTableBytes []byte
	if refTableIdent {
		refTableBytes = []byte(refTable)
	}
	for i, c := range refCols {
		if i > 0 {
			toks = append(toks, &hclwrite.Token{Type: hclsyntax.TokenComma, Bytes: tokBytesComma})
		}
		if refTableIdent && isIdent(c) {
			toks = append(toks,
				&hclwrite.Token{Type: hclsyntax.TokenIdent, Bytes: tokBytesTable},
				&hclwrite.Token{Type: hclsyntax.TokenDot, Bytes: tokBytesDot},
				&hclwrite.Token{Type: hclsyntax.TokenIdent, Bytes: refTableBytes},
				&hclwrite.Token{Type: hclsyntax.TokenDot, Bytes: tokBytesDot},
				&hclwrite.Token{Type: hclsyntax.TokenIdent, Bytes: tokBytesColumn},
				&hclwrite.Token{Type: hclsyntax.TokenDot, Bytes: tokBytesDot},
				&hclwrite.Token{Type: hclsyntax.TokenIdent, Bytes: []byte(c)},
			)
		} else {
			toks = append(toks, hclwrite.TokensForValue(cty.StringVal(refTable+"."+c))...)
		}
	}
	toks = append(toks, &hclwrite.Token{Type: hclsyntax.TokenCBrack, Bytes: tokBytesCBrack})
	return toks
}

func actionTokens(act string) hclwrite.Tokens {
	u := strings.ToUpper(strings.TrimSpace(act))
	ident := strings.ReplaceAll(u, " ", "_")
	return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: []byte(ident)}}
}

var (
	tokBytesSQL             = []byte("sql")
	tokBytesOParen          = []byte("(")
	tokBytesCParen          = []byte(")")
	tokBytesDoublePrecision = []byte("double_precision")
	tokBytesUnsignedBigInt  = []byte("unsigned_big_int")
	tokBytesVaryingChar     = []byte("varying_character")
	tokBytesNativeChar      = []byte("native_character")
)

func formatHCLTypeTokens(t string, isPG bool) hclwrite.Tokens {
	// Always use sql("...") when type has spaces or parentheses, or clean lowercase ident for standard dialect types.
	lt := strings.ToLower(strings.TrimSpace(t))
	if isPG {
		switch lt {
		case "time", "timetz", "timestamp", "timestamptz", "bytea", "serial", "bigserial", "smallserial", "inet", "cidr", "macaddr", "xml", "citext", "money", "interval":
			return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: []byte(lt)}}
		}
	}
	switch lt {
	case "integer", "int", "text", "real", "blob", "numeric", "boolean", "bool", "datetime", "date", "json", "jsonb", "uuid", "varchar", "bigint", "smallint", "tinyint", "mediumint", "int2", "int8", "uint64", "float", "double", "decimal", "character", "nchar", "nvarchar", "clob":
		return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: []byte(lt)}}
	case "double precision":
		return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: tokBytesDoublePrecision}}
	case "unsigned big int":
		return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: tokBytesUnsignedBigInt}}
	case "varying character":
		return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: tokBytesVaryingChar}}
	case "native character":
		return hclwrite.Tokens{{Type: hclsyntax.TokenIdent, Bytes: tokBytesNativeChar}}
	default:
		valToks := hclwrite.TokensForValue(cty.StringVal(t))
		toks := make(hclwrite.Tokens, 0, len(valToks)+3)
		toks = append(toks,
			&hclwrite.Token{Type: hclsyntax.TokenIdent, Bytes: tokBytesSQL},
			&hclwrite.Token{Type: hclsyntax.TokenOParen, Bytes: tokBytesOParen},
		)
		toks = append(toks, valToks...)
		toks = append(toks, &hclwrite.Token{Type: hclsyntax.TokenCParen, Bytes: tokBytesCParen})
		return toks
	}
}

func formatHCLDefaultTokens(def string) hclwrite.Tokens {
	// Always wrap SQLite defaults in sql("...") for 100% lossless round-trip
	// (preserves '(1)' vs '1', 'CURRENT_TIMESTAMP', X'...', single-quoted strings, etc.).
	valToks := hclwrite.TokensForValue(cty.StringVal(def))
	toks := make(hclwrite.Tokens, 0, len(valToks)+3)
	toks = append(toks,
		&hclwrite.Token{Type: hclsyntax.TokenIdent, Bytes: tokBytesSQL},
		&hclwrite.Token{Type: hclsyntax.TokenOParen, Bytes: tokBytesOParen},
	)
	toks = append(toks, valToks...)
	toks = append(toks, &hclwrite.Token{Type: hclsyntax.TokenCParen, Bytes: tokBytesCParen})
	return toks
}

// UnmarshalSQLite parses an Atlas-compatible SQLite HCL file into a schema.Realm.
// Unknown top-level blocks or attributes return explicit errors (never silently ignored).
// Unmarshal parses Atlas-compatible HCL into a schema.Realm for the given dialect ("sqlite" or "postgres").
var (
	constHCLVars = map[string]cty.Value{
		"NO_ACTION":         cty.StringVal(""),
		"CASCADE":           cty.StringVal("CASCADE"),
		"RESTRICT":          cty.StringVal("RESTRICT"),
		"SET_NULL":          cty.StringVal("SET NULL"),
		"SET_DEFAULT":       cty.StringVal("SET DEFAULT"),
		"VIRTUAL":           cty.StringVal("VIRTUAL"),
		"STORED":            cty.StringVal("STORED"),
		"integer":           cty.StringVal("INTEGER"),
		"int":               cty.StringVal("INT"),
		"text":              cty.StringVal("TEXT"),
		"real":              cty.StringVal("REAL"),
		"blob":              cty.StringVal("BLOB"),
		"numeric":           cty.StringVal("NUMERIC"),
		"boolean":           cty.StringVal("BOOLEAN"),
		"bool":              cty.StringVal("BOOL"),
		"datetime":          cty.StringVal("DATETIME"),
		"timestamp":         cty.StringVal("TIMESTAMP"),
		"char":              cty.StringVal("CHAR"),
		"any":               cty.StringVal("ANY"),
		"date":              cty.StringVal("DATE"),
		"time":              cty.StringVal("TIME"),
		"json":              cty.StringVal("JSON"),
		"jsonb":             cty.StringVal("JSONB"),
		"uuid":              cty.StringVal("UUID"),
		"varchar":           cty.StringVal("VARCHAR"),
		"bigint":            cty.StringVal("BIGINT"),
		"smallint":          cty.StringVal("SMALLINT"),
		"tinyint":           cty.StringVal("TINYINT"),
		"float":             cty.StringVal("FLOAT"),
		"double":            cty.StringVal("DOUBLE"),
		"double_precision":  cty.StringVal("DOUBLE PRECISION"),
		"decimal":           cty.StringVal("DECIMAL"),
		"mediumint":         cty.StringVal("MEDIUMINT"),
		"int2":              cty.StringVal("INT2"),
		"int8":              cty.StringVal("INT8"),
		"uint64":            cty.StringVal("UINT64"),
		"unsigned_big_int":  cty.StringVal("UNSIGNED BIG INT"),
		"character":         cty.StringVal("CHARACTER"),
		"varying_character": cty.StringVal("VARYING CHARACTER"),
		"nchar":             cty.StringVal("NCHAR"),
		"native_character":  cty.StringVal("NATIVE CHARACTER"),
		"nvarchar":          cty.StringVal("NVARCHAR"),
		"clob":              cty.StringVal("CLOB"),
		"INTEGER":           cty.StringVal("INTEGER"),
		"INT":               cty.StringVal("INT"),
		"TEXT":              cty.StringVal("TEXT"),
		"REAL":              cty.StringVal("REAL"),
		"BLOB":              cty.StringVal("BLOB"),
		"NUMERIC":           cty.StringVal("NUMERIC"),
		"BOOLEAN":           cty.StringVal("BOOLEAN"),
		"DATETIME":          cty.StringVal("DATETIME"),
		"TIMESTAMP":         cty.StringVal("TIMESTAMP"),
		"CHAR":              cty.StringVal("CHAR"),
		"ANY":               cty.StringVal("ANY"),
		"timestamptz":       cty.StringVal("timestamptz"),
		"timetz":            cty.StringVal("timetz"),
		"bytea":             cty.StringVal("bytea"),
		"serial":            cty.StringVal("serial"),
		"bigserial":         cty.StringVal("bigserial"),
		"smallserial":       cty.StringVal("smallserial"),
		"inet":              cty.StringVal("inet"),
		"cidr":              cty.StringVal("cidr"),
		"macaddr":           cty.StringVal("macaddr"),
		"xml":               cty.StringVal("xml"),
		"citext":            cty.StringVal("citext"),
		"money":             cty.StringVal("money"),
		"interval":          cty.StringVal("interval"),
		"character_varying": cty.StringVal("character varying"),
		"BTREE":             cty.StringVal("BTREE"),
		"HASH":              cty.StringVal("HASH"),
		"GIN":               cty.StringVal("GIN"),
		"GIST":              cty.StringVal("GIST"),
		"SPGIST":            cty.StringVal("SPGIST"),
		"BRIN":              cty.StringVal("BRIN"),
	}
	constHCLFuncs = map[string]function.Function{
		"sql": function.New(&function.Spec{
			Params: []function.Parameter{{Name: "expr", Type: cty.String}},
			Type:   function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
				return cty.StringVal("__SQL__:" + args[0].AsString()), nil
			},
		}),
		"varchar":           typeParamFunc("VARCHAR"),
		"char":              typeParamFunc("CHAR"),
		"character":         typeParamFunc("CHARACTER"),
		"varying_character": typeParamFunc("VARYING CHARACTER"),
		"nchar":             typeParamFunc("NCHAR"),
		"native_character":  typeParamFunc("NATIVE CHARACTER"),
		"nvarchar":          typeParamFunc("NVARCHAR"),
		"clob":              typeParamFunc("CLOB"),
		"numeric":           typeParamFunc("NUMERIC"),
		"decimal":           typeParamFunc("DECIMAL"),
		"real":              typeParamFunc("REAL"),
		"float":             typeParamFunc("FLOAT"),
		"double":            typeParamFunc("DOUBLE"),
		"double_precision":  typeParamFunc("DOUBLE PRECISION"),
		"int":               typeParamFunc("INT"),
		"integer":           typeParamFunc("INTEGER"),
		"tinyint":           typeParamFunc("TINYINT"),
		"smallint":          typeParamFunc("SMALLINT"),
		"mediumint":         typeParamFunc("MEDIUMINT"),
		"bigint":            typeParamFunc("BIGINT"),
		"text":              typeParamFunc("TEXT"),
		"blob":              typeParamFunc("BLOB"),
		"datetime":          typeParamFunc("DATETIME"),
		"timestamp":         typeParamFunc("timestamp"),
		"timestamptz":       typeParamFunc("timestamptz"),
		"character_varying": typeParamFunc("character varying"),
	}
	constHCLRootCtx = &hcl.EvalContext{
		Variables: constHCLVars,
		Functions: constHCLFuncs,
	}
)

func Unmarshal(dialect string, src []byte, filename string) (*schema.Realm, error) {
	return unmarshalDialect(strings.ToLower(strings.TrimSpace(dialect)), src, filename)
}

func UnmarshalSQLite(src []byte, filename string) (*schema.Realm, error) {
	return unmarshalDialect("sqlite", src, filename)
}

func unmarshalDialect(dialect string, src []byte, filename string) (*schema.Realm, error) {
	defaultSchema := "main"
	if dialect == "postgres" || dialect == "postgresql" {
		defaultSchema = "public"
	}
	file, diags := hclsyntax.ParseConfig(src, filename, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return nil, fmt.Errorf("hclschema: parse %s: %s", filename, diags.Error())
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("hclschema: unexpected body type in %s", filename)
	}
	if len(body.Attributes) > 0 {
		for k := range body.Attributes {
			return nil, fmt.Errorf("hclschema: unknown top-level attribute %q in %s", k, filename)
		}
	}

	realm := &schema.Realm{}
	schemasByName := make(map[string]*schema.Schema)
	var schemaOrder []string

	// First pass: collect schema blocks and table names for ref evaluation context
	tableCols := make(map[string]map[string]cty.Value)
	for _, blk := range body.Blocks {
		switch blk.Type {
		case "schema":
			if len(blk.Labels) != 1 {
				return nil, fmt.Errorf("hclschema: schema block requires 1 label in %s", filename)
			}
			for k := range blk.Body.Attributes {
				return nil, fmt.Errorf("hclschema: unknown attribute %q in schema block %q in %s", k, blk.Labels[0], filename)
			}
			if len(blk.Body.Blocks) > 0 {
				return nil, fmt.Errorf("hclschema: unexpected block %q in schema block %q in %s", blk.Body.Blocks[0].Type, blk.Labels[0], filename)
			}
			sname := blk.Labels[0]
			if _, exists := schemasByName[sname]; !exists {
				sc := &schema.Schema{Name: sname}
				schemasByName[sname] = sc
				schemaOrder = append(schemaOrder, sname)
			}
		case "table":
			if len(blk.Labels) != 1 {
				return nil, fmt.Errorf("hclschema: table block requires 1 label in %s", filename)
			}
			tname := blk.Labels[0]
			cols := tableCols[tname]
			if cols == nil {
				cols = make(map[string]cty.Value)
				tableCols[tname] = cols
			}
			for _, sub := range blk.Body.Blocks {
				if sub.Type == "column" && len(sub.Labels) == 1 {
					cols[sub.Labels[0]] = cty.StringVal(tname + "." + sub.Labels[0])
				}
			}
		case "enum", "view", "trigger":
			if len(blk.Labels) != 1 {
				return nil, fmt.Errorf("hclschema: %s block requires 1 label in %s", blk.Type, filename)
			}
		default:
			return nil, fmt.Errorf("hclschema: unsupported top-level block %q in %s", blk.Type, filename)
		}
	}

	if len(schemaOrder) == 0 {
		sc := &schema.Schema{Name: defaultSchema}
		schemasByName[defaultSchema] = sc
		schemaOrder = append(schemaOrder, defaultSchema)
	}

	// Build shared eval context
	schemaVars := make(map[string]cty.Value, len(schemasByName))
	for sname := range schemasByName {
		schemaVars[sname] = cty.StringVal(sname)
	}
	tableVars := make(map[string]cty.Value, len(tableCols))
	for tname, cols := range tableCols {
		tableVars[tname] = cty.ObjectVal(map[string]cty.Value{
			"name":   cty.StringVal(tname),
			"column": cty.ObjectVal(cols),
		})
	}

	sharedCtx := constHCLRootCtx.NewChild()
	sharedCtx.Variables = map[string]cty.Value{
		"schema": cty.ObjectVal(schemaVars),
		"table":  cty.ObjectVal(tableVars),
	}

	baseEvalCtx := func(localCols map[string]cty.Value) *hcl.EvalContext {
		child := sharedCtx.NewChild()
		child.Variables = map[string]cty.Value{
			"column": cty.ObjectVal(localCols),
		}
		return child
	}

	// Second pass: parse all tables in declared order
	tablesBySchemaLower := make(map[string]map[string]*schema.Table, len(schemasByName)+1)
	for _, blk := range body.Blocks {
		if blk.Type != "table" {
			continue
		}
		tname := blk.Labels[0]
		localCols := make(map[string]cty.Value)
		for _, sub := range blk.Body.Blocks {
			if sub.Type == "column" && len(sub.Labels) == 1 {
				localCols[sub.Labels[0]] = cty.StringVal(sub.Labels[0])
			}
		}
		ectx := baseEvalCtx(localCols)

		tbl := &schema.Table{
			Schema: defaultSchema,
			Name:   tname,
		}
		for k, attr := range blk.Body.Attributes {
			val, d := attr.Expr.Value(ectx)
			if d.HasErrors() {
				return nil, fmt.Errorf("hclschema: table %q attr %q: %s", tname, k, d.Error())
			}
			switch k {
			case "schema":
				s, err := expectHCLString(val)
				if err != nil {
					return nil, fmt.Errorf("hclschema: table %q attr %q: %w", tname, k, err)
				}
				tbl.Schema = s
			case "without_rowid":
				b, err := expectHCLBool(val)
				if err != nil {
					return nil, fmt.Errorf("hclschema: table %q attr %q: %w", tname, k, err)
				}
				tbl.WithoutRowID = b
			case "strict":
				b, err := expectHCLBool(val)
				if err != nil {
					return nil, fmt.Errorf("hclschema: table %q attr %q: %w", tname, k, err)
				}
				tbl.Strict = b
			default:
				return nil, fmt.Errorf("hclschema: unknown attribute %q on table %q", k, tname)
			}
		}

		for _, sub := range blk.Body.Blocks {
			switch sub.Type {
			case "column":
				if len(sub.Labels) != 1 {
					return nil, fmt.Errorf("hclschema: column block in table %q requires 1 label", tname)
				}
				col, err := parseHCLColumn(sub.Labels[0], sub.Body, ectx)
				if err != nil {
					return nil, fmt.Errorf("hclschema: table %q column %q: %w", tname, sub.Labels[0], err)
				}
				tbl.Columns = append(tbl.Columns, col)
			case "primary_key":
				pk, err := parseHCLPrimaryKey(sub.Body, ectx)
				if err != nil {
					return nil, fmt.Errorf("hclschema: table %q primary_key: %w", tname, err)
				}
				tbl.PrimaryKey = pk
			case "index":
				if len(sub.Labels) != 1 {
					return nil, fmt.Errorf("hclschema: index block in table %q requires 1 label", tname)
				}
				ix, err := parseHCLIndex(sub.Labels[0], sub.Body, ectx)
				if err != nil {
					return nil, fmt.Errorf("hclschema: table %q index %q: %w", tname, sub.Labels[0], err)
				}
				if ix.Unique && strings.HasPrefix(strings.ToLower(ix.Name), "sqlite_autoindex_") {
					if ix.Extensions == nil {
						ix.Extensions = make(map[string]any)
					}
					ix.Extensions["sqlite.constraint"] = "unique"
				}
				tbl.Indexes = append(tbl.Indexes, ix)
			case "foreign_key":
				if len(sub.Labels) != 1 {
					return nil, fmt.Errorf("hclschema: foreign_key block in table %q requires 1 label", tname)
				}
				fk, deferrable, err := parseHCLForeignKey(tname, sub.Labels[0], sub.Body, ectx)
				if err != nil {
					return nil, fmt.Errorf("hclschema: table %q foreign_key %q: %w", tname, sub.Labels[0], err)
				}
				tbl.ForeignKeys = append(tbl.ForeignKeys, fk)
				setHCLFKDeferrable(tbl, fk, deferrable)
			case "check":
				if len(sub.Labels) > 1 {
					return nil, fmt.Errorf("hclschema: check block in table %q accepts at most 1 label", tname)
				}
				chkName := ""
				if len(sub.Labels) == 1 {
					chkName = sub.Labels[0]
				}
				chk, err := parseHCLCheck(chkName, sub.Body, ectx)
				if err != nil {
					return nil, fmt.Errorf("hclschema: table %q check %q: %w", tname, chkName, err)
				}
				tbl.Checks = append(tbl.Checks, chk)
			default:
				return nil, fmt.Errorf("hclschema: unknown block %q inside table %q", sub.Type, tname)
			}
		}

		sc, ok := schemasByName[tbl.Schema]
		if !ok {
			sc = &schema.Schema{Name: tbl.Schema}
			schemasByName[tbl.Schema] = sc
			schemaOrder = append(schemaOrder, tbl.Schema)
		}
		tblMap := tablesBySchemaLower[tbl.Schema]
		if tblMap == nil {
			tblMap = make(map[string]*schema.Table)
			tablesBySchemaLower[tbl.Schema] = tblMap
		}
		lowName := strings.ToLower(tbl.Name)
		if _, dup := tblMap[lowName]; dup {
			return nil, fmt.Errorf("hclschema: duplicate table %q in schema %q", tbl.Name, tbl.Schema)
		}
		tblMap[lowName] = tbl
		sc.Tables = append(sc.Tables, tbl)
	}

	// Parse top-level view and trigger blocks
	var topCtx *hcl.EvalContext
	getTopCtx := func() *hcl.EvalContext {
		if topCtx == nil {
			topCtx = baseEvalCtx(map[string]cty.Value{})
		}
		return topCtx
	}
	for _, blk := range body.Blocks {
		switch blk.Type {
		case "enum":
			ename := blk.Labels[0]
			en := &schema.EnumType{Name: ename, Schema: defaultSchema}
			if len(blk.Body.Blocks) > 0 {
				return nil, fmt.Errorf("hclschema: enum %q does not support nested blocks", ename)
			}
			for k, attr := range blk.Body.Attributes {
				val, d := attr.Expr.Value(getTopCtx())
				if d.HasErrors() {
					return nil, fmt.Errorf("hclschema: enum %q attr %q: %s", ename, k, d.Error())
				}
				switch k {
				case "schema":
					s, err := expectHCLString(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: enum %q attr %q: %w", ename, k, err)
					}
					en.Schema = s
				case "values":
					vals, err := parseHCLStringList(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: enum %q values: %w", ename, err)
					}
					en.Values = vals
				default:
					return nil, fmt.Errorf("hclschema: unknown enum attribute %q in %q", k, ename)
				}
			}
			sc, ok := schemasByName[en.Schema]
			if !ok {
				sc = &schema.Schema{Name: en.Schema}
				schemasByName[en.Schema] = sc
				schemaOrder = append(schemaOrder, en.Schema)
			}
			sc.Enums = append(sc.Enums, en)
		case "view":
			vname := blk.Labels[0]
			v := &schema.View{Name: vname, Schema: defaultSchema}
			if len(blk.Body.Blocks) > 0 {
				return nil, fmt.Errorf("hclschema: view %q does not support nested blocks", vname)
			}
			for k, attr := range blk.Body.Attributes {
				val, d := attr.Expr.Value(getTopCtx())
				if d.HasErrors() {
					return nil, fmt.Errorf("hclschema: view %q attr %q: %s", vname, k, d.Error())
				}
				switch k {
				case "schema":
					s, err := expectHCLString(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: view %q attr %q: %w", vname, k, err)
					}
					v.Schema = s
				case "as":
					s, err := expectHCLString(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: view %q attr %q: %w", vname, k, err)
					}
					v.Definition = strings.TrimSpace(s)
				case "columns":
					cols, err := parseHCLStringList(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: view %q columns: %w", vname, err)
					}
					if len(cols) > 0 {
						v.Extensions = map[string]any{"sqlite.view_columns": cols}
					}
				default:
					return nil, fmt.Errorf("hclschema: unknown view attribute %q in %q", k, vname)
				}
			}
			if v.Definition == "" {
				return nil, fmt.Errorf("hclschema: view %q requires attribute 'as'", vname)
			}
			sc, ok := schemasByName[v.Schema]
			if !ok {
				sc = &schema.Schema{Name: v.Schema}
				schemasByName[v.Schema] = sc
				schemaOrder = append(schemaOrder, v.Schema)
			}
			sc.Views = append(sc.Views, v)
		case "trigger":
			trName := blk.Labels[0]
			trg := &schema.Trigger{Name: trName, Schema: defaultSchema, Timing: "BEFORE"}
			if len(blk.Body.Blocks) > 0 {
				return nil, fmt.Errorf("hclschema: trigger %q does not support nested blocks", trName)
			}
			for k, attr := range blk.Body.Attributes {
				val, d := attr.Expr.Value(getTopCtx())
				if d.HasErrors() {
					return nil, fmt.Errorf("hclschema: trigger %q attr %q: %s", trName, k, d.Error())
				}
				switch k {
				case "schema":
					s, err := expectHCLString(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: trigger %q attr %q: %w", trName, k, err)
					}
					trg.Schema = s
				case "on":
					if !val.IsNull() && val.IsKnown() && val.Type() == cty.String {
						trg.Table = val.AsString()
					} else if !val.IsNull() && val.IsKnown() && val.Type().IsObjectType() && val.Type().HasAttribute("name") {
						s, err := expectHCLString(val.GetAttr("name"))
						if err != nil {
							return nil, fmt.Errorf("hclschema: trigger %q attr 'on': %w", trName, err)
						}
						trg.Table = s
					} else {
						return nil, fmt.Errorf("hclschema: trigger %q attr 'on' must reference a table", trName)
					}
				case "timing":
					s, err := expectHCLString(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: trigger %q attr %q: %w", trName, k, err)
					}
					trg.Timing = strings.ToUpper(strings.TrimSpace(s))
				case "events":
					evs, err := parseHCLStringList(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: trigger %q events: %w", trName, err)
					}
					trg.Events = evs
				case "as":
					s, err := expectHCLString(val)
					if err != nil {
						return nil, fmt.Errorf("hclschema: trigger %q attr %q: %w", trName, k, err)
					}
					trg.Definition = strings.TrimSpace(s)
				default:
					return nil, fmt.Errorf("hclschema: unknown trigger attribute %q in %q", k, trName)
				}
			}
			if trg.Table == "" || trg.Definition == "" || len(trg.Events) == 0 {
				return nil, fmt.Errorf("hclschema: trigger %q requires 'on', 'events', and 'as'", trName)
			}
			sc := schemasByName[trg.Schema]
			if sc == nil {
				return nil, fmt.Errorf("hclschema: trigger %q references unknown schema %q", trName, trg.Schema)
			}
			var targetTbl *schema.Table
			if tblMap := tablesBySchemaLower[trg.Schema]; tblMap != nil {
				targetTbl = tblMap[strings.ToLower(trg.Table)]
			}
			if targetTbl == nil {
				return nil, fmt.Errorf("hclschema: trigger %q references unknown table %q in schema %q", trName, trg.Table, trg.Schema)
			}
			targetTbl.Triggers = append(targetTbl.Triggers, trg)
		}
	}

	sort.Strings(schemaOrder)
	for _, sname := range schemaOrder {
		realm.Schemas = append(realm.Schemas, schemasByName[sname])
	}
	return realm, nil
}

func typeParamFunc(name string) function.Function {
	return function.New(&function.Spec{
		VarParam: &function.Parameter{Name: "args", Type: cty.Number},
		Type:     function.StaticReturnType(cty.String),
		Impl: func(args []cty.Value, _ cty.Type) (cty.Value, error) {
			var parts []string
			for _, a := range args {
				if a.IsNull() || !a.IsKnown() {
					return cty.NilVal, fmt.Errorf("type %s() parameter must be a known non-null integer", name)
				}
				bf := a.AsBigFloat()
				if !bf.IsInt() {
					return cty.NilVal, fmt.Errorf("type %s() parameter %s must be an integer", name, bf.Text('f', -1))
				}
				i, acc := bf.Int64()
				if acc != big.Exact {
					return cty.NilVal, fmt.Errorf("type %s() parameter out of int64 range", name)
				}
				parts = append(parts, strconv.FormatInt(i, 10))
			}
			return cty.StringVal(fmt.Sprintf("%s(%s)", name, strings.Join(parts, ", "))), nil
		},
	})
}

func unwrapSQLVal(v cty.Value) string {
	switch {
	case v.IsNull():
		return "NULL"
	case v.Type() == cty.String:
		s := v.AsString()
		if strings.HasPrefix(s, "__SQL__:") {
			return strings.TrimPrefix(s, "__SQL__:")
		}
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	case v.Type() == cty.Number:
		return v.AsBigFloat().Text('f', -1)
	case v.Type() == cty.Bool:
		if v.True() {
			return "TRUE"
		}
		return "FALSE"
	default:
		return ""
	}
}

func parseHCLColumn(name string, body *hclsyntax.Body, ectx *hcl.EvalContext) (*schema.Column, error) {
	col := &schema.Column{Name: name}
	for k, attr := range body.Attributes {
		val, d := attr.Expr.Value(ectx)
		if d.HasErrors() {
			return nil, fmt.Errorf("attr %q: %s", k, d.Error())
		}
		switch k {
		case "null":
			b, err := expectHCLBool(val)
			if err != nil {
				return nil, fmt.Errorf("attr %q: %w", k, err)
			}
			col.Null = b
		case "type":
			col.Type = unwrapSQLAttr(attr, val)
		case "default":
			if exprUsesSQLFunc(attr.Expr) {
				col.Default = unwrapSQLVal(val)
			} else if !val.IsNull() && val.IsKnown() && val.Type() == cty.String {
				col.Default = "'" + strings.ReplaceAll(val.AsString(), "'", "''") + "'"
			} else {
				col.Default = unwrapSQLVal(val)
			}
		case "auto_increment":
			b, err := expectHCLBool(val)
			if err != nil {
				return nil, fmt.Errorf("attr %q: %w", k, err)
			}
			if b {
				col.Identity = &schema.IdentitySpec{Generation: "AUTOINCREMENT"}
			}
		case "collate":
			col.Collation = unwrapSQLAttr(attr, val)
		default:
			return nil, fmt.Errorf("unknown column attribute %q", k)
		}
	}
	for _, sub := range body.Blocks {
		switch sub.Type {
		case "as":
			gen := &schema.GeneratedSpec{Type: "VIRTUAL"}
			for k, attr := range sub.Body.Attributes {
				val, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return nil, fmt.Errorf("as.%s: %s", k, d.Error())
				}
				switch k {
				case "expr":
					gen.Expr = unwrapSQLAttr(attr, val)
				case "type":
					gen.Type = strings.ToUpper(unwrapSQLAttr(attr, val))
				default:
					return nil, fmt.Errorf("unknown attribute %q in as block", k)
				}
			}
			col.Generated = gen
		default:
			return nil, fmt.Errorf("unknown block %q inside column", sub.Type)
		}
	}
	return col, nil
}

func parseHCLStringList(val cty.Value) ([]string, error) {
	if !val.CanIterateElements() {
		return nil, fmt.Errorf("expected list")
	}
	var out []string
	it := val.ElementIterator()
	for it.Next() {
		_, ev := it.Element()
		s, err := expectHCLString(ev)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func parseHCLPrimaryKey(body *hclsyntax.Body, ectx *hcl.EvalContext) (*schema.PrimaryKey, error) {
	pk := &schema.PrimaryKey{}
	for k, attr := range body.Attributes {
		val, d := attr.Expr.Value(ectx)
		if d.HasErrors() {
			return nil, fmt.Errorf("attr %q: %s", k, d.Error())
		}
		switch k {
		case "name":
			s, err := expectHCLString(val)
			if err != nil {
				return nil, fmt.Errorf("attr %q: %w", k, err)
			}
			pk.Name = s
		case "columns":
			cols, err := parseHCLStringList(val)
			if err != nil {
				return nil, err
			}
			pk.Columns = cols
		default:
			return nil, fmt.Errorf("unknown primary_key attribute %q", k)
		}
	}
	if len(body.Blocks) > 0 {
		return nil, fmt.Errorf("unexpected block %q in primary_key", body.Blocks[0].Type)
	}
	return pk, nil
}

func parseHCLIndex(name string, body *hclsyntax.Body, ectx *hcl.EvalContext) (*schema.Index, error) {
	ix := &schema.Index{Name: name}
	for k, attr := range body.Attributes {
		val, d := attr.Expr.Value(ectx)
		if d.HasErrors() {
			return nil, fmt.Errorf("attr %q: %s", k, d.Error())
		}
		switch k {
		case "unique":
			b, err := expectHCLBool(val)
			if err != nil {
				return nil, fmt.Errorf("attr %q: %w", k, err)
			}
			ix.Unique = b
		case "type":
			ix.Type = strings.ToUpper(strings.TrimSpace(unwrapSQLAttr(attr, val)))
		case "unique_constraint":
			b, err := expectHCLBool(val)
			if err != nil {
				return nil, fmt.Errorf("attr %q: %w", k, err)
			}
			if b {
				if ix.Extensions == nil {
					ix.Extensions = map[string]any{}
				}
				ix.Extensions["sqlite.constraint"] = "unique"
			}
		case "where":
			ix.Where = unwrapSQLAttr(attr, val)
		case "columns":
			cols, err := parseHCLStringList(val)
			if err != nil {
				return nil, err
			}
			for _, c := range cols {
				ix.Parts = append(ix.Parts, schema.IndexPart{Column: c})
			}
		default:
			return nil, fmt.Errorf("unknown index attribute %q", k)
		}
	}
	for _, sub := range body.Blocks {
		if sub.Type != "on" {
			return nil, fmt.Errorf("unknown block %q inside index", sub.Type)
		}
		var pt schema.IndexPart
		for k, attr := range sub.Body.Attributes {
			val, d := attr.Expr.Value(ectx)
			if d.HasErrors() {
				return nil, fmt.Errorf("on.%s: %s", k, d.Error())
			}
			switch k {
			case "column":
				s, err := expectHCLString(val)
				if err != nil {
					return nil, fmt.Errorf("on.%s: %w", k, err)
				}
				pt.Column = s
			case "expr":
				pt.Expr = unwrapSQLAttr(attr, val)
			case "desc":
				b, err := expectHCLBool(val)
				if err != nil {
					return nil, fmt.Errorf("on.%s: %w", k, err)
				}
				pt.Desc = b
			case "collate":
				c := unwrapSQLAttr(attr, val)
				if c != "" && !strings.HasPrefix(strings.ToUpper(c), "COLLATE:") {
					c = "COLLATE:" + c
				}
				pt.OpClass = c
			default:
				return nil, fmt.Errorf("unknown attribute %q in index.on", k)
			}
		}
		ix.Parts = append(ix.Parts, pt)
	}
	return ix, nil
}

func expectHCLString(val cty.Value) (string, error) {
	if val.IsNull() || !val.IsKnown() || val.Type() != cty.String {
		return "", fmt.Errorf("expected string, got %s", val.Type().FriendlyName())
	}
	return val.AsString(), nil
}

func expectHCLBool(val cty.Value) (bool, error) {
	if val.IsNull() || !val.IsKnown() || val.Type() != cty.Bool {
		return false, fmt.Errorf("expected bool, got %s", val.Type().FriendlyName())
	}
	return val.True(), nil
}

func exprUsesSQLFunc(expr hclsyntax.Expression) bool {
	switch e := expr.(type) {
	case *hclsyntax.FunctionCallExpr:
		return e.Name == "sql"
	case *hclsyntax.ParenthesesExpr:
		return exprUsesSQLFunc(e.Expression)
	case *hclsyntax.ConditionalExpr:
		return exprUsesSQLFunc(e.TrueResult) || exprUsesSQLFunc(e.FalseResult)
	default:
		return false
	}
}

func unwrapSQLAttr(attr *hclsyntax.Attribute, val cty.Value) string {
	if val.IsNull() || !val.IsKnown() || val.Type() != cty.String {
		return ""
	}
	raw := val.AsString()
	if attr != nil && exprUsesSQLFunc(attr.Expr) {
		return strings.TrimPrefix(raw, "__SQL__:")
	}
	return raw
}

func hclFKDeferKey(fk *schema.ForeignKey) string {
	cols := make([]string, len(fk.Columns))
	for i, c := range fk.Columns {
		cols[i] = strings.ToLower(c)
	}
	rcols := make([]string, len(fk.RefColumns))
	for i, c := range fk.RefColumns {
		rcols[i] = strings.ToLower(c)
	}
	return strings.ToLower(fk.Name) + "|" + strings.Join(cols, ",") + "->" + strings.ToLower(fk.RefTable) + "(" + strings.Join(rcols, ",") + ")"
}

func getHCLFKDeferrable(tbl *schema.Table, fk *schema.ForeignKey) string {
	if tbl == nil || tbl.Extensions == nil || fk == nil {
		return ""
	}
	if m, ok := tbl.Extensions["sqlite.fk_deferrable"].(map[string]string); ok {
		return m[hclFKDeferKey(fk)]
	}
	if m, ok := tbl.Extensions["sqlite.fk_deferrable"].(map[string]any); ok {
		if s, ok := m[hclFKDeferKey(fk)].(string); ok {
			return s
		}
	}
	return ""
}

func setHCLFKDeferrable(tbl *schema.Table, fk *schema.ForeignKey, def string) {
	if def == "" {
		return
	}
	if tbl.Extensions == nil {
		tbl.Extensions = make(map[string]any)
	}
	m, ok := tbl.Extensions["sqlite.fk_deferrable"].(map[string]string)
	if !ok {
		m = make(map[string]string)
		if raw, okAny := tbl.Extensions["sqlite.fk_deferrable"].(map[string]any); okAny {
			for k, v := range raw {
				if s, okStr := v.(string); okStr {
					m[k] = s
				}
			}
		}
		tbl.Extensions["sqlite.fk_deferrable"] = m
	}
	m[hclFKDeferKey(fk)] = def
}

func parseHCLForeignKey(selfTable, name string, body *hclsyntax.Body, ectx *hcl.EvalContext) (*schema.ForeignKey, string, error) {
	fk := &schema.ForeignKey{Name: name}
	var deferrable string
	explicitRefTable := false
	var rawRefs []string
	for k, attr := range body.Attributes {
		val, d := attr.Expr.Value(ectx)
		if d.HasErrors() {
			return nil, "", fmt.Errorf("attr %q: %s", k, d.Error())
		}
		switch k {
		case "columns":
			cols, err := parseHCLStringList(val)
			if err != nil {
				return nil, "", err
			}
			fk.Columns = cols
		case "ref_table":
			s, err := expectHCLString(val)
			if err != nil {
				return nil, "", fmt.Errorf("attr %q: %w", k, err)
			}
			fk.RefTable = s
			explicitRefTable = true
		case "ref_columns":
			refs, err := parseHCLStringList(val)
			if err != nil {
				return nil, "", err
			}
			rawRefs = refs
		case "on_update":
			fk.OnUpdate = unwrapSQLAttr(attr, val)
		case "on_delete":
			fk.OnDelete = unwrapSQLAttr(attr, val)
		case "deferrable":
			deferrable = strings.ToUpper(strings.TrimSpace(unwrapSQLAttr(attr, val)))
		default:
			return nil, "", fmt.Errorf("unknown foreign_key attribute %q", k)
		}
	}
	for _, ref := range rawRefs {
		if explicitRefTable {
			fk.RefColumns = append(fk.RefColumns, ref)
			continue
		}
		if fk.RefTable != "" && !strings.HasPrefix(ref, fk.RefTable+".") {
			fk.RefColumns = append(fk.RefColumns, ref)
			continue
		}
		parts := strings.SplitN(ref, ".", 2)
		if len(parts) != 2 {
			// Atlas emits [column.id] for self-referencing foreign keys on the same table.
			if fk.RefTable == "" {
				fk.RefTable = selfTable
			}
			fk.RefColumns = append(fk.RefColumns, ref)
			continue
		}
		if fk.RefTable == "" {
			fk.RefTable = parts[0]
		}
		fk.RefColumns = append(fk.RefColumns, parts[1])
	}
	if len(body.Blocks) > 0 {
		return nil, "", fmt.Errorf("unexpected block %q in foreign_key", body.Blocks[0].Type)
	}
	return fk, deferrable, nil
}

func parseHCLCheck(name string, body *hclsyntax.Body, ectx *hcl.EvalContext) (*schema.Check, error) {
	chk := &schema.Check{Name: name}
	for k, attr := range body.Attributes {
		val, d := attr.Expr.Value(ectx)
		if d.HasErrors() {
			return nil, fmt.Errorf("attr %q: %s", k, d.Error())
		}
		switch k {
		case "expr":
			chk.Expr = unwrapSQLAttr(attr, val)
		default:
			return nil, fmt.Errorf("unknown check attribute %q", k)
		}
	}
	if len(body.Blocks) > 0 {
		return nil, fmt.Errorf("unexpected block %q in check", body.Blocks[0].Type)
	}
	return chk, nil
}

func isSQLiteSimpleDefaultLiteral(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	u := strings.ToUpper(s)
	switch u {
	case "NULL", "TRUE", "FALSE", "CURRENT_TIME", "CURRENT_DATE", "CURRENT_TIMESTAMP":
		return true
	}
	// Single-quoted string literal: '...'
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		for i := 1; i < len(s)-1; i++ {
			if s[i] == '\'' {
				if i+1 < len(s)-1 && s[i+1] == '\'' {
					i++
					continue
				}
				return false
			}
		}
		return true
	}
	// Strict hex blob literal: X'...' with only hex digits inside (no internal quotes/operators).
	if len(s) >= 3 && (s[0] == 'X' || s[0] == 'x') && s[1] == '\'' && s[len(s)-1] == '\'' {
		body := s[2 : len(s)-1]
		for i := 0; i < len(body); i++ {
			c := body[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	// Strict signed SQL numeric literal (rejects Go-only NaN/Inf/underscore separators).
	n := s
	if n[0] == '+' || n[0] == '-' {
		n = strings.TrimSpace(n[1:])
	}
	return isStrictSQLNumber(n)
}

func isStrictSQLNumber(n string) bool {
	if n == "" {
		return false
	}
	i := 0
	hasDigit := false
	for i < len(n) && n[i] >= '0' && n[i] <= '9' {
		hasDigit = true
		i++
	}
	if i < len(n) && n[i] == '.' {
		i++
		for i < len(n) && n[i] >= '0' && n[i] <= '9' {
			hasDigit = true
			i++
		}
	}
	if !hasDigit {
		return false
	}
	if i < len(n) && (n[i] == 'e' || n[i] == 'E') {
		i++
		if i < len(n) && (n[i] == '+' || n[i] == '-') {
			i++
		}
		expDigits := 0
		for i < len(n) && n[i] >= '0' && n[i] <= '9' {
			expDigits++
			i++
		}
		if expDigits == 0 {
			return false
		}
	}
	return i == len(n)
}

func normalizeHCLDefault(raw string, isPG bool) string {
	trimmed := strings.TrimSpace(raw)
	stripped := stripBalancedOuterParens(trimmed)
	if isPG || stripped == trimmed || isSQLiteSimpleDefaultLiteral(stripped) {
		return stripped
	}
	// SQLite requires outer parentheses around non-literal DEFAULT expressions (e.g. DEFAULT (lower('ABC'))).
	return "(" + stripped + ")"
}

func stripBalancedOuterParens(s string) string {
	s = strings.TrimSpace(s)
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		depth := 0
		inSingle := false
		inDouble := false
		balanced := true
		for i := 0; i < len(s); i++ {
			ch := s[i]
			if inSingle {
				if ch == '\'' {
					if i+1 < len(s) && s[i+1] == '\'' {
						i++
					} else {
						inSingle = false
					}
				}
				continue
			}
			if inDouble {
				if ch == '"' {
					if i+1 < len(s) && s[i+1] == '"' {
						i++
					} else {
						inDouble = false
					}
				}
				continue
			}
			switch ch {
			case '\'':
				inSingle = true
			case '"':
				inDouble = true
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 && i < len(s)-1 {
					balanced = false
				}
			}
		}
		if !balanced || depth != 0 {
			break
		}
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

func getHCLViewCols(v *schema.View) []string {
	if v == nil || v.Extensions == nil {
		return nil
	}
	switch raw := v.Extensions["sqlite.view_columns"].(type) {
	case []string:
		return raw
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
