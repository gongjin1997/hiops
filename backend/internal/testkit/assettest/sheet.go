package assettest

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"testing"

	"hiops/internal/sheet"
	"hiops/internal/testkit/sampleproduct"
)

// Import 上传一份表格并检查状态码。previewID 为空时只预览。
func Import(t *testing.T, h *sampleproduct.ClusterHarness, path, file, previewID string, status int) (out sheet.SheetImportResult) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "sheet")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, file)
	_ = form.WriteField("previewId", previewID)
	_ = form.Close()
	code, raw := Raw(t, h, http.MethodPost, path, body.Bytes(), map[string]string{"Content-Type": form.FormDataContentType()})
	if code != status {
		t.Fatalf("import returned %d, want %d: %s", code, status, raw)
	}
	if code == http.StatusOK {
		if err = json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}
