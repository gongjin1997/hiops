package software

import (
	"bytes"
	"io"

	"golang.org/x/text/encoding"
	"golang.org/x/text/transform"
)

// TextInspector checks one immutable artifact while it is being stored.
// A binary package is a valid upload, so a failed check never stops the copy.
type TextInspector struct {
	check  *transform.Writer
	binary bool
}

func (t *TextInspector) Write(p []byte) (int, error) {
	if !t.binary && len(p) > 0 {
		if bytes.IndexByte(p, 0) >= 0 {
			t.binary = true
		} else {
			if t.check == nil {
				t.check = transform.NewWriter(io.Discard, encoding.UTF8Validator)
			}
			_, err := t.check.Write(p)
			t.binary = err != nil
		}
	}
	return len(p), nil
}

// Finish rejects empty input and any incomplete trailing UTF-8 character.
func (t *TextInspector) Finish() bool {
	return !t.binary && t.check != nil && t.check.Close() == nil
}
