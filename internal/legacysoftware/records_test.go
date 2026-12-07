package legacysoftware

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestReleaseRecordContract(t *testing.T) {
	db := softwareDB(t)
	if _, err := db.Exec(RecordSchema); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, nil)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	goLog := releaseRecordFlow(t, srv.URL)
	_ = goLog
	var count int
	if err := db.QueryRow("SELECT count(*) FROM ops_softversion_release_operarecord_t").Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected release record SQL state: %d %v", count, err)
	}
}

func releaseRecordFlow(t *testing.T, root string) flowResult {
	t.Helper()
	flow := flowResult{ids: map[string]string{}}
	request := func(name, method, path string, input any, code string) values {
		t.Helper()
		res := foundationRequest(t, root, method, RecordPrefix+path, input)
		if res["code"] != code {
			t.Fatalf("%s expected %s, got %s", name, code, jsonBytes(res))
		}
		flow.steps = append(flow.steps, step{name, res})
		return res
	}
	add := func(name string, record values) string {
		t.Helper()
		res := request(name, "POST", "", record, "200")
		row := valueMap(t, res["data"])
		id := stringValue(row["id"])
		if !validUUID.MatchString(id) || !timestamp.MatchString(stringValue(row["statusUpdateTime"])) {
			t.Fatalf("release id and timestamp shape: %v", row)
		}
		flow.ids[id] = "<" + name + ">"
		return id
	}
	request("empty-list", "GET", "", nil, "200")
	invalid := recordInput("release-a", "app-A", "product-A", "2024-01-01 10:00:00~2024-01-01 11:00:00")
	invalid["implementor"] = "invalid"
	request("validate-implementor", "POST", "", invalid, "201")
	delete(invalid, "implementor")
	request("required-implementor", "POST", "", invalid, "201")
	invalid["implementor"] = "ABC123456"
	invalid["releaseStatus"] = "no"
	request("invalid-status-body", "POST", "", invalid, "201")
	a := recordInput("release-a", "app-A", "product-A", "2024-01-01 10:00:00~2024-01-01 11:00:00")
	a["releaseStatus"] = 2
	aID := add("create-A", a)
	time.Sleep(1100 * time.Millisecond)
	b := recordInput("release-b", "app-A", "product-B", "2024-01-02 09:00:00~2024-01-02 20:00:00")
	b["releaseStatus"] = 0
	bID := add("create-B", b)
	time.Sleep(1100 * time.Millisecond)
	c := recordInput("release-c", "app-C", "product-B", "2024-01-03 11:00:00~2024-01-03 11:30:00")
	cID := add("create-C", c)

	one := request("single-page-total", "GET", "?pageNum=1&pageSize=1", nil, "200")
	if got := valueMap(t, one["pageInfo"])["total"]; got != float64(1) {
		t.Fatalf("total should be current result size, got %v", got)
	}
	request("last-page-clamps", "GET", "?pageNum=9&pageSize=1", nil, "200")
	request("by-software-version-id", "GET", "?microVersionId=release-b", nil, "200")
	request("type-filters", "GET", "?versionType=stable&fourType=change", nil, "200")
	request("exact-release-interval", "GET", "?releaseTime="+url.QueryEscape(a["releaseTime"].(string)), nil, "200")
	request("interval-includes-boundary", "GET", "?startTime="+url.QueryEscape("2024-01-01 11:00:00")+"&endTime="+url.QueryEscape("2024-01-02 19:00:00"), nil, "200")
	request("ignores-single-sided-interval", "GET", "?startTime="+url.QueryEscape("2040-01-01 11:00:00"), nil, "200")
	request("comma-app-name", "GET", "?appName=app-A,app-C", nil, "200")
	request("union-with-only-initial-page", "GET", "?appName=app-A&nameCn=product-B&pageNum=1&pageSize=1", nil, "200")
	request("six-way-union", "GET", "?appid=input-app&appName=app-A&nameCn=product-B&prodNameCn=group&subProdNameCn=team&pageSize=1", nil, "200")
	byStatus := request("release-status-filter", "GET", "?releaseStatus=2", nil, "200")
	if list := byStatus["data"].([]any); len(list) != 1 || valueMap(t, list[0])["id"] != aID {
		t.Fatalf("releaseStatus=2 should return only record A: %v", byStatus)
	}
	byZeroStatus := request("release-status-zero-filter", "GET", "?releaseStatus=0", nil, "200")
	if list := byZeroStatus["data"].([]any); len(list) != 1 || valueMap(t, list[0])["id"] != bID {
		t.Fatalf("releaseStatus=0 should return only record B: %v", byZeroStatus)
	}
	request("release-status-invalid-filter", "GET", "?releaseStatus=bad", nil, "201")
	byMicro := request("micro-service-filter", "GET", "?microService=demo", nil, "200")
	if list := byMicro["data"].([]any); len(list) != 3 {
		t.Fatalf("microService=demo should return 3 records: %v", byMicro)
	}
	byMissingMicro := request("micro-service-absent", "GET", "?microService=absent", nil, "200")
	if list := byMissingMicro["data"].([]any); len(list) != 0 {
		t.Fatalf("microService=absent should return 0 records: %v", byMissingMicro)
	}
	byEmptyApp := request("empty-app-name-ignored", "GET", "?appName=", nil, "200")
	if list := byEmptyApp["data"].([]any); len(list) != 3 {
		t.Fatalf("empty appName filter should return all 3 records: %v", byEmptyApp)
	}
	request("malformed-pagination", "GET", "?pageNum=oops", nil, "201")
	change := recordInput("release-a", "renamed", "product-A", a["releaseTime"].(string))
	change["id"], change["changeContent"], change["releaseStatus"] = aID, "overwritten", 9
	request("app-name-update-succeeds", "PUT", "", change, "200")
	renamedRes := request("app-name-update-persisted", "GET", "?id="+aID, nil, "200")
	renamedRow := valueMap(t, renamedRes["data"].([]any)[0])
	if renamedRow["appName"] != "renamed" || renamedRow["changeContent"] != "overwritten" || renamedRow["releaseStatus"] != float64(9) {
		t.Fatalf("appName update should persist: %v", renamedRow)
	}
	delete(change, "appName")
	change["releaseStatus"] = 0
	request("update-with-zero-status", "PUT", "", change, "200")
	after := request("zero-status-updates-to-zero", "GET", "?id="+aID, nil, "200")
	updated := valueMap(t, after["data"].([]any)[0])
	if updated["releaseStatus"] != float64(0) || updated["appName"] != "renamed" || updated["changeContent"] != "overwritten" {
		t.Fatalf("zero releaseStatus update should persist: %v", updated)
	}
	delete(change, "id")
	request("absent-id-update-is-a-no-op", "PUT", "", change, "200")
	request("empty-delete-id", "DELETE", "?id=", nil, "200")
	request("missing-delete-id", "DELETE", "", nil, "201")
	request("delete-nonexistent", "DELETE", "?id=absent", nil, "200")
	badTime := add("create-legacy-single-time", recordInput("release-old", "app-legacy", "legacy", "2024-01-05 00:00:00"))
	request("interval-malformed-stored-record", "GET", "?id="+badTime+"&startTime="+url.QueryEscape("2024-01-01 00:00:00")+"&endTime="+url.QueryEscape("2024-01-10 00:00:00"), nil, "201")
	for _, id := range []string{aID, bID, cID, badTime} {
		request("delete-record", "DELETE", "?id="+id, nil, "200")
	}
	request("all-records-removed", "GET", "", nil, "200")
	return flow
}

func recordInput(id, app, product, release string) values {
	return values{"appName": app, "appid": "input-app", "microVersionId": id, "microService": "demo", "fileName": "demo.zip",
		"changeContent": "updated version", "versionType": "stable", "versionNo": "1.23", "fourType": "change", "fourNumber": "SAMPLE_1",
		"changeApp": "liveops", "tag": "release", "implementor": "U123456", "releaseTime": release,
		"nameCn": product, "prodNameCn": "group", "subProdNameCn": "team", "fileUrl": "tenant/archive/v1/pkg.zip"}
}

func TestReleaseRecordReadMethods(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   bool
	}{
		{"GET", true}, {"HEAD", true}, {"OPTIONS", true}, {"POST", false}, {"PUT", false}, {"DELETE", false},
	} {
		req := httptest.NewRequest(tc.method, RecordPrefix, nil)
		if IsRead(req) != tc.want {
			t.Errorf("unexpected authorization classification for %s", tc.method)
		}
	}
}
