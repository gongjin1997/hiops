package sqlstep

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
)

// Source creates independent readers for validation, execution and concurrent
// retries. Files are verified, private snapshots before the target is opened.
type Source func() io.Reader

func Text(s string) Source {
	return func() io.Reader { return strings.NewReader(s) }
}

// Replace applies each rule to the output of the preceding one, even for a
// key split between buffers. A large replacement is drained in caller chunks.
func (s Source) Replace(key, value string) Source {
	if key == "" || key == value {
		return s
	}
	return func() io.Reader {
		return &substitution{src: bufio.NewReaderSize(s(), max(2*len(key), 32<<10)), key: []byte(key), value: value}
	}
}

type substitution struct {
	src            *bufio.Reader
	key            []byte
	value, pending string
}

func (r *substitution) Read(p []byte) (int, error) {
	for len(p) > 0 {
		if len(r.pending) > 0 {
			n := copy(p, r.pending)
			r.pending = r.pending[n:]
			return n, nil
		}
		// Peek enough for one possible match. In a full buffer only the
		// trailing len(key)-1 bytes may be part of a match in the next buffer.
		b, err := r.src.Peek(len(r.key))
		if err != nil {
			if len(b) == 0 || err != io.EOF {
				return 0, err
			}
			n := copy(p, b)
			_, _ = r.src.Discard(n)
			return n, nil
		}
		b, _ = r.src.Peek(r.src.Buffered())
		end := bytes.Index(b, r.key)
		if end == 0 {
			_, _ = r.src.Discard(len(r.key))
			r.pending = r.value
			continue
		}
		if end < 0 {
			end = len(b) - len(r.key) + 1
		}
		n := copy(p, b[:end])
		_, _ = r.src.Discard(n)
		return n, nil
	}
	return 0, nil
}

func (s Source) walk(ctx context.Context, emit func(string) error) (string, error) {
	if s == nil {
		return "", errors.New("缺少 SQL 来源")
	}
	h := sha256.New()
	if err := scan(ctx, io.TeeReader(s(), h), emit); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
