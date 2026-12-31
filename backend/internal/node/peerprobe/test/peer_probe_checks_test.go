package peerprobe_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/node/peerprobe"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// 节点页“节点间连通”用的接口（P6-09）：列出源节点的许可和最近一次结果、按许可发起检查、读结果。
// 节点、许可、探测都是临时库里的合成记录；源节点不会真的去连接，结果由测试直接改探测记录模拟。

func markNodeOffline(t *testing.T, h *sampleproduct.ClusterHarness, id string) {
	t.Helper()
	if _, err := h.DB.Exec(`UPDATE node_agents SET last_seen=clock_timestamp()-interval '10 minutes' WHERE environment_id=$1 AND id=$2`, h.EnvID, id); err != nil {
		t.Fatalf("mark %s offline: %v", id, err)
	}
}

func probeStatusInDB(t *testing.T, h *sampleproduct.ClusterHarness, id string) (status string, sameActor bool) {
	t.Helper()
	err := h.DB.QueryRow(`SELECT q.status, q.actor=p.created_by FROM node_peer_probes q
 JOIN node_peer_permits p ON p.environment_id=q.environment_id AND p.source_node=q.source_node AND p.target_node=q.target_node AND p.target_port=q.target_port
 WHERE q.id=$1 AND q.environment_id=$2`, id, h.EnvID).Scan(&status, &sameActor)
	if err != nil {
		t.Fatalf("read probe %s: %v", id, err)
	}
	return status, sameActor
}

func TestPeerProbeChecksListStartAndReadPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	seedSyntheticNode(t, h.DB, env, "chk-src", "10.62.1.10", false)
	seedSyntheticNode(t, h.DB, env, "chk-dst-b", "10.62.1.12", false)
	seedSyntheticNode(t, h.DB, env, "chk-dst-a", "10.62.1.11", false)
	seedSyntheticNode(t, h.DB, env, "chk-off", "10.62.1.13", false)
	markNodeOffline(t, h, "chk-off")

	base := fmt.Sprintf("/api/v1/environments/%s", env)
	permits := base + "/nodes/chk-src/peer-permits"
	probes := base + "/nodes/chk-src/peer-probes"

	// 没有许可时列表为空，源节点在线。
	var list peerprobe.PeerProbePermitList
	doPermitJSON(t, h, http.MethodGet, permits, nil, http.StatusOK, &list)
	if list.SourceNode != "chk-src" || !list.SourceOnline || len(list.Items) != 0 {
		t.Fatalf("empty list mismatch: %+v", list)
	}

	doPermitJSON(t, h, http.MethodPut, permits, map[string]any{"targetNode": "chk-dst-b", "port": 22}, http.StatusOK, nil)
	doPermitJSON(t, h, http.MethodPut, permits, map[string]any{"targetNode": "chk-dst-a", "port": 443}, http.StatusOK, nil)
	doPermitJSON(t, h, http.MethodPut, permits, map[string]any{"targetNode": "chk-dst-a", "port": 80}, http.StatusOK, nil)
	doPermitJSON(t, h, http.MethodGet, permits, nil, http.StatusOK, &list)
	var order []string
	for _, item := range list.Items {
		order = append(order, fmt.Sprintf("%s/%s/%s:%d", item.TargetNode, item.TargetName, item.TargetAddress, item.Port))
		if item.CreatedBy == "" || item.CreatedAt.IsZero() || item.LastStatus != "" || item.LastProbeID != "" || item.LastCheckedAt != nil {
			t.Fatalf("fresh permit carries wrong metadata: %+v", item)
		}
	}
	if got := strings.Join(order, ","); got != "chk-dst-a/chk-dst-a/10.62.1.11:80,chk-dst-a/chk-dst-a/10.62.1.11:443,chk-dst-b/chk-dst-b/10.62.1.12:22" {
		t.Fatalf("permit order = %s", got)
	}

	// 按许可发起：202、排队中，探测记录用许可里记下的地址和端口，发起人是当前用户。
	var started peerprobe.PeerProbeStatusView
	doPermitJSON(t, h, http.MethodPost, probes, map[string]any{"targetNode": "chk-dst-a", "port": 443}, http.StatusAccepted, &started)
	if started.ID == "" || started.SourceNode != "chk-src" || started.TargetNode != "chk-dst-a" || started.Port != 443 || started.Status != "queued" {
		t.Fatalf("start view mismatch: %+v", started)
	}
	if status, same := probeStatusInDB(t, h, started.ID); status != "queued" || !same {
		t.Fatalf("queued probe in db: status=%s sameActor=%v", status, same)
	}
	var read peerprobe.PeerProbeStatusView
	doPermitJSON(t, h, http.MethodGet, base+"/peer-probes/"+started.ID, nil, http.StatusOK, &read)
	if read != started {
		t.Fatalf("read %+v, want %+v", read, started)
	}
	doPermitJSON(t, h, http.MethodGet, permits, nil, http.StatusOK, &list)
	if item := list.Items[1]; item.LastProbeID != started.ID || item.LastStatus != "queued" || item.LastCheckedAt == nil {
		t.Fatalf("list does not show queued probe: %+v", item)
	}

	// 源节点回执可达后，读结果和列表都显示可达。
	if _, err := h.DB.Exec(`UPDATE node_peer_probes SET status='reachable',finished_at=clock_timestamp() WHERE id=$1`, started.ID); err != nil {
		t.Fatal(err)
	}
	doPermitJSON(t, h, http.MethodGet, base+"/peer-probes/"+started.ID, nil, http.StatusOK, &read)
	if read.Status != "reachable" {
		t.Fatalf("reachable probe read as %q", read.Status)
	}
	doPermitJSON(t, h, http.MethodGet, permits, nil, http.StatusOK, &list)
	if item := list.Items[1]; item.LastStatus != "reachable" || item.LastCheckedAt == nil {
		t.Fatalf("list does not show reachable probe: %+v", item)
	}

	// 排队超过 30 秒没人领取的按超时显示。
	var stale peerprobe.PeerProbeStatusView
	doPermitJSON(t, h, http.MethodPost, probes, map[string]any{"targetNode": "chk-dst-b", "port": 22}, http.StatusAccepted, &stale)
	if _, err := h.DB.Exec(`UPDATE node_peer_probes SET created_at=clock_timestamp()-interval '1 minute' WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	doPermitJSON(t, h, http.MethodGet, base+"/peer-probes/"+stale.ID, nil, http.StatusOK, &read)
	if read.Status != "expired" {
		t.Fatalf("stale probe read as %q", read.Status)
	}
	doPermitJSON(t, h, http.MethodGet, permits, nil, http.StatusOK, &list)
	if item := list.Items[2]; item.LastProbeID != stale.ID || item.LastStatus != "expired" {
		t.Fatalf("list does not show expired probe: %+v", item)
	}

	// 没有许可的端口 404，坏请求 422，不留探测记录。
	var before int
	if err := h.DB.QueryRow(`SELECT count(*) FROM node_peer_probes WHERE environment_id=$1`, env).Scan(&before); err != nil {
		t.Fatal(err)
	}
	doPermitJSON(t, h, http.MethodPost, probes, map[string]any{"targetNode": "chk-dst-a", "port": 8080}, http.StatusNotFound, nil)
	st, raw := doPermitRaw(t, h, http.MethodPost, probes, ptr(`{"targetNode":"chk-dst-a","port":0}`), true)
	assertPermitValidationFields(t, "probe port 0", st, raw, []string{"port"})
	st, raw = doPermitRaw(t, h, http.MethodPost, probes, ptr(`{"targetNode":"chk-src","port":22}`), true)
	assertPermitValidationFields(t, "probe self", st, raw, []string{"targetNode"})

	// 源节点不在线时 409，列表标出不在线。
	offline := base + "/nodes/chk-off/peer-permits"
	doPermitJSON(t, h, http.MethodPut, offline, map[string]any{"targetNode": "chk-dst-a", "port": 443}, http.StatusOK, nil)
	doPermitJSON(t, h, http.MethodPost, base+"/nodes/chk-off/peer-probes", map[string]any{"targetNode": "chk-dst-a", "port": 443}, http.StatusConflict, nil)
	doPermitJSON(t, h, http.MethodGet, offline, nil, http.StatusOK, &list)
	if list.SourceOnline || len(list.Items) != 1 {
		t.Fatalf("offline source list mismatch: %+v", list)
	}
	var after int
	if err := h.DB.QueryRow(`SELECT count(*) FROM node_peer_probes WHERE environment_id=$1`, env).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("rejected starts left probes: before=%d after=%d", before, after)
	}

	// 不在本环境的节点 404。
	doPermitJSON(t, h, http.MethodGet, base+"/nodes/missing-node/peer-permits", nil, http.StatusNotFound, nil)
}

func TestPeerProbeChecksQueueLimitAndPermissionsPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	seedSyntheticNode(t, h.DB, env, "lim-src", "10.63.1.10", false)
	seedSyntheticNode(t, h.DB, env, "lim-dst", "10.63.1.11", false)
	base := fmt.Sprintf("/api/v1/environments/%s/nodes/lim-src", env)
	doPermitJSON(t, h, http.MethodPut, base+"/peer-permits", map[string]any{"targetNode": "lim-dst", "port": 443}, http.StatusOK, nil)

	// 同一源节点同时最多 12 个没结束的探测，第 13 个 409。
	body := map[string]any{"targetNode": "lim-dst", "port": 443}
	for i := 0; i < 12; i++ {
		doPermitJSON(t, h, http.MethodPost, base+"/peer-probes", body, http.StatusAccepted, nil)
	}
	raw := doPermitJSON(t, h, http.MethodPost, base+"/peer-probes", body, http.StatusConflict, nil)
	if !strings.Contains(string(raw), "队列已满") {
		t.Fatalf("queue limit message: %s", raw)
	}

	// 只读成员能看许可，不能发起；操作员也不能发起（与授予许可同为环境管理员）；未登录 401。
	viewer, viewerID := loginPermitUser(t, h, "chk_view_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", env, viewerID), map[string]string{"level": "read"}, http.StatusOK, nil)
	operator, operatorID := loginPermitUser(t, h, "chk_op_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", env, operatorID), map[string]string{"level": "operate"}, http.StatusOK, nil)
	var list peerprobe.PeerProbePermitList
	doPermitJSON(t, viewer, http.MethodGet, base+"/peer-permits", nil, http.StatusOK, &list)
	if len(list.Items) != 1 {
		t.Fatalf("viewer list mismatch: %+v", list)
	}
	payload := `{"targetNode":"lim-dst","port":443}`
	if st, raw := doPermitRaw(t, viewer, http.MethodPost, base+"/peer-probes", &payload, true); st != http.StatusForbidden {
		t.Fatalf("viewer start: got %d want 403 (%s)", st, raw)
	}
	if st, raw := doPermitRaw(t, operator, http.MethodPost, base+"/peer-probes", &payload, true); st != http.StatusForbidden {
		t.Fatalf("operator start: got %d want 403 (%s)", st, raw)
	}
	if st, raw := doPermitRaw(t, h, http.MethodGet, base+"/peer-permits", nil, false); st != http.StatusUnauthorized {
		t.Fatalf("unauth list: got %d want 401 (%s)", st, raw)
	}
}

func ptr(s string) *string { return &s }

func TestPeerProbeSameAddressPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/nodes/source/"
	seedSyntheticNode(t, h.DB, h.EnvID, "source", "10.62.4.10", false)
	for _, dst := range []string{"dst-a", "dst-b"} {
		seedSyntheticNode(t, h.DB, h.EnvID, dst, "10.62.4.11", false)
		doPermitJSON(t, h, http.MethodPut, base+"peer-permits", map[string]any{"targetNode": dst, "port": 443}, http.StatusOK, nil)
	}
	var started peerprobe.PeerProbeStatusView
	doPermitJSON(t, h, http.MethodPost, base+"peer-probes", map[string]any{"targetNode": "dst-b", "port": 443}, http.StatusAccepted, &started)
	var list peerprobe.PeerProbePermitList
	doPermitJSON(t, h, http.MethodGet, base+"peer-permits", nil, http.StatusOK, &list)
	if len(list.Items) != 2 || list.Items[0].LastProbeID != "" || list.Items[1].TargetNode != "dst-b" || list.Items[1].LastProbeID != started.ID || started.ID == "" {
		t.Fatalf("expected one probe for dst-b, got %+v", list.Items)
	}
	// 目标换地址后，不能借用仍指向旧地址的另一台节点的许可。
	if _, err := h.DB.Exec(`UPDATE node_agents SET address='10.62.4.12' WHERE environment_id=$1 AND id='dst-b'`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	doPermitJSON(t, h, http.MethodPost, base+"peer-probes", map[string]any{"targetNode": "dst-b", "port": 443}, http.StatusConflict, nil)
	var count int
	if err := h.DB.QueryRow(`SELECT count(*) FROM node_peer_probes WHERE environment_id=$1`, h.EnvID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("probes = %d, err = %v", count, err)
	}
}
