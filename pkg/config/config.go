// Package config parses atlas.hcl project configuration files (B3):
// env, variable, locals, --env, --var, --config, getenv(), file(), REQ-CFG blocks,
// and data "external_schema" (strict argv list, no shell, timeout, display command).
// Cloud blocks and unknown fields are rejected with clear errors.
package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

var (
	ErrCloudUnsupported = errors.New("stratum: blocos Atlas Cloud não são suportados (o Stratum opera 100% localmente)")
	ErrUnknownField     = errors.New("stratum: campo ou bloco desconhecido em atlas.hcl")
	ErrEnvNotFound      = errors.New("stratum: ambiente (--env) não encontrado em atlas.hcl")
	ErrExternalSchema   = errors.New("stratum: falha em data \"external_schema\"")
)

const DefaultExternalSchemaTimeout = 30 * time.Second

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	rem := l.limit - l.buf.Len()
	if rem <= 0 {
		l.truncated = true
		return origLen, nil
	}
	if len(p) > rem {
		p = p[:rem]
		l.truncated = true
	}
	_, _ = l.buf.Write(p)
	return origLen, nil
}

func (l *limitedBuffer) Bytes() []byte  { return l.buf.Bytes() }
func (l *limitedBuffer) String() string { return l.buf.String() }

// Project is the parsed representation of an atlas.hcl file.
type Project struct {
	ConfigPath      string
	BaseDir         string
	Envs            map[string]*Env
	ExternalSchemas map[string]*ExternalSchema
	Vars            map[string]string
	DefaultDiff     DiffConfig
	DefaultLint     LintConfig
}

// Env represents an env "<name>" block in atlas.hcl.
type Env struct {
	Name      string
	Src       []string
	URL       string
	Dev       string
	Schemas   []string
	Exclude   []string
	Migration MigrationConfig
	Format    FormatConfig
	Diff      DiffConfig
	Lint      LintConfig
}

type MigrationConfig struct {
	Dir             string
	Format          string
	LockTimeout     string
	RevisionsSchema string
	ExecOrder       string
	Baseline        string
}

type FormatConfig struct {
	SchemaInspect string
	SchemaDiff    string
	MigrateDiff   string
	MigrateApply  string
	MigrateStatus string
	MigrateLint   string
}

type DiffConfig struct {
	SkipDropSchema bool
	SkipDropTable  bool
	SkipDropColumn bool
	SkipDropIndex  bool
	SkipDropFK     bool
	ConcurrentIdx  bool
}

type CustomLintRule struct {
	Code        string
	Description string
	Match       string
	Message     string
	Severity    string // "error" | "warning"
	Dialect     string // optional: "sqlite" | "postgres"
}

type LintConfig struct {
	DestructiveError bool
	DataDependError  bool
	PGError          bool
	Latest           int
	GitDir           string
	GitBase          string
	Rules            []CustomLintRule
}

// ExternalSchema represents data "external_schema" "<name>" in atlas.hcl.
type ExternalSchema struct {
	Name           string
	Program        []string
	WorkingDir     string
	Timeout        time.Duration
	DisplayCommand string
}

// LoadOptions configures how atlas.hcl is loaded.
type LoadOptions struct {
	ConfigPath string
	Vars       map[string]string
	EnvLookup  func(string) (string, bool)
}

func expectString(v cty.Value, field string) (string, error) {
	if v.IsNull() || !v.IsKnown() || v.Type() != cty.String {
		return "", fmt.Errorf("config: %s deve ser string (recebido %s)", field, v.Type().FriendlyName())
	}
	return v.AsString(), nil
}

func expectBool(v cty.Value, field string) (bool, error) {
	if v.IsNull() || !v.IsKnown() || v.Type() != cty.Bool {
		return false, fmt.Errorf("config: %s deve ser booleano (recebido %s)", field, v.Type().FriendlyName())
	}
	return v.True(), nil
}

func expectInt(v cty.Value, field string) (int, error) {
	if v.IsNull() || !v.IsKnown() || v.Type() != cty.Number {
		return 0, fmt.Errorf("config: %s deve ser número inteiro (recebido %s)", field, v.Type().FriendlyName())
	}
	bf := v.AsBigFloat()
	i, acc := bf.Int64()
	if acc != big.Exact {
		return 0, fmt.Errorf("config: %s deve ser número inteiro exato", field)
	}
	return int(i), nil
}

