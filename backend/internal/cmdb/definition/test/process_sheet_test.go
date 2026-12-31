package definition_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"hiops/internal/cmdb/definition"
	"hiops/internal/sheet"
	"hiops/internal/testkit"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func TestProcessSheetPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	send := func(file, previewID string, status int) sheet.SheetImportResult {
		t.Helper()
		return assettest.Import(t, h, env+"/cmdb/processes/import", file, previewID, status)
	}
	processes := func() []definition.CMDBProcess {
		t.Helper()
		var list definition.CMDBProcessList
		h.API(http.MethodGet, env+"/cmdb/processes", nil, http.StatusOK, &list)
		return list.Items
	}
	for i, name := range []string{"web-1", "web-2"} {
		h.API(http.MethodPost, env+"/hosts", map[string]any{"hostName": name, "address": "192.0.2." + string(rune('1'+i)), "lifecycleStatus": "active"}, http.StatusCreated, nil)
	}
	names := func(p definition.CMDBProcess) (out []string) {
		for _, h := range p.Hosts {
			out = append(out, h.HostName)
		}
		return out
	}
	const first = "进程名称,进程名,端口,主机\n订单网关,nginx,8080,\"web-1、web-2\"\n对账任务,java,,web-1\n"
	preview := send(first, "", http.StatusOK)
	if preview.Created != 2 || len(processes()) != 0 {
		t.Fatalf("preview %+v", preview)
	}
	send(first, preview.PreviewID, http.StatusOK)
	if got := processes(); len(got) != 2 || got[1].Port != 8080 || !slices.Equal(names(got[1]), []string{"web-1", "web-2"}) {
		t.Fatalf("processes %+v", got)
	}

	const edit = "进程名称,端口,主机,工作目录\n订单网关,9090,web-2,/srv\n对账任务,,,\n"
	preview = send(edit, "", http.StatusOK)
	if preview.Updated != 1 || preview.Unchanged != 1 || len(preview.Rows[0].Changes) != 3 {
		t.Fatalf("edit preview %+v", preview)
	}
	send(edit, preview.PreviewID, http.StatusOK)
	if got := processes(); got[1].Port != 9090 || got[1].ProcessName != "nginx" || !slices.Equal(names(got[1]), []string{"web-2"}) || got[1].WorkDir != "/srv" {
		t.Fatalf("processes %+v", got)
	}

	bad := send("进程名称,端口,主机\n新进程,八零,web-9\n订单网关,99999,\n", "", http.StatusOK)
	want := []sheet.SheetImportProblem{{Column: "端口", Message: "端口须为整数"}, {Column: "主机", Message: "在用的主机里没有 web-9"}, {Column: "端口", Message: "端口应在 0 到 65535 之间"}}
	if bad.Failed != 2 || bad.PreviewID != "" || !slices.Equal(append(bad.Rows[0].Problems, bad.Rows[1].Problems...), want) {
		t.Fatalf("bad import %+v", bad)
	}
}

func TestProcessSheetReferencesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID + "/cmdb/processes/import"
	db := h.DB
	testkit.ExecEnv(t, db, h.EnvID, `INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES ($1,'a','api','192.0.2.7','active')`)
	const create = "进程名称,进程名,主机\n网关,nginx,api\n"
	preview := assettest.Import(t, h, path, create, "", 200)
	testkit.ExecEnv(t, db, h.EnvID, `UPDATE cmdb_hosts SET lifecycle='retired',retired_at=now() WHERE environment_id=$1 AND id='a'`,
		`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES($1,'b','api','192.0.2.7','active')`)
	assettest.Import(t, h, path, create, preview.PreviewID, 409)
	testkit.ExecEnv(t, db, h.EnvID, `INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle,labels) VALUES($1,'unrelated','other','192.0.2.8','active','{"bad":7}')`)
	preview = assettest.Import(t, h, path, create, "", 200)
	if preview.Created != 1 {
		t.Fatalf("stale preview changed process: %+v", preview)
	}
	assettest.Import(t, h, path, create, preview.PreviewID, 200)
	var bound string
	if err := db.QueryRow(`SELECT host_id FROM cmdb_process_hosts WHERE environment_id=$1`, h.EnvID).Scan(&bound); err != nil || bound != "b" {
		t.Fatalf("bound host %q, %v", bound, err)
	}
	const edit = "进程名称,端口\n网关,8080\n"
	preview = assettest.Import(t, h, path, edit, "", 200)
	testkit.ExecEnv(t, db, h.EnvID, `DELETE FROM cmdb_processes WHERE environment_id=$1 AND name='网关'`,
		`INSERT INTO cmdb_processes(environment_id,id,name,process_name) VALUES($1,'replacement','网关','nginx')`,
		`INSERT INTO cmdb_process_hosts(environment_id,process_id,host_id) VALUES($1,'replacement','b')`)
	assettest.Import(t, h, path, edit, preview.PreviewID, 409)
}

