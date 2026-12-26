package inspect_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/node/inspect"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

type obj = map[string]any

type response struct {
	Items []struct {
		AssetID, NodeID, Binding, BlockedReason, Status, FileStatus, Reason string
	}
	Total, NodeTotal, OnlineTotal, TotalNodes, OnlineNodes int
	NodeFindings                                           []struct{ NodeID, Status, Detail string }
	NextCursor                                             string
	Error                                                  httpx.ErrorBody
}

// files 代替节点程序答题，记录问了谁、问了什么。
type files struct {
	asked  []string
	path   string
	sum    string
	answer map[string]agentproto.ServiceCheckResult
	err    error
	during func()
}

func (f *files) check(ctx context.Context, _ *sql.DB, env, app string, nodes []string, path, sum string) (map[string]agentproto.ServiceCheckResult, error) {
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 18*time.Second || env != "main" || app != "main" {
		return nil, fmt.Errorf("范围或时限不对：%s %s", env, app)
	}
	f.asked, f.path, f.sum = append(f.asked, nodes...), path, sum
	if f.during != nil {
		f.during()
		f.during = nil
	}
	return f.answer, f.err
}

type fixture struct {
	t       *testing.T
	db, env *sql.DB
	h       http.Handler
	cookie  *http.Cookie
	files   *files
}