func expectStringList(v cty.Value, field string) ([]string, error) {
	if v.IsNull() || !v.IsKnown() || (!v.Type().IsListType() && !v.Type().IsTupleType() && !v.Type().IsSetType()) {
		return nil, fmt.Errorf("config: %s deve ser lista de strings (recebido %s)", field, v.Type().FriendlyName())
	}
	var out []string
	it := v.ElementIterator()
	for it.Next() {
		_, ev := it.Element()
		if ev.IsNull() || !ev.IsKnown() || ev.Type() != cty.String {
			return nil, fmt.Errorf("config: %s deve conter apenas strings (recebido %s)", field, ev.Type().FriendlyName())
		}
		out = append(out, ev.AsString())
	}
	return out, nil
}

// Load parses an atlas.hcl file (supporting file:// prefix or filesystem path).
func Load(opts LoadOptions) (*Project, error) {
	cfgPath := strings.TrimSpace(opts.ConfigPath)
	if cfgPath == "" {
		cfgPath = "atlas.hcl"
	}
	cfgPath = strings.TrimPrefix(cfgPath, "file://")
	absPath, err := filepath.Abs(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("config: resolve path %q: %w", cfgPath, err)
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("config: read %q: %w", absPath, err)
	}
	return Parse(data, absPath, opts)
}

