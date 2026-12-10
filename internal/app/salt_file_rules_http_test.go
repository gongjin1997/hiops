package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"hiops/internal/node/salt"
	"hiops/internal/store"
)

func TestSaltFileRulesHTTPVersionAndScopePostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	app := f.server.legacyAppID()
	const asset, host, address, minion = "file-rules-asset", "file-rules-host", "192.0.2.213", "file-rules-minion"
	const source, dest = "salt://file/settings.yaml", "/opt/hiops/files/settings.yaml"
	f.exec(`INSERT INTO ` + store.LegacyTablePrefix + `master_configs(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE
 VALUES(971,'https://127.0.0.1:443','192.0.2.214','fixture',decode('0011','hex'),'{}','fixture','fixture');
 INSERT INTO projects(id,name) VALUES('file-rules-foreign','File Rule Foreign Environment')`)
	f.exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object(
 'id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text,'pip','971'))`, asset, app, host, address)
	f.exec(`INSERT INTO `+store.LegacyTablePrefix+`salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 VALUES($1,$2,$3,$4,971,$5,$6)`, app, asset, host, address, minion, f.actor)

	var binding string
	if err := f.server.DB.QueryRow(`SELECT grant_id::text FROM `+store.LegacyTablePrefix+`salt_minion_bindings WHERE app_id=$1 AND asset_id=$2`, app, asset).Scan(&binding); err != nil {
		t.Fatal(err)
	}
	type reply struct {
		Code string
		Data struct {
			RuleVersion string
			Current     bool
			List        []struct {
				RuleVersion string
				Current     bool
			}
		}
	}
	send := func(method, path, environment string, body map[string]any) (int, reply, error) {
		payload, err := json.Marshal(body)
		if err != nil {
			return 0, reply{}, err
		}
		req := httptest.NewRequest(method, salt.SaltMinionFilesPath+path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		if environment != "" {
			req.Header.Set("X-HiOPS-Environment", environment)
		}
		req.AddCookie(f.cookie)
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, req)
		var out reply
		if response.Body.Len() > 0 {
			err = json.Unmarshal(response.Body.Bytes(), &out)
		}
		return response.Code, out, err
	}
	request := func(method, path, env string, body map[string]any) reply {
		t.Helper()
		status, value, err := send(method, path, env, body)
		if status != http.StatusOK || err != nil {
			t.Fatalf("%s %s: HTTP %d, code %q, error %v", method, path, status, value.Code, err)
		}
		return value
	}
	input := func(hash, expected string) map[string]any {
		return map[string]any{"assetId": asset, "source": source, "destination": dest,
			"sha256": strings.Repeat(hash, 64), "bindingVersion": binding, "expectedVersion": expected}
	}
	put := func(hash, expected string) reply { return request("PUT", "", "main", input(hash, expected)) }
	list := func() reply { return request("GET", "?assetId="+asset, "main", nil) }
	if got := list(); got.Code != "200" || len(got.Data.List) != 0 {
		t.Fatal(got)
	}
	untrusted := input("a", "")
	untrusted["source"] = "salt://file/../settings.yaml"
	if got := request("PUT", "", "main", untrusted); got.Code != "201" {
		t.Fatal("untrusted source accepted")
	}
	if status, got, _ := send("GET", "?assetId="+asset, "file-rules-foreign", nil); status == 200 && got.Code == "200" {
		t.Fatal("unauthorized environment read")
	}
	add := put("a", "")
	if add.Code != "200" || !add.Data.Current || add.Data.RuleVersion == "" {
		t.Fatal(add)
	}
	first := add.Data.RuleVersion
	if same := put("a", ""); same.Code != "200" || same.Data.RuleVersion != first {
		t.Fatal("idempotent creation changed version", same)
	}
	var wg sync.WaitGroup
	type call struct {
		status int
		reply  reply
		err    error
	}
	out := make(chan call, 2)
	for _, hash := range []string{"b", "c"} {
		wg.Go(func() {
			status, response, err := send("PUT", "", "main", input(hash, first))
			out <- call{status, response, err}
		})
	}
	wg.Wait()
	close(out)
	var winners int
	var latest string
	for result := range out {
		if result.err != nil || result.status != 200 {
			t.Fatal(result)
		}
		switch result.reply.Code {
		case "200":
			winners++
			latest = result.reply.Data.RuleVersion
		case "201":
		default:
			t.Fatal(result)
		}
	}
	if winners != 1 || latest == first || latest == "" {
		t.Fatalf("concurrent CAS yielded %d winning writes", winners)
	}
	deleteInput := map[string]any{"assetId": asset, "source": source, "destination": dest, "expectedVersion": first}
	if got := request("DELETE", "", "main", deleteInput); got.Code != "201" {
		t.Fatal("stale deletion moved the current rule", got)
	}
	f.exec("UPDATE " + store.LegacyTablePrefix + "master_configs SET revision=revision+1 WHERE id=971")
	if got := list(); got.Code != "200" || len(got.Data.List) != 1 || got.Data.List[0].Current {
		t.Fatal("changed master revision kept the rule current", got)
	}
	f.exec(`UPDATE `+store.LegacyTablePrefix+`salt_minion_bindings SET grant_id=gen_random_uuid() WHERE app_id=$1 AND asset_id=$2`, app, asset)
	if got := put("a", latest); got.Code != "201" {
		t.Fatal("stale binding authorized a new rule", got)
	}
	deleteInput["expectedVersion"] = latest
	if got := request("DELETE", "", "main", deleteInput); got.Code != "200" {
		t.Fatal("current rule could not be removed", got)
	}
	if got := list(); got.Code != "200" || len(got.Data.List) != 0 {
		t.Fatal("deleted rule is still visible", got)
	}
}