// 主机顺序变化不算更新。混合导入只写变化行，整表校验失败时不写任何一行。
func TestProcessSheetBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.DB
	path := "/api/v1/environments/" + h.EnvID + "/cmdb/processes/import"
	testkit.ExecEnv(t, db, h.EnvID,
		`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES($1,'a','web-a','192.0.2.1','active'),($1,'b','web-b','192.0.2.2','maintenance')`,
		`INSERT INTO cmdb_processes(environment_id,id,name,port) VALUES($1,'p','existing',10),($1,'u','same',20),($1,'d','duplicate',1),($1,'e','duplicate',2)`,
		`INSERT INTO cmdb_process_hosts(environment_id,process_id,host_id) VALUES($1,'p','b'),($1,'u','b'),($1,'u','a')`)
	if _, err := db.Exec(` CREATE SEQUENCE sheet_write_count;
 CREATE FUNCTION note_process_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM nextval('sheet_write_count');RETURN NULL;END $$;
 CREATE TRIGGER note_process_change AFTER INSERT OR UPDATE OR DELETE ON cmdb_processes FOR EACH STATEMENT EXECUTE FUNCTION note_process_write();
 CREATE TRIGGER note_binding_change AFTER INSERT OR UPDATE OR DELETE ON cmdb_process_hosts FOR EACH STATEMENT EXECUTE FUNCTION note_process_write()`); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM sheet_write_count`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const header = "进程编号,进程名称,端口,主机\n"
	rejected := assettest.Import(t, h, path, header+",new,1,web-a\n,duplicate,80,web-a\n,existing,80000,web-b\n", "", 200)
	if rejected.Failed != 2 || rejected.Created != 1 || count() != 0 {
		t.Errorf("invalid batch wrote %d statements: %+v", count(), rejected)
	}
	var f strings.Builder
	f.WriteString(header + "p,renamed,11,web-a\n,same,20,web-b、web-a、web-b\ne,duplicate,3,-\n")
	for i := range 80 {
		fmt.Fprintf(&f, ",service-%d,9000,web-b、web-a\n", i)
	}
	before := count()
	preview := assettest.Import(t, h, path, f.String(), "", 200)
	if preview.Created != 80 || preview.Updated != 2 || preview.Unchanged != 1 || preview.Failed != 0 || count()-before > 4 {
		t.Errorf("preview created=%d updated=%d unchanged=%d failed=%d writes=%d", preview.Created, preview.Updated, preview.Unchanged, preview.Failed, count()-before)
	}
	if assettest.Audits(t, h, "cmdb.process.%") != 0 {
		t.Fatal("preview committed audit")
	}
	before = count()
	applied := assettest.Import(t, h, path, f.String(), preview.PreviewID, 200)
	if !applied.Applied || count()-before > 4 || assettest.Audits(t, h, "cmdb.process.create") != 80 || assettest.Audits(t, h, "cmdb.process.update") != 2 {
		t.Fatalf("batch wrote %d statements or incorrect audit totals", count()-before)
	}
	var ok bool
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM cmdb_processes WHERE environment_id=$1)=84 AND (SELECT count(*) FROM cmdb_process_hosts WHERE environment_id=$1)=163
 AND EXISTS(SELECT 1 FROM cmdb_process_hosts x JOIN cmdb_processes p ON p.environment_id=x.environment_id AND p.id=x.process_id WHERE p.environment_id=$1 AND p.id='p' AND p.name='renamed' AND x.host_id='a')
 AND (SELECT port FROM cmdb_processes WHERE environment_id=$1 AND id='e')=3`, h.EnvID).Scan(&ok); err != nil || !ok {
		t.Fatalf("process or host bindings incorrect: %v", err)
	}
	// 即使进程行保存成功，少写关联也必须整批撤销。
	if _, err := db.Exec(`CREATE FUNCTION skip_process_binding() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL;END $$;
 CREATE TRIGGER omit_binding BEFORE INSERT OR DELETE ON cmdb_process_hosts FOR EACH ROW EXECUTE FUNCTION skip_process_binding()`); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"p,renamed,15,web-b", "p,renamed,15,-", "e,duplicate,4,web-a"} {
		assettest.Import(t, h, path, header+line+"\n", "", 409)
	}
}
