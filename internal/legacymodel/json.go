package legacymodel

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The released HTTP converter and CfgJsonType accept single quotes, bare
// object keys, comments, and extra commas in addition to strict JSON.
func ParseJSON(input string, expected byte) (any, string) {
	p := legacyJSONParser{input: strings.TrimPrefix(input, "\ufeff")}
	p.skipSpace()
	if p.problem != "" {
		return nil, p.problem
	}
	if p.peek() == 0 || p.token() == "null" {
		return nil, ""
	}
	if p.peek() != expected {
		token := p.token()
		if expected == '[' {
			switch p.peek() {
			case 'n':
				if strings.HasPrefix(p.input[p.pos:], "no") {
					return nil, "error parse new"
				}
				return nil, "error parse null"
			case 'x':
				if p.pos+1 == len(p.input) {
					return nil, "illegal state. \u001a"
				}
			}
			return nil, fmt.Sprintf("syntax error, expect [, actual %s, pos %d, fieldName null", token, p.pos)
		}
		if p.peek() == '[' && strings.TrimSpace(p.input[p.pos+1:]) == "]" {
			return nil, ""
		}
		if token == "error" {
			return nil, "syntax error,expect start with { or [,but actually start with error"
		}
		return nil, fmt.Sprintf("syntax error, expect {, actual %s, pos %d, fastjson-version 1.2.83", token, p.pos)
	}
	var strict any
	decoder := json.NewDecoder(strings.NewReader(input))
	decoder.UseNumber()
	if json.Valid([]byte(input)) && decoder.Decode(&strict) == nil {
		return strict, ""
	}
	object := p.parse(0)
	p.skipSpace()
	if p.problem == "" && p.peek() != 0 {
		p.problem = "not close json text, token : " + p.token()
	}
	return object, p.problem
}

type legacyJSONParser struct {
	input   string
	pos     int
	problem string
}

func (p *legacyJSONParser) peek() byte {
	if p.pos >= len(p.input) {
		return 0
	}
	return p.input[p.pos]
}

func (p *legacyJSONParser) skipSpace() {
	for p.problem == "" {
		switch p.peek() {
		case ' ', '\t', '\r', '\n', '\f', '\b':
			p.pos++
		case '/':
			rest := p.input[p.pos:]
			if strings.HasPrefix(rest, "//") {
				end := strings.IndexByte(rest, '\n')
				if end < 0 {
					end = len(rest)
				}
				p.pos += end
			} else if strings.HasPrefix(rest, "/*") {
				end := strings.Index(rest[2:], "*/")
				if end < 0 {
					p.problem = "unclosed comment"
					return
				}
				p.pos += end + 4
			} else {
				return
			}
		default:
			return
		}
	}
}

func (p *legacyJSONParser) token() string {
	c := p.peek()
	switch {
	case c == 0:
		return "EOF"
	case strings.ContainsRune("{}[],:()", rune(c)):
		return string(c)
	case c == '"' || c == '\'':
		return "string"
	case c == '-' || c >= '0' && c <= '9':
		num := p.input[p.pos:]
		end := strings.IndexAny(num, " ,]}\r\t\n")
		if end >= 0 {
			num = num[:end]
		}
		if strings.ContainsAny(num, ".eEfFdD") {
			return "float"
		}
		return "int"
	default:
		for _, token := range []string{"true", "false", "null", "undefined"} {
			if strings.HasPrefix(p.input[p.pos:], token) {
				suffix := p.input[p.pos+len(token):]
				if suffix == "" || strings.ContainsRune(" \t\r\n,]}:/", rune(suffix[0])) {
					return token
				}
			}
		}
		return "error"
	}
}

