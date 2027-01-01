package config

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/zclconf/go-cty/cty"
)

// decodeYAMLToCty parses a YAML 1.2 document into a cty.Value without external dependencies.
// Supports block and flow mappings/sequences, single/double-quoted and plain scalars,
// literal (|) and folded (>) block scalars, comments, booleans, integers, floats, and null.
func decodeYAMLToCty(src string) (cty.Value, error) {
	p := &yamlParser{lines: splitYAMLLines(src)}
	p.skipBlankAndComments()
	if p.pos >= len(p.lines) {
		return cty.NullVal(cty.DynamicPseudoType), nil
	}
	// Skip optional document start marker "---"
	if strings.TrimSpace(p.lines[p.pos]) == "---" {
		p.pos++
		p.skipBlankAndComments()
		if p.pos >= len(p.lines) {
			return cty.NullVal(cty.DynamicPseudoType), nil
		}
	}
	val, err := p.parseBlock(-1)
	if err != nil {
		return cty.NilVal, err
	}
	p.skipBlankAndComments()
	if p.pos < len(p.lines) && strings.TrimSpace(p.lines[p.pos]) == "..." {
		p.pos++
		p.skipBlankAndComments()
	}
	if p.pos < len(p.lines) {
		return cty.NilVal, fmt.Errorf("yamldecode: unexpected trailing content at line %d: %q", p.pos+1, strings.TrimSpace(p.lines[p.pos]))
	}
	return goToCty(val)
}

func splitYAMLLines(src string) []string {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.ReplaceAll(src, "\r", "\n")
	return strings.Split(src, "\n")
}

type yamlParser struct {
	lines []string
	pos   int
}

func (p *yamlParser) skipBlankAndComments() {
	for p.pos < len(p.lines) {
		trimmed := strings.TrimSpace(p.lines[p.pos])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			p.pos++
			continue
		}
		break
	}
}

func countIndent(line string) (int, error) {
	n := 0
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' {
			n++
		} else if line[i] == '\t' {
			return 0, fmt.Errorf("yamldecode: tab character not allowed for indentation")
		} else {
			break
		}
	}
	return n, nil
}

func (p *yamlParser) parseBlock(parentIndent int) (any, error) {
	p.skipBlankAndComments()
	if p.pos >= len(p.lines) {
		return nil, nil
	}
	line := p.lines[p.pos]
	indent, err := countIndent(line)
	if err != nil {
		return nil, fmt.Errorf("line %d: %w", p.pos+1, err)
	}
	if indent <= parentIndent {
		return nil, nil
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "..." {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		flowText := p.consumeFlow(indent)
		return parseFlowValue(flowText)
	}
	if trimmed == "-" || strings.HasPrefix(trimmed, "- ") {
		return p.parseSequence(indent)
	}
	if _, _, ok := splitMappingLine(trimmed); ok {
		return p.parseMapping(indent)
	}
	// Single scalar line
	p.pos++
	return parseScalar(stripInlineComment(trimmed))
}

func (p *yamlParser) consumeFlowFrom(firstChunk string) string {
	var sb strings.Builder
	depth := 0
	inSingle := false
	inDouble := false
	escaped := false

	feed := func(line string) {
		if sb.Len() > 0 {
			sb.WriteByte(' ')
		}
		for i := 0; i < len(line); i++ {
			ch := line[i]
			if inDouble {
				sb.WriteByte(ch)
				if escaped {
					escaped = false
				} else if ch == '\\' {
					escaped = true
				} else if ch == '"' {
					inDouble = false
				}
				continue
			}
			if inSingle {
				sb.WriteByte(ch)
				if ch == '\'' {
					if i+1 < len(line) && line[i+1] == '\'' {
						sb.WriteByte('\'')
						i++
					} else {
						inSingle = false
					}
				}
				continue
			}
			if ch == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				break
			}
			if ch == '"' {
				inDouble = true
			} else if ch == '\'' {
				inSingle = true
			} else if ch == '{' || ch == '[' {
				depth++
			} else if ch == '}' || ch == ']' {
				depth--
			}
			sb.WriteByte(ch)
		}
	}

	feed(strings.TrimSpace(firstChunk))
	for (depth > 0 || inSingle || inDouble) && p.pos < len(p.lines) {
		line := strings.TrimSpace(p.lines[p.pos])
		p.pos++
		feed(line)
	}
	return strings.TrimSpace(sb.String())
}

func (p *yamlParser) consumeFlow(baseIndent int) string {
	_ = baseIndent
	if p.pos >= len(p.lines) {
		return ""
	}
	first := p.lines[p.pos]
	p.pos++
	return p.consumeFlowFrom(first)
}

