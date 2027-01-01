package sheet_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/sheet"
)

func TestStreamCSVMultipart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	body, err := os.Create(filepath.Join(t.TempDir(), "post"))
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	form := multipart.NewWriter(body)
	part, err := form.CreateFormFile("file", "hosts.csv")
	if err != nil {
		t.Fatal(err)
	}
	// The file contains no unusually long cell, just many empty lines.
	padding := strings.Repeat("\n", 32<<10)
	for i := 0; i < 257; i++ {
		if _, err = io.WriteString(part, padding); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = io.WriteString(part, "主机名,编码\n节点一,007\n"); err != nil {
		t.Fatal(err)
	}
	if err = form.WriteField("previewId", "sample"); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = body.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	result, ok := table.Receive(w, r)
	if !ok || len(result.Rows) != 1 || result.Rows[0].Values["name"] != "节点一" || result.Rows[0].Number != 257*(32<<10)+2 {
		t.Fatal("CSV lost rows or line numbers", w.Body.String())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("upload left a file", err)
	}
}

func TestWorkbookOrderAndSharedText(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	pack := func(body string) *io.SectionReader {
		var raw bytes.Buffer
		z := zip.NewWriter(&raw)
		for name, xml := range map[string]string{
			"xl/workbook.xml":            "\uFEFF" + `<workbook xmlns:r="r"><sheets><sheet r:id="B"/><sheet r:id="A"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="A" Type="rel/worksheet" Target="worksheets/sheet1.xml"/><Relationship Id="B" Type="rel/worksheet" Target="/xl/worksheets/sheet2.xml"/><Relationship Id="S" Type="rel/sharedStrings" Target="strings.xml"/></Relationships>`,
			"xl/worksheets/sheet1.xml":   `<worksheet><sheetData><row><c><v>wrong</v></c></row></sheetData></worksheet>`,
			"xl/worksheets/sheet2.xml":   `<worksheet><dimension ref="A1"/><sheetData>` + body + `</sheetData></worksheet>`,
			"xl/strings.xml":             `<sst><si><t>0012</t></si><si><r><t>节点</t></r><r><t>二_x000D_</t></r></si></sst>`,
		} {
			entry, err := z.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = io.WriteString(entry, xml); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return io.NewSectionReader(bytes.NewReader(raw.Bytes()), 0, int64(raw.Len()))
	}
	book := pack(`<row r="3"><c t="s" r="A3"><v>1</v></c><c t="inlineStr" r="C3"><is><t>_x005F_x000D_</t></is></c><c t="s"><v>0</v></c><c><f>1+1</f><v>2</v></c></row>`)
	seen := 0
	visit := func(n int, values []string, formula int) error {
		if n != 3 || formula != 5 || strings.Join(values, "|") != "节点二\r||_x000D_|0012|2" {
			t.Fatalf("bad row %d values=%q formula=%d", n, values, formula)
		}
		seen++
		return nil
	}
	if err := sheet.ReadWorkbook(t.Context(), book, false, visit); err != nil || seen != 1 {
		t.Fatal(err, seen)
	}
	if err := sheet.ReadWorkbook(t.Context(), book, true, visit); !errors.Is(err, sheet.ErrWorkbook) {
		t.Fatal("second sheet not rejected", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sheet.ReadWorkbook(ctx, book, false, visit); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel not honored", err)
	}
	for _, xml := range []string{`<row><c t="s"><v>50</v></c></row>`, `<row><c r="A2"/></row>`, `<row r="2"/><row r="2"/>`, `<row><c r="A1"/><c r="A1"/></row>`, `<row><c r="ZZZZ1"/></row>`, `<row>`} {
		if err := sheet.ReadWorkbook(t.Context(), pack(xml), false, func(int, []string, int) error { return nil }); !errors.Is(err, sheet.ErrWorkbook) {
			t.Error("accepted invalid XML", xml, err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("shared string spill left a file", err)
	}
}
