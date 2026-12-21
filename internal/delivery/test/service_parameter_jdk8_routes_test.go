package delivery_test

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"hiops/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	delivery "hiops/internal/testkit/trackone"
)

func TestLegacyJDK8ServiceParameterImportsAndSelection(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(preparation.PreparationSchema + configcenter.UnifiedDictionarySchema + specification.SpecificationSchema + parameter.ParameterImportSchema + parameter.ParameterImportWorkSchema + store.EnvTableRenamesDDL + `
INSERT INTO delivery_projects(id,name,version) VALUES('key-fixture','fixture','1.0');
INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('key-fixture','{}');`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	const subdir = "1.0/service_config"
	if err := os.MkdirAll(filepath.Join(dir, subdir), 0700); err != nil {
		t.Fatal(err)
	}
	expected := map[[2]string]string{}
	rows := func(prefix string) []wire.Object {
		var values []wire.Object
		for _, row := range []struct {
			mapping, name, value string
			kept                 bool
		}{
			{"stack", "İ", "dotted-I", true}, {"stack", "i", "plain-i", true}, {"STACK", "I", "case-collision", false},
			{"a_b", "c", "joined-first", true}, {"a", "b_c", "joined-second", false},
			{"ΟΣ", "x", "word-middle-sigma", true}, {"Οσ", "X", "middle-collision", false},
			{"ΟΣ-", "x", "word-final-sigma", true}, {"Ος-", "X", "final-collision", false},
			{"geo", "Ა", "jdk8-georgian-upper", true}, {"geo", "ა", "jdk8-georgian-lower", true},
		} {
			mapping := prefix + row.mapping
			values = append(values, wire.Object{"mapping": mapping, "keyName": row.name, "keyValue": row.value, "appid": "app"})
			if row.kept {
				expected[[2]string{mapping, row.name}] = row.value
			}
		}
		return values
	}
	book := func(prefix string) []byte {
		t.Helper()
		out, err := preparation.MakeBook("params", parameter.ParameterColumns, rows(prefix))
		if err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	online := book("online-")
	if err := os.WriteFile(filepath.Join(dir, subdir, "archive.xlsx"), book("excel-"), 0600); err != nil {
		t.Fatal(err)
	}
	var records []wire.Object
	for i, row := range rows("json-") {
		key := "name"
		if i%2 != 0 {
			key = "key"
		}
		records = append(records, wire.Object{"mapping": row["mapping"], key: row["keyName"], "value": row["keyValue"], "appid": "app"})
	}
	if err := os.WriteFile(filepath.Join(dir, subdir, "archive.json"), []byte(wire.Document(records)), 0600); err != nil {
		t.Fatal(err)
	}
	opts := wire.Options{VersionSourceDir: dir, ParameterImport: parameterImportFixtureScope()}
	mux := http.NewServeMux()
	delivery.Register(mux, db, nil, opts)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	p := preparationSuite{t: t, clients: []preparationClient{{base: server.URL, ids: map[string]string{}}}}
	const onlinePath = parameter.ParameterPrefix + "/service/last/excel/import/file"
	p.upload(onlinePath, [][]byte{online}, "200")
	files := []wire.Object{{"filePath": subdir + "/archive.xlsx"}, {"filePath": subdir + "/archive.json"}}
	const queuePath = parameter.ServiceParameterImportPath + "?projectId=key-fixture"
	p.compare("POST", queuePath, files, "", "200")
	for i := range 3 {
		did, err := parameter.ProcessParameterImport(t.Context(), db, opts)
		if err != nil || did != (i < 2) {
			t.Fatalf("file worker round %d claimed %t, error %v", i, did, err)
		}
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM delivery_parameter_versions WHERE appid='app' AND parameter_type='service'`).Scan(&count); err != nil || count != len(expected) {
		t.Fatalf("stored %d rows, want %d original keys (%v)", count, len(expected), err)
	}
	for key, want := range expected {
		var got string
		if err := db.QueryRow(`SELECT key_value FROM delivery_parameter_versions WHERE appid='app' AND mapping=$1 AND key_name=$2`, key[0], key[1]).Scan(&got); err != nil || got != want {
			t.Fatalf("original row (%q,%q) lost its first value (%v)", key[0], key[1], err)
		}
	}
	state := func() string {
		t.Helper()
		var value string
		if err := db.QueryRow(`SELECT jsonb_agg(jsonb_build_array(id,version_time,mapping,key_name) ORDER BY id)::text
FROM delivery_parameter_versions WHERE appid='app' AND parameter_type='service'`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := state()
	p.upload(onlinePath, [][]byte{online}, "200")
	p.compare("POST", queuePath, files, "", "200")
	for i := range 3 {
		did, err := parameter.ProcessParameterImport(t.Context(), db, opts)
		if err != nil || did != (i < 2) {
			t.Fatalf("historical file replay round %d claimed %t, error %v", i, did, err)
		}
	}
	response := p.compare("POST", parameter.IntegrationParamFilesPath, []string{subdir + "/archive.xlsx", subdir + "/archive.json"}, "", "200")
	if strings.Count(wire.Document(response["data"]), "总共导入7个服务参数，其中更改0个") != 2 || state() != before {
		t.Fatal("matching retries did not preserve stored row IDs and versions")
	}
	if _, err := db.Exec(`INSERT INTO delivery_service_specifications(id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply)
 VALUES('georgian-spec','fixture','app','same-stack','Ა','1','2','3','4',1);
 INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,appid,mapping,version_tag,version_time) VALUES
 ('georgian-service','spec@აCPU','owned-service','service','app','same-stack','last',1),
 ('georgian-mapping','same-name','owned-upper','service','app','Ა','last',1),
 ('lower-mapping','same-name','owned-lower','service','app','ა','last',1),
 ('foreign-mapping','spec@ᲐCPU','foreign','service','elsewhere','same-stack','last',1);`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	snapshots, err := parameter.CaptureTemplateServiceParameters(t.Context(), tx, "app", []string{"same-stack", "Ა", "ა", "ONLINE-STACK", "online-a"})
	if err != nil {
		t.Fatal(err)
	}
	all, err := parameter.ResolveTemplateServiceParameters(snapshots["same-stack"], "")
	if err != nil {
		t.Fatal(err)
	}
	merged := map[string]string{}
	for _, item := range all {
		merged[item.Name] = item.Value
	}
	if merged["spec@ᲐCPU"] != "1" || merged["spec@აCPU"] != "owned-service" || len(snapshots["online-a"]) != 0 {
		t.Fatal("selection lost independent Georgian keys or changed delimiter priority")
	}
	for mapping, want := range map[string]string{"Ა": "owned-upper", "ა": "owned-lower"} {
		snapshot := snapshots[mapping]
		if len(snapshot) != 1 || snapshot[0].Mapping != mapping || snapshot[0].StoredValue != want {
			t.Fatal("mapping equality crossed a Java 8 case boundary")
		}
	}
	public, _ := json.Marshal(snapshots["ONLINE-STACK"])
	if len(snapshots["ONLINE-STACK"]) != 2 || !strings.Contains(string(public), `"name":"İ"`) || !strings.Contains(string(public), `"name":"i"`) {
		t.Fatal("template selection lost the distinct original I spellings")
	}
}

func TestServiceParameterImportWhitespace(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(preparation.PreparationSchema + configcenter.UnifiedDictionarySchema + parameter.ParameterImportSchema + parameter.ParameterImportWorkSchema + store.EnvTableRenamesDDL + `
INSERT INTO delivery_projects(id,name,version) VALUES('whitespace','fixture','1.0');
INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('whitespace','{}');`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	const source = "1.0/service_config/"
	if err := os.MkdirAll(filepath.Join(dir, source), 0700); err != nil {
		t.Fatal(err)
	}
	book := func(prefix string, inline bool) []byte {
		t.Helper()
		data, err := preparation.MakeBook("parameters", parameter.ParameterColumns, []wire.Object{
			{"mapping": " " + prefix + "-stack ", "keyName": "\u00a0", "keyValue": " workbook value ", "description": " workbook note ", "appid": " app "},
			{"mapping": "\u3000", "keyName": prefix + "-wide", "keyValue": "wide", "appid": "app"},
			{"mapping": prefix + "-stack", "keyName": "control-placeholder", "keyValue": "control", "appid": "app"},
			{"mapping": prefix + "-stack", "keyName": " \t ", "keyValue": "skip blank name"},
			{"mapping": " \t ", "keyName": prefix + "-blank", "keyValue": "skip blank mapping"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return serviceParameterWhitespaceWorkbook(t, data.Bytes(), inline)
	}
	if err := os.WriteFile(filepath.Join(dir, source+"whitespace.xlsx"), book("archive", false), 0600); err != nil {
		t.Fatal(err)
	}
	archiveJSON := []wire.Object{
		{"mapping": " json-stack ", "name": "\u00a0", "key": "ignored", "value": " JSON value ", "description": " JSON note ", "appid": " app "},
		{"mapping": "\u3000", "key": "json-wide", "value": "wide", "appid": "app"},
		{"mapping": "json-stack", "name": " \x1f ", "key": " fallback ", "value": "alias", "appid": "app"},
		{"mapping": "json-stack", "name": "\x1f", "value": "skip control"},
		{"mapping": "\x1f", "name": "skip-control-mapping", "value": "skip control"},
	}
	if err := os.WriteFile(filepath.Join(dir, source+"whitespace.json"), []byte(wire.Document(archiveJSON)), 0600); err != nil {
		t.Fatal(err)
	}
	opts := wire.Options{VersionSourceDir: dir, ParameterImport: parameterImportFixtureScope()}
	mux := http.NewServeMux()
	delivery.Register(mux, db, nil, opts)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	p := preparationSuite{t: t, clients: []preparationClient{{base: server.URL, ids: map[string]string{}}}}
	online := book("online", true)
	read := func() string {
		t.Helper()
		p.upload(parameter.ParameterPrefix+"/service/last/excel/import/file", [][]byte{online}, "200")
		p.compare("POST", parameter.ServiceParameterImportPath+"?projectId=whitespace", []wire.Object{{"filePath": "whitespace.xlsx"}, {"filePath": "whitespace.json"}}, "", "200")
		for range 2 {
			if did, err := parameter.ProcessParameterImport(t.Context(), db, opts); err != nil || !did {
				t.Fatalf("file worker claimed %t, error %v", did, err)
			}
		}
		var state string
		if err := db.QueryRow(`SELECT coalesce(jsonb_agg(jsonb_build_array(id,xmin::text) ORDER BY id)::text,'[]')
FROM delivery_parameter_versions WHERE parameter_type='service'`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := read()
	want := [][5]string{
		{"online-stack", "\u00a0", "workbook value", "workbook note", "app"}, {"\u3000", "online-wide", "wide", "", "app"},
		{"online-stack", "_x001F_", "control", "", "app"},
		{"archive-stack", "\u00a0", "workbook value", "workbook note", "app"}, {"\u3000", "archive-wide", "wide", "", "app"},
		{" json-stack ", "\u00a0", " JSON value ", " JSON note ", " app "}, {"\u3000", "json-wide", "wide", "", "app"},
		{"json-stack", " fallback ", "alias", "", "app"},
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM delivery_parameter_versions WHERE parameter_type='service'`).Scan(&count); count != len(want) || err != nil {
		t.Fatalf("stored %d file rows, want %d (%v)", count, len(want), err)
	}
	for _, row := range want {
		var present bool
		if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM delivery_parameter_versions WHERE parameter_type='service'
AND mapping=$1 AND key_name=$2 AND key_value=$3 AND coalesce(description,'')=$4 AND appid=$5)`, row[0], row[1], row[2], row[3], row[4]).Scan(&present); !present || err != nil {
			t.Fatalf("file import lost field spelling for %q/%q (%v)", row[0], row[1], err)
		}
	}
	if read() != before {
		t.Fatal("matching whitespace inputs rewrote stored tuples on retry")
	}
}

func serviceParameterWhitespaceWorkbook(t *testing.T, book []byte, inline bool) []byte {
	t.Helper()
	input, err := zip.NewReader(bytes.NewReader(book), int64(len(book)))
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	archive := zip.NewWriter(&output)
	for _, part := range input.File {
		file, err := part.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		name := part.Name
		switch name {
		case "xl/worksheets/sheet1.xml":
			// The first workbook relation names this part, independently of the
			// worksheet ID and the member's file name.
			name = "xl/worksheets/sheet9.xml"
			if inline {
				cell := regexp.MustCompile(`<c r="A4" t="s"><v>[0-9]+</v></c>`)
				if !cell.Match(data) {
					t.Fatal("missing control cell in the workbook fixture")
				}
				data = cell.ReplaceAllLiteral(data, []byte(`<c r="A4" t="inlineStr"><is><r><t>_x00</t></r><r><t>1F_</t></r></is></c>`))
			}
		case "xl/sharedStrings.xml":
			if !inline {
				data = bytes.ReplaceAll(data, []byte("control-placeholder"), []byte("_x001F_"))
			}
		case "[Content_Types].xml", "xl/_rels/workbook.xml.rels":
			data = bytes.ReplaceAll(data, []byte("worksheets/sheet1.xml"), []byte("worksheets/sheet9.xml"))
		}
		partWriter, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := partWriter.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}