func (p *legacyJSONParser) parse(depth int) any {
	p.skipSpace()
	if depth > 512 {
		p.problem = "level too deep"
		return nil
	}
	switch p.token() {
	case "{":
		return p.object(depth)
	case "[":
		return p.array(depth)
	case "string":
		return p.quoted()
	case "true", "false", "null", "undefined":
		token := p.token()
		p.pos += len(token)
		if token == "true" || token == "false" {
			return token == "true"
		}
		return nil
	case "int", "float":
		start := p.pos
		for p.peek() != 0 && strings.ContainsRune("-+0123456789.eE", rune(p.peek())) {
			p.pos++
		}
		number := p.input[start:p.pos]
		if strings.ContainsRune("LSBFD", rune(p.peek())) {
			p.pos++
		}
		if number != "" {
			return json.Number(number)
		}
	}
	p.syntaxError()
	return nil
}

func (p *legacyJSONParser) object(depth int) map[string]any {
	out := make(map[string]any)
	p.pos++
	for p.problem == "" {
		p.separators()
		if p.peek() == '}' {
			p.pos++
			return out
		}
		var key string
		if p.token() == "string" {
			key = p.quoted()
		} else {
			start := p.pos
			for p.peek() != 0 {
				r, size := utf8.DecodeRuneInString(p.input[p.pos:])
				if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$') {
					break
				}
				p.pos += size
			}
			if p.pos == start {
				p.problem = "syntax error"
				break
			}
			key = p.input[start:p.pos]
		}
		p.skipSpace()
		if p.problem != "" {
			break
		}
		if p.peek() != ':' {
			p.problem = fmt.Sprintf("expect ':' at 0, actual %c", p.peek())
			break
		}
		p.pos++
		out[key] = p.parse(depth + 1)
		p.skipSpace()
		if p.problem == "" && p.peek() != ',' && p.peek() != '}' {
			p.syntaxError()
		}
	}
	return out
}

func (p *legacyJSONParser) array(depth int) []any {
	out := make([]any, 0)
	p.pos++
	for p.problem == "" {
		p.separators()
		switch p.peek() {
		case ']':
			p.pos++
			return out
		case 0:
			p.problem = "unclosed jsonArray"
			return out
		}
		out = append(out, p.parse(depth+1))
		p.skipSpace()
		if p.problem == "" && p.peek() != ',' && p.peek() != ']' {
			if p.peek() == 0 {
				p.problem = "unclosed jsonArray"
			} else {
				p.syntaxError()
			}
		}
	}
	return out
}

func (p *legacyJSONParser) separators() {
	p.skipSpace()
	for p.peek() == ',' {
		p.pos++
		p.skipSpace()
	}
}

func (p *legacyJSONParser) quoted() string {
	quote := p.peek()
	p.pos++
	var out strings.Builder
	out.WriteByte('"')
	for p.peek() != 0 {
		c := p.peek()
		p.pos++
		switch {
		case c == quote:
			out.WriteByte('"')
			var decoded string
			if err := json.Unmarshal([]byte(out.String()), &decoded); err != nil {
				p.problem = "unclosed string"
			}
			return decoded
		case c == '\\':
			escaped := p.peek()
			if escaped == 0 {
				break
			}
			p.pos++
			switch escaped {
			case '\'':
				out.WriteByte(escaped)
			case 'v':
				out.WriteString(`\u000b`)
			case '0', '1', '2', '3', '4', '5', '6', '7':
				out.WriteString(`\u000`)
				out.WriteByte(escaped)
			case 'x':
				out.WriteString(`\u00`)
				end := min(p.pos+2, len(p.input))
				out.WriteString(p.input[p.pos:end])
				p.pos = end
			default:
				out.WriteByte(c)
				out.WriteByte(escaped)
			}
		case c == '"':
			out.WriteString(`\"`)
		case c < 32:
			fmt.Fprintf(&out, `\u%04x`, c)
		default:
			out.WriteByte(c)
		}
	}
	p.problem = "unclosed string"
	return ""
}

func (p *legacyJSONParser) syntaxError() {
	pos := min(p.pos+1, len(p.input))
	prior := p.input[:pos]
	line := strings.Count(prior, "\n") + 1
	column := pos - strings.LastIndexByte(prior, '\n')
	p.problem = fmt.Sprintf("syntax error, pos %d, line %d, column %d%s", pos, line, column, p.input)
}
