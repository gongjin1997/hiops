package delivery_test

import (
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
	"testing"
)

func TestP610DeliveryDictionaryExportProtectionPostgres(t *testing.T) {
	db, srv := provisionPreparation(t)
	_, err := db.ExecContext(t.Context(), `INSERT INTO config_dictionaries(id,namespace,item_type,code,name,value,description,ext_value1,ext_value4,remark) VALUES
 ('d0','delivery','text','visible','visible','public','description','a','',''),
 ('d1','delivery','pwd','protected-type','test','hidden','b','c','',''),
 ('d2','delivery','text','protected-extra','test','hidden','d','e',$1,''),
 ('d3','delivery','text','protected-remark','test','hidden','f','g','',$2),
 ('p1','platform','text','other','other','other','','','','')`, keyring.AESValuePrefix+"test-only", keyring.SM4ValuePrefix+"test-only")
	if err != nil {
		t.Fatal(err)
	}
	p := preparationSuite{t: t, clients: []preparationClient{{srv.URL, map[string]string{}}}}
	check := func(rows []wire.Object) {
		if len(rows) != 4 {
			t.Fatalf("expected 4 rows, got %d", len(rows))
		}
		for _, r := range rows {
			if r["extValue4"] != nil || r["remark"] != nil || r["storedName"] != nil {
				t.Fatal("internal protection columns returned")
			}
			switch wire.Str(r["key"]) {
			case "visible":
				if wire.Str(r["value"]) != "public" || wire.Str(r["extValue1"]) != "a" || wire.Str(r["description"]) != "description" {
					t.Error("ordinary fields were lost")
				}
			case "protected-type", "protected-extra", "protected-remark":
				for _, key := range []string{"value", "description", "extValue1", "extValue2", "extValue3"} {
					if wire.Str(r[key]) != "" {
						t.Errorf("protected row %s exposed column %s", wire.Str(r["key"]), key)
					}
				}
			default:
				t.Error("unexpected row or namespace")
			}
		}
	}
	page := p.compare("GET", preparation.ConfigPrefix+"?pageNum=1&pageSize=20", nil, "", "200")
	var list []wire.Object
	for _, v := range wire.AsObject(page["data"])["list"].([]any) {
		list = append(list, wire.AsObject(v))
	}
	check(list)
	books := p.export(preparation.ConfigPrefix+"/export/all", preparation.DictionarySheet, preparation.DictionaryColumns, check)
	p.upload(preparation.ConfigPrefix+"/import/file", books, "5000")
	p.compare("PUT", preparation.ConfigPrefix, wire.Object{"id": "d1", "pid": "0", "type": "text", "key": "protected-type", "value": "overwritten"}, "", "5000")
	p.compare("PUT", preparation.ConfigPrefix, wire.Object{"id": "d1", "pid": "0", "type": "text", "key": "protected-type"}, "", "5000")
	corrupt, err := preparation.MakeBook(preparation.DictionarySheet, preparation.DictionaryColumns, []wire.Object{
		{"id": "d0", "pid": "0", "type": "text", "key": "visible", "value": "should-rollback"},
		{"id": "d2", "pid": "0", "type": "text", "key": "protected-extra", "description": "overwritten"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.upload(preparation.ConfigPrefix+"/import/file", [][]byte{corrupt.Bytes()}, "5000")
	var visible string
	if err := db.QueryRowContext(t.Context(), "SELECT value FROM config_dictionaries WHERE id='d0'").Scan(&visible); err != nil || visible != "public" {
		t.Fatal("rejected workbook left a partial write")
	}
	var preserved int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM config_dictionaries WHERE namespace='delivery' AND value='hidden' AND
 ((id='d1' AND item_type='pwd' AND description='b' AND ext_value1='c') OR
 (id='d2' AND description='d' AND ext_value1='e' AND ext_value4=$1) OR
 (id='d3' AND description='f' AND ext_value1='g' AND remark=$2))`, keyring.AESValuePrefix+"test-only", keyring.SM4ValuePrefix+"test-only").Scan(&preserved); err != nil || preserved != 3 {
		t.Fatalf("preserved %d/3 protected entries, err=%v", preserved, err)
	}
}
