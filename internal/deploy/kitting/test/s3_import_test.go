package kitting_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/objectstore"

	"hiops/internal/deploy/contract"
)

func TestAppModelObjectImport(t *testing.T) {
	db := modelDB(t)
	files := map[string]string{
		"/template-store/releases/owner/templates/models/direct.json": `{"amId":"direct","amName":"直接导入","amVersion":"1","amType":"app","steps":[{"stepType":"startStep","stepName":"启动"}]}`,
		"/template-store/owner/group.json":                            `{"id":"group","groupName":"归档导入","groupVersion":"1","serviceName":"service","microService":"api","amMembers":[{"amId":"groupchild","aliaName":"API"}],"appMemberArray":[{"amId":"groupchild","amName":"归档成员","amVersion":"1","amType":"app","steps":[{"stepType":"startStep","stepName":"启动"}]}]}`,
		"/template-store/owner/template.json":                         `{"amId":"single","amName":"另一个模板","amVersion":"1","amType":"app","steps":[{"stepType":"startStep","stepName":"启动"}]}`,
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			t.Error("missing signed GET")
		}
		if value, exists := files[r.URL.Path]; exists {
			_, _ = fmt.Fprintln(w, value)
			return
		}
		http.NotFound(w, r)
	}))
	defer remote.Close()
	store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "template-store", AccessKey: "fixture", SecretKey: "secret"}
	m := http.NewServeMux()
	registerKittingMuxWithStorage(m, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, m)
	call("POST", contract.FilePrefix+"/upLoadAppModel/json", "owner", `{"jsonPath":"other/template.json"}`, "201")
	call("POST", contract.FilePrefix+"/upLoadAppModel/json", "owner", `{"jsonPath":"owner/template.json","bucket":"foreign"}`, "201")
	call("POST", contract.FilePrefix+"/upLoadAppModel/json", "owner", `{"jsonPath":"owner/template.json"}`, "200")
	call("POST", contract.FilePrefix+"/upLoadAppModel/json", "owner", `{"jsonPath":"owner/template.json"}`, "201")
	call("POST", contract.GroupPrefix+"/import/json", "owner", `{"jsonPath":"owner/group.json"}`, "200")
	out := call("POST", contract.SyncPrefix+"/importJson", "owner", `{"jsonPath":"releases/owner/templates/models/direct.json","bucket":"template-store"}`, "200")
	if contract.Document(out["data"].(map[string]any)).String("id") != "direct" {
		t.Fatal(out)
	}
	groups := call("POST", contract.GroupPrefix+"/query", "owner", "{}", "200").Objects("data")
	models := call("POST", contract.Prefix+"/query", "owner", "{}", "200").Objects("data")
	if len(groups) != 1 || len(models) != 3 {
		t.Fatal(len(groups), len(models))
	}
}
