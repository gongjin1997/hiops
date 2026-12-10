package attachment_test

import (
	"fmt"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/objectstore"

	"hiops/internal/deploy/contract"
)

func TestAppModelS3PushConfigDependencies(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('ops_configlabel_t','settings','{"appId":"owner","labelName":"配置","attribute":"部署"}'),
('ops_configparams_t','port','{"confId":"settings","key":"port","type":"string","name":"端口","value":"8080"}'),
('ops_configlabel_t','private','{"appId":"other","labelName":"私有"}'),
('ops_configlabel_t','protected','{"appId":"owner","labelName":"凭据"}'),
('ops_configparams_t','password','{"confId":"protected","key":"password","type":"pwd","value":"never-export-fixture"}');`); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var writes []string
	byPath := map[string][]byte{}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			t.Error("missing signed PUT")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		writes = append(writes, r.URL.Path)
		byPath[r.URL.Path] = raw
		mu.Unlock()
		if strings.Contains(r.URL.Path, "/fails/") && strings.HasSuffix(r.URL.Path, "/configs/settings.json") {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer remote.Close()
	mux := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "templates", AccessKey: "fixture", SecretKey: "fixture-secret"}
	registerAttachmentMuxWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, mux)
	save := func(name, label string) string {
		t.Helper()
		body := fmt.Sprintf(`{"amName":%q,"amVersion":"1","amType":"app","share":"N","defaultFlageId":%q,
"steps":[{"stepType":"startStep","stepName":"启动"}]}`, name, label)
		return call("POST", contract.Prefix+"/save", "owner", body, "200").String("data")
	}
	target := save("带配置", "settings")
	for _, item := range []string{save("私有配置", "private")} {
		call("POST", contract.SyncPrefix+"/pushModels", "owner", fmt.Sprintf(`{"ids":[%q],"version":"reject"}`, item), "201")
	}
	mu.Lock()
	n := len(writes)
	mu.Unlock()
	if n != 0 {
		t.Fatal("invalid configuration caused an object write")
	}
	protected := save("密码配置", "protected")
	call("POST", contract.SyncPrefix+"/pushModels", "owner", fmt.Sprintf(`{"ids":[%q],"version":"redacted"}`, protected), "200")
	mu.Lock()
	masked := byPath["/templates/"+httpx.LegacyTemplateReleaseRoot+"/redacted/owner/templates/configs/protected.json"]
	mu.Unlock()
	secure, err := contract.DecodeDocument(masked)
	if err != nil || len(secure.Objects("configs")) != 1 || secure.Objects("configs")[0]["redacted"] != true || secure.Objects("configs")[0]["value"] != nil || strings.Contains(string(masked), "never-export-fixture") {
		t.Fatal("password value was published or its declaration was discarded")
	}
	out := call("POST", contract.SyncPrefix+"/pushModels", "owner", fmt.Sprintf(`{"ids":[%q],"version":"v1"}`, target), "200")
	if fmt.Sprint(contract.ObjectField(contract.ObjectField(out, "data"), "configs")["success"]) != "[settings]" {
		t.Fatal(out)
	}
	const key = "/templates/" + httpx.LegacyTemplateReleaseRoot + "/v1/owner/templates/configs/settings.json"
	mu.Lock()
	configBytes := byPath[key]
	mu.Unlock()
	config, err := contract.DecodeDocument(configBytes)
	if err != nil || config.String("confId") != "settings" || config.String("labelName") != "配置" ||
		len(config.Objects("configs")) != 1 || config.Objects("configs")[0].String("value") != "8080" {
		t.Fatal(config, err)
	}
	call("POST", contract.GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"配置组","groupVersion":"1","serviceName":"service","microService":"api",
"amMembers":[{"amId":%q,"aliaName":"API"}],"defaultFlageId":"settings"}`, target), "200")
	gid := call("POST", contract.GroupPrefix+"/query", "owner", `{"groupName":"配置组"}`, "200").Objects("data")[0].String("id")
	out = call("POST", contract.SyncPrefix+"/pushModelGroup", "owner", fmt.Sprintf(`{"id":%q,"version":"fails"}`, gid), "201")
	data := contract.ObjectField(out, "data")
	if fmt.Sprint(contract.ObjectField(data, "configs")["fail"]) != "[settings]" || fmt.Sprint(contract.ObjectField(data, "groups")["fail"]) != "["+gid+"]" {
		t.Fatal(out)
	}
	mu.Lock()
	_, published := byPath["/templates/"+httpx.LegacyTemplateReleaseRoot+"/fails/owner/templates/groups/"+gid+".json"]
	mu.Unlock()
	if published {
		t.Fatal("a group manifest was published despite a failed dependency")
	}
}
