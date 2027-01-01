package sheet

import (
	"bufio"
	"encoding/binary"
	"encoding/xml"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"hiops/internal/artifact"
)

type textItem struct {
	Text string   `xml:"t"`
	Runs []string `xml:"r>t"`
}

func (v textItem) text() string {
	return decodeEscapes(v.Text + strings.Join(v.Runs, ""))
}

// OOXML escapes control characters and the first underscore of a literal
// escape sequence. Decode once so _x005F_x000D_ stays literal.
var escaped = regexp.MustCompile(`(?i)_xD[89AB][0-9a-f]{2}__xD[C-F][0-9a-f]{2}_|_x[0-9a-f]{4}_`)

func decodeEscapes(text string) string {
	if !strings.Contains(text, "_") {
		return text
	}
	unit := func(v string) rune { n, _ := strconv.ParseUint(v[2:6], 16, 16); return rune(n) }
	return escaped.ReplaceAllStringFunc(text, func(token string) string {
		if len(token) == 14 {
			return string(utf16.DecodeRune(unit(token), unit(token[7:])))
		}
		return string(unit(token))
	})
}

// XLSX cells can refer to strings in any order. Keep both bytes and offsets
// on private, unlinked files, independent of the number of unique strings.
type sharedStrings struct {
	index, data *os.File
	count       int64
}

func (s *sharedStrings) close() {
	if s.index != nil {
		_ = s.index.Close()
	}
	if s.data != nil {
		_ = s.data.Close()
	}
}

func (s *sharedStrings) read(book workbook, name string) error {
	var err error
	if s.index, err = artifact.PrivateFile(); err != nil {
		return err
	}
	if s.data, err = artifact.PrivateFile(); err != nil {
		return err
	}
	keys, values := bufio.NewWriter(s.index), bufio.NewWriterSize(s.data, 64<<10)
	var pos uint64
	if err = book.each(name, "sst", "", "si", func(d *xml.Decoder, start xml.StartElement) error {
		var value textItem
		if d.DecodeElement(&value, &start) != nil {
			return ErrWorkbook
		}
		text := value.text()
		if !FitsCell(text) || strings.IndexByte(text, 0) >= 0 {
			return ErrWorkbook
		}
		var entry [16]byte
		binary.LittleEndian.PutUint64(entry[:8], pos)
		binary.LittleEndian.PutUint64(entry[8:], uint64(len(text)))
		if _, err := keys.Write(entry[:]); err != nil {
			return err
		}
		if _, err := values.WriteString(text); err != nil {
			return err
		}
		pos += uint64(len(text))
		s.count++
		return nil
	}); err != nil {
		return err
	}
	if err = keys.Flush(); err != nil {
		return err
	}
	return values.Flush()
}

func (s *sharedStrings) get(key string) (string, error) {
	i, err := strconv.ParseInt(strings.TrimSpace(key), 10, 64)
	if err != nil || i < 0 || i >= s.count {
		return "", ErrWorkbook
	}
	var entry [16]byte
	if _, err = s.index.ReadAt(entry[:], i*16); err != nil {
		return "", err
	}
	text := make([]byte, binary.LittleEndian.Uint64(entry[8:]))
	if _, err = s.data.ReadAt(text, int64(binary.LittleEndian.Uint64(entry[:8]))); err != nil {
		return "", err
	}
	return string(text), nil
}
