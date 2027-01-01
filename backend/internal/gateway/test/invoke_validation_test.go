package gateway_test

import (
	"net/http"
	"testing"

	"hiops/internal/testkit/assettest"
)

func TestGatewayBatchAndInvokeFieldsPostgres(t *testing.T) {
	h := newGatewayFixture(t)
	if _, err := h.db.Exec(`INSERT INTO gateway_upstreams(environment_id,id,alias,name,base_url)
 VALUES ('main','demo','demo68','演示服务','https://fixture.invalid');
 INSERT INTO gateway_rules(id,environment_id,rule_kind,name,upstream_alias,method,fixed_path,strict_query_keys)
 VALUES ('sample','main','api','查询样例','demo68','GET','/orders',true);
 INSERT INTO gateway_rules(id,environment_id,rule_kind,name,upstream_alias,method,fixed_path,parameters)
 VALUES ('bad-map','main','api','无效参数样例','demo68','GET','/orders','[{"type":"private-marker"}]')`); err != nil {
		t.Fatal(err)
	}
	const root = "/api/v1/environments/main/gateway/"
	const batch = root + "rules/batch"
	for _, tc := range []struct {
		path, method, data string
		fields             []string
	}{
		{batch, "POST", `{"items":[{"id":false,"revision":"private-marker"}],"action":17,"needAuthorize":[],"authAppIds":[{},null]}`, []string{"items[0].id", "items[0].revision", "action", "needAuthorize", "authAppIds[0]", "authAppIds[1]"}},
		{batch, "POST", `{"action":"delete","items":[{"id":"sample","revision":1,"revision":1}]}`, []string{"items[0].revision"}},
		{batch, "POST", `{"action":"delete","items":[{"id":"sample","revision":1}],"action":"delete"}`, []string{"action"}},
		{batch, "POST", `{"action":"grant","items":[null,{"id":"sample","revision":1,"extra":true}]}`, []string{"items[0]", "items[1].extra"}},
		{batch, "POST", `{"action":"grant","items":[{"id":"sample","revision":0}],"needAuthorize":false,"authAppIds":[" "]}`, []string{"items[0].revision", "needAuthorize", "authAppIds[0]"}},
		{batch, "POST", `[]`, []string{"body"}},
		{root + "invoke/sample", "POST", `{"key":"private-marker"`, []string{"body"}},
		{root + "invoke/bad-map", "GET", "", []string{"parameters"}},
		{root + "invoke/sample?missing=private-marker", "GET", "", []string{"query"}},
	} {
		w := h.send(tc.method, tc.path, tc.data)
		assettest.RequireFields(t, w.Code, w.Body.Bytes(), []string{"private-marker", "pq:", "SELECT"}, tc.fields...)
	}
	if status := h.send("POST", batch, "{").Code; status != http.StatusBadRequest {
		t.Fatalf("malformed batch %d", status)
	}
	var n int
	if err := h.db.QueryRow("SELECT count(*) FROM gateway_rules WHERE id='sample' AND revision=1").Scan(&n); err != nil || n != 1 || h.attempts != 0 {
		t.Fatal("rejected input changed rule or reached upstream", err)
	}
}
