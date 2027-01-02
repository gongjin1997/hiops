package configcenter_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/configcenter/dictionarybook"
	"hiops/internal/httpx"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"

	"github.com/xuri/excelize/v2"
)

var xlsxDimRe = regexp.MustCompile(`<dimension\s+ref="([^"]+)"\s*/?>`)

func xlsxSheetDimension(t *testing.T, raw []byte) string {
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
			m := xlsxDimRe.FindSubmatch(body)
			if len(m) < 2 {
				t.Fatal("missing dimension element in sheet1.xml")
			}
			return string(m[1])
		}
	}
	t.Fatal("missing xl/worksheets/sheet1.xml")
	return ""
}

func makeMultipartXLSX(t *testing.T, filename string, raw []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create multipart file: %v", err)
	}
	if _, err := part.Write(raw); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func TestP610DualSpaceDictionaryXLSXDimensionRedactionAndParentUpdatePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	base := fmt.Sprintf("/api/v1/environments/%s/dictionaries", envID)

	viewer := assettest.Member(t, h, "p610-dict-viewer", "read")
	operator, operatorID := assettest.Login(t, h, "p610-dict-oper")
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, operatorID), map[string]any{"level": "operate"}, http.StatusOK, nil)

	for _, path := range []string{"?namespace=platform&code=%zz", "?namespace=platform&q=%00", "?namespace=delivery&parentCode=%ff", "/export?namespace=platform&code=unused", "/export?namespace=platform&namespace=delivery"} {
		h.API(http.MethodGet, base+path, nil, http.StatusBadRequest, nil)
	}
	const secretMarker = "P610_DICT_SECRET_CIPHER_DO_NOT_LEAK"

	for _, ns := range []string{"platform", "delivery"} {
		t.Run(ns, func(t *testing.T) {
			// Seed 505 rows (>500 page size) including 1 protected row and parent/child entries.
			if _, err := h.DB.Exec(`INSERT INTO config_dictionaries(environment_id,id,namespace,parent_code,item_type,code,name,value,order_num,description,ext_value1,remark)
SELECT $1,
  $2 || '-seed-' || i,
  $2,
 NULL,
  CASE WHEN i = 505 THEN 'pwd' ELSE 'text' END,
  'p610-1221-' || $2 || '-' || lpad(i::text, 3, '0'),
  '字典项-' || i,
  CASE WHEN i = 505 THEN 'secret-' || $3 ELSE 'val-' || i END,
  1000 - i,
  CASE WHEN i = 505 THEN 'secret-desc-' || $3 ELSE 'desc-' || i END,
  CASE WHEN i = 505 THEN 'ext-' || $3 ELSE 'val-' || i END,
  CASE WHEN i = 505 THEN 'remark-' || $3 ELSE 'rmk-' || i END
FROM generate_series(1, 505) i`, envID, ns, secretMarker); err != nil {
				t.Fatalf("seed %s rows: %v", ns, err)
			}

			// 1. Pagination > 500: page 1 = 500, page 2 = 5, protected row redacted.
			var page1, page2 struct {
				Items []configcenter.UnifiedDictionaryItem `json:"items"`
				Total int                                  `json:"total"`
			}
			h.API(http.MethodGet, base+"?namespace="+ns+"&q=p610-1221-"+ns+"-&page=1&limit=500", nil, http.StatusOK, &page1)
			h.API(http.MethodGet, base+"?namespace="+ns+"&q=p610-1221-"+ns+"-&page=2&limit=500", nil, http.StatusOK, &page2)
			if page1.Total != 505 || len(page1.Items) != 500 || page2.Total != 505 || len(page2.Items) != 5 {
				t.Fatalf("%s pagination mismatch: p1=%d/%d p2=%d/%d", ns, len(page1.Items), page1.Total, len(page2.Items), page2.Total)
			}
			protItem := page2.Items[len(page2.Items)-1]
			if !protItem.Encrypted || protItem.Value != "" || protItem.Description != "" || protItem.ExtValue1 != "" || protItem.Remark != "" {
				t.Fatalf("%s protected item not redacted in list response", ns)
			}

			// 2. Export real XLSX: verify exact <dimension ref="A1:N..."> (never A1), normal == stream rows, zero secret leak.
			resp := h.DoRaw(http.MethodGet, base+"/export?namespace="+ns, nil, nil)
			rawXLSX, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("%s export status=%d err=%v", ns, resp.StatusCode, err)
			}
			if bytes.Contains(rawXLSX, []byte(secretMarker)) {
				t.Fatalf("%s export leaked protected marker in xlsx bytes", ns)
			}
			f, err := excelize.OpenReader(bytes.NewReader(rawXLSX), excelize.Options{RawCellValue: true})
			if err != nil {
				t.Fatalf("%s open exported xlsx: %v", ns, err)
			}
			sheet := f.GetSheetName(0)
			normalRows, err := f.GetRows(sheet, excelize.Options{RawCellValue: true})
			if err != nil {
				_ = f.Close()
				t.Fatalf("%s GetRows: %v", ns, err)
			}
			iter, err := f.Rows(sheet)
			if err != nil {
				_ = f.Close()
				t.Fatalf("%s stream Rows: %v", ns, err)
			}
			var streamRows [][]string
			for iter.Next() {
				cols, err := iter.Columns(excelize.Options{RawCellValue: true})
				if err != nil {
					_ = iter.Close()
					_ = f.Close()
					t.Fatalf("%s stream Columns: %v", ns, err)
				}
				streamRows = append(streamRows, cols)
			}
			_ = iter.Close()
			_ = f.Close()

			wantDim := fmt.Sprintf("A1:N%d", len(normalRows))
			if gotDim := xlsxSheetDimension(t, rawXLSX); gotDim != wantDim || len(normalRows) < 506 {
				t.Fatalf("%s export dimension=%q want=%q rows=%d", ns, gotDim, wantDim, len(normalRows))
			}
			if len(streamRows) != len(normalRows) {
				t.Fatalf("%s normal=%d vs stream=%d rows mismatch", ns, len(normalRows), len(streamRows))
			}
			foundProtected := false
			for i := range normalRows {
				if !slices.Equal(normalRows[i], streamRows[i]) {
					t.Fatalf("%s row %d normal vs stream differ", ns, i+1)
				}
				if len(normalRows[i]) == 14 && normalRows[i][1] == "p610-1221-"+ns+"-505" {
					foundProtected = true
					if normalRows[i][13] != "是" || normalRows[i][5] != "" || normalRows[i][7] != "" || normalRows[i][8] != "" || normalRows[i][12] != "" {
						t.Fatalf("%s protected row not properly redacted in exported xlsx", ns)
					}
				}
			}
			if !foundProtected {
				t.Fatalf("%s exported xlsx missing protected row", ns)
			}

			// 3. Import child-before-parent succeeds (201) and invalid rows reject with 422 rows[n].field and zero DB write.
			order1 := 1
			order2 := 2
			validBook, err := dictionarybook.Build([]dictionarybook.Row{
				{Namespace: ns, Code: "p610-1221-" + ns + "-imp-child", Name: "导入子项", Parent: "p610-1221-" + ns + "-imp-parent", Type: "text", Value: "拨测标签:child", Ext1: "独立扩展值", Order: &order2},
				{Namespace: ns, Code: "p610-1221-" + ns + "-imp-parent", Name: "导入父项", Parent: "0", Type: "text", Value: "parent-v", Order: &order1},
			})
			if err != nil {
				t.Fatalf("%s build import book: %v", ns, err)
			}
			upload := func(actor *sampleproduct.ClusterHarness, raw []byte, wantStatus int) []byte {
				t.Helper()
				body, ct := makeMultipartXLSX(t, "p610-1221-"+ns+".xlsx", raw)
				req, err := http.NewRequest(http.MethodPost, actor.HTTP.URL+base+"/import?namespace="+ns, body)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", ct)
				if actor.AdminCookie != nil {
					req.AddCookie(actor.AdminCookie)
				}
				if actor.CSRFCookie != nil {
					req.AddCookie(actor.CSRFCookie)
					req.Header.Set("X-CSRF-Token", actor.CSRFCookie.Value)
				}
				res, err := actor.HTTP.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer res.Body.Close()
				out, _ := io.ReadAll(res.Body)
				if res.StatusCode != wantStatus {
					t.Fatalf("%s import status=%d, want %d", ns, res.StatusCode, wantStatus)
				}
				return out
			}
			// Viewer cannot import -> 403.
			upload(viewer, validBook, http.StatusForbidden)
			// Operator imports -> 201 with exact row numbers.
			impRaw := upload(operator, validBook, http.StatusCreated)
			var impRes configcenter.DictionaryImportResult
			if err := json.Unmarshal(impRaw, &impRes); err != nil || impRes.EnvironmentID != envID || impRes.Namespace != ns || impRes.Imported != 2 || len(impRes.Items) != 2 {
				t.Fatalf("%s unexpected import result: imported=%d", ns, impRes.Imported)
			}

			var got configcenter.DictionaryPage
			h.API(http.MethodGet, base+"?namespace="+ns+"&code="+impRes.Items[0].Code, nil, http.StatusOK, &got)
			if len(got.Items) != 1 || got.Items[0].ParentCode != impRes.Items[1].Code || got.Items[0].Value != "拨测标签:child" || got.Items[0].ExtValue1 != "独立扩展值" {
				t.Fatalf("workbook values: %+v", got.Items)
			}
			cycle, err := dictionarybook.Build([]dictionarybook.Row{
				{Namespace: ns, Code: "cycle1", Name: "甲", Parent: "cycle2"},
				{Namespace: ns, Code: "cycle2", Name: "乙", Parent: "cycle1"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if raw := upload(operator, cycle, http.StatusUnprocessableEntity); !bytes.Contains(raw, []byte("rows[2].parentCode")) {
				t.Fatal("no cycle location")
			}

			// Invalid import (missing parent on row 2) -> 422 rows[2].parentCode, zero write.
			badBook, err := dictionarybook.Build([]dictionarybook.Row{
				{Namespace: ns, Code: "p610-1221-" + ns + "-never-written", Name: "坏行", Parent: "p610-missing-parent", Type: "text", Value: "x"},
			})
			if err != nil {
				t.Fatal(err)
			}
			errRaw := upload(operator, badBook, http.StatusUnprocessableEntity)
			var errEnv httpx.ErrorEnvelope
			if err := json.Unmarshal(errRaw, &errEnv); err != nil || errEnv.Error.Code != httpx.ErrCodeValidationFailed {
				t.Fatalf("%s bad import expected VALIDATION_FAILED, got code=%q", ns, errEnv.Error.Code)
			}
			if !strings.Contains(string(errRaw), "rows[2].parentCode") {
				t.Fatalf("%s bad import missing rows[2].parentCode location", ns)
			}
			var leaked int
			if err := h.DB.QueryRow(`SELECT count(*) FROM config_dictionaries WHERE environment_id=$1 AND namespace=$2 AND code=$3`, envID, ns, "p610-1221-"+ns+"-never-written").Scan(&leaked); err != nil || leaked != 0 {
				t.Fatalf("%s failed import mutated db: count=%d err=%v", ns, leaked, err)
			}

			// 4. Protected item edit: empty protected fields keep the stored value; non-empty protected field rejected 422.
			h.API(http.MethodPut, base+"/"+protItem.ID, map[string]any{"name": "仅改说明名称", "value": "", "extValue1": ""}, http.StatusOK, nil)
			resReject := h.DoRaw(http.MethodPut, base+"/"+protItem.ID, map[string]any{"name": "尝试覆写", "value": "override"}, nil)
			_ = resReject.Body.Close()
			if resReject.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("%s protected overwrite status=%d, want 422", ns, resReject.StatusCode)
			}
			var kept bool
			if err := h.DB.QueryRow(`SELECT value=$3 AND ext_value1=$4 FROM config_dictionaries WHERE environment_id=$1 AND id=$2`, envID, protItem.ID, "secret-"+secretMarker, "ext-"+secretMarker).Scan(&kept); err != nil || !kept {
				t.Fatalf("%s protected values were modified", ns)
			}
		})
	}

	// Moving a child keeps its parent code in the workbook.
	var parentRec, childRec configcenter.UnifiedDictionaryItem
	h.API(http.MethodPost, base, map[string]any{
		"namespace": "delivery", "code": "p610-1221-deliv-p1", "name": "交付父1", "type": "text", "value": "p1",
	}, http.StatusCreated, &parentRec)
	h.API(http.MethodPost, base, map[string]any{
		"namespace": "delivery", "code": "p610-1221-deliv-c1", "name": "交付子1", "type": "text", "value": "c1",
	}, http.StatusCreated, &childRec)

	badParentRes := h.DoRaw(http.MethodPut, base+"/"+childRec.ID, map[string]any{
		"name": "改无效父项", "parentCode": "dict_nonexistent_parent",
	}, nil)
	badParentBody, _ := io.ReadAll(badParentRes.Body)
	_ = badParentRes.Body.Close()
	if badParentRes.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(badParentBody), `"parentCode"`) {
		t.Fatalf("delivery update nonexistent parentCode: status=%d, want 422 on parentCode", badParentRes.StatusCode)
	}

	var updatedChild configcenter.UnifiedDictionaryItem
	h.API(http.MethodPut, base+"/"+childRec.ID, map[string]any{
		"name": "改有效父项", "parentCode": parentRec.Code,
	}, http.StatusOK, &updatedChild)
	if updatedChild.ParentCode != parentRec.Code {
		t.Fatalf("delivery parent=%q, want %q", updatedChild.ParentCode, parentRec.Code)
	}
	// Export the moved child with the same parent code.
	expRes := h.DoRaw(http.MethodGet, base+"/export?namespace=delivery", nil, nil)
	expBytes, _ := io.ReadAll(expRes.Body)
	_ = expRes.Body.Close()
	if expRes.StatusCode != http.StatusOK {
		t.Fatalf("delivery export after valid parent update failed: status=%d", expRes.StatusCode)
	}
	ef, err := excelize.OpenReader(bytes.NewReader(expBytes), excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatalf("open delivery export after update: %v", err)
	}
	erows, _ := ef.GetRows(ef.GetSheetName(0), excelize.Options{RawCellValue: true})
	_ = ef.Close()
	matchedParentCode := false
	for _, r := range erows {
		if len(r) >= 4 && r[1] == "p610-1221-deliv-c1" && r[3] == "p610-1221-deliv-p1" {
			matchedParentCode = true
		}
	}
	if !matchedParentCode {
		t.Fatal("delivery export lost the parent code")
	}

	// 6. Revocation (失权): removing operator membership immediately blocks export and import with zero write.
	h.API(http.MethodDelete, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, operatorID), nil, http.StatusOK, nil)
	revExport := operator.DoRaw(http.MethodGet, base+"/export?namespace=platform", nil, nil)
	_ = revExport.Body.Close()
	if revExport.StatusCode != http.StatusForbidden && revExport.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked export status=%d, want 403/404", revExport.StatusCode)
	}
	revBook, _ := dictionarybook.Build([]dictionarybook.Row{
		{Namespace: "platform", Code: "p610-1221-revoked-import", Name: "失权导入", Parent: "0", Value: "no"},
	})
	revBody, revCT := makeMultipartXLSX(t, "revoked.xlsx", revBook)
	revReq, _ := http.NewRequest(http.MethodPost, operator.HTTP.URL+base+"/import?namespace=platform", revBody)
	revReq.Header.Set("Content-Type", revCT)
	if operator.AdminCookie != nil {
		revReq.AddCookie(operator.AdminCookie)
	}
	if operator.CSRFCookie != nil {
		revReq.AddCookie(operator.CSRFCookie)
		revReq.Header.Set("X-CSRF-Token", operator.CSRFCookie.Value)
	}
	revRes, err := operator.HTTP.Client().Do(revReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = revRes.Body.Close()
	if revRes.StatusCode != http.StatusForbidden && revRes.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked import status=%d, want 403/404", revRes.StatusCode)
	}
	var revWritten int
	if err := h.DB.QueryRow(`SELECT count(*) FROM config_dictionaries WHERE environment_id=$1 AND code='p610-1221-revoked-import'`, envID).Scan(&revWritten); err != nil || revWritten != 0 {
		t.Fatalf("revoked import mutated db: count=%d err=%v", revWritten, err)
	}
}