// Parse parses atlas.hcl content with base directory derived from filename.
func Parse(src []byte, filename string, opts LoadOptions) (*Project, error) {
	file, diags := hclsyntax.ParseConfig(src, filename, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return nil, fmt.Errorf("config: parse %s: %s", filename, diags.Error())
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("config: unexpected body type in %s", filename)
	}
	if len(body.Attributes) > 0 {
		for k := range body.Attributes {
			return nil, fmt.Errorf("%w: atributo de topo %q em %s", ErrUnknownField, k, filename)
		}
	}

	baseDir := filepath.Dir(filename)
	lookupEnv := opts.EnvLookup
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	funcs := buildConfigFunctions(baseDir, lookupEnv)

	proj := &Project{
		ConfigPath:      filename,
		BaseDir:         baseDir,
		Envs:            make(map[string]*Env),
		ExternalSchemas: make(map[string]*ExternalSchema),
		Vars:            make(map[string]string),
	}

	// Pass 1: reject cloud blocks & unknown top-level blocks, parse variables
	varMap := make(map[string]cty.Value)
	evalCtx := &hcl.EvalContext{
		Variables: map[string]cty.Value{},
		Functions: funcs,
	}

	for _, blk := range body.Blocks {
		switch blk.Type {
		case "cloud", "atlas":
			return nil, fmt.Errorf("%w: bloco %q encontrado em %s", ErrCloudUnsupported, blk.Type, filename)
		case "variable":
			if len(blk.Labels) != 1 {
				return nil, fmt.Errorf("config: bloco variable exige 1 nome em %s", filename)
			}
			vname := blk.Labels[0]
			if len(blk.Body.Blocks) > 0 {
				return nil, fmt.Errorf("%w: bloco %q dentro de variable %q", ErrUnknownField, blk.Body.Blocks[0].Type, vname)
			}
			cliVal, hasCLIVal := opts.Vars[vname]
			var defVal cty.Value
			hasDefault := false
			for k, attr := range blk.Body.Attributes {
				switch k {
				case "type":
					// type expression metadata accepted
				case "description":
					v, d := attr.Expr.Value(evalCtx)
					if d.HasErrors() {
						return nil, fmt.Errorf("config: variable %q description: %s", vname, d.Error())
					}
					if _, err := expectString(v, fmt.Sprintf("variable.%s.description", vname)); err != nil {
						return nil, err
					}
				case "default":
					if !hasCLIVal {
						v, d := attr.Expr.Value(evalCtx)
						if d.HasErrors() {
							return nil, fmt.Errorf("config: variable %q default: %s", vname, d.Error())
						}
						defVal = v
					}
					hasDefault = true
				default:
					return nil, fmt.Errorf("%w: campo %q em variable %q", ErrUnknownField, k, vname)
				}
			}
			if _, dup := varMap[vname]; dup {
				return nil, fmt.Errorf("config: variável %q duplicada em %s", vname, filename)
			}
			if hasCLIVal {
				varMap[vname] = cty.StringVal(cliVal)
				proj.Vars[vname] = cliVal
			} else if hasDefault {
				varMap[vname] = defVal
				if !defVal.IsNull() && defVal.IsKnown() && defVal.Type() == cty.String {
					proj.Vars[vname] = defVal.AsString()
				}
			} else {
				return nil, fmt.Errorf("config: variável obrigatória %q não fornecida (use --var %s=...)", vname, vname)
			}
		case "locals", "data", "env", "diff", "lint":
			// handled in subsequent passes
		default:
			return nil, fmt.Errorf("%w: bloco de topo %q em %s", ErrUnknownField, blk.Type, filename)
		}
	}
	evalCtx.Variables["var"] = cty.ObjectVal(varMap)

	// Pass 2: parse locals (supports inter-local references via iterative resolution)
	localMap := make(map[string]cty.Value)
	pendingLocals := make(map[string]*hclsyntax.Attribute)
	for _, blk := range body.Blocks {
		if blk.Type != "locals" {
			continue
		}
		if len(blk.Labels) != 0 {
			return nil, fmt.Errorf("config: bloco locals não aceita labels em %s", filename)
		}
		if len(blk.Body.Blocks) > 0 {
			return nil, fmt.Errorf("%w: bloco %q dentro de locals", ErrUnknownField, blk.Body.Blocks[0].Type)
		}
		for k, attr := range blk.Body.Attributes {
			pendingLocals[k] = attr
		}
	}
	for len(pendingLocals) > 0 {
		evalCtx.Variables["local"] = cty.ObjectVal(localMap)
		progressed := false
		var lastErr error
		for k, attr := range pendingLocals {
			v, d := attr.Expr.Value(evalCtx)
			if d.HasErrors() {
				lastErr = fmt.Errorf("config: local.%s: %s", k, d.Error())
				continue
			}
			localMap[k] = v
			delete(pendingLocals, k)
			progressed = true
		}
		if !progressed {
			return nil, lastErr
		}
	}
	evalCtx.Variables["local"] = cty.ObjectVal(localMap)

	// Pass 3: parse data blocks (data "external_schema" "<name>"; reject cloud data sources)
	extDataVars := make(map[string]cty.Value)
	for _, blk := range body.Blocks {
		if blk.Type != "data" {
			continue
		}
		if len(blk.Labels) != 2 {
			return nil, fmt.Errorf("config: bloco data exige 2 labels (tipo e nome) em %s", filename)
		}
		dtype, dname := blk.Labels[0], blk.Labels[1]
		switch dtype {
		case "remote_dir", "remote_schema", "cloud_schema":
			return nil, fmt.Errorf("%w: data %q %q não é suportado", ErrCloudUnsupported, dtype, dname)
		case "external_schema":
			if _, dup := proj.ExternalSchemas[dname]; dup {
				return nil, fmt.Errorf("config: data %q %q duplicado em %s", dtype, dname, filename)
			}
			ext, err := parseExternalSchema(dname, blk.Body, evalCtx, baseDir)
			if err != nil {
				return nil, err
			}
			proj.ExternalSchemas[dname] = ext
			extDataVars[dname] = cty.ObjectVal(map[string]cty.Value{
				"url": cty.StringVal("external://" + dname),
			})
		default:
			return nil, fmt.Errorf("%w: data %q %q desconhecido em %s", ErrUnknownField, dtype, dname, filename)
		}
	}
	evalCtx.Variables["data"] = cty.ObjectVal(map[string]cty.Value{
		"external_schema": cty.ObjectVal(extDataVars),
	})

	// Pass 3b: parse optional top-level diff and lint blocks
	for _, blk := range body.Blocks {
		switch blk.Type {
		case "diff":
			if len(blk.Labels) != 0 {
				return nil, fmt.Errorf("config: bloco diff de topo não aceita labels em %s", filename)
			}
			if err := parseDiffBlock(blk.Body, evalCtx, "diff", &proj.DefaultDiff); err != nil {
				return nil, err
			}
		case "lint":
			if len(blk.Labels) != 0 {
				return nil, fmt.Errorf("config: bloco lint de topo não aceita labels em %s", filename)
			}
			if err := parseLintBlock(blk.Body, evalCtx, "lint", &proj.DefaultLint); err != nil {
				return nil, err
			}
		}
	}

	// Pass 4: parse env blocks (supporting Atlas for_each = toset([...]) and dynamic name)
	for _, blk := range body.Blocks {
		if blk.Type != "env" {
			continue
		}
		if feAttr, hasForEach := blk.Body.Attributes["for_each"]; hasForEach {
			feVal, d := feAttr.Expr.Value(evalCtx)
			if d.HasErrors() {
				return nil, fmt.Errorf("config: env.for_each: %s", d.Error())
			}
			if feVal.IsNull() || !feVal.IsKnown() || (!feVal.Type().IsSetType() && !feVal.Type().IsListType() && !feVal.Type().IsTupleType() && !feVal.Type().IsMapType() && !feVal.Type().IsObjectType()) {
				return nil, fmt.Errorf("config: env.for_each deve ser conjunto, lista ou mapa")
			}
			it := feVal.ElementIterator()
			for it.Next() {
				ek, ev := it.Element()
				keyVal := ek
				if feVal.Type().IsSetType() {
					keyVal = ev
				}
				childVars := make(map[string]cty.Value, len(evalCtx.Variables)+1)
				for vk, vv := range evalCtx.Variables {
					childVars[vk] = vv
				}
				childVars["each"] = cty.ObjectVal(map[string]cty.Value{
					"key":   keyVal,
					"value": ev,
				})
				childCtx := &hcl.EvalContext{Variables: childVars, Functions: evalCtx.Functions}
				ename := ""
				if nameAttr, hasName := blk.Body.Attributes["name"]; hasName {
					nv, nd := nameAttr.Expr.Value(childCtx)
					if nd.HasErrors() {
						return nil, fmt.Errorf("config: env.name: %s", nd.Error())
					}
					s, err := expectString(nv, "env.name")
					if err != nil {
						return nil, err
					}
					ename = s
				} else if keyVal.Type() == cty.String && keyVal.AsString() != "" {
					ename = keyVal.AsString()
				} else if ev.Type() == cty.String && ev.AsString() != "" {
					ename = ev.AsString()
				} else if len(blk.Labels) == 1 {
					ename = blk.Labels[0]
				}
				if ename == "" {
					return nil, fmt.Errorf("config: bloco env com for_each exige atributo name ou valor string em %s", filename)
				}
				envObj, err := parseEnvBlock(ename, blk.Body, childCtx, proj.DefaultDiff, proj.DefaultLint)
				if err != nil {
					return nil, err
				}
				if _, dup := proj.Envs[ename]; dup {
					return nil, fmt.Errorf("config: bloco env %q duplicado em %s", ename, filename)
				}
				proj.Envs[ename] = envObj
			}
			continue
		}
		if len(blk.Labels) != 1 {
			return nil, fmt.Errorf("config: bloco env exige 1 nome em %s", filename)
		}
		ename := blk.Labels[0]
		envObj, err := parseEnvBlock(ename, blk.Body, evalCtx, proj.DefaultDiff, proj.DefaultLint)
		if err != nil {
			return nil, err
		}
		if _, dup := proj.Envs[ename]; dup {
			return nil, fmt.Errorf("config: bloco env %q duplicado em %s", ename, filename)
		}
		proj.Envs[ename] = envObj
	}

	return proj, nil
}

