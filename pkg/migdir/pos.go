package migdir

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// SourcePos represents an `-- atlas:pos <target>[type=<kind>] <file>:<line>[-<endLine>][:<col>]`
// (or `# atlas:pos` / `// atlas:pos` in HCL) directive emitted by ORM providers such as
// ariga/atlas-provider-gorm, atlas-provider-typeorm, atlas-provider-doctrine, and entgo.io/ent
// (MIG-14 / REQ-HCL-003 / REQ-LNT-005).
type SourcePos struct {
	Target  string `json:"target"`
	Kind    string `json:"kind,omitempty"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	EndLine int    `json:"end_line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Raw     string `json:"raw"`
}

// ParseAtlasPos extracts and validates all `atlas:pos` directives from SQL (`-- atlas:pos ...`)
// or HCL (`# atlas:pos ...`, `// atlas:pos ...`) content.
var atlasPosNeedle = []byte("atlas:pos")

func ParseAtlasPos(content []byte) ([]SourcePos, error) {
	if !bytes.Contains(content, atlasPosNeedle) {
		return nil, nil
	}
	var out []SourcePos
	rest := content
	for idx := 0; len(rest) > 0; idx++ {
		var lineBytes []byte
		if nl := bytes.IndexByte(rest, '\n'); nl >= 0 {
			lineBytes = rest[:nl]
			rest = rest[nl+1:]
		} else {
			lineBytes = rest
			rest = nil
		}
		if len(lineBytes) > 0 && lineBytes[len(lineBytes)-1] == '\r' {
			lineBytes = lineBytes[:len(lineBytes)-1]
		}
		if !bytes.Contains(lineBytes, atlasPosNeedle) {
			continue
		}
		trimmed := strings.TrimSpace(string(lineBytes))
		var body string
		switch {
		case strings.HasPrefix(trimmed, "--"):
			body = strings.TrimSpace(trimmed[2:])
		case strings.HasPrefix(trimmed, "//"):
			body = strings.TrimSpace(trimmed[2:])
		case strings.HasPrefix(trimmed, "#"):
			body = strings.TrimSpace(trimmed[1:])
		default:
			continue
		}
		if !strings.HasPrefix(body, "atlas:pos") {
			continue
		}
		after := strings.TrimPrefix(body, "atlas:pos")
		if after == "" {
			return nil, fmt.Errorf("atlas:pos inválido na linha %d: esperado '-- atlas:pos <alvo> <arquivo>:<linha>'", idx+1)
		}
		if after[0] != ' ' && after[0] != '\t' {
			// Normal comment starting with a longer word such as "-- atlas:pos-info"
			continue
		}
		pos, err := parsePosPayload(strings.TrimSpace(after), trimmed)
		if err != nil {
			return nil, fmt.Errorf("linha %d: %w", idx+1, err)
		}
		out = append(out, pos)
	}
	return out, nil
}

// PosDirectives extracts all `-- atlas:pos` directives from a migration file.
func (f *File) PosDirectives() ([]SourcePos, error) {
	return ParseAtlasPos(f.Bytes)
}

func parsePosPayload(payload, raw string) (SourcePos, error) {
	// Split into target token and location token (location may contain spaces in file paths
	// only if quoted, otherwise standard whitespace split of first token + remainder).
	spaceIdx := strings.IndexAny(payload, " \t")
	if spaceIdx == -1 {
		return SourcePos{}, fmt.Errorf("atlas:pos incompleto %q: falta <arquivo>:<linha>", payload)
	}
	targetSpec := strings.TrimSpace(payload[:spaceIdx])
	locSpec := strings.TrimSpace(payload[spaceIdx+1:])
	if targetSpec == "" || locSpec == "" {
		return SourcePos{}, fmt.Errorf("atlas:pos incompleto %q: esperado <alvo> <arquivo>:<linha>", payload)
	}

	target, kind, err := parsePosTarget(targetSpec)
	if err != nil {
		return SourcePos{}, err
	}
	file, line, endLine, col, err := parsePosLocation(locSpec)
	if err != nil {
		return SourcePos{}, err
	}
	return SourcePos{
		Target:  target,
		Kind:    kind,
		File:    file,
		Line:    line,
		EndLine: endLine,
		Column:  col,
		Raw:     raw,
	}, nil
}

func parsePosTarget(spec string) (target, kind string, err error) {
	lb := strings.IndexByte(spec, '[')
	if lb == -1 {
		return spec, "", nil
	}
	if !strings.HasSuffix(spec, "]") {
		return "", "", fmt.Errorf("atlas:pos alvo malformado %q: colchete '[' não fechado", spec)
	}
	target = spec[:lb]
	if target == "" {
		return "", "", fmt.Errorf("atlas:pos alvo vazio em %q", spec)
	}
	meta := spec[lb+1 : len(spec)-1]
	if strings.TrimSpace(meta) == "" {
		return "", "", fmt.Errorf("atlas:pos metadado vazio em %q", spec)
	}
	for _, pair := range strings.Split(meta, ",") {
		pair = strings.TrimSpace(pair)
		k, v, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return "", "", fmt.Errorf("atlas:pos metadado inválido %q em %q", pair, spec)
		}
		if strings.TrimSpace(k) == "type" {
			kind = strings.TrimSpace(v)
		}
	}
	if kind == "" {
		return "", "", fmt.Errorf("atlas:pos metadado sem 'type=' em %q", spec)
	}
	return target, kind, nil
}

func parsePosLocation(loc string) (file string, line, endLine, col int, err error) {
	loc = strings.TrimSpace(loc)
	if len(loc) >= 2 && loc[0] == '"' && loc[len(loc)-1] == '"' {
		loc = loc[1 : len(loc)-1]
	}
	// Parse from the right to support Windows drive letters (e.g. C:\path\model.go:12)
	// and optional :col suffix (e.g. models/user.go:12:4) or line range (models/user.go:12-20).
	lastColon := strings.LastIndexByte(loc, ':')
	if lastColon <= 0 || lastColon == len(loc)-1 {
		return "", 0, 0, 0, fmt.Errorf("atlas:pos localização inválida %q: esperado <arquivo>:<linha>", loc)
	}
	part1 := loc[lastColon+1:]
	rest := loc[:lastColon]

	// Check if part1 is a line range (start-end)
	if dash := strings.IndexByte(part1, '-'); dash != -1 {
		startStr, endStr := part1[:dash], part1[dash+1:]
		l, e1 := strconv.Atoi(startStr)
		el, e2 := strconv.Atoi(endStr)
		if e1 != nil || e2 != nil || l <= 0 || el < l {
			return "", 0, 0, 0, fmt.Errorf("atlas:pos intervalo de linhas inválido %q", part1)
		}
		return rest, l, el, 0, nil
	}

	n1, err := strconv.Atoi(part1)
	if err != nil || n1 <= 0 {
		return "", 0, 0, 0, fmt.Errorf("atlas:pos número de linha inválido em %q", loc)
	}

	// Check whether rest also ends with :<line> (meaning n1 was column)
	prevColon := strings.LastIndexByte(rest, ':')
	if prevColon > 0 {
		maybeLine := rest[prevColon+1:]
		if l, lErr := strconv.Atoi(maybeLine); lErr == nil && l > 0 {
			return rest[:prevColon], l, 0, n1, nil
		}
	}
	return rest, n1, 0, 0, nil
}
