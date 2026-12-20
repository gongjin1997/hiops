package delivery_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"regexp"
	"testing"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
)

var legacyBookDimRe = regexp.MustCompile(`<dimension\s+ref="([^"]+)"\s*(?:/>|>\s*</dimension>)`)

func TestP610LegacyDeliveryDictionaryExportRedactionAndImportGuardPostgres(t *testing.T) {
	db, srv := provisionPreparation(t)
	seedPreparation(t, db)
	p := preparationSuite{t: t, clients: []preparationClient{{srv.URL, map[string]string{}}}}
	dict := preparation.ConfigPrefix

	const secretVal = "P610_LEGACY_DELIV_SECRET_MARKER"
	if _, err := db.Exec(`INSERT INTO config_dictionaries(id,namespace,parent_id,parent_code,item_type,code,name,value,description,ext_value1,ext_value4,remark)
VALUES
  ('p610-leg-sec-1','delivery','0','0','pwd','p610.leg.pwd','密码项','AESGCM:'||$1,'密文描述-'||$1,'ext1-'||$1,'',''),
  ('p610-leg-sec-2','delivery','0','0','text','p610.leg.ext4','扩展保护','plain-val-'||$1,'desc-'||$1,'ext1-'||$1,'SM4GCM:'||$1,'')`, secretVal); err != nil {
		t.Fatalf("seed protected legacy delivery rows: %v", err)
	}

	// 1. Export legacy delivery dictionary workbook: exact dimension (never A1) and zero protected leakage.
	res, err := http.Get(srv.URL + dict + "/export/all")
	if err != nil {
		t.Fatalf("GET legacy export/all: %v", err)
	}
	raw, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("legacy export/all status=%d err=%v", res.StatusCode, err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open legacy export zip: %v", err)
	}
	dim := ""
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte(secretVal)) {
			t.Fatalf("protected fields leaked into %s", f.Name)
		}
		if f.Name == "xl/worksheets/sheet1.xml" {
			if m := legacyBookDimRe.FindSubmatch(body); len(m) >= 2 {
				dim = string(m[1])
			}
		}
	}
	if dim == "" || dim == "A1" {
		t.Fatalf("legacy delivery export dimension invalid: %q", dim)
	}

	// 2. Re-importing redacted protected row or importing new protected row MUST fail with zero overwrite.
	reimportBook, err := preparation.MakeBook(preparation.DictionarySheet, preparation.DictionaryColumns, []wire.Object{
		{"id": "p610-leg-sec-2", "pid": "0", "type": "text", "key": "p610.leg.ext4", "value": "overwrite-attempt", "description": "cleared"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.upload(dict+"/import/file", [][]byte{reimportBook.Bytes()}, "5000")

	var preserved bool
	if err := db.QueryRow(`SELECT value='plain-val-'||$1 AND ext_value4='SM4GCM:'||$1 FROM config_dictionaries WHERE id='p610-leg-sec-2'`, secretVal).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("legacy import overwrote protected row: preserved=%t err=%v", preserved, err)
	}

	newProtectedBook, err := preparation.MakeBook(preparation.DictionarySheet, preparation.DictionaryColumns, []wire.Object{
		{"id": "p610-leg-new-sec", "pid": "0", "type": "pwd", "key": "p610.leg.new.pwd", "value": "plain"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.upload(dict+"/import/file", [][]byte{newProtectedBook.Bytes()}, "5000")
	var inserted int
	if err := db.QueryRow(`SELECT count(*) FROM config_dictionaries WHERE id='p610-leg-new-sec'`).Scan(&inserted); err != nil || inserted != 0 {
		t.Fatalf("legacy import inserted protected row: count=%d err=%v", inserted, err)
	}
}
