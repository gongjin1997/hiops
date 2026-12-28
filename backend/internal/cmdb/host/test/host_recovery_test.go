package host_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"hiops/internal/cmdb/host"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func TestHostRecoveryHistoryAndStaleRevisionPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	root := "/api/v1/environments/" + h.EnvID
	var v host.HostAssetView
	h.API("POST", root+"/hosts", map[string]string{"hostName": "restore-qa", "address": "192.0.2.22", "lifecycleStatus": "planned"}, 201, &v)
	endpoint := root + "/hosts/" + v.ID + "/lifecycle"
	for _, body := range []string{`{"status":"active"}`, `{"status":"active","revision":0}`, `{"status":"active","revision":null}`, `{"status":"active","revision":-1}`, `{"status":"active","revision":2,"revision":1}`, `{"status":"active","revision":"1"}`} {
		status, raw := doHostRawText(t, h, "PUT", endpoint, &body, true)
		assertHostValidationFields(t, "invalid-revision", status, raw, []string{"revision"})
	}
	type change struct{ from, to, action, reason string }
	changes := []change{
		{"planned", "active", "cmdb.host.lifecycle.active", "入库"},
		{"active", "maintenance", "cmdb.host.lifecycle.maintenance", "维护"},
		{"maintenance", "active", "cmdb.host.lifecycle.active", "完成维护"},
		{"active", "retired", "cmdb.host.retire", "暂停使用"},
		{"retired", "active", "cmdb.host.unretire", "恢复验收"},
	}
	for i, c := range changes {
		if i == 4 {
			h.API("PUT", endpoint, map[string]any{"status": "active", "revision": 4}, 409, nil)
		}
		var updated host.HostAssetView
		h.API("PUT", endpoint, map[string]any{"status": c.to, "revision": i + 1, "reason": "  " + c.reason + "  "}, 200, &updated)
		if updated.Revision != i+2 || updated.LifecycleStatus != c.to || updated.ID != v.ID {
			t.Fatal("wrong host revision", i)
		}
		if i == 4 && (updated.RetireReason != "" || updated.RetiredAt != "") {
			t.Fatal("retirement fields survived recovery")
		}
		var details struct {
			From, To, Reason string
			Revision         int
		}
		var raw []byte
		err := h.DB.QueryRow(`SELECT detail FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action=$3 ORDER BY id DESC LIMIT 1`, h.EnvID, v.ID, c.action).Scan(&raw)
		if err != nil || json.Unmarshal(raw, &details) != nil || details.From != c.from || details.To != c.to || details.Revision != i+2 || details.Reason != c.reason {
			t.Errorf("missing authoritative transition %d", i+2)
		}
	}
	// 即使目标状态相同，缺少或过期的修订号也不能通过。
	h.API("PUT", endpoint, map[string]string{"status": "active"}, 422, nil)
	h.API("PUT", endpoint, map[string]any{"status": "active", "revision": len(changes)}, 409, nil)
	h.API("PUT", endpoint, map[string]any{"status": "active", "reason": "无变化", "revision": len(changes) + 1}, 200, nil)
	var list host.HistoryList
	h.API("GET", root+"/hosts/"+v.ID+"/history", nil, 200, &list)
	history := list.Items
	if len(history) != len(changes)+1 {
		t.Fatalf("history length %d", len(history))
	}
	for i, c := range changes {
		entry := history[i+1]
		if entry.Action != c.action || entry.Reason != c.reason || entry.Revision != i+2 {
			t.Errorf("history entry %d differs", i+2)
		}
	}
}

func TestHostEditAndLifecycleShareRevisionPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/hosts"
	var v host.HostAssetView
	h.API("POST", base, map[string]string{"hostName": "revision-race", "address": "192.0.2.236"}, 201, &v)
	path := base + "/" + v.ID
	status := [2]int{}
	var wg sync.WaitGroup
	for i, op := range []struct{ path, field, value string }{
		{path, "description", "新说明"},
		{path + "/lifecycle", "status", "maintenance"},
	} {
		wg.Go(func() {
			r := h.DoRaw("PUT", op.path, map[string]any{"revision": v.Revision, op.field: op.value}, nil)
			defer r.Body.Close()
			status[i] = r.StatusCode
		})
	}
	wg.Wait()
	if status != [2]int{200, 409} && status != [2]int{409, 200} {
		t.Fatalf("same revision writes: %v", status)
	}
	var got host.HostAssetView
	h.API("GET", path, nil, 200, &got)
	if got.Revision != v.Revision+1 || (got.Description == "新说明") != (status[0] == 200) || (got.LifecycleStatus == "maintenance") != (status[1] == 200) {
		t.Fatalf("unexpected write after %v: %+v", status, got)
	}
}

