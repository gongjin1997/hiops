package node_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// 执行节点页“本地服务”用的接口（P6-09）：提交启动、停止、重载、查询状态，按编号读结果，列出节点最近的动作。
// 节点和动作都是临时库里的合成记录，没有真的节点领取；结束状态由测试直接改动作记录模拟。

func seedLifecycleNode(t *testing.T, h *sampleproduct.ClusterHarness, id, address string) {
	t.Helper()
	sum := sha256.Sum256([]byte("lifecycle-token-" + h.EnvID + "-" + id))
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen)
 VALUES($1,$2,$1,$3,$4,now())`, id, h.EnvID, address, hex.EncodeToString(sum[:])); err != nil {
		t.Fatalf("seed node %s: %v", id, err)
	}
}

// lifecycleMember 新建一个账号、按角色加入环境并登录，返回用它的会话发请求的副本。
func lifecycleMember(t *testing.T, h *sampleproduct.ClusterHarness, level string) *sampleproduct.ClusterHarness {
	t.Helper()
	username := "lc_" + level + "_" + store.UID()[:6]
	var person struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{"username": username, "name": username}, http.StatusCreated, &person)
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", h.EnvID, person.Account.ID), map[string]string{"level": level}, http.StatusOK, nil)
	member := *h
	login := func(password string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{"username": username, "password": password}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = cookie
			case httpx.CSRFCookieName:
				member.CSRFCookie = cookie
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("login %s: status %d", username, res.StatusCode)
		}
	}
	login(person.TemporaryPassword)
	permanent := "Lifecycle9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	login(permanent)
	return &member
}

func lifecycleFailure(t *testing.T, h *sampleproduct.ClusterHarness, body map[string]string, want int, message string) {
	t.Helper()
	var out struct {
		Error struct{ Message string } `json:"error"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/node-lifecycle", body, want, &out)
	if !strings.Contains(out.Error.Message, message) {
		t.Fatalf("POST %v: message %q, want it to contain %q", body, out.Error.Message, message)
	}
}

func TestNodeLifecycleSubmitReadAndListPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedLifecycleNode(t, h, "lc-a", "10.63.1.10")
	seedLifecycleNode(t, h, "lc-b", "10.63.1.11")
	base := "/api/v1/environments/" + h.EnvID

	var list node.NodeLifecycleOperationList
	h.API(http.MethodGet, base+"/nodes/lc-a/lifecycle", nil, http.StatusOK, &list)
	if list.NodeID != "lc-a" || list.Items == nil || len(list.Items) != 0 {
		t.Fatalf("empty list: %+v", list)
	}

	// 提交查询状态：202 和编号；读出来是排队中，记了发起人和提交时间。
	var queued struct{ ID string }
	h.API(http.MethodPost, base+"/node-lifecycle", map[string]string{"nodeId": "lc-a", "action": "status"}, http.StatusAccepted, &queued)
	if queued.ID == "" {
		t.Fatal("no operation id")
	}
	var view node.NodeLifecycleOperationView
	h.API(http.MethodGet, base+"/node-lifecycle/"+queued.ID, nil, http.StatusOK, &view)
	var app string
	if err := h.DB.QueryRow(`SELECT application FROM node_service_operations WHERE id=$1`, queued.ID).Scan(&app); err != nil {
		t.Fatal(err)
	}
	if view.ID != queued.ID || view.NodeID != "lc-a" || view.Action != "status" || view.Status != "queued" || view.Application != app ||
		view.State != nil || view.Actor == "" || view.CreatedAt.IsZero() || view.FinishedAt != nil {
		t.Fatalf("queued view: %+v", view)
	}

	// 同一个动作重复提交拿到同一个编号；换一个动作时说清楚节点正忙。
	var again struct{ ID string }
	h.API(http.MethodPost, base+"/node-lifecycle", map[string]string{"nodeId": "lc-a", "action": "status"}, http.StatusAccepted, &again)
	if again.ID != queued.ID {
		t.Fatalf("repeat produced %q, want %q", again.ID, queued.ID)
	}
	lifecycleFailure(t, h, map[string]string{"nodeId": "lc-a", "action": "stop"}, http.StatusConflict, "节点已有待处理的服务动作")

	// 节点回执后读到结束状态和服务状态。
	if _, err := h.DB.Exec(`UPDATE node_service_operations SET status='succeeded',observed_state='active',finished_at=clock_timestamp() WHERE id=$1`, queued.ID); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodGet, base+"/node-lifecycle/"+queued.ID, nil, http.StatusOK, &view)
	if view.Status != "succeeded" || view.State == nil || *view.State != "active" || view.FinishedAt == nil {
		t.Fatalf("finished view: %+v", view)
	}

	// 再提交启动并让它排队超过 5 分钟：列表按提交时间倒序，排队过久的显示未领取已过期。
	var started struct{ ID string }
	h.API(http.MethodPost, base+"/node-lifecycle", map[string]string{"nodeId": "lc-a", "action": "start"}, http.StatusAccepted, &started)
	if _, err := h.DB.Exec(`UPDATE node_service_operations SET created_at=clock_timestamp()-interval '6 minutes' WHERE id=$1`, started.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.Exec(`UPDATE node_service_operations SET created_at=clock_timestamp()-interval '10 minutes' WHERE id=$1`, queued.ID); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodGet, base+"/nodes/lc-a/lifecycle", nil, http.StatusOK, &list)
	if len(list.Items) != 2 || list.Items[0].ID != started.ID || list.Items[0].Status != "expired" || list.Items[0].Action != "start" ||
		list.Items[1].ID != queued.ID || list.Items[1].Status != "succeeded" {
		t.Fatalf("list after two actions: %+v", list.Items)
	}
	expired := list.Items[0]
	if expired.FinishedAt == nil || !expired.FinishedAt.Equal(expired.CreatedAt.Add(5*time.Minute)) {
		t.Fatalf("排队过期时间与截止时间不一致 %+v", expired)
	}
	check := func(status string, deadline time.Time) {
		t.Helper()
		var current node.NodeLifecycleOperationView
		h.API(http.MethodGet, base+"/node-lifecycle/"+started.ID, nil, 200, &current)
		if current.Status != status || current.FinishedAt == nil || !current.FinishedAt.Equal(deadline) {
			t.Fatalf("状态 %s，预期截止 %s，实际 %+v", status, deadline, current)
		}
	}
	check("expired", *expired.FinishedAt)
	var leaseEnd time.Time
	if err := h.DB.QueryRow(`UPDATE node_service_operations SET status='leased',lease_until=clock_timestamp()-interval '1 minute' WHERE id=$1 RETURNING lease_until`, started.ID).Scan(&leaseEnd); err != nil {
		t.Fatal(err)
	}
	check("unknown", leaseEnd)
	// 下次领取前的清理也不能把实际截止改成清理执行时间。
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if busy, err := node.NodeLifecycleInFlight(t.Context(), tx, "lc-a"); err != nil || busy {
		t.Fatal(busy, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check("unknown", leaseEnd)
	h.API(http.MethodGet, base+"/nodes/lc-b/lifecycle", nil, http.StatusOK, &list)
	if len(list.Items) != 0 {
		t.Fatalf("other node sees lc-a actions: %+v", list.Items)
	}

	// 没登记的节点 404；停用的节点说明原因。
	h.API(http.MethodGet, base+"/nodes/lc-missing/lifecycle", nil, http.StatusNotFound, nil)
	lifecycleFailure(t, h, map[string]string{"nodeId": "lc-missing", "action": "start"}, http.StatusNotFound, "当前环境没有此登记节点")
	if _, err := h.DB.Exec(`UPDATE node_agents SET disabled_at=clock_timestamp() WHERE environment_id=$1 AND id='lc-b'`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	lifecycleFailure(t, h, map[string]string{"nodeId": "lc-b", "action": "start"}, http.StatusConflict, "已登记节点停用")
}

func TestNodeLifecyclePermissionsPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedLifecycleNode(t, h, "lc-p", "10.63.2.10")
	base := "/api/v1/environments/" + h.EnvID
	var queued struct{ ID string }
	h.API(http.MethodPost, base+"/node-lifecycle", map[string]string{"nodeId": "lc-p", "action": "status"}, http.StatusAccepted, &queued)

	// 只读成员能看列表和结果，不能提交。
	viewer := lifecycleMember(t, h, "read")
	var list node.NodeLifecycleOperationList
	viewer.API(http.MethodGet, base+"/nodes/lc-p/lifecycle", nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].ID != queued.ID {
		t.Fatalf("viewer list: %+v", list.Items)
	}
	viewer.API(http.MethodGet, base+"/node-lifecycle/"+queued.ID, nil, http.StatusOK, nil)
	viewer.API(http.MethodPost, base+"/node-lifecycle", map[string]string{"nodeId": "lc-p", "action": "status"}, http.StatusForbidden, nil)

	// 操作级成员过了路由权限，但本地服务控制要环境管理员：403 并说明原因，不留记录。
	operator := lifecycleMember(t, h, "operate")
	lifecycleFailure(t, operator, map[string]string{"nodeId": "lc-p", "action": "status"}, http.StatusForbidden, "本地服务控制需要当前环境管理员权限")
	var count int
	if err := h.DB.QueryRow(`SELECT count(*) FROM node_service_operations WHERE environment_id=$1`, h.EnvID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("operations after refused submit: %d (%v)", count, err)
	}
}
