package sheet_test

import (
	"bytes"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/simplifiedchinese"

	"hiops/internal/sheet"
)

func TestSheetSelection(t *testing.T) {
	for body, want := range map[string]string{`{}`: "ab", `{"ids":[]}`: "", `{"ids":["b","gone","a"]}`: "ba"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		ids, ok := sheet.ReadSelection(w, r)
		if !ok {
			t.Fatalf("%s: %s", body, w.Body.String())
		}
		rows := sheet.Pick([]string{"a", "b"}, ids, func(id string) string { return id }, func(id string) sheet.Values { return sheet.Values{"name": id} })
		var got string
		for _, row := range rows {
			got += row["name"]
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", body, got, want)
		}
	}
}

var table = sheet.Table{Name: "主机", Limit: 3, Columns: []sheet.Column{
	{Key: "name", Title: "主机名", Must: true},
	{Key: "zone", Title: "安全域", Options: []string{"办公区", "生产区"}},
	{Key: "code", Title: "编码"},
	{Key: "online", Title: "在线", View: true},
}}

func parse(t *testing.T, file string) *sheet.Upload {
	t.Helper()
	u, err := table.ParseForTest([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestExportReadsBack(t *testing.T) {
	rows := []sheet.Values{
		{"name": "web-01", "zone": "办公区", "code": "0012", "online": "是"},
		{"name": "=1+1", "code": "123456789012345678"},
	}
	book, err := table.Export(rows)
	if err != nil {
		t.Fatal(err)
	}
	u := parse(t, string(book))
	if len(u.Rows) != 2 || u.Rows[0].Number != 2 || len(u.Ignored) != 0 {
		t.Fatalf("rows %+v ignored %v", u.Rows, u.Ignored)
	}
	if got := u.Rows[0].Values; got["code"] != "0012" || got["zone"] != "办公区" || got["online"] != "" {
		t.Fatalf("first row %v", got)
	}
	if got := u.Rows[1].Values; got["name"] != "=1+1" || got["code"] != "123456789012345678" {
		t.Fatalf("text was reinterpreted: %v", got)
	}

	blank, err := table.Template()
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(blank))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	header, err := f.GetRows("主机")
	lists, listErr := f.GetDataValidations("主机")
	if err != nil || listErr != nil || !slices.Equal(header[0], []string{"主机名", "安全域", "编码"}) || len(lists) != 1 || lists[0].Formula1 != "'可选值'!$A$2:$A$3" {
		t.Fatalf("template header %v lists %+v", header, lists)
	}
	if help, _ := f.GetRows("填写说明"); len(help) < 5 || help[1][1] != "必填" {
		t.Fatalf("help sheet %v", help)
	}
	if _, err = table.ParseForTest(blank); err == nil || err.Error() != "表格里没有要导入的数据" {
		t.Fatalf("an empty template was accepted: %v", err)
	}
}

func TestReadCSV(t *testing.T) {
	const text = "备注,编码,主机名\r\n随便,007,web-01\r\n\r\n,-,\"web\r\n02\"\r\n"
	gbk, err := simplifiedchinese.GB18030.NewEncoder().String(text)
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string]string{"utf-8": text, "带 BOM": "\xEF\xBB\xBF" + text, "GBK": gbk, "制表符": strings.ReplaceAll(text, ",", "\t")} {
		u := parse(t, file)
		if len(u.Rows) != 2 || !slices.Equal(u.Ignored, []string{"备注"}) || u.Rows[0].Values["code"] != "007" || u.Rows[1].Number != 4 {
			t.Fatalf("%s: rows %+v ignored %v", name, u.Rows, u.Ignored)
		}
		if cleared, written := u.Rows[1].Text("code"); cleared != "" || !written {
			t.Fatalf("%s: a minus sign should clear the cell", name)
		}
		if _, written := u.Rows[0].Text("zone"); written {
			t.Fatalf("%s: a missing cell was treated as written", name)
		}
	}
}

func TestRejectedFiles(t *testing.T) {
	many := "主机名\n"
	for i := range 4 {
		many += "h" + strconv.Itoa(i) + "\n"
	}
	for file, want := range map[string]string{
		"":                                 "没有要导入的数据",
		"名称,安全域\na,b\n":                    "没有找到“主机名”列",
		"主机名,主机名\na,b\n":                   "有两列“主机名”",
		many:                               "一次最多导入 3 行",
		"主机名\n\"a\n":                       "",
		"\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1": "旧版 .xls",
		"PK\x03\x04broken":                 "表格打不开",
		"\x89PNG\r\n\x1a\n\x00\x00":        "只支持 .xlsx 和 .csv",
	} {
		_, err := table.ParseForTest([]byte(file))
		if want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%.12q: got %v, want %q", file, err, want)
		}
	}
}

func TestExportTextBoundaries(t *testing.T) {
	prefix := strings.Repeat("🟢", 16383)
	for _, in := range []string{prefix + "内", prefix + "超过", prefix + "🟢"} {
		book, err := table.Export([]sheet.Values{{"name": in}})
		if err != nil {
			t.Fatal(err)
		}
		f, err := excelize.OpenReader(bytes.NewReader(book))
		if err != nil {
			t.Fatal(err)
		}
		name, err := f.GetCellValue(table.Name, "A2")
		f.Close()
		if err != nil || !sheet.FitsCell(name) {
			t.Fatal("bad cell", err)
		}
		if in == prefix+"内" {
			if name != in {
				t.Fatal("exact limit must survive")
			}
		} else if !strings.HasSuffix(name, "…（内容太长，已截断）") || !strings.HasPrefix(name, strings.Repeat("🟢", 16370)) || strings.ContainsRune(name, '�') {
			t.Fatal("missing truncation mark or incomplete character")
		}
	}
}
