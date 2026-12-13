package listener_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"hiops/internal/agent/operation/internal/listener"
)

const (
	oldLimit = 1 << 20
	header   = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode"
	listen4  = "   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 424242 1 0000000000000000 100 0 0 10 0\n"
	listen6  = "   0: 00000000000000000000000001000000:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 424242 1 0000000000000000 100 0 0 10 0\n"
)

func process(table string, data []byte) fstest.MapFS {
	return fstest.MapFS{
		"fd/7":         {Mode: fs.ModeSymlink, Data: []byte("socket:[424242]")},
		"net/" + table: {Data: data},
	}
}

// Pad the header so all data rows are complete, even at a one-byte boundary.
func largeTable(row string, size int, last bool) []byte {
	filler := []byte(strings.NewReplacer(" 0A ", " 01 ", "424242", "999999").Replace(row))
	n := (size - len(header) - 1) / len(filler)
	data := make([]byte, 0, size)
	data = append(data, header...)
	data = append(data, bytes.Repeat([]byte{' '}, size-len(header)-1-n*len(filler))...)
	data = append(data, '\n')
	for i := range n {
		if (!last && i == 0) || (last && i == n-1) {
			data = append(data, row...)
		} else {
			data = append(data, filler...)
		}
	}
	return data
}

func TestListenerLargeTables(t *testing.T) {
	for _, family := range []struct{ table, row string }{{"tcp", listen4}, {"tcp6", listen6}} {
		for _, tc := range []struct {
			size int
			pos  string
		}{
			{oldLimit - 1, "first"}, {oldLimit - 1, "last"},
			{oldLimit, "first"}, {oldLimit, "last"},
			{oldLimit + 1, "first"}, {oldLimit + 1, "last"},
			{oldLimit + 1 + len(family.row), "beyond"},
		} {
			t.Run(fmt.Sprintf("%s/%d/%s", family.table, tc.size, tc.pos), func(t *testing.T) {
				data := largeTable(family.row, tc.size, tc.pos != "first")
				offset := bytes.Index(data, []byte(family.row))
				if len(data) != tc.size || offset < 0 || (tc.pos == "beyond" && offset <= oldLimit) {
					t.Fatalf("invalid fixture size %d, listener offset %d", len(data), offset)
				}
				if !listener.Owns(t.Context(), process(family.table, data), 8080) {
					t.Fatalf("missed owned LISTEN row at offset %d", offset)
				}
			})
		}
	}
}
