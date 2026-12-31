package inspect_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/iam/perm"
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
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/node/inspect"
	"hiops/internal/testkit"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

type obj = map[string]any

type response struct {
	Items []struct{ HostID, Status, FileStatus, Reason string }
	Error httpx.ErrorBody
}

const digest = "1111111111111111111111111111111111111111111111111111111111111111"

func file(path, sum string) obj { return obj{"path": path, "sha256": sum} }

func TestInspectPostgres(t *testing.T) {
	db := testkit.Environment(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// h1 到 h5 在线，h6 离线，h7 停用，h8 没有接入，h9 已退役，h10 已删除。
	exec(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) SELECT 'main','h'||i,'lab-'||i,'192.0.2.'||i,'active' FROM generate_series(1,10) i`)
	exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,host_asset_id) SELECT 'n'||i,'main','lab-'||i,'192.0.2.'||i,'hash-'||i,now(),'h'||i FROM generate_series(1,7) i`)
	exec(`UPDATE node_agents SET last_seen=now()-interval '3 min' WHERE id='n6'`)
	exec(`UPDATE node_agents SET disabled_at=now() WHERE id='n7'`)
	exec(`UPDATE cmdb_hosts SET lifecycle='retired',retired_at=now() WHERE environment_id='main' AND id='h9'`)
	exec(`UPDATE cmdb_hosts SET deleted_at=now() WHERE environment_id='main' AND id='h10'`)
	// 名称和地址一样，没有关联也不能当成接入了。
	exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,host_asset_id) VALUES('n8','main','lab-8','192.0.2.8','hash-8',now(),'')`)

	// 代替节点答题，记下问了谁、问了什么。
	var asked []string
	var question string
	var refuse error
	answers := map[string]agentproto.ServiceCheckResult{
		"n1": {FileState: "match", Message: "文件一致"},
		"n2": {FileState: "missing", Message: "目标文件不存在"},
		"n3": {Message: "节点程序账号没有读取这个文件的权限"},
		"n4": {},
	}
	mux := http.NewServeMux()
	inspect.API{
		API: envapi.API{
			Routes: httpx.NewRouteRegistry(nil), Tag: "node",
			ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
				return httpx.Actor{ID: "tester", Username: "tester", SubjectType: "user"}, true
			},
			DB: db,
		},
		CheckFiles: func(ctx context.Context, _ *sql.DB, env string, nodes []string, path, sum string) (map[string]agentproto.ServiceCheckResult, error) {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 18*time.Second {
				return nil, errors.New("要有时限")
			}
			asked, question = nodes, env+" "+path+" "+sum
			return answers, refuse
		},
	}.Register(mux)
	call := func(want int, input obj) (out response) {
		t.Helper()
		body, _ := json.Marshal(input)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", httpx.APIV1Prefix+"/environments/main/nodes/inspect", bytes.NewReader(body)))
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != want {
			t.Fatalf("%v：HTTP %d，应为 %d：%s", input, w.Code, want, w.Body)
		}
		return out
	}
	summary := func(r response) string {
		parts := make([]string, len(r.Items))
		for i, v := range r.Items {
			parts[i] = strings.TrimSpace(strings.Join([]string{v.HostID, v.Status, v.FileStatus, v.Reason}, " "))
		}
		return strings.Join(parts, "\n")
	}

	all := []string{"h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9", "h10", "h1"}
	if got := summary(call(200, obj{"hostIds": all})); asked != nil || got != "h1 online\nh10 gone\nh2 online\nh3 online\nh4 online\nh5 online\nh6 offline\nh7 disabled\nh8 none\nh9 gone" {
		t.Fatalf("接入状态（问了 %v）：\n%s", asked, got)
	}
	got := summary(call(200, obj{"hostIds": all[:6], "file": file("/etc/app/a.conf", strings.Repeat("A", 64))}))
	if want := `h1 online match
