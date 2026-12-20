package kitting_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func TestArtifactRulesBuiltinChineseAndRealMatchingEffectPostgres(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.UnifiedArtifactRulesSchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	svc := artifact.UnifiedArtifactRulesService{
		ProjectAuth: func(_ http.ResponseWriter, _ *http.Request, _ string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "operator-1", Username: "operator"}, true
		},
		EnvDB: func(_ context.Context, _ string) (*sql.DB, func(), error) {
			return db, func() {}, nil
		},
	}
	mux.HandleFunc("GET /api/v1/environments/{project}/artifact-rulesets", svc.ListRulesets)
	mux.HandleFunc("GET /api/v1/environments/{project}/artifact-rules", svc.ListRules)
	mux.HandleFunc("POST /api/v1/environments/{project}/artifact-rules", svc.CreateRule)
	mux.HandleFunc("PUT /api/v1/environments/{project}/artifact-rules/{id}", svc.UpdateRule)
	mux.HandleFunc("DELETE /api/v1/environments/{project}/artifact-rules/{id}", svc.DeleteRule)

	req := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	// 1. Built-in default ruleset and 6 built-in rules have Chinese names and load cleanly via unified API.
	rsW := req(http.MethodGet, "/api/v1/environments/main/artifact-rulesets", "")
	if rsW.Code != http.StatusOK {
		t.Fatalf("list rulesets status=%d body=%s", rsW.Code, rsW.Body.String())
	}
	var rsResp struct {
		Items []artifact.ArtifactRulesetRecord `json:"items"`
	}
	if err := json.Unmarshal(rsW.Body.Bytes(), &rsResp); err != nil {
		t.Fatal(err)
	}
	if len(rsResp.Items) != 1 || rsResp.Items[0].ID != catalog.DefaultModelKittingRuleset || rsResp.Items[0].Name != "通用交付" {
		t.Fatalf("unexpected builtin rulesets: %+v", rsResp.Items)
	}

	rulesW := req(http.MethodGet, "/api/v1/environments/main/artifact-rules?rulesetId="+catalog.DefaultModelKittingRuleset, "")
	if rulesW.Code != http.StatusOK {
		t.Fatalf("list rules status=%d body=%s", rulesW.Code, rulesW.Body.String())
	}
	var rulesResp struct {
		Items []artifact.ArtifactRuleRecord `json:"items"`
	}
	if err := json.Unmarshal(rulesW.Body.Bytes(), &rulesResp); err != nil {
		t.Fatal(err)
	}
	wantBuiltins := map[string]string{
		"Container Image": "镜像",
		"Base Image":      "基础镜像",
		"Kitting Model":   "交付清单",
		"Deploy Template": "部署模板",
		"Deploy Package":  "部署包",
		"Env Params":      "环境参数",
	}
	gotBuiltins := map[string]string{}
	for _, r := range rulesResp.Items {
		gotBuiltins[r.Name] = r.NameCN
	}
	for en, wantCN := range wantBuiltins {
		if gotBuiltins[en] != wantCN {
			t.Fatalf("builtin rule %q nameCn=%q want %q", en, gotBuiltins[en], wantCN)
		}
	}

	// 2. Create a rule whose code contains underscore (matches validation error text), save & re-read.
	createBody := `{
		"rulesetId": "general-delivery-default",
		"name": "service_bundle",
		"nameCn": "业务定制包",
		"storageRule": "{deploy_version}/bundles/{service_name}/",
		"registryRule": "",
		"variables": [
			{"scope": "version", "mapfield": "version", "varname": "deploy_version"},
			{"scope": "package", "mapfield": "path", "splitrule": "/,0", "varname": "service_name"}
		]
	}`
	createW := req(http.MethodPost, "/api/v1/environments/main/artifact-rules", createBody)
	if createW.Code != http.StatusCreated {
		t.Fatalf("create underscore rule status=%d body=%s", createW.Code, createW.Body.String())
	}
	var created artifact.ArtifactRuleRecord
	if err := json.Unmarshal(createW.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode created rule: %v body=%s", err, createW.Body.String())
	}

	apply := func(items []wire.Object) {
		t.Helper()
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		project := wire.Object{"imageRepo": "registry.example.local", "imageOrga": "ops"}
		version := wire.Object{"version": "2.1.0"}
		if err := catalog.ApplyKittingRules(context.Background(), tx, "model", catalog.DefaultModelKittingRuleset, project, version, items); err != nil {
			t.Fatalf("ApplyKittingRules failed: %v", err)
		}
	}

	// 3. Matching custom underscore rule, custom underscore rule with &NZ qualifier,
	// built-in Container Image with legacy _NZ qualifier, and non-matching tag.
	items := []wire.Object{
		{
			"name":      "orders-app.tar.gz",
			"type":      "package",
			"tagInfo":   "service_bundle",
			"iszippack": "0",
			"ruleInput": wire.Object{"path": "orders/orders-app.tar.gz"},
		},
		{
			"name":      "billing-app.zip",
			"type":      "package",
			"tagInfo":   "service_bundle&NZ",
			"iszippack": "1",
			"ruleInput": wire.Object{"path": "billing/billing-app.zip"},
		},
		{
			"name":      "gateway.tar",
			"fullname":  "gateway.tar",
			"type":      "docker-image",
			"tagInfo":   "Container Image_NZ",
			"ruleInput": wire.Object{"path": "gateway/img.tar", "pathname": "ops/gateway:2.1.0"},
		},
		{
			"name":      "orphan.bin",
			"type":      "package",
			"tagInfo":   "unmatched_tag",
			"ruleInput": wire.Object{"path": "orphan/orphan.bin"},
		},
	}
	apply(items)

	if wire.Str(items[0]["packcate"]) != "service_bundle" || wire.Str(items[0]["currpath"]) != "2.1.0/bundles/orders/orders-app.tar.gz" {
		t.Fatalf("custom underscore rule mismatch: %+v", items[0])
	}
	if wire.Str(items[1]["packcate"]) != "service_bundle" || wire.Str(items[1]["schematar"]) != "NZ" || wire.Str(items[1]["currpath"]) != "2.1.0/bundles/billing/billing-app.zip" {
		t.Fatalf("custom underscore &NZ rule mismatch: %+v", items[1])
	}
	if wire.Str(items[2]["packcate"]) != "Container Image" || wire.Str(items[2]["schematar"]) != "NZ" ||
		wire.Str(items[2]["mediumpath"]) != "2.1.0/images/gateway/gateway.tar" ||
		wire.Str(items[2]["currpath"]) != "registry.example.local/ops/gateway:2.1.0" ||
		wire.Str(items[2]["registryPublish"]) != "1" {
		t.Fatalf("builtin Container Image_NZ compatibility broken: %+v", items[2])
	}
	if wire.Str(items[3]["packcate"]) != "-1" || wire.Str(items[3]["currpath"]) != "" {
		t.Fatalf("non-matching tag should produce packcate=-1 and empty currpath: %+v", items[3])
	}

	// 4. Update the saved rule -> subsequent matching immediately reflects updated storageRule.
	updateBody := `{
		"rulesetId": "general-delivery-default",
		"name": "service_bundle",
		"nameCn": "业务定制包V2",
		"storageRule": "v2/{deploy_version}/custom/{service_name}/",
		"registryRule": "",
		"variables": [
			{"scope": "version", "mapfield": "version", "varname": "deploy_version"},
			{"scope": "package", "mapfield": "path", "splitrule": "/,0", "varname": "service_name"}
		]
	}`
	updateW := req(http.MethodPut, "/api/v1/environments/main/artifact-rules/"+created.ID, updateBody)
	if updateW.Code != http.StatusOK {
		t.Fatalf("update rule status=%d body=%s", updateW.Code, updateW.Body.String())
	}

	afterUpdate := []wire.Object{{
		"name":      "orders-app.tar.gz",
		"type":      "package",
		"tagInfo":   "service_bundle",
		"iszippack": "0",
		"ruleInput": wire.Object{"path": "orders/orders-app.tar.gz"},
	}}
	apply(afterUpdate)
	if wire.Str(afterUpdate[0]["currpath"]) != "v2/2.1.0/custom/orders/orders-app.tar.gz" {
		t.Fatalf("updated rule did not take effect: %+v", afterUpdate[0])
	}

	// 5. Delete the rule -> subsequent matching falls back to unmatched (-1).
	delW := req(http.MethodDelete, "/api/v1/environments/main/artifact-rules/"+created.ID, "")
	if delW.Code != http.StatusOK {
		t.Fatalf("delete rule status=%d body=%s", delW.Code, delW.Body.String())
	}
	afterDelete := []wire.Object{{
		"name":      "orders-app.tar.gz",
		"type":      "package",
		"tagInfo":   "service_bundle",
		"iszippack": "0",
		"ruleInput": wire.Object{"path": "orders/orders-app.tar.gz"},
	}}
	apply(afterDelete)
	if wire.Str(afterDelete[0]["packcate"]) != "-1" || wire.Str(afterDelete[0]["currpath"]) != "" {
		t.Fatalf("deleted rule should no longer match: %+v", afterDelete[0])
	}
}
