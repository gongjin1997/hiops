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

// CheckSelection 核对导出只含被选中的一条。省略筛选才是全部，错误输入不能变成全量导出。
func CheckSelection(t *testing.T, h *sampleproduct.ClusterHarness, path, id, name string) {
	t.Helper()
	data, err := json.Marshal(sheet.SheetExportRequest{IDs: []string{"missing", id}})
	if err != nil {
		t.Fatal(err)
	}
	status, file := Raw(t, h, http.MethodPost, path+"/export", data, nil)
	if status != http.StatusOK {
		t.Fatalf("export status %d", status)
	}
	got := Import(t, h, path+"/import", string(file), "", http.StatusOK)
	if got.Unchanged != 1 || len(got.Rows) != 1 || got.Rows[0].Name != name {
		t.Fatalf("selection: %+v, want only %s", got, name)
	}
	for _, bad := range []any{nil, []any{nil}, []string{" "}, []string{"bad\x00id"}} {
		h.API(http.MethodPost, path+"/export", map[string]any{"ids": bad}, http.StatusUnprocessableEntity, nil)
	}
}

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