func parseExternalSchema(name string, body *hclsyntax.Body, ectx *hcl.EvalContext, baseDir string) (*ExternalSchema, error) {
	if len(body.Blocks) > 0 {
		return nil, fmt.Errorf("%w: bloco %q em data \"external_schema\" %q", ErrUnknownField, body.Blocks[0].Type, name)
	}
	ext := &ExternalSchema{
		Name:    name,
		Timeout: DefaultExternalSchemaTimeout,
	}
	for k, attr := range body.Attributes {
		v, d := attr.Expr.Value(ectx)
		if d.HasErrors() {
			return nil, fmt.Errorf("%w: %s.%s: %s", ErrExternalSchema, name, k, d.Error())
		}
		switch k {
		case "program":
			argv, err := expectStringList(v, fmt.Sprintf("data.external_schema.%s.program", name))
			if err != nil {
				return nil, fmt.Errorf("%w: %q program deve ser lista argv de strings (ex: [\"python3\", \"gen.py\"]), sem shell", ErrExternalSchema, name)
			}
			if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
				return nil, fmt.Errorf("%w: %q program não pode ser vazio", ErrExternalSchema, name)
			}
			ext.Program = argv
		case "working_dir":
			wd, err := expectString(v, fmt.Sprintf("data.external_schema.%s.working_dir", name))
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrExternalSchema, err)
			}
			if wd != "" && !filepath.IsAbs(wd) {
				wd = filepath.Join(baseDir, wd)
			}
			ext.WorkingDir = wd
		case "timeout":
			ts, err := expectString(v, fmt.Sprintf("data.external_schema.%s.timeout", name))
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrExternalSchema, err)
			}
			dur, err := time.ParseDuration(ts)
			if err != nil || dur <= 0 {
				return nil, fmt.Errorf("%w: %q timeout inválido %q", ErrExternalSchema, name, ts)
			}
			ext.Timeout = dur
		default:
			return nil, fmt.Errorf("%w: campo %q em data \"external_schema\" %q", ErrUnknownField, k, name)
		}
	}
	if len(ext.Program) == 0 {
		return nil, fmt.Errorf("%w: %q requer o campo program", ErrExternalSchema, name)
	}
	ext.DisplayCommand = formatDisplayCommand(ext.Program)
	return ext, nil
}