h2 online missing
h3 online unchecked 节点程序账号没有读取这个文件的权限
h4 online unchecked 节点没有给出核对结论，请复查
h5 online unchecked 节点没有在时限内完成核对，请稍后复查
h6 offline unchecked`; got != want {
		t.Fatalf("文件核对：\n%s", got)
	}
	if !slices.Equal(asked, []string{"n1", "n2", "n3", "n4", "n5"}) || question != "main /etc/app/a.conf "+strings.Repeat("a", 64) {
		t.Fatalf("只问在线的主机，摘要用小写：%v %s", asked, question)
	}
	var detail string
	if err := db.QueryRow(`SELECT detail::text FROM audit_env_events WHERE action='node.inspect' ORDER BY id DESC LIMIT 1`).Scan(&detail); err != nil || !strings.Contains(detail, "/etc/app/a.conf") {
		t.Fatalf("审计要记下核对了哪个文件：%q %v", detail, err)
	}

	for _, ids := range [][]string{{}, {"h1", " "}, {"h1", "h2\x00"}, strings.Split(strings.Repeat("a", 33), "")} {
		if r := call(422, obj{"hostIds": ids}); !strings.Contains(fmt.Sprint(r.Error.Details["fields"]), "hostIds") {
			t.Errorf("没有指明 hostIds：%+v", r.Error)
		}
	}
	for field, bad := range map[string]obj{
		"file.path":   {"hostIds": all[:1], "file": file("/etc/../a.conf", digest)},
		"file.sha256": {"hostIds": all[:1], "file": file("/etc/a.conf", "sha256:"+digest)},
	} {
		if r := call(422, bad); !strings.Contains(fmt.Sprint(r.Error.Details["fields"]), strings.TrimSpace(field)) {
			t.Errorf("没有说明是 %s：%+v", field, r.Error)
		}
	}
	call(400, obj{"hostIds": all[:1], "hosts": all[:1]})
	refuse = errors.New("登记核对任务失败")
	call(500, obj{"hostIds": all[:1], "file": file("/etc/app/a.conf", digest)})
}

// 真实节点程序：分发一个文件，再按同一个路径核对。
func TestInspectionWithRealAgentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	base := "/api/v1/environments/" + h.EnvID
	outside := filepath.Join(t.TempDir(), "plain.conf")
	if err := os.WriteFile(outside, []byte("cfg=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.Agents[0].ExchangeDir, h.EnvID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sent.conf"), []byte("cfg=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 2)
	for i, a := range h.Agents {
		var host struct{ ID string }
		h.API("POST", base+"/hosts", obj{"hostName": a.Name, "address": a.Address, "lifecycleStatus": "active"}, 201, &host)
		ids[i] = host.ID
	}
	assettest.Refuse(t, assettest.Member(t, h, "viewer", "read"), "POST", base+"/nodes/inspect", obj{"hostIds": ids}, 403)
	check := func(path, sum string) map[string]string {
		t.Helper()
		started := time.Now()
		var got response
		h.API("POST", base+"/nodes/inspect", obj{"hostIds": ids, "file": obj{"path": path, "sha256": sum}}, 200, &got)
		if took := time.Since(started); took > 10*time.Second {
			var state string
			_ = h.DB.QueryRowContext(t.Context(), `SELECT string_agg(node_name||' '||status||' '||coalesce(receipt::text,''),'; ') FROM ops_job_targets WHERE environment_id=$1`, h.EnvID).Scan(&state)
			t.Fatalf("节点在线却等了 %s：%s；%s", took, state, h.Agents[0].StderrText())
		}
		out := map[string]string{}
		for _, v := range got.Items {
			if v.Status != "online" {
				t.Fatalf("节点应该在线：%+v", v)
			}
			out[v.HostID] = strings.TrimSpace(v.FileStatus + " " + v.Reason)
		}
		return out
	}
	content := sha256.Sum256([]byte("cfg=1\n"))
	real := hex.EncodeToString(content[:])
	first, second := ids[0], ids[1]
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
			req.Header.Set("X-Node-ID", h.Agents[0].NodeID)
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