func (p *yamlParser) parseSequence(seqIndent int) ([]any, error) {
	var items []any
	for {
		p.skipBlankAndComments()
		if p.pos >= len(p.lines) {
			break
		}
		line := p.lines[p.pos]
		indent, err := countIndent(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", p.pos+1, err)
		}
		if indent < seqIndent {
			break
		}
		if indent > seqIndent {
			return nil, fmt.Errorf("yamldecode: unexpected indentation at line %d", p.pos+1)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed != "-" && !strings.HasPrefix(trimmed, "- ") {
			break
		}
		rest := ""
		if len(trimmed) > 1 {
			rest = strings.TrimSpace(trimmed[1:])
		}
		p.pos++

		if rest == "" || strings.HasPrefix(rest, "#") {
			val, err := p.parseBlock(seqIndent)
			if err != nil {
				return nil, err
			}
			items = append(items, val)
			continue
		}
		if rest == "|" || rest == "|-" || rest == ">" || rest == ">-" {
			s, err := p.parseBlockScalar(seqIndent, rest)
			if err != nil {
				return nil, err
			}
			items = append(items, s)
			continue
		}
		if strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "[") {
			flowText := p.consumeFlowFrom(rest)
			val, err := parseFlowValue(flowText)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", p.pos, err)
			}
			items = append(items, val)
			continue
		}
		// Inline mapping inside sequence item: "- key: val"
		if k, v, ok := splitMappingLine(rest); ok {
			m := make(map[string]any)
			keyStr, err := parseKey(k)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", p.pos, err)
			}
			itemIndent := seqIndent + 2
			if idx := strings.Index(line[seqIndent+1:], rest); idx >= 0 {
				itemIndent = seqIndent + 1 + idx
			}
			val, err := p.parseMappingValue(v, itemIndent)
			if err != nil {
				return nil, err
			}
			m[keyStr] = val
			// Parse any additional sibling keys at itemIndent
			if err := p.parseMappingEntriesInto(m, itemIndent); err != nil {
				return nil, err
			}
			items = append(items, m)
			continue
		}
		val, err := parseScalar(stripInlineComment(rest))
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", p.pos, err)
		}
		items = append(items, val)
	}
	return items, nil
}

func (p *yamlParser) parseMapping(mapIndent int) (map[string]any, error) {
	m := make(map[string]any)
	if err := p.parseMappingEntriesInto(m, mapIndent); err != nil {
		return nil, err
	}
	return m, nil
}

func (p *yamlParser) parseMappingEntriesInto(m map[string]any, mapIndent int) error {
	for {
		p.skipBlankAndComments()
		if p.pos >= len(p.lines) {
			break
		}
		line := p.lines[p.pos]
		indent, err := countIndent(line)
		if err != nil {
			return fmt.Errorf("line %d: %w", p.pos+1, err)
		}
		if indent < mapIndent {
			break
		}
		if indent > mapIndent {
			return fmt.Errorf("yamldecode: unexpected indentation at line %d", p.pos+1)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "..." || trimmed == "---" {
			break
		}
		k, v, ok := splitMappingLine(trimmed)
		if !ok {
			return fmt.Errorf("yamldecode: expected 'key: value' at line %d, got %q", p.pos+1, trimmed)
		}
		keyStr, err := parseKey(k)
		if err != nil {
			return fmt.Errorf("line %d: %w", p.pos+1, err)
		}
		p.pos++
		val, err := p.parseMappingValue(v, mapIndent)
		if err != nil {
			return err
		}
		if _, exists := m[keyStr]; exists {
			return fmt.Errorf("yamldecode: duplicate key %q at line %d", keyStr, p.pos)
		}
		m[keyStr] = val
	}
	return nil
}

func (p *yamlParser) parseMappingValue(rawVal string, mapIndent int) (any, error) {
	v := strings.TrimSpace(rawVal)
	if v == "" || strings.HasPrefix(v, "#") {
		// Nested block (mapping or sequence) or null
		p.skipBlankAndComments()
		if p.pos >= len(p.lines) {
			return nil, nil
		}
		nextIndent, err := countIndent(p.lines[p.pos])
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", p.pos+1, err)
		}
		nextTrim := strings.TrimSpace(p.lines[p.pos])
		// YAML allows block sequence at same indent as parent mapping key
		if nextIndent == mapIndent && (nextTrim == "-" || strings.HasPrefix(nextTrim, "- ")) {
			return p.parseSequence(nextIndent)
		}
		if nextIndent <= mapIndent {
			return nil, nil
		}
		return p.parseBlock(mapIndent)
	}
	if v == "|" || v == "|-" || v == ">" || v == ">-" {
		return p.parseBlockScalar(mapIndent, v)
	}
	if strings.HasPrefix(v, "{") || strings.HasPrefix(v, "[") {
		cleaned := stripInlineComment(v)
		if isBalancedFlow(cleaned) {
			return parseFlowValue(cleaned)
		}
		flowText := p.consumeFlowFrom(v)
		return parseFlowValue(flowText)
	}
	return parseScalar(stripInlineComment(v))
}