func formatDisplayCommand(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		if strings.ContainsAny(a, " \t\n\"'") {
			quoted[i] = fmt.Sprintf("%q", a)
		} else {
			quoted[i] = a
		}
	}
	return strings.Join(quoted, " ")
}

// Run executes the external_schema argv list directly (NO shell), with timeout,
// returning its stdout SQL bytes.
func (e *ExternalSchema) Run(ctx context.Context) ([]byte, error) {
	if len(e.Program) == 0 {
		return nil, fmt.Errorf("%w: empty program", ErrExternalSchema)
	}
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = DefaultExternalSchemaTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, e.Program[0], e.Program[1:]...)
	configureProcessGroup(cmd)
	if e.WorkingDir != "" {
		cmd.Dir = e.WorkingDir
	}
	const (
		maxExternalStdout = 32 << 20 // 32 MiB
		maxExternalStderr = 1 << 20  // 1 MiB
	)
	stdout := &limitedBuffer{limit: maxExternalStdout}
	stderr := &limitedBuffer{limit: maxExternalStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: comando %s excedeu timeout de %s", ErrExternalSchema, e.DisplayCommand, timeout)
		}
		return nil, fmt.Errorf("%w: comando %s falhou: %v (stderr: %s)", ErrExternalSchema, e.DisplayCommand, err, strings.TrimSpace(stderr.String()))
	}
	if stdout.truncated {
		return nil, fmt.Errorf("%w: saída stdout do comando %s excedeu limite de %d bytes", ErrExternalSchema, e.DisplayCommand, maxExternalStdout)
	}
	return stdout.Bytes(), nil
}

