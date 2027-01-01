package dictionarybook_test

import (
	"archive/zip"
	"bytes"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"

	"hiops/internal/configcenter/dictionarybook"
	"hiops/internal/httpx"

	"github.com/xuri/excelize/v2"
)

var sheetDimensionRe = regexp.MustCompile(`<dimension\s+ref="([^"]+)"\s*(?:/>|>\s*</dimension>)`)

func readSheetDimensionXML(t *testing.T, raw []byte) string {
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
			m := sheetDimensionRe.FindSubmatch(body)
			if len(m) < 2 {
				t.Fatal("sheet1.xml missing dimension element")
			}
			return string(m[1])
		}
	}
	t.Fatal("xlsx missing xl/worksheets/sheet1.xml")
	return ""
}

func forceSheetDimensionA1(t *testing.T, raw []byte) []byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open xlsx zip: %v", err)
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		if f.Name == "xl/worksheets/sheet1.xml" {
			data = sheetDimensionRe.ReplaceAll(data, []byte(`<dimension ref="A1"/>`))
		}
		w, err := zw.Create(f.Name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", f.Name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("write zip entry %s: %v", f.Name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return out.Bytes()
}

func readStreamRows(t *testing.T, raw []byte) [][]string {
	t.Helper()
	f, err := excelize.OpenReader(bytes.NewReader(raw), excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatalf("excelize OpenReader: %v", err)
	}
	defer f.Close()
	sheet := f.GetSheetName(0)
	iter, err := f.Rows(sheet)
	if err != nil {
		t.Fatalf("excelize Rows: %v", err)
	}
	defer iter.Close()
	var rows [][]string
	for iter.Next() {
		cols, err := iter.Columns(excelize.Options{RawCellValue: true})
		if err != nil {
			t.Fatalf("excelize Columns: %v", err)
		}
		rows = append(rows, cols)
	}
	if err := iter.Error(); err != nil {
		t.Fatalf("excelize iter error: %v", err)
	}
	return rows
}

func TestBuildSetsExactDimensionAndRedactsProtectedRows(t *testing.T) {
	emptyBook, err := dictionarybook.Build(nil)
	if err != nil {
		t.Fatalf("build empty book: %v", err)
	}
	if dim := readSheetDimensionXML(t, emptyBook); dim != "A1:N1" {
		t.Fatalf("empty workbook dimension=%q, want A1:N1", dim)
	}

	order1 := 10
	order2 := 20
	rows := []dictionarybook.Row{
		{
			Namespace:   "platform",
			Code:        "p610-1221-plat-root",
			Name:        "平台根项",
			Parent:      "0",
			Type:        "text",
			Value:       "plain-root",
			Order:       &order1,
			Description: "根说明",
			Ext1:        "plain-root",
			Remark:      "normal",
		},
		{
			Namespace:   "platform",
			Code:        "p610-1221-plat-secret",
			Name:        "平台受保护项",
			Parent:      "p610-1221-plat-root",
			Type:        "pwd",
			Value:       "AESGCM:opaque-cipher-payload",
			Order:       &order2,
			Description: "protected-desc",
			Ext1:        "ext1-secret",
			Ext2:        "ext2-secret",
			Ext3:        "ext3-secret",
			Ext4:        "ext4-secret",
			Remark:      "remark-secret",
			Encrypted:   true,
		},
	}
	raw, err := dictionarybook.Build(rows)
	if err != nil {
		t.Fatalf("build populated book: %v", err)
	}
	if dim := readSheetDimensionXML(t, raw); dim != "A1:N3" {
		t.Fatalf("populated workbook dimension=%q, want A1:N3", dim)
	}
	if bytes.Contains(raw, []byte("opaque-cipher-payload")) || bytes.Contains(raw, []byte("ext1-secret")) || bytes.Contains(raw, []byte("protected-desc")) {
		t.Fatal("exported xlsx leaked protected field text")
	}

	f, err := excelize.OpenReader(bytes.NewReader(raw), excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatalf("open built workbook: %v", err)
	}
	defer f.Close()
	normalRows, err := f.GetRows(f.GetSheetName(0), excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatalf("GetRows: %v", err)
	}
	streamRows := readStreamRows(t, raw)
	if len(normalRows) != 3 || len(streamRows) != 3 {
		t.Fatalf("row count mismatch: normal=%d stream=%d, want 3", len(normalRows), len(streamRows))
	}
	for i := range normalRows {
		if !slices.Equal(normalRows[i], streamRows[i]) {
			t.Fatalf("row %d normal vs stream mismatch", i+1)
		}
	}
	secretRow := streamRows[2]
	if len(secretRow) != 14 || secretRow[13] != "是" {
		t.Fatalf("protected row missing encrypted marker: cols=%d", len(secretRow))
	}
	for _, idx := range []int{5, 7, 8, 9, 10, 11, 12} {
		if secretRow[idx] != "" {
			t.Fatalf("protected row col %d was not cleared", idx)
		}
	}
}