func (p *yamlParser) parseBlockScalar(parentIndent int, style string) (string, error) {
	var collected []string
	blockIndent := -1
	for p.pos < len(p.lines) {
		line := p.lines[p.pos]
		if strings.TrimSpace(line) == "" {
			collected = append(collected, "")
			p.pos++
			continue
		}
		indent, err := countIndent(line)
		if err != nil {
			return "", fmt.Errorf("line %d: %w", p.pos+1, err)
		}
		if indent <= parentIndent {
			break
		}
		if blockIndent == -1 {
			blockIndent = indent
		}
		if indent < blockIndent {
			break
		}
		collected = append(collected, line[blockIndent:])
		p.pos++
	}
	// Trim trailing empty lines
	for len(collected) > 0 && collected[len(collected)-1] == "" {
		collected = collected[:len(collected)-1]
	}
	var out string
	if strings.HasPrefix(style, "|") {
		out = strings.Join(collected, "\n")
	} else {
		// Folded ">"
		var parts []string
		var para []string
		for _, l := range collected {
			if l == "" {
				if len(para) > 0 {
					parts = append(parts, strings.Join(para, " "))
					para = nil
				}
				parts = append(parts, "")
			} else {
				para = append(para, l)
			}
		}
		if len(para) > 0 {
			parts = append(parts, strings.Join(para, " "))
		}
		out = strings.Join(parts, "\n")
	}
	if !strings.HasSuffix(style, "-") && out != "" {
		out += "\n"
	}
	return out, nil
}

func splitMappingLine(line string) (string, string, bool) {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inDouble {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if ch == '"' {
			inDouble = true
		} else if ch == '\'' {
			inSingle = true
		} else if ch == ':' {
			if i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t' {
				key := strings.TrimSpace(line[:i])
				if key == "" {
					return "", "", false
				}
				val := ""
				if i+1 < len(line) {
					val = strings.TrimSpace(line[i+1:])
				}
				return key, val, true
			}
		}
	}
	return "", "", false
}

func stripInlineComment(s string) string {
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inDouble {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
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
		if ch == '"' {
			inDouble = true
		} else if ch == '\'' {
			inSingle = true
		} else if ch == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

func isBalancedFlow(s string) bool {
	depth := 0
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inDouble {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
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
		if ch == '"' {
			inDouble = true
		} else if ch == '\'' {
			inSingle = true
		} else if ch == '{' || ch == '[' {
			depth++
		} else if ch == '}' || ch == ']' {
			depth--
		}
	}
	return depth == 0 && !inSingle && !inDouble
}

func parseKey(raw string) (string, error) {
	v, err := parseScalar(raw)
	if err != nil {
		return "", err
	}
	if v == nil {
		return "null", nil
	}
	return fmt.Sprintf("%v", v), nil
}

func parseScalar(s string) (any, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" || s == "Null" || s == "NULL" || s == "~" {
		return nil, nil
	}
	if len(s) >= 2 && s[0] == '"' {
		if s[len(s)-1] != '"' {
			return nil, fmt.Errorf("yamldecode: unterminated double-quoted string %q", s)
		}
		norm := normalizeYAMLDoubleQuoted(s)
		unq, err := strconv.Unquote(norm)
		if err != nil {
			return nil, fmt.Errorf("yamldecode: invalid double-quoted string %q: %w", s, err)
		}
		return unq, nil
	}
	if len(s) >= 2 && s[0] == '\'' {
		if s[len(s)-1] != '\'' {
			return nil, fmt.Errorf("yamldecode: unterminated single-quoted string %q", s)
		}
		inner := s[1 : len(s)-1]
		return strings.ReplaceAll(inner, "''", "'"), nil
	}
	if s == "true" || s == "True" || s == "TRUE" {
		return true, nil
	}
	if s == "false" || s == "False" || s == "FALSE" {
		return false, nil
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		if iv, err := strconv.ParseInt(s[2:], 16, 64); err == nil {
			return iv, nil
		}
	} else if strings.HasPrefix(s, "0o") || strings.HasPrefix(s, "0O") {
		if iv, err := strconv.ParseInt(s[2:], 8, 64); err == nil {
			return iv, nil
		}
	} else if isCanonicalDecimalInt(s) {
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
			return iv, nil
		}
	} else if isLeadingZeroDigits(s) {
		// YAML 1.2 Core Schema: leading-zero digit sequences (e.g. 0123) are strings, never octal.
		return s, nil
	}
	if fv, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) {
		return fv, nil
	}
	return s, nil
}

