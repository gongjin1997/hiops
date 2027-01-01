package sqlstep

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// ValidateScript and execution use exactly the same PostgreSQL lexer.
func ValidateScript(ctx context.Context, src io.Reader) error {
	return scan(ctx, src, nil)
}
func checkStatement(stmt string) error {
	if !utf8.ValidString(stmt) || strings.IndexByte(stmt, 0) >= 0 {
		return errors.New("SQL 脚本需要不含空字节的 UTF-8 文本")
	}
	first, rest := keyword(stmt)
	switch first {
	case "BEGIN", "COMMIT", "END", "ROLLBACK", "ABORT", "SAVEPOINT", "RELEASE":
		return ErrTransactionControl
	case "START", "PREPARE":
		if second, _ := keyword(rest); second == "TRANSACTION" {
			return ErrTransactionControl
		}
	}
	return nil
}

func keyword(s string) (string, string) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && nameByte(s[i]) {
		i++
	}
	return strings.ToUpper(s[:i]), s[i:]
}

// scan retains only one statement. Comments are streamed away. An invalid
// transaction command anywhere rejects the entire file before execution.
func scan(ctx context.Context, src io.Reader, emit func(string) error) error {
	r := bufio.NewReaderSize(src, 64<<10)
	var cur strings.Builder
	var any bool
	finish := func() error {
		stmt := strings.TrimSpace(cur.String())
		cur.Reset()
		if stmt == "" {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := checkStatement(stmt); err != nil {
			return err
		}
		any = true
		if emit != nil {
			return emit(stmt)
		}
		return nil
	}
	for {
		if r.Buffered() == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		c, err := r.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch {
		case c == ';':
			if err := finish(); err != nil {
				return err
			}
			continue
		case c == '-' && take(r, '-'):
			for {
				_, e := r.ReadSlice('\n')
				if e == bufio.ErrBufferFull {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					continue
				}
				if e != nil && e != io.EOF {
					return e
				}
				break
			}
			c = ' '
		case c == '/' && take(r, '*'):
			if err := blockComment(ctx, r); err != nil {
				return err
			}
			c = ' '
		case c == '\'' || c == '"':
			prefix := cur.String()
			i := len(prefix) - 1
			escape := c == '\'' && i >= 0 && (prefix[i] == 'e' || prefix[i] == 'E') && !insideName(prefix, i)
			cur.WriteByte(c)
			if err := quoted(ctx, r, &cur, c, escape); err != nil {
				return err
			}
			continue
		case c == '$' && !insideName(cur.String(), cur.Len()):
			if err := dollar(ctx, r, &cur); err != nil {
				return err
			}
			continue
		}
		if cur.Len() > 0 || !asciiSpace(c) {
			cur.WriteByte(c)
		}
	}
	if err := finish(); err != nil {
		return err
	}
	if !any {
		return errors.New("SQL 脚本内容为空")
	}
	return ctx.Err()
}

func asciiSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\v' || c == '\f'
}
func take(r *bufio.Reader, c byte) bool {
	b, _ := r.Peek(1)
	if len(b) == 0 || b[0] != c {
		return false
	}
	_, _ = r.Discard(1)
	return true
}

func nextByte(ctx context.Context, r *bufio.Reader) (byte, error) {
	if r.Buffered() == 0 && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	c, err := r.ReadByte()
	if err == io.EOF {
		return 0, errors.New("SQL 中有未闭合的引号或注释")
	}
	return c, err
}

func blockComment(ctx context.Context, r *bufio.Reader) error {
	for depth := 1; depth > 0; {
		c, err := nextByte(ctx, r)
		if err != nil {
			return err
		}
		if c == '/' && take(r, '*') {
			depth++
		} else if c == '*' && take(r, '/') {
			depth--
		}
	}
	return nil
}

func quoted(ctx context.Context, r *bufio.Reader, b *strings.Builder, delim byte, escape bool) error {
	for {
		c, err := nextByte(ctx, r)
		if err != nil {
			return err
		}
		b.WriteByte(c)
		if escape && c == '\\' {
			next, err := nextByte(ctx, r)
			if err != nil {
				return err
			}
			b.WriteByte(next)
		} else if c == delim {
			if !take(r, c) {
				return nil
			}
			b.WriteByte(c)
		}
	}
}

// $1 and name$tag$ are not dollar strings. A genuine tag can straddle reads.
func dollar(ctx context.Context, r *bufio.Reader, b *strings.Builder) error {
	start := b.Len()
	b.WriteByte('$')
	for {
		next, err := r.Peek(1)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		c := next[0]
		if c != '$' && (!nameByte(c) || b.Len() == start+1 && c <= '9') {
			return nil
		}
		_, _ = r.Discard(1)
		b.WriteByte(c)
		if c == '$' {
			break
		}
	}
	tag := b.String()[start:]
	offset := b.Len()
	for {
		c, err := nextByte(ctx, r)
		if err != nil {
			return err
		}
		b.WriteByte(c)
		if c == '$' && b.Len()-offset >= len(tag) && strings.HasSuffix(b.String(), tag) {
			return nil
		}
	}
}

// insideName reports whether the character before i continues a name or number.
func insideName(s string, i int) bool {
	return i > 0 && (nameByte(s[i-1]) || s[i-1] == '$')
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c >= 0x80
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
