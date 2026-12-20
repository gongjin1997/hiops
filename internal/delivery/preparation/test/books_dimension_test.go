package preparation_test

import (
	"archive/zip"
	"bytes"
	"io"
	"regexp"
	"testing"

	"github.com/xuri/excelize/v2"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
)

var dimRe = regexp.MustCompile(`<dimension\s+ref="([^"]+)"\s*/?>`)

func extractDimension(t *testing.T, raw []byte) string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open xlsx zip: %v", err)
	}
	for _, f := range zr.File {
		if f.Name == "xl/worksheets/sheet1.xml" {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open sheet1.xml: %v", err)
			}
			body, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read sheet1.xml: %v", err)
			}
			m := dimRe.FindSubmatch(body)
			if len(m) < 2 {
				t.Fatal("missing dimension element")
			}
			return string(m[1])
		}
	}
	t.Fatal("missing xl/worksheets/sheet1.xml")
	return ""
}

func TestDictionaryMakeBookSetsExactSheetDimension(t *testing.T) {
	records := []wire.Object{
		{"id": "d1", "pid": "0", "type": "text", "key": "p610-1221-root", "value": "v1"},
		{"id": "d2", "pid": "d1", "type": "text", "key": "p610-1221-child", "value": "v2"},
	}
	buf, err := preparation.MakeBook(preparation.DictionarySheet, preparation.DictionaryColumns, records)
	if err != nil {
		t.Fatalf("MakeBook: %v", err)
	}
	// DictionaryColumns has 13 columns (A..M), header + 2 rows = 3 rows.
	if dim := extractDimension(t, buf.Bytes()); dim != "A1:M3" {
		t.Fatalf("MakeBook dimension=%q, want A1:M3", dim)
	}
	f, err := excelize.OpenReader(bytes.NewReader(buf.Bytes()), excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatalf("open MakeBook xlsx: %v", err)
	}
	defer f.Close()
	rows, err := f.GetRows(preparation.DictionarySheet, excelize.Options{RawCellValue: true})
	if err != nil || len(rows) != 3 {
		t.Fatalf("MakeBook normal rows=%d err=%v, want 3", len(rows), err)
	}
	iter, err := f.Rows(preparation.DictionarySheet)
	if err != nil {
		t.Fatalf("MakeBook stream Rows: %v", err)
	}
	streamCount := 0
	for iter.Next() {
		streamCount++
	}
	_ = iter.Close()
	if streamCount != 3 {
		t.Fatalf("MakeBook stream rows=%d, want 3", streamCount)
	}

	emptyBuf, err := preparation.MakeBook(preparation.DictionarySheet, preparation.DictionaryColumns, nil)
	if err != nil {
		t.Fatalf("MakeBook empty: %v", err)
	}
	if dim := extractDimension(t, emptyBuf.Bytes()); dim != "A1:M1" {
		t.Fatalf("MakeBook empty dimension=%q, want A1:M1", dim)
	}
}