func (f *fixture) exec(db *sql.DB, q string, args ...any) {
	f.t.Helper()
	if _, err := db.ExecContext(f.t.Context(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) call(label string, input any, want int) response {
	f.t.Helper()
	body, _ := json.Marshal(input)
	if input == nil {
		body = nil
	}
	req := httptest.NewRequest("POST", "/api/v1/environments/main/nodes/inspect", bytes.NewReader(body))
	req.AddCookie(f.cookie)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, req)
	var result response
	if err := json.Unmarshal(w.Body.Bytes(), &result); w.Code != want || err != nil {
		f.t.Fatalf("%s：要 %d，得到 %d %s", label, want, w.Code, w.Body)
	}
	if want >= 400 && (result.Error.Code != httpx.DefaultErrorCode(want) || result.Items != nil) {
		f.t.Fatalf("%s：错误回答不对 %+v", label, result)
	}
	return result
}

func newFixture(t *testing.T) *fixture {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := testkit.FreshDB(t, dsn)
	s, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: "Isolated-Lab-Inspect-27"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	w := httptest.NewRecorder()
	s.Handler(nil).ServeHTTP(w, httptest.NewRequest("POST", httpx.APIV1Prefix+"/login", strings.NewReader(`{"username":"admin","password":"Isolated-Lab-Inspect-27"}`)))
	if w.Code != 200 {
		t.Fatal("login", w.Code)
	}
	env, err := s.OpenEnvironment(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	mux, iam := http.NewServeMux(), s.IAMService()
	f := &fixture{t: t, db: db, env: env.DB, h: mux, cookie: w.Result().Cookies()[0], files: &files{}}
	inspect.NewService(inspect.Options{
		ControlDB: db, Routes: httpx.NewRouteRegistry(iam.AuthorizeMiddleware), ProjectAuth: iam.Project,
		OpenEnvDB: func(ctx context.Context, id string) (*sql.DB, string, error) {
			srv, err := s.OpenEnvironment(ctx, id)
			if err != nil {
				return nil, "", err
			}
			return srv.DB, srv.LegacyAppID(), nil
		},
		CheckFiles: f.files.check,
	}).RegisterRoutes(mux)
	return f
}

func (f *fixture) seed() {
	f.exec(f.db, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen,host_asset_id)
 SELECT 'node-'||k,'main','lab-'||k,'staging','192.0.2.'||i,'hash-'||k,now(),'asset-'||k FROM generate_series(1,201) i,lateral(SELECT lpad(i::text,3,'0') k)d`)
	f.exec(f.env, `INSERT INTO cmdb_instances(kind,id,payload) SELECT 'cmdb_host_t','asset-'||k,jsonb_build_object(
 'id','asset-'||k,'appid','main','host_name','lab-'||k,'host_innerip','192.0.2.'||i,'go_node_id','node-'||k)
 FROM generate_series(1,201) i,lateral(SELECT lpad(i::text,3,'0') k)d`)
	f.exec(f.env, `INSERT INTO cmdb_instances(kind,id,payload) VALUES ('cmdb_host_t','retired','{"id":"retired","appid":"main","lifecycle_status":"retired"}'),('cmdb_host_t','other','{"id":"other","appid":"other"}')`)
}

func selections(p response, n int) []obj {
	out := make([]obj, n)
	for j, h := range p.Items[:n] {
		out[j] = obj{"assetId": h.AssetID, "binding": h.Binding}
	}
	return out
}

const digest = "1111111111111111111111111111111111111111111111111111111111111111"

func file(path string) obj { return obj{"path": path, "sha256": "sha256:" + digest} }

func TestInspectionPagesPostgres(t *testing.T) {
	f := newFixture(t)
	if r := f.call("没有节点", nil, 200); r.NodeTotal != 0 || r.NextCursor != "" || r.NodeFindings == nil {
		t.Fatal("empty")
	}
	if r := f.call("没有主机", obj{"mode": "candidates"}, 200); r.Total != 0 || r.Items == nil {
		t.Fatal("empty candidates")
	}
	f.seed()
	p := f.call("汇总第一页", obj{}, 200)
	if p.NodeTotal != 201 || p.OnlineTotal != 201 || p.TotalNodes != 200 || p.OnlineNodes != 200 || p.NextCursor == "" ||
		p.NodeFindings[0].Status != "online" || !strings.HasPrefix(p.NodeFindings[0].Detail, "hiops-agent 心跳正常") {
		t.Fatalf("summary %+v", p.NodeFindings[0])
	}
	end := f.call("汇总最后一页", obj{"cursor": p.NextCursor}, 200)
	if end.TotalNodes != 1 || end.NextCursor != "" || end.OnlineTotal != 201 {
		t.Fatal("last")
	}
	for j, v := range append(p.NodeFindings, end.NodeFindings...) {
		if v.NodeID != fmt.Sprintf("node-%03d", j+1) {
			t.Fatal("node", j)
		}
	}
	all := f.call("候选", obj{"mode": "candidates"}, 200)
	tail := f.call("候选最后一页", obj{"mode": "candidates", "cursor": all.NextCursor}, 200)
	if all.Total != 201 || len(all.Items) != 200 || len(tail.Items) != 1 || tail.NextCursor != "" {
		t.Fatal("asset count", all.Total)
	}
	f.call("候选的游标不能用来翻汇总", obj{"cursor": all.NextCursor}, 400)
	f.call("汇总的游标不能用来翻候选", obj{"mode": "candidates", "cursor": p.NextCursor}, 400)
	f.call("超过 32 台", obj{"mode": "check", "targets": selections(all, 33)}, 422)
	f.call("一台都没有", obj{"mode": "check", "targets": []obj{}}, 422)
	dup := selections(all, 2)
	dup[1] = dup[0]
	f.call("重复", obj{"mode": "check", "targets": dup}, 422)
	f.call("汇总不能带文件", obj{"file": file("/etc/a.conf")}, 422)

	f.exec(f.db, `UPDATE node_agents SET last_seen=now()-interval '3 min' WHERE id='node-003'`)
	f.exec(f.db, `UPDATE node_agents SET disabled_at=now() WHERE id='node-004'`)
	f.exec(f.db, `UPDATE node_agents SET last_seen=now()+interval '5 minutes' WHERE id='node-005'`)
	// 按候选的顺序分批查完，逐台核对回答的是同一台。
	all.Items = append(all.Items, tail.Items...)
	want := map[int]string{2: "timeout", 3: "disabled", 4: "timeout"}
	for offset := 0; offset < len(all.Items); offset += 32 {
		chunk := selections(all, min(offset+32, len(all.Items)))[offset:]
		got := f.call("分批", obj{"mode": "check", "targets": chunk}, 200)
		if got.Total != len(chunk) || len(got.Items) != len(chunk) {
			t.Fatal("少了结果")
		}
		for j, item := range got.Items {
			status := "ok"
			if s := want[offset+j]; s != "" {
				status = s
			}
			if item.AssetID != fmt.Sprintf("asset-%03d", offset+j+1) || item.Binding != chunk[j]["binding"] || item.Status != status || item.FileStatus != "unchecked" {
				t.Fatalf("第 %d 台：%+v", offset+j+1, item)
			}
		}
	}
	if f.files.asked != nil {
		t.Fatal("没选文件核对，不该问节点")
	}
	f.exec(f.db, "ALTER TABLE cmdb_inventory_assets RENAME TO hidden_assets")
	if r := f.call("读不到登记", obj{"mode": "candidates"}, 500); r.Error.Details["requestId"] == "" {
		t.Fatal("request ID")
	}
}

func TestInspectionFilePostgres(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.exec(f.db, `UPDATE node_agents SET last_seen=now()-interval '3 min' WHERE id='node-006'`)
	f.exec(f.db, `UPDATE node_agents SET token_hash='' WHERE id='node-008'`)
	p := f.call("候选", obj{"mode": "candidates", "limit": 8}, 200)
	req := obj{"mode": "check", "targets": selections(p, 8), "file": obj{"path": "/etc/app/a.conf", "sha256": "sha256:" + strings.Repeat("A", 64)}}
	for _, bad := range []obj{file("a.conf"), file("/etc/../a.conf"), {"path": "/etc/a.conf", "sha256": digest}, {"path": "/etc/a.conf", "sha256": "sha256:1234"}} {
		f.call("文件参数", obj{"mode": "check", "targets": selections(p, 1), "file": bad}, 422)
	}
	f.files.answer = map[string]agentproto.ServiceCheckResult{
		"node-001": {FileState: "match", Message: "文件一致"},
		"node-002": {FileState: "mismatch", Message: "文件不一致"},
		"node-003": {FileState: "missing", Message: "目标文件不存在"},
		"node-004": {Message: "节点程序账号没有读取这个文件的权限"},
		"node-005": {},
	}
	got := f.call("核对", req, 200)
	for j, want := range [][3]string{
		{"ok", "match", ""}, {"ok", "mismatch", ""}, {"ok", "missing", ""},
		{"ok", "unchecked", "节点程序账号没有读取这个文件的权限"},
		{"ok", "unchecked", "节点没有给出核对结论，请复查"},
		{"timeout", "unchecked", ""},
		{"ok", "unchecked", "节点没有在时限内完成核对，请稍后复查"},
		{"unregistered", "unchecked", ""},
	} {
		if v := got.Items[j]; [3]string{v.Status, v.FileStatus, v.Reason} != want {
			t.Fatalf("第 %d 台：%+v，要 %v", j+1, v, want)
		}
	}
	if slices.Contains(f.files.asked, "node-006") || len(f.files.asked) != 6 || f.files.path != "/etc/app/a.conf" || f.files.sum != strings.Repeat("a", 64) {
		t.Fatalf("只问应答正常的主机，摘要用小写：%+v", f.files)
	}
	var detail string
	if err := f.db.QueryRowContext(t.Context(), `SELECT detail::text FROM audit_env_events WHERE action='node.inspect' ORDER BY id DESC LIMIT 1`).Scan(&detail); err != nil || !strings.Contains(detail, "/etc/app/a.conf") {
		t.Fatalf("审计要记下核对了哪个文件：%q %v", detail, err)
	}

	f.files.during = func() { f.exec(f.db, `UPDATE node_agents SET host_asset_id='someone-else' WHERE id='node-001'`) }
	f.call("等节点期间归属变了", obj{"mode": "check", "targets": selections(p, 1), "file": file("/etc/app/a.conf")}, 409)
	blocked := f.call("归属冲突", obj{"mode": "candidates", "limit": 1}, 200).Items[0]
	if blocked.BlockedReason == "" || blocked.NodeID != "" || blocked.Binding != "" {
		t.Fatalf("归属冲突的主机不能巡检：%+v", blocked)
	}
	// 主机名和地址一样也不能当关联依据。
	f.exec(f.db, "UPDATE node_agents SET host_asset_id='' WHERE id='node-002'")
	f.exec(f.env, "UPDATE cmdb_instances SET payload=payload-'go_node_id' WHERE id='asset-002'")
	fresh := f.call("没有关联", obj{"mode": "candidates", "limit": 2}, 200)
	if v := f.call("没有接入", obj{"mode": "check", "targets": selections(fresh, 2)[1:]}, 200).Items[0]; v.Status != "unregistered" || v.NodeID != "" {
		t.Fatalf("不能按名称猜节点：%+v", v)
	}
	f.files.err = context.DeadlineExceeded
	f.call("登记核对任务就超时", obj{"mode": "check", "targets": selections(p, 3)[2:], "file": file("/etc/app/a.conf")}, 503)
}

func TestInspectionRevocationPostgres(t *testing.T) {
	f := newFixture(t)
	f.seed()
	p := f.call("候选", obj{"mode": "candidates", "limit": 3}, 200)
	req := obj{"mode": "check", "targets": selections(p, 1), "file": file("/etc/a.conf")}
	f.exec(f.env, `UPDATE cmdb_instances SET payload=payload||'{"lifecycle_status":"retired"}'::jsonb WHERE id='asset-003'`)
	f.call("已退役", obj{"mode": "check", "targets": selections(p, 3)[2:]}, 403)
	role := func(name, level string) func() {
		return func() {
			f.exec(f.db, `INSERT INTO iam_memberships(project_id,user_id,role,level) VALUES('main','initial-admin',$1,$2) ON CONFLICT(project_id,user_id) DO UPDATE SET role=$1,level=$2`, name, level)
		}
	}
	f.exec(f.db, `UPDATE iam_users SET is_admin=false WHERE id='initial-admin'`)
	role("viewer", "read")()
	f.call("只读成员不能巡检", req, 403)
	role("operator", "operate")()
	f.files.during = role("viewer", "read")
	f.call("等节点期间权限被收回", req, 403)
	role("operator", "operate")()
	f.files.during = func() { f.exec(f.db, "DELETE FROM iam_sessions WHERE user_id='initial-admin'") }
	f.call("等节点期间会话没了", req, 403)
}

// 真实节点程序：分发一个文件，再按同一个路径核对。
func TestInspectionWithRealAgentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	base := "/api/v1/environments/" + h.EnvID
	outside := filepath.Join(t.TempDir(), "plain.conf")
	if err := os.WriteFile(outside, []byte("cfg=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.Agents[0].ExchangeDir, h.EnvServer().LegacyAppID(), h.Agents[0].Environment)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sent.conf"), []byte("cfg=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, a := range h.Agents {
		if _, err := h.EnvServer().DB.ExecContext(t.Context(), `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object(
 'id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text,'go_node_id',$5::text))`,
			"real-"+a.NodeID, h.EnvServer().LegacyAppID(), a.Name, a.Address, a.NodeID); err != nil {
			t.Fatal(err)
		}
	}
	var p response
	h.API("POST", base+"/nodes/inspect", obj{"mode": "candidates"}, 200, &p)
	if p.Total != 2 {
		t.Fatalf("候选 %+v", p)
	}
	check := func(path, sum string) map[string]string {
		t.Helper()
		started := time.Now()
		var got response
		h.API("POST", base+"/nodes/inspect", obj{"mode": "check", "targets": selections(p, 2), "file": obj{"path": path, "sha256": "sha256:" + sum}}, 200, &got)
		if took := time.Since(started); took > 10*time.Second {
			var state string
			_ = h.EnvServer().DB.QueryRowContext(t.Context(), `SELECT string_agg(node_name||' '||status||' '||coalesce(receipt::text,''),'; ') FROM ops_basic_targets`).Scan(&state)
			t.Fatalf("节点在线却等了 %s：%s；%s", took, state, h.Agents[0].StderrText())
		}
		out := map[string]string{}
		for _, v := range got.Items {
			if v.Status != "ok" {
				t.Fatalf("节点应该在线：%+v", v)
			}
			out[v.NodeID] = strings.TrimSpace(v.FileStatus + " " + v.Reason)
		}
		return out
	}
	content := sha256.Sum256([]byte("cfg=1\n"))
	real := hex.EncodeToString(content[:])
	first, second := h.Agents[0].NodeID, h.Agents[1].NodeID
	if got := check("/opt/hiops/files/sent.conf", real); got[first] != "match" || got[second] != "missing" {
		t.Fatalf("收发目录：%v", got)
	}
	if got := check(outside, real); got[first] != "match" || got[second] != "match" {
		t.Fatalf("本机绝对路径：%v", got)
	}
	if got := check(outside, digest); got[first] != "mismatch" || got[second] != "mismatch" {
		t.Fatalf("内容不同：%v", got)
	}
	if got := check(filepath.Dir(outside), real); got[first] != "unchecked 目标路径不是普通文件" {
		t.Fatalf("目录：%v", got)
	}

	// 旧版节点不带核对文件的声明：平台当场答复，不等满时限，也不把任务派过去。
	h.StopAgent(h.Agents[0])
	token, err := os.ReadFile(h.Agents[0].TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	defer func() { <-done }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			req, _ := http.NewRequestWithContext(ctx, "POST", h.HTTP.URL+agentproto.OperationPrefix+"claim", nil)
			req.Header.Set("X-Node-ID", first)
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
			req.Header.Set(agentproto.ServiceCheckHeader, agentproto.ServiceCheckVersion)
			if res, err := http.DefaultClient.Do(req); err == nil {
				body, _ := io.ReadAll(res.Body)
				res.Body.Close()
				if bytes.Contains(body, []byte("filePath")) {
					t.Errorf("任务派给了旧版节点：%s", body)
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	if got := check(outside, real); got[first] != "unchecked 节点程序版本过旧，升级后才能核对文件" || got[second] != "match" {
		t.Fatalf("旧版节点：%v", got)
	}
}