func parseEnvBlock(name string, body *hclsyntax.Body, ectx *hcl.EvalContext, defDiff DiffConfig, defLint LintConfig) (*Env, error) {
	envLint := defLint
	if len(defLint.Rules) > 0 {
		envLint.Rules = append([]CustomLintRule(nil), defLint.Rules...)
	}
	env := &Env{Name: name, Diff: defDiff, Lint: envLint}
	for k, attr := range body.Attributes {
		if k == "for_each" || k == "name" {
			continue
		}
		v, d := attr.Expr.Value(ectx)
		if d.HasErrors() {
			return nil, fmt.Errorf("config: env.%s.%s: %s", name, k, d.Error())
		}
		field := fmt.Sprintf("env.%s.%s", name, k)
		switch k {
		case "src":
			if !v.IsNull() && v.IsKnown() && v.Type() == cty.String {
				env.Src = []string{v.AsString()}
			} else {
				list, err := expectStringList(v, field)
				if err != nil {
					return nil, fmt.Errorf("config: env.%s.src deve ser string ou lista de strings", name)
				}
				env.Src = list
			}
		case "url":
			s, err := expectString(v, field)
			if err != nil {
				return nil, err
			}
			env.URL = s
		case "dev":
			s, err := expectString(v, field)
			if err != nil {
				return nil, err
			}
			env.Dev = s
		case "schemas":
			list, err := expectStringList(v, field)
			if err != nil {
				return nil, err
			}
			env.Schemas = list
		case "exclude":
			list, err := expectStringList(v, field)
			if err != nil {
				return nil, err
			}
			env.Exclude = list
		default:
			return nil, fmt.Errorf("%w: campo %q em env %q", ErrUnknownField, k, name)
		}
	}

	for _, sub := range body.Blocks {
		switch sub.Type {
		case "cloud", "atlas":
			return nil, fmt.Errorf("%w: bloco %q dentro de env %q", ErrCloudUnsupported, sub.Type, name)
		case "migration":
			if len(sub.Body.Blocks) > 0 {
				return nil, fmt.Errorf("%w: sub-bloco %q em env.%s.migration", ErrUnknownField, sub.Body.Blocks[0].Type, name)
			}
			for k, attr := range sub.Body.Attributes {
				v, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return nil, fmt.Errorf("config: env.%s.migration.%s: %s", name, k, d.Error())
				}
				s, err := expectString(v, fmt.Sprintf("env.%s.migration.%s", name, k))
				if err != nil {
					return nil, err
				}
				switch k {
				case "dir":
					env.Migration.Dir = s
				case "format":
					env.Migration.Format = s
				case "lock_timeout":
					env.Migration.LockTimeout = s
				case "revisions_schema":
					env.Migration.RevisionsSchema = s
				case "exec_order":
					env.Migration.ExecOrder = s
				case "baseline":
					env.Migration.Baseline = s
				default:
					return nil, fmt.Errorf("%w: campo %q em env.%s.migration", ErrUnknownField, k, name)
				}
			}
		case "format":
			for k := range sub.Body.Attributes {
				return nil, fmt.Errorf("%w: campo %q em env.%s.format", ErrUnknownField, k, name)
			}
			for _, fsub := range sub.Body.Blocks {
				if len(fsub.Body.Blocks) > 0 {
					return nil, fmt.Errorf("%w: sub-bloco %q em env.%s.format.%s", ErrUnknownField, fsub.Body.Blocks[0].Type, name, fsub.Type)
				}
				switch fsub.Type {
				case "schema":
					for k, attr := range fsub.Body.Attributes {
						v, d := attr.Expr.Value(ectx)
						if d.HasErrors() {
							return nil, fmt.Errorf("config: env.%s.format.schema.%s: %s", name, k, d.Error())
						}
						s, err := expectString(v, fmt.Sprintf("env.%s.format.schema.%s", name, k))
						if err != nil {
							return nil, err
						}
						switch k {
						case "inspect":
							env.Format.SchemaInspect = s
						case "diff":
							env.Format.SchemaDiff = s
						default:
							return nil, fmt.Errorf("%w: campo %q em env.%s.format.schema", ErrUnknownField, k, name)
						}
					}
				case "migrate":
					for k, attr := range fsub.Body.Attributes {
						v, d := attr.Expr.Value(ectx)
						if d.HasErrors() {
							return nil, fmt.Errorf("config: env.%s.format.migrate.%s: %s", name, k, d.Error())
						}
						s, err := expectString(v, fmt.Sprintf("env.%s.format.migrate.%s", name, k))
						if err != nil {
							return nil, err
						}
						switch k {
						case "diff":
							env.Format.MigrateDiff = s
						case "apply":
							env.Format.MigrateApply = s
						case "status":
							env.Format.MigrateStatus = s
						case "lint":
							env.Format.MigrateLint = s
						default:
							return nil, fmt.Errorf("%w: campo %q em env.%s.format.migrate", ErrUnknownField, k, name)
						}
					}
				default:
					return nil, fmt.Errorf("%w: bloco %q em env.%s.format", ErrUnknownField, fsub.Type, name)
				}
			}
		case "diff":
			if err := parseDiffBlock(sub.Body, ectx, fmt.Sprintf("env.%s.diff", name), &env.Diff); err != nil {
				return nil, err
			}
		case "lint":
			if err := parseLintBlock(sub.Body, ectx, fmt.Sprintf("env.%s.lint", name), &env.Lint); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("%w: bloco %q em env %q", ErrUnknownField, sub.Type, name)
		}
	}

	return env, nil
}

// GetEnv returns the named environment or ErrEnvNotFound.
func (p *Project) GetEnv(name string) (*Env, error) {
	if p == nil {
		return nil, ErrEnvNotFound
	}
	e, ok := p.Envs[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrEnvNotFound, name)
	}
	return e, nil
}