func parseFlowValue(s string) (any, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if strings.HasPrefix(s, "[") {
		if !strings.HasSuffix(s, "]") {
			return nil, fmt.Errorf("yamldecode: unterminated flow sequence %q", s)
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return []any{}, nil
		}
		parts, err := splitFlowItems(inner)
		if err != nil {
			return nil, err
		}
		out := make([]any, 0, len(parts))
		for _, part := range parts {
			v, err := parseFlowValue(part)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	if strings.HasPrefix(s, "{") {
		if !strings.HasSuffix(s, "}") {
			return nil, fmt.Errorf("yamldecode: unterminated flow mapping %q", s)
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return map[string]any{}, nil
		}
		parts, err := splitFlowItems(inner)
		if err != nil {
			return nil, err
		}
		out := make(map[string]any, len(parts))
		for _, part := range parts {
			k, v, ok := splitMappingLine(part)
			if !ok {
				return nil, fmt.Errorf("yamldecode: invalid flow mapping entry %q", part)
			}
			keyStr, err := parseKey(k)
			if err != nil {
				return nil, err
			}
			val, err := parseFlowValue(v)
			if err != nil {
				return nil, err
			}
			if _, exists := out[keyStr]; exists {
				return nil, fmt.Errorf("yamldecode: duplicate key %q in flow mapping", keyStr)
			}
			out[keyStr] = val
		}
		return out, nil
	}
	return parseScalar(s)
}

func splitFlowItems(s string) ([]string, error) {
	var parts []string
	depth := 0
	inSingle := false
	inDouble := false
	escaped := false
	start := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inDouble {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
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
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("yamldecode: unexpected closing bracket %q", ch)
			}
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	if depth != 0 || inSingle || inDouble {
		return nil, fmt.Errorf("yamldecode: unterminated flow structure in %q", s)
	}
	tail := strings.TrimSpace(s[start:])
	if tail != "" {
		parts = append(parts, tail)
	}
	return parts, nil
}

func goToCty(v any) (cty.Value, error) {
	switch x := v.(type) {
	case nil:
		return cty.NullVal(cty.DynamicPseudoType), nil
	case bool:
		return cty.BoolVal(x), nil
	case int64:
		return cty.NumberIntVal(x), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return cty.NilVal, fmt.Errorf("yamldecode: non-finite float %v is not representable in HCL", x)
		}
		bf := new(big.Float).SetFloat64(x)
		return cty.NumberVal(bf), nil
	case string:
		return cty.StringVal(x), nil
	case []any:
		if len(x) == 0 {
			return cty.EmptyTupleVal, nil
		}
		vals := make([]cty.Value, len(x))
		for i, item := range x {
			cv, err := goToCty(item)
			if err != nil {
				return cty.NilVal, err
			}
			vals[i] = cv
		}
		return cty.TupleVal(vals), nil
	case map[string]any:
		if len(x) == 0 {
			return cty.EmptyObjectVal, nil
		}
		attrs := make(map[string]cty.Value, len(x))
		for k, item := range x {
			cv, err := goToCty(item)
			if err != nil {
				return cty.NilVal, err
			}
			attrs[k] = cv
		}
		return cty.ObjectVal(attrs), nil
	default:
		return cty.NilVal, fmt.Errorf("yamldecode: unsupported value type %T", v)
	}
}

func isCanonicalDecimalInt(s string) bool {
	if s == "" {
		return false
	}
	t := s
	if t[0] == '+' || t[0] == '-' {
		t = t[1:]
		if t == "" {
			return false
		}
	}
	if len(t) > 1 && t[0] == '0' {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] < '0' || t[i] > '9' {
			return false
		}
	}
	return true
}

func isLeadingZeroDigits(s string) bool {
	if len(s) < 2 || s[0] != '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeYAMLDoubleQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '/':
				b.WriteByte('/')
				i++
				continue
			case ' ':
				b.WriteByte(' ')
				i++
				continue
			case 'e':
				b.WriteString(`\x1b`)
				i++
				continue
			case '0':
				b.WriteString(`\x00`)
				i++
				continue
			case '\\':
				b.WriteString(`\\`)
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
