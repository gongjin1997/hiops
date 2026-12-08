package deploy

import (
	"fmt"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/objectstore"
)

func TestAppModelObjectPull(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.Schema); err != nil {
		t.Fatal(err)
	}
	const root = httpx.LegacyTemplateReleaseRoot + "/v1/owner/templates/"
	files := map[string]string{
		root + "models/base.json":      `{"amId":"base","amName":"仓库依赖","amVersion":"1","amType":"app","steps":[{"stepType":"startStep","stepName":"启动"}]}`,
		root + "models/main.json":      `{"amId":"main","amName":"仓库模板","amVersion":"1","amType":"cluster","steps":[{"stepType":"app","stepName":"部署","amType":"app","amId":"base","stepParams":[]}],"defaultFlageId":"settings"}`,
		root + "groups/group.json":     `{"id":"group","groupName":"仓库组","groupVersion":"1","serviceName":"service","microService":"api","amMembers":[{"amId":"main","aliaName":"API"}]}`,
		root + "configs/settings.json": `{"confId":"settings","labelName":"仓库配置","configs":[{"name":"端口","key":"PORT","type":"string","value":"8080"}]}`,
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			t.Error("missing signed GET")
		}
		if r.URL.Query().Get("list-type") != "" {
			prefix := r.URL.Query().Get("prefix")
			_, _ = fmt.Fprint(w, "<ListBucketResult><IsTruncated>false</IsTruncated>")
			for key := range files {
				if strings.HasPrefix(key, prefix) {
					_, _ = fmt.Fprintf(w, "<Contents><Key>%s</Key></Contents>", key)
				}
			}
			_, _ = fmt.Fprint(w, "</ListBucketResult>")
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/templates/")
		if value, ok := files[key]; ok {
			_, _ = fmt.Fprint(w, value)
			return
		}
		http.NotFound(w, r)
	}))
	defer remote.Close()
	m := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "templates", AccessKey: "fixture", SecretKey: "secret"}
	RegisterWithStorage(m, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, m)
	p := SyncPrefix + "/importFromS3"
	call("POST", p, "owner", `{"version":"v1","appid":"outside"}`, "201")
	call("POST", p, "owner", `{"version":"v1","filter":true,"groupFiles":["invalid.zip"]}`, "201")
	out := call("POST", p, "owner", `{"version":"v1","filter":true,"groupFiles":["group.json"]}`, "200")
	d := document(out["data"].(map[string]any))
	if fmt.Sprint(d["groups"]) != "[group]" || fmt.Sprint(d["models"]) != "[base main]" || fmt.Sprint(d["configs"]) != "[settings]" {
		t.Fatal(d)
	}
	group := call("POST", GroupPrefix+"/query", "owner", `{}`, "200").objects("data")[0]
	if group.objects("amMembers")[0].string("amId") != "main" {
		t.Fatal(group)
	}
	label := call("POST", DeployPrefix+"/queryConfigs", "owner", `{"queryType":"configs","confId":"settings"}`, "200").objects("data")[0]
	if label.objects("configs")[0].string("value") != "8080" {
		t.Fatal(label)
	}
	d = document(call("POST", p, "owner", `{"version":"v1"}`, "200")["data"].(map[string]any))
	if fmt.Sprint(d["groups"]) != "[]" || fmt.Sprint(d["models"]) != "[]" {
		t.Fatal(d)
	}
}