func TestHostUsageIdempotencyAndIdentityPG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	root := "/api/v1/environments/" + h.EnvID
	var v host.HostAssetView
	h.API("POST", root+"/hosts", map[string]string{"hostName": "usage-qa", "address": "192.0.2.23"}, 201, &v)
	name := "usage_" + store.UID()[:6]
	a, aID := loginHostUser(t, h, name)
	b, bID := loginHostUser(t, h, "other_"+store.UID()[:6])
	grant := func(id, level string) {
		h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+id, map[string]string{"level": level}, 200, nil)
	}
	grant(aID, "operate")
	grant(bID, "operate")
	reg := root + "/hosts/" + v.ID + "/usage"
	purpose := map[string]string{"purpose": "x"}
	reason := map[string]string{"reason": "代归还"}
	type reply struct {
		status int
		body   []byte
		replay bool
	}
	send := func(user *sampleproduct.ClusterHarness, path, key string, body map[string]string) reply {
		res := user.DoRaw(http.MethodPost, path, body, map[string]string{httpx.IdempotencyKeyHeader: key})
		defer res.Body.Close()
		buf, _ := io.ReadAll(res.Body)
		return reply{res.StatusCode, buf, res.Header.Get(httpx.IdempotencyReplayedHeader) == "true"}
	}
	race := func(user *sampleproduct.ClusterHarness, path, key string, body map[string]string, want int) reply {
		t.Helper()
		var wg sync.WaitGroup
		replies := make([]reply, 6)
		for i := range replies {
			wg.Go(func() { replies[i] = send(user, path, key, body) })
		}
		wg.Wait()
		original := 0
		for _, r := range replies {
			if r.status != want || !bytes.Equal(replies[0].body, r.body) {
				t.Fatalf("same-key concurrent replay differs, want %d got %d", want, r.status)
			}
			if !r.replay {
				original++
			}
		}
		if original != 1 {
			t.Fatalf("got %d original replies", original)
		}
		return replies[0]
	}
	a.API(http.MethodPost, reg, purpose, http.StatusBadRequest, nil)
	created := race(a, reg, "intent-a", purpose, 201)
	var first host.HostUsage
	if json.Unmarshal(created.body, &first) != nil || first.UserID != aID || first.UserName != name {
		t.Fatal("wrong registration identity")
	}
	if r := send(b, reg, "intent-a", purpose); r.status != 409 || r.replay {
		t.Fatal("another actor saw the same key")
	}
	if r := send(a, reg, "intent-a", map[string]string{"purpose": "y"}); r.status != 409 || !bytes.Contains(r.body, []byte(httpx.ErrCodeIdempotencyConflict)) {
		t.Fatal("key reused for changed body")
	}
	ret := reg + "/" + first.ID + "/return"
	b.API(http.MethodPost, ret, reason, http.StatusBadRequest, nil)
	returned := race(b, ret, "intent-b", reason, 200)
	var got host.HostUsage
	if json.Unmarshal(returned.body, &got) != nil || got.UserID != aID || got.UserName != name || got.State != "returned" || got.Revision != 2 {
		t.Fatal("return replaced the original requester")
	}
	var records struct{ Items []host.HostUsage }
	h.API("GET", reg, nil, 200, &records)
	if len(records.Items) != 1 || records.Items[0].UserName != got.UserName || records.Items[0].UserID != got.UserID {
		t.Fatal("response and list disagree")
	}
	if r := send(a, reg, "intent-a", purpose); r.status != 201 || !r.replay || !bytes.Equal(r.body, created.body) {
		t.Fatal("registration replay was not the original snapshot")
	}
	if r := send(b, ret, "other", reason); r.status != 409 {
		t.Fatal("another return succeeded")
	}
	if r := send(b, ret, "intent-b", map[string]string{"reason": "不同内容"}); r.status != 409 || !bytes.Contains(r.body, []byte(httpx.ErrCodeIdempotencyConflict)) {
		t.Fatal("return key reused for changed body")
	}
	grant(bID, "read")
	if r := send(b, ret, "intent-b", reason); r.status != 403 || r.replay || strings.Contains(string(r.body), first.ID) {
		t.Fatal("downgraded caller obtained a cached receipt")
	}
	grant(bID, "operate")
	if r := send(b, ret, "intent-b", reason); r.status != 200 || !r.replay || !bytes.Equal(r.body, returned.body) {
		t.Fatal("restored member cannot retrieve receipt")
	}
	for action, actor := range map[string]string{"cmdb.host.usage.register": aID, "cmdb.host.usage.return": bID} {
		var n int
		if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND detail->>'hostId'=$3 AND actor_id=$4 AND action=$5`, h.EnvID, first.ID, v.ID, actor, action).Scan(&n); err != nil || n != 1 {
			t.Fatal("expected one audit per operation", action)
		}
	}
	if countUsages(t, h.DB, h.EnvID) != 1 {
		t.Fatal("duplicate records")
	}
	var returnedBy sql.NullString
	if err := h.DB.QueryRow(`SELECT actor FROM cmdb_host_usages WHERE environment_id=$1 AND id=$2`, h.EnvID, first.ID).Scan(&returnedBy); err != nil || returnedBy.String != bID {
		t.Fatal("wrong return operator")
	}
	if r := send(b, reg, "new-attempt", purpose); r.status != 201 || r.replay {
		t.Fatal("returned host did not become available")
	}
}
