package dictionarybook_test

import (
	"archive/zip"
	"bytes"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/configcenter/dictionarybook"
)

// A real dictionary export with a large attachment and a large worksheet.
// Only the worksheet and referenced strings should be decompressed.
func TestWorkbookMultipartBeyondHistoricalLimits(t *testing.T) {
	body, err := os.Create(filepath.Join(t.TempDir(), "post"))
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	raw, err := dictionarybook.Build([]dictionarybook.Row{{Namespace: "platform", Code: "large", Name: "中文", Value: "a\r\nb"}})
	if err != nil {
		t.Fatal(err)
	}
	original, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	form := multipart.NewWriter(body)
	part, err := form.CreateFormFile("file", "large.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	dst := zip.NewWriter(part)
	// Store the attachment verbatim to make the actual HTTP payload exceed 16 MiB.
	media, err := dst.CreateHeader(&zip.FileHeader{Name: "xl/media/photo.png", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1<<20)
	for range 17 {
		if _, err = media.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	var expanded int
	for _, entry := range original.File {
		if entry.Name != "xl/worksheets/sheet1.xml" {
			if err = dst.Copy(entry); err != nil {
				t.Fatal(err)
			}
			continue
		}
		src, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		xml, err := io.ReadAll(src)
		src.Close()
		if err != nil {
			t.Fatal(err)
		}
		before, after, ok := bytes.Cut(xml, []byte("</sheetData>"))
		if !ok {
			t.Fatal("missing data tag")
		}
		out, err := dst.Create(entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = out.Write(before); err != nil {
			t.Fatal(err)
		}
		comment := []byte("<!--" + strings.Repeat("x", 32768) + "-->")
		for expanded < 65<<20 {
			n, err := out.Write(comment)
			if err != nil {
				t.Fatal(err)
			}
			expanded += n
		}
		if _, err = io.WriteString(out, "</sheetData>"); err != nil {
			t.Fatal(err)
		}
		if _, err = out.Write(after); err != nil {
			t.Fatal(err)
		}
	}
	if err = dst.Close(); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	size, err := body.Seek(0, io.SeekCurrent)
	if err != nil || size <= 16<<20 || expanded <= 64<<20 {
		t.Fatal("bad test dimensions", size, expanded, err)
	}
	if _, err = body.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	parsed, err := dictionarybook.Upload(httptest.NewRecorder(), r, "platform")
	if err != nil || len(parsed) != 1 || parsed[0].Value != "a\r\nb" || parsed[0].Name != "中文" {
		t.Fatal("changed data", err, parsed)
	}
	t.Logf("multipart=%d worksheet-padding=%d", size, expanded)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("temporary workbook leak", err)
	}
}
