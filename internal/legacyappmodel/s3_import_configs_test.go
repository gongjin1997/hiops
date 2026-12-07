package legacyappmodel

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacyobject"
)

func TestAppModelJSONBundleImportConfigs(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(legacyconfigcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload)
VALUES('ops_configlabel_t','foreign-label','{"appId":"outside","labelName":"隔离配置"}');`); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"owner/template.json": `{"amId":"configured","amName":"带配置模板","amVersion":"1","amType":"app",
"steps":[{"stepType":"startStep","stepName":"启动"}],"configData":{"confId":"local-label","appId":"source",
"labelName":"可导入配置","configs":[{"key":"PORT","name":"端口","type":"string","value":"8080"}]}}`,
		"owner/foreign.json": `{"amId":"private-reference","amName":"外域配置模板","amVersion":"1","amType":"app",
"steps":[{"stepType":"startStep","stepName":"启动"}],"configData":{"confId":"foreign-label","labelName":"隔离配置"}}`,
		"owner/invalid.json": `{"amId":"invalid","amName":"无效模板","amVersion":"1","amType":"app",
"steps":[],"configData":{"confId":"must-rollback","labelName":"回滚配置","configs":[{"key":"PORT","name":"端口","type":"string","value":"8080"}]}}`,
		"owner/secret.json": `{"amId":"secret","amName":"需要凭据的模板","amVersion":"1","amType":"app",
"steps":[{"stepType":"startStep","stepName":"启动"}],"configData":{"confId":"secret-label","labelName":"凭据配置",
"configs":[{"key":"TOKEN","name":"云凭据","type":"pwd","value":"fixture-secret-never-import"}]}}`,
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			t.Error("missing signed object request")
		}
		raw, ok := files[strings.TrimPrefix(r.URL.Path, "/templates/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, raw)
	}))
	defer remote.Close()
	mux := http.NewServeMux()
	store := legacyobject.ObjectStore{Endpoint: remote.URL, DefaultBucket: "templates", AccessKey: "fixture", SecretKey: "test-secret"}
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, mux)
	const route = FilePrefix + "/upLoadAppModel/json"
	call("POST", route, "owner", `{"jsonPath":"owner/template.json"}`, "200")
	models := call("POST", Prefix+"/query", "owner", `{"amId":"configured"}`, "200").objects("data")
	if len(models) != 1 || models[0].string("defaultFlageId") != "local-label" {
		t.Fatal(models)
	}
	labels := call("POST", DeployPrefix+"/queryConfigs", "owner", `{"queryType":"configs","confId":"local-label"}`, "200").objects("data")
	if len(labels) != 1 || labels[0].string("appId") != "owner" || labels[0].objects("configs")[0].string("value") != "8080" {
		t.Fatal(labels)
	}
	for _, key := range []string{"foreign", "invalid", "secret"} {
		call("POST", route, "owner", fmt.Sprintf(`{"jsonPath":%q}`, "owner/"+key+".json"), "201")
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM legacy_config_center_docs
WHERE kind='ops_configlabel_t' AND id IN ('must-rollback','secret-label')`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