func parseDiffBlock(body *hclsyntax.Body, ectx *hcl.EvalContext, prefix string, dst *DiffConfig) error {
	for k := range body.Attributes {
		return fmt.Errorf("%w: campo %q em %s", ErrUnknownField, k, prefix)
	}
	for _, dsub := range body.Blocks {
		if len(dsub.Body.Blocks) > 0 {
			return fmt.Errorf("%w: sub-bloco %q em %s.%s", ErrUnknownField, dsub.Body.Blocks[0].Type, prefix, dsub.Type)
		}
		switch dsub.Type {
		case "skip":
			for k, attr := range dsub.Body.Attributes {
				v, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return fmt.Errorf("config: %s.skip.%s: %s", prefix, k, d.Error())
				}
				b, err := expectBool(v, fmt.Sprintf("%s.skip.%s", prefix, k))
				if err != nil {
					return err
				}
				switch k {
				case "drop_schema":
					dst.SkipDropSchema = b
				case "drop_table":
					dst.SkipDropTable = b
				case "drop_column":
					dst.SkipDropColumn = b
				case "drop_index":
					dst.SkipDropIndex = b
				case "drop_foreign_key":
					dst.SkipDropFK = b
				default:
					return fmt.Errorf("%w: campo %q em %s.skip", ErrUnknownField, k, prefix)
				}
			}
		case "concurrent_index":
			anyEnabled := len(dsub.Body.Attributes) == 0
			for k, attr := range dsub.Body.Attributes {
				v, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return fmt.Errorf("config: %s.concurrent_index.%s: %s", prefix, k, d.Error())
				}
				switch k {
				case "create", "drop":
					b, err := expectBool(v, fmt.Sprintf("%s.concurrent_index.%s", prefix, k))
					if err != nil {
						return err
					}
					if b {
						anyEnabled = true
					}
				default:
					return fmt.Errorf("%w: campo %q em %s.concurrent_index", ErrUnknownField, k, prefix)
				}
			}
			dst.ConcurrentIdx = anyEnabled
		default:
			return fmt.Errorf("%w: bloco %q em %s", ErrUnknownField, dsub.Type, prefix)
		}
	}
	return nil
}

