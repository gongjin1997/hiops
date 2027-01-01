package sqlstep

import (
	"errors"
	"strings"
)

// ValidateScript checks the same statements during product import and execution.
func ValidateScript(script string) error {
	_, err := statements(script)
	return err
}

func statements(script string) ([]string, error) {
	stmts := splitSQLStatements(script)
	if len(stmts) == 0 {
		return nil, errors.New("SQL 脚本内容为空")
	}
	for _, stmt := range stmts {
		// The splitter has already replaced comments by spaces. Only examine top-level commands.
		first, rest := keyword(stmt)
		switch first {
		case "BEGIN", "COMMIT", "END", "ROLLBACK", "ABORT", "SAVEPOINT", "RELEASE":
			return nil, ErrTransactionControl
		case "START", "PREPARE":
			if second, _ := keyword(rest); second == "TRANSACTION" {
				return nil, ErrTransactionControl
			}
		}
	}
	return stmts, nil
}

func keyword(s string) (string, string) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && nameByte(s[i]) {
		i++
	}
	return strings.ToUpper(s[:i]), s[i:]
}

// splitSQLStatements splits a script on top-level semicolons. Strings, quoted
// names, dollar-quoted blocks and comments may contain semicolons themselves.
// A comment counts as one space.
func splitSQLStatements(script string) []string {
	var out []string
	var cur strings.Builder
	finish := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for i := 0; i < len(script); {
		rest, size := script[i:], 1
		switch {
		case strings.HasPrefix(rest, "--"):
			if size = strings.IndexByte(rest, '\n'); size < 0 {
				size = len(rest)
			}
			cur.WriteByte(' ')
			i += size
			continue
		case strings.HasPrefix(rest, "/*"):
			cur.WriteByte(' ')
			i += blockCommentSize(rest)
			continue
		case rest[0] == ';':
			finish()
			i++
			continue
		case rest[0] == '\'':
			// E'…' is the one form where a backslash hides the next character.
			size = quotedSize(rest, i > 0 && (script[i-1] == 'E' || script[i-1] == 'e') && !insideName(script, i-1))
		case rest[0] == '"':
			size = quotedSize(rest, false)
		case rest[0] == '$' && !insideName(script, i):
			if tag, ok := matchDollarTag(rest); ok {
				size = len(rest)
				if end := strings.Index(rest[len(tag):], tag); end >= 0 {
					size = end + 2*len(tag)
				}
			}
		}
		cur.WriteString(rest[:size])
		i += size
	}
	finish()
	return out
}

// quotedSize is the length of the quoted text s starts with. A doubled quote belongs to it.
func quotedSize(s string, backslash bool) int {
	for i := 1; i < len(s); i++ {
		switch {
		case backslash && s[i] == '\\':
			i++
		case s[i] != s[0]:
		case i+1 < len(s) && s[i+1] == s[0]:
			i++
		default:
			return i + 1
		}
	}
	return len(s)
}

// blockCommentSize is the length of the comment s starts with. PostgreSQL nests them.
func blockCommentSize(s string) int {
	depth := 0
	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// insideName reports whether the character before i continues a name or number.
func insideName(s string, i int) bool {
	return i > 0 && (nameByte(s[i-1]) || s[i-1] == '$')
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c >= 0x80
}

// matchDollarTag returns the $tag$ that s starts with. $1 is a parameter, not a tag.
func matchDollarTag(s string) (string, bool) {
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '$':
			return s[:i+1], true
		case !nameByte(s[i]) || i == 1 && s[i] <= '9':
			return "", false
		}
	}
	return "", false
}

// HasParentPathSegment reports whether any slash-delimited path segment equals "..".
func HasParentPathSegment(p string) bool {
	if strings.ContainsRune(p, '\x00') {
		return true
	}
	norm := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
