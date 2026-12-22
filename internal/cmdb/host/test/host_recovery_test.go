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
	for _, body := range []string{`{"status":"active","revision":0}`, `{"status":"active","revision":null}`, `{"status":"active","revision":-1}`, `{"status":"active","revision":2,"revision":1}`, `{"status":"active","revision":"1"}`} {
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
		err := h.DB.QueryRow(`SELECT detail FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action=$3 ORDER BY id DESC LIMIT 1`, h.EnvID, v.ID, c.action).Scan(&raw)
		if err != nil || json.Unmarshal(raw, &details) != nil || details.From != c.from || details.To != c.to || details.Revision != i+2 || details.Reason != c.reason {
			t.Errorf("missing authoritative transition %d", i+2)
		}
	}
	// Legacy requests may omit revision. An unchanged state must not produce
	// an extra audit entry, even if another reason was supplied.
	h.API("PUT", endpoint, map[string]string{"status": "active", "reason": "无变化"}, 200, nil)
	var history []struct {
		Action, Reason string
		Revision       int
	}
	h.API("GET", root+"/inventory/"+v.ID+"/history", nil, 200, &history)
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
	reg := root + "/hosts/" + v.ID + "/requests"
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
	created := race(a, reg, "intent-a", purpose, 201)
	var first host.HostReqView
	if json.Unmarshal(created.body, &first) != nil || first.Requester != aID || first.RequesterName != name {
		t.Fatal("wrong registration identity")
	}
	if r := send(b, reg, "intent-a", purpose); r.status != 409 || r.replay {
		t.Fatal("another actor saw the same key")
	}
	if r := send(a, reg, "intent-a", map[string]string{"purpose": "y"}); r.status != 409 || !bytes.Contains(r.body, []byte(httpx.ErrCodeIdempotencyConflict)) {
		t.Fatal("key reused for changed body")
	}
	ret := reg + "/" + first.ID + "/return"
	returned := race(b, ret, "intent-b", reason, 200)
	var got host.HostReqView
	if json.Unmarshal(returned.body, &got) != nil || got.Requester != aID || got.RequesterName != name || got.State != "returned" || got.Revision != 2 {
		t.Fatal("return replaced the original requester")
	}
	var records struct{ Items []host.HostReqView }
	h.API("GET", reg, nil, 200, &records)
	if len(records.Items) != 1 || records.Items[0].RequesterName != got.RequesterName || records.Items[0].Requester != got.Requester {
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
		if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND detail->>'hostId'=$3 AND actor_id=$4 AND action=$5`, h.EnvID, first.ID, v.ID, actor, action).Scan(&n); err != nil || n != 1 {
			t.Fatal("expected one audit per operation", action)
		}
	}
	if countUsageRequests(t, h.DB, h.EnvID) != 1 {
		t.Fatal("duplicate records")
	}
	var returnedBy sql.NullString
	if err := h.DB.QueryRow(`SELECT actor FROM approval_resource_requests WHERE project_id=$1 AND id=$2`, h.EnvID, first.ID).Scan(&returnedBy); err != nil || returnedBy.String != bID {
		t.Fatal("wrong return operator")
	}
	// Historical pending records also prevent a new exclusive registration.
	if _, err := h.DB.Exec(`INSERT INTO approval_resource_requests(project_id,id,asset_id,asset_name,requester,purpose,state,actor,reason)
 VALUES($1,$2,$3,'usage-qa',$4,'历史申请','requested',$4,'历史申请')`, h.EnvID, store.UID(), v.ID, aID); err != nil {
		t.Fatal(err)
	}
	if r := send(b, reg, "new-attempt", purpose); r.status != 409 {
		t.Fatal("historical application was bypassed")
	}
}