func parseLintBlock(body *hclsyntax.Body, ectx *hcl.EvalContext, prefix string, dst *LintConfig) error {
	for k, attr := range body.Attributes {
		v, d := attr.Expr.Value(ectx)
		if d.HasErrors() {
			return fmt.Errorf("config: %s.%s: %s", prefix, k, d.Error())
		}
		switch k {
		case "latest":
			iv, err := expectInt(v, fmt.Sprintf("%s.%s", prefix, k))
			if err != nil {
				return err
			}
			if iv < 0 {
				return fmt.Errorf("config: %s.latest não pode ser negativo (%d)", prefix, iv)
			}
			dst.Latest = iv
		default:
			return fmt.Errorf("%w: campo %q em %s", ErrUnknownField, k, prefix)
		}
	}
	for _, lsub := range body.Blocks {
		if len(lsub.Body.Blocks) > 0 {
			return fmt.Errorf("%w: sub-bloco %q em %s.%s", ErrUnknownField, lsub.Body.Blocks[0].Type, prefix, lsub.Type)
		}
		switch lsub.Type {
		case "destructive":
			for k, attr := range lsub.Body.Attributes {
				v, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return fmt.Errorf("config: %s.destructive.%s: %s", prefix, k, d.Error())
				}
				if k == "error" {
					b, err := expectBool(v, fmt.Sprintf("%s.destructive.%s", prefix, k))
					if err != nil {
						return err
					}
					dst.DestructiveError = b
				} else {
					return fmt.Errorf("%w: campo %q em %s.destructive", ErrUnknownField, k, prefix)
				}
			}
		case "data_depend":
			for k, attr := range lsub.Body.Attributes {
				v, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return fmt.Errorf("config: %s.data_depend.%s: %s", prefix, k, d.Error())
				}
				if k == "error" {
					b, err := expectBool(v, fmt.Sprintf("%s.data_depend.%s", prefix, k))
					if err != nil {
						return err
					}
					dst.DataDependError = b
				} else {
					return fmt.Errorf("%w: campo %q em %s.data_depend", ErrUnknownField, k, prefix)
				}
			}
		case "pg":
			for k, attr := range lsub.Body.Attributes {
				v, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return fmt.Errorf("config: %s.pg.%s: %s", prefix, k, d.Error())
				}
				if k == "error" {
					b, err := expectBool(v, fmt.Sprintf("%s.pg.%s", prefix, k))
					if err != nil {
						return err
					}
					dst.PGError = b
				} else {
					return fmt.Errorf("%w: campo %q em %s.pg", ErrUnknownField, k, prefix)
				}
			}
		case "rule":
			if len(lsub.Labels) != 1 || strings.TrimSpace(lsub.Labels[0]) == "" {
				return fmt.Errorf("config: %s.rule exige 1 label com o código da regra (ex.: rule \"CUST01\" { ... })", prefix)
			}
			rule := CustomLintRule{
				Code:     strings.TrimSpace(lsub.Labels[0]),
				Severity: "warning",
			}
			var hasSeverity, hasError bool
			for k, attr := range lsub.Body.Attributes {
				v, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return fmt.Errorf("config: %s.rule.%s.%s: %s", prefix, rule.Code, k, d.Error())
				}
				switch k {
				case "description":
					sv, err := expectString(v, fmt.Sprintf("%s.rule.%s.%s", prefix, rule.Code, k))
					if err != nil {
						return err
					}
					rule.Description = sv
				case "match":
					sv, err := expectString(v, fmt.Sprintf("%s.rule.%s.%s", prefix, rule.Code, k))
					if err != nil {
						return err
					}
					rule.Match = sv
				case "message":
					sv, err := expectString(v, fmt.Sprintf("%s.rule.%s.%s", prefix, rule.Code, k))
					if err != nil {
						return err
					}
					rule.Message = sv
				case "severity":
					sv, err := expectString(v, fmt.Sprintf("%s.rule.%s.%s", prefix, rule.Code, k))
					if err != nil {
						return err
					}
					low := strings.ToLower(strings.TrimSpace(sv))
					if low != "error" && low != "warning" {
						return fmt.Errorf("config: %s.rule.%s.severity inválido %q (use error ou warning)", prefix, rule.Code, sv)
					}
					rule.Severity = low
					hasSeverity = true
				case "error":
					b, err := expectBool(v, fmt.Sprintf("%s.rule.%s.%s", prefix, rule.Code, k))
					if err != nil {
						return err
					}
					if b {
						rule.Severity = "error"
					} else {
						rule.Severity = "warning"
					}
					hasError = true
				case "dialect":
					sv, err := expectString(v, fmt.Sprintf("%s.rule.%s.%s", prefix, rule.Code, k))
					if err != nil {
						return err
					}
					rule.Dialect = strings.ToLower(strings.TrimSpace(sv))
				default:
					return fmt.Errorf("%w: campo %q em %s.rule.%s", ErrUnknownField, k, prefix, rule.Code)
				}
			}
			if hasSeverity && hasError {
				return fmt.Errorf("config: %s.rule.%s não pode definir severity e error ao mesmo tempo", prefix, rule.Code)
			}
			if strings.TrimSpace(rule.Match) == "" {
				return fmt.Errorf("config: %s.rule.%s exige atributo match não vazio", prefix, rule.Code)
			}
			if _, err := regexp.Compile(rule.Match); err != nil {
				return fmt.Errorf("config: %s.rule.%s.match regex inválido %q: %w", prefix, rule.Code, rule.Match, err)
			}
			switch rule.Dialect {
			case "", "sqlite", "postgres":
			case "sqlite3":
				rule.Dialect = "sqlite"
			case "pg", "postgresql":
				rule.Dialect = "postgres"
			default:
				return fmt.Errorf("config: %s.rule.%s.dialect inválido %q (use sqlite ou postgres)", prefix, rule.Code, rule.Dialect)
			}
			if strings.TrimSpace(rule.Message) == "" {
				if rule.Description != "" {
					rule.Message = rule.Description
				} else {
					rule.Message = fmt.Sprintf("custom lint rule %s violated", rule.Code)
				}
			}
			dst.Rules = append(dst.Rules, rule)
		case "git":
			for k, attr := range lsub.Body.Attributes {
				v, d := attr.Expr.Value(ectx)
				if d.HasErrors() {
					return fmt.Errorf("config: %s.git.%s: %s", prefix, k, d.Error())
				}
				s, err := expectString(v, fmt.Sprintf("%s.git.%s", prefix, k))
				if err != nil {
					return err
				}
				switch k {
				case "dir":
					dst.GitDir = s
				case "base":
					dst.GitBase = s
				default:
					return fmt.Errorf("%w: campo %q em %s.git", ErrUnknownField, k, prefix)
				}
			}
		default:
			return fmt.Errorf("%w: bloco %q em %s", ErrUnknownField, lsub.Type, prefix)
		}
	}
	return nil
}