func TestParseReadsStaleA1DimensionAndReportsExactFieldErrors(t *testing.T) {
	order := 5
	raw, err := dictionarybook.Build([]dictionarybook.Row{
		{Namespace: "delivery", Code: "p610-1221-child", Name: "子项", Parent: "p610-1221-parent", Type: "text", Value: "v-child", Order: &order},
		{Namespace: "delivery", Code: "p610-1221-parent", Name: "父项", Parent: "0", Type: "text", Value: "v-parent"},
	})
	if err != nil {
		t.Fatalf("build delivery book: %v", err)
	}
	staleA1 := forceSheetDimensionA1(t, raw)
	if dim := readSheetDimensionXML(t, staleA1); dim != "A1" {
		t.Fatalf("expected stale A1 fixture, got %q", dim)
	}
	parsed, err := dictionarybook.Parse(t.Context(), io.NewSectionReader(bytes.NewReader(staleA1), 0, int64(len(staleA1))), "delivery")
	if err != nil {
		t.Fatalf("parse stale A1 workbook failed: %v", err)
	}
	if len(parsed) != 2 || parsed[0].Code != "p610-1221-child" || parsed[1].Code != "p610-1221-parent" {
		t.Fatalf("stale A1 workbook dropped rows: got %d", len(parsed))
	}

	assertFieldErr := func(name string, book []byte, ns, wantField string) {
		t.Helper()
		_, err := dictionarybook.Parse(t.Context(), io.NewSectionReader(bytes.NewReader(book), 0, int64(len(book))), ns)
		fe, ok := httpx.AsFieldErrors(err)
		if !ok || len(fe.List()) == 0 || fe.List()[0].Field != wantField {
			t.Fatalf("%s: want field %q, got err=%v", name, wantField, err)
		}
	}

	// Wrong namespace on row 2.
	wrongNS, err := dictionarybook.Build([]dictionarybook.Row{{Namespace: "platform", Code: "c1", Name: "n1", Parent: "0"}})
	if err != nil {
		t.Fatal(err)
	}
	assertFieldErr("wrongNamespace", wrongNS, "delivery", "rows[2].namespace")

	// Duplicate code on row 3.
	dupBook, err := dictionarybook.Build([]dictionarybook.Row{
		{Namespace: "platform", Code: "dup-code", Name: "one", Parent: "0"},
		{Namespace: "platform", Code: "dup-code", Name: "two", Parent: "0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertFieldErr("duplicateCode", dupBook, "platform", "rows[3].code")

	// Protected row rejected on import at row 2.
	protBook, err := dictionarybook.Build([]dictionarybook.Row{
		{Namespace: "platform", Code: "sec-row", Name: "secret", Parent: "0", Type: "pwd", Encrypted: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertFieldErr("protectedRow", protBook, "platform", "rows[2].encrypted")

	// Formula cell rejected with exact row/field location.
	f := excelize.NewFile()
	defer f.Close()
	sh := f.GetSheetName(0)
	headers := []string{"空间", "编码", "名称", "父编码", "类型", "内容", "排序", "描述", "扩展字段1", "扩展字段2", "扩展字段3", "扩展字段4", "备注", "是否加密"}
	for j, h := range headers {
		cell, _ := excelize.CoordinatesToCellName(j+1, 1)
		_ = f.SetCellStr(sh, cell, h)
	}
	row2 := []string{"platform", "f-code", "f-name", "0", "text", "", "", "", "", "", "", "", "", "否"}
	for j, v := range row2 {
		cell, _ := excelize.CoordinatesToCellName(j+1, 2)
		_ = f.SetCellStr(sh, cell, v)
	}
	_ = f.SetCellFormula(sh, "F2", "1+1")
	_ = f.SetSheetDimension(sh, "A1:N2")
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	assertFieldErr("formulaCell", buf.Bytes(), "platform", "rows[2].value")
}

func TestBuildRejectsPartialText(t *testing.T) {
	data, err := dictionarybook.Build([]dictionarybook.Row{{Namespace: "delivery", Code: "test", Name: "测试", Value: strings.Repeat("🟢", 16384)}})
	if err == nil || data != nil || !strings.Contains(err.Error(), "上限") {
		t.Fatal("partial dictionary export", err)
	}
}
