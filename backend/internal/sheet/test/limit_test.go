package sheet_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"hiops/internal/sheet"
)

// book 写一份工作簿，part 和 shared 直接写出对应部件的 XML，内容可以远大于压缩后的文件。
func book(t *testing.T, part, shared func(io.Writer)) *io.SectionReader {
	t.Helper()
	var raw bytes.Buffer
	z := zip.NewWriter(&raw)
	z.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestSpeed) })
	add := func(name string, write func(io.Writer)) {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		write(w)
	}
	text := func(s string) func(io.Writer) { return func(w io.Writer) { _, _ = io.WriteString(w, s) } }
	add("xl/workbook.xml", text(`<workbook xmlns:r="r"><sheets><sheet r:id="A"/></sheets></workbook>`))
	add("xl/_rels/workbook.xml.rels", text(`<Relationships><Relationship Id="A" Type="rel/worksheet" Target="sheet1.xml"/><Relationship Id="S" Type="rel/sharedStrings" Target="strings.xml"/></Relationships>`))
	add("xl/sheet1.xml", func(w io.Writer) {
		_, _ = io.WriteString(w, "<worksheet><sheetData>")
		part(w)
		_, _ = io.WriteString(w, "</sheetData></worksheet>")
	})
	add("xl/strings.xml", func(w io.Writer) {
		_, _ = io.WriteString(w, "<sst>")
		shared(w)
		_, _ = io.WriteString(w, "</sst>")
	})
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return io.NewSectionReader(bytes.NewReader(raw.Bytes()), 0, int64(raw.Len()))
}

func repeat(text string, bytes int) func(io.Writer) {
	block := strings.Repeat(text, 1+(64<<10)/len(text))
	return func(w io.Writer) {
		for n := 0; n < bytes; n += len(block) {
			_, _ = io.WriteString(w, block)
		}
	}
}

func around(open string, body func(io.Writer), end string) func(io.Writer) {
	return func(w io.Writer) {
		_, _ = io.WriteString(w, open)
		body(w)
		_, _ = io.WriteString(w, end)
	}
}

// 几百 KB 的文件不能在服务端展开成几个 GB。
func TestWorkbookExpansionIsBounded(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	none := func(io.Writer) {}
	full := strings.Repeat("长", 32767)
	for name, tc := range map[string]struct {
		part, shared func(io.Writer)
		want         error
	}{
		"one huge cell":          {around(`<row><c t="inlineStr"><is><t>`, repeat("x", 32<<20), `</t></is></c></row>`), none, sheet.ErrTooLarge},
		"one huge shared string": {none, around(`<si><t>`, repeat("x", 32<<20), `</t></si>`), sheet.ErrTooLarge},
		"one huge comment":       {around(`<!--`, repeat("x", 16<<20), `-->`), none, sheet.ErrTooLarge},
		"empty cells in one row": {around(`<row>`, repeat(`<c/>`, 1<<20), `</row>`), none, sheet.ErrWorkbook},
		"deep skipped elements":  {repeat(`<a>`, 1<<20), none, sheet.ErrWorkbook},
		"one string many cells":  {repeat(`<row><c t="s"><v>0</v></c></row>`, 1<<20), around(`<si><t>`, func(w io.Writer) { _, _ = io.WriteString(w, full) }, `</t></si>`), sheet.ErrTooLarge},
		"endless empty rows":     {repeat(`<a/>`, 136<<20), none, sheet.ErrTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := book(t, tc.part, tc.shared)
			if src.Size() > 8<<20 {
				t.Fatalf("the sample is %d bytes, not a small file", src.Size())
			}
			err := sheet.ReadWorkbook(context.Background(), src, false, func(int, []string, int) error { return nil })
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

// 单个元素很大时，累计分配的内存也不能随解压后的内容增长。
func TestWorkbookHugeCellMemory(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	src := book(t, around(`<row><c t="inlineStr"><is><t>`, repeat("x", 128<<20), `</t></is></c></row>`), func(io.Writer) {})
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := sheet.ReadWorkbook(t.Context(), src, false, func(int, []string, int) error { return nil })
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; !errors.Is(err, sheet.ErrTooLarge) || used > 32<<20 {
		t.Fatalf("allocated %d MiB for a %d KiB file, err %v", used>>20, src.Size()>>10, err)
	}
}

type endless struct{ left int64 }

func (r *endless) Read(b []byte) (int, error) {
	if r.left <= 0 {
		return 0, io.EOF
	}
	n := min(int64(len(b)), r.left)
	for i := range b[:n] {
		b[i] = '\n'
	}
	r.left -= n
	return int(n), nil
}

func TestUploadSizeLimit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	var head bytes.Buffer
	form := multipart.NewWriter(&head)
	if _, err := form.CreateFormFile("file", "hosts.csv"); err != nil {
		t.Fatal(err)
	}
	body := &endless{1 << 40}
	r := httptest.NewRequest("POST", "/", io.MultiReader(&head, body))
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	if _, ok := table.Receive(w, r); ok || w.Code != 422 || !strings.Contains(w.Body.String(), "64 MiB") {
		t.Fatalf("HTTP %d %s", w.Code, w.Body.String())
	}
	if read := int64(1<<40) - body.left; read > 65<<20 {
		t.Fatalf("read %d MiB of an oversized file", read>>20)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("rejected upload left a file", err)
	}
}
