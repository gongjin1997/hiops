package host_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// TestHostBatchDeleteSoftPG16 covers P6-09 host deletion (页面设计「主机资产」, 决策 D59):
// the whole batch is refused when one host is busy or missing, deleted hosts keep
// their row under the deleted kind and drop out of every host read, their Go nodes
// are retired, and the name and address can be registered again.
func TestHostBatchDeleteSoftPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID
	envDB := h.EnvDB()
	hostsURL := fmt.Sprintf("/api/v1/environments/%s/hosts", envID)
	deleteURL := hostsURL + "/batch-delete"

	create := func(name, address string) host.HostAssetView {
		t.Helper()
		var v host.HostAssetView
		doHostJSON(t, h, http.MethodPost, hostsURL, map[string]any{"hostName": name, "address": address}, http.StatusCreated, &v)
		return v
	}
	hostA := create("del-host-a", "10.77.1.10")
	hostB := create("del-host-b", "10.77.1.11")
	hostC := create("del-host-c", "10.77.1.12")
	busy := create("del-host-busy", "10.77.1.13")
	var usage host.HostUsage
	doHostJSON(t, h, http.MethodPost, hostsURL+"/"+busy.ID+"/usage", map[string]any{"purpose": "删除门控校验使用登记"}, http.StatusCreated, &usage)

	// A Go node linked to host A must be retired together with the host.
	nodeID := "del-node-" + store.UID()[:6]
	sum := sha256.Sum256([]byte("del-token-" + nodeID))
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,host_asset_id)
 VALUES($1,$2,'del-host-a','10.77.1.10',$3,now(),$4)`, nodeID, envID, hex.EncodeToString(sum[:]), hostA.ID); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	rowsBefore := countHostRows(t, envDB)

	// 1. Invalid bodies are refused field by field and change nothing.
	for _, c := range []struct {
		label, body string
		fields      []string
	}{
		{"missing", `{}`, []string{"ids"}},
		{"empty", `{"ids":[]}`, []string{"ids"}},
		{"not-array", `{"ids":"abc"}`, []string{"ids"}},
		{"blank-and-dup", fmt.Sprintf(`{"ids":[%q,"  ",%q]}`, hostA.ID, hostA.ID), []string{"ids[1]", "ids[2]"}},
		{"unknown", fmt.Sprintf(`{"ids":[%q],"force":true}`, hostA.ID), []string{"force"}},
		{"dup-key", fmt.Sprintf(`{"ids":[%q],"ids":[%q]}`, hostA.ID, hostB.ID), []string{"ids"}},
	} {
		body := c.body
		st, raw := doHostRawText(t, h, http.MethodPost, deleteURL, &body, true)
		assertHostValidationFields(t, "delete-"+c.label, st, raw, c.fields)
	}
	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("host-%03d", i)
	}
	rawTooMany, _ := json.Marshal(map[string]any{"ids": tooMany})
	sTooMany := string(rawTooMany)
	st, raw := doHostRawText(t, h, http.MethodPost, deleteURL, &sTooMany, true)
	assertHostValidationFields(t, "delete-too-many", st, raw, []string{"ids"})

	// 2. Read-only members and anonymous callers cannot delete.
	viewer, viewerID := loginHostUser(t, h, "host_del_view_"+store.UID()[:6])
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, viewerID), map[string]string{"role": "viewer"}, http.StatusOK, nil)
	body := fmt.Sprintf(`{"ids":[%q]}`, hostA.ID)
	if st, raw := doHostRawText(t, viewer, http.MethodPost, deleteURL, &body, true); st != http.StatusForbidden {
		t.Fatalf("viewer delete: got %d want 403 (%s)", st, raw)
	}
	if st, raw := doHostRawText(t, h, http.MethodPost, deleteURL, &body, false); st != http.StatusUnauthorized {
		t.Fatalf("anonymous delete: got %d want 401 (%s)", st, raw)
	}

	// 3. One busy host keeps the whole batch: 409 names the host and the reason.
	raw = doHostJSON(t, h, http.MethodPost, deleteURL, map[string]any{"ids": []string{hostA.ID, busy.ID}}, http.StatusConflict, nil)
	if text := string(raw); !strings.Contains(text, "del-host-busy") || !strings.Contains(text, "无法删除") || !strings.Contains(text, "这一批都没有删除") ||
		strings.Contains(text, "del-host-a") {
		t.Fatalf("busy batch message: %s", text)
	}
	// 4. A missing host keeps the whole batch too.
	doHostJSON(t, h, http.MethodPost, deleteURL, map[string]any{"ids": []string{hostA.ID, "no-such-host"}}, http.StatusNotFound, nil)
	if got := countHostRows(t, envDB); got != rowsBefore {
		t.Fatalf("refused deletes changed hosts: %d rows, want %d", got, rowsBefore)
	}
	var retired bool
	if err := h.DB.QueryRow(`SELECT retired_at IS NOT NULL FROM node_agents WHERE id=$1`, nodeID).Scan(&retired); err != nil || retired {
		t.Fatalf("refused delete retired node: %v %v", retired, err)
	}

	// 5. Another environment cannot reach these hosts.
	var envB struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name": "host-del-env-" + store.UID()[:6], "class": "staging", "stageRoot": t.TempDir(),
	}, http.StatusCreated, &envB)
	doHostJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/hosts/batch-delete", envB.ID),
		map[string]any{"ids": []string{hostA.ID}}, http.StatusNotFound, nil)

	// 6. Delete A and B together.
	var list struct {
		Items []host.HostAssetView `json:"items"`
		Total int                  `json:"total"`
	}
	h.API(http.MethodGet, hostsURL, nil, http.StatusOK, &list)
	listedBefore := list.Total
	var result host.DeleteHostsResult
	doHostJSON(t, h, http.MethodPost, deleteURL, map[string]any{"ids": []string{hostA.ID, hostB.ID}}, http.StatusOK, &result)
	if result.Deleted != 2 || len(result.IDs) != 2 || result.IDs[0] != hostA.ID || result.IDs[1] != hostB.ID {
		t.Fatalf("delete result: %+v", result)
	}
	list.Items, list.Total = nil, 0
	h.API(http.MethodGet, hostsURL, nil, http.StatusOK, &list)
	for _, item := range list.Items {
		if item.ID == hostA.ID || item.ID == hostB.ID {
			t.Fatalf("deleted host still listed: %+v", item)
		}
	}
	if list.Total != listedBefore-2 {
		t.Fatalf("list after delete: total %d, want %d", list.Total, listedBefore-2)
	}
	doHostJSON(t, h, http.MethodGet, hostsURL+"/"+hostA.ID, nil, http.StatusNotFound, nil)
	doHostJSON(t, h, http.MethodPut, hostsURL+"/"+hostA.ID+"/lifecycle", map[string]any{"revision": hostA.Revision, "status": "maintenance"}, http.StatusNotFound, nil)
	doHostJSON(t, h, http.MethodPost, deleteURL, map[string]any{"ids": []string{hostA.ID}}, http.StatusNotFound, nil)

	// The rows are kept under the deleted kind with who and when.
	var kind, deletedBy, deletedAt, name string
	if err := envDB.QueryRow(`SELECT kind, payload->>'deleted_by', payload->>'deleted_at', payload->>'host_name' FROM cmdb_instances WHERE id=$1`,
		hostA.ID).Scan(&kind, &deletedBy, &deletedAt, &name); err != nil {
		t.Fatalf("read deleted row: %v", err)
	}
	if kind != catalog.DeletedHostKind || deletedBy == "" || deletedAt == "" || name != "del-host-a" {
		t.Fatalf("deleted row: kind=%q by=%q at=%q name=%q", kind, deletedBy, deletedAt, name)
	}
	if got := countHostRows(t, envDB); got != rowsBefore-2 {
		t.Fatalf("live hosts after delete: %d, want %d", got, rowsBefore-2)
	}
	if err := h.DB.QueryRow(`SELECT retired_at IS NOT NULL FROM node_agents WHERE id=$1`, nodeID).Scan(&retired); err != nil || !retired {
		t.Fatalf("linked node not retired: %v %v", retired, err)
	}
	if got := countEnvAudits(t, h.DB, envID, "cmdb.host.delete"); got != 2 {
		t.Fatalf("delete audits: %d, want 2", got)
	}
	var auditTarget string
	if err := h.DB.QueryRow(`SELECT resource_id FROM audit_env_events WHERE environment_id=$1 AND action='cmdb.host.delete' ORDER BY id LIMIT 1`, envID).Scan(&auditTarget); err != nil || auditTarget != "del-host-a" {
		t.Fatalf("delete audit target: %q %v", auditTarget, err)
	}

	// 7. A retired host can be deleted; the busy host can after its usage returns.
	doHostJSON(t, h, http.MethodPut, hostsURL+"/"+hostC.ID+"/lifecycle", map[string]any{"revision": hostC.Revision, "status": "retired", "reason": "下线后再删除"}, http.StatusOK, nil)
	doHostJSON(t, h, http.MethodPost, hostsURL+"/"+busy.ID+"/usage/"+usage.ID+"/return", nil, http.StatusOK, nil)
	doHostJSON(t, h, http.MethodPost, deleteURL, map[string]any{"ids": []string{hostC.ID, busy.ID}}, http.StatusOK, &result)
	if result.Deleted != 2 || countHostRows(t, envDB) != rowsBefore-4 {
		t.Fatalf("second delete: %+v, live=%d", result, countHostRows(t, envDB))
	}

	// 8. The name and address can be registered again as a new host.
	again := create("del-host-a", "10.77.1.10")
	if again.ID == hostA.ID {
		t.Fatalf("re-registered host reused the deleted id")
	}
}
