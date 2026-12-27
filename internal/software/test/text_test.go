package software_test

import (
	"bytes"
	"testing"
	"unicode/utf8"

	"hiops/internal/software"
)

func TestTextInspector(t *testing.T) {
	for _, raw := range []string{"", "abc", "a界🍵b", "a\uFFFD", "a\x00b", "a\xff", "a\xf0\x9f", "\xe0\x80\x80", "汉\xc2x"} {
		content := []byte(raw)
		want := len(content) > 0 && utf8.Valid(content) && !bytes.Contains(content, []byte{0})
		for i := 0; i <= len(content); i++ {
			for j := i; j <= len(content); j++ {
				var text software.TextInspector
				for _, block := range [][]byte{content[:i], content[i:j], content[j:]} {
					if n, err := text.Write(block); err != nil || n != len(block) {
						t.Fatal("binary data interrupted the upload")
					}
				}
				if got := text.Finish(); got != want {
					t.Fatalf("input %x split %d/%d: text=%t want %t", content, i, j, got, want)
				}
			}
		}
	}
}
