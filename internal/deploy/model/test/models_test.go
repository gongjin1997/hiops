package model_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"hiops/internal/store"

	"hiops/internal/deploy/contract"
)

func TestAppModelLifecycle(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	var audits []string
	registerModelMux(m, db, func(h http.Handler) http.Handler { return h }, func(_ *http.Request, action, target string) {
		audits = append(audits, action+":"+target)
	})
	call := func(action, app, body, code string) contract.Document {
		t.Helper()
		out, err := modelRequest(m, action, app, body)
		if err != nil || out.String("code") != code {
			t.Fatalf("%s: got %v, %v, want %s", action, out, err, code)
		}
		return out
	}
	source := `{"amName":"部署基础","amVersion":"1.0","appId":"spoofed","createBy":"spoofed","share":"Y","amType":"app","steps":[{"stepName":"容器就绪","stepType":"startStep","hostInfos":"${nodes}"},{"stepName":"操作完成","stepType":"script","execUser":"ops","script":"echo okay","context":"${plan.id}"}]}`
	id := call("save", "local", source, "200").String("data")
	if len(id) != 32 {
		t.Fatal(id)
	}
	call("save", "local", source, "201")
	private := strings.ReplaceAll(strings.ReplaceAll(source, `"部署基础"`, `"隐藏"`), `"Y"`, `"N"`)
	privateID := call("save", "foreign", private, "200").String("data")
	query := call("query", "local", `{"amName":"部署","amVersion":1,"pageNum":"1","pageSize":15,"amType":"app","hasStart":true}`, "200")
	if query["total"] != float64(1) {
		t.Fatal(query)
	}
	model := query.Objects("data")[0]
	if model.String("appId") != "local" || model.String("createBy") != "trusted-account" || len(model.Objects("steps")) != 1 || !reflect.DeepEqual(model.Objects("steps")[0]["params"], []any{"nodes"}) {
		t.Fatal(model)
	}
	query = call("query", "foreign", fmt.Sprintf(`{"amIds":"bad,%s"}`, id), "200")
	if len(query.Objects("data")) != 1 {
		t.Fatal(query)
	}
	cluster := fmt.Sprintf(`{"amName":"组合","amVersion":"1.0","share":"N","amType":"cluster","steps":[{"stepName":"装入基础模板","stepType":"app","amType":"app","amId":%q,"stepParams":[]}]}`, id)
	clusterID := call("save", "local", cluster, "200").String("data")
	call("save", "local", strings.ReplaceAll(cluster, id, privateID), "201")
	groupSource := fmt.Sprintf(`{"appId":"local","amMembers":[{"amId":%q}],"packageFile":"historical-name"}`, id)
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES ('dp_appmodelgroup_t','group-test',$1)`, groupSource); err != nil {
		t.Fatal(err)
	}

	updated := fmt.Sprintf(`{"amId":%q,"amName":"部署重命名","appId":"foreign","amType":"cluster","steps":[{"stepName":"容器就绪","stepType":"startStep","hostInfos":"${replacement}"}]}`, id)
	call("update", "foreign", updated, "201")
	call("update", "local", updated, "200")
	model = call("query", "local", fmt.Sprintf(`{"amId":%q}`, id), "200").Objects("data")[0]
	if model.String("amType") != "app" || model.String("amName") != "部署重命名" || model.String("appId") != "local" {
		t.Fatal(model)
	}
	ref := call("query", "local", fmt.Sprintf(`{"amId":%q}`, clusterID), "200").Objects("data")[0].Objects("steps")[0]
	if ref.String("amName") != "部署重命名" || ref.Objects("stepParams")[0].String("name") != "replacement" {
		t.Fatal(ref)
	}
	var valid bool
	if err := db.QueryRow(`SELECT NOT payload ? 'packageFile' FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE family='dp_appmodelgroup_t' AND id='group-test'`).Scan(&valid); err != nil || !valid {
		t.Fatal(valid, err)
	}

	call("delete", "local", fmt.Sprintf(`{"amIds":[%q,%q]}`, id, privateID), "201")
	if len(call("query", "local", fmt.Sprintf(`{"amId":%q}`, id), "200").Objects("data")) != 1 {
		t.Fatal("partially deleted mixed-app batch")
	}
	call("delete", "local", fmt.Sprintf(`{"amIds":[%q]}`, id), "200")
	ref = call("query", "local", fmt.Sprintf(`{"amId":%q}`, clusterID), "200").Objects("data")[0].Objects("steps")[0]
	if ref.String("isError") == "" {
		t.Fatal(ref)
	}
	call("delete", "local", fmt.Sprintf(`{"amIds":[%q]}`, clusterID), "200")
	if len(audits) != 6 || audits[3] != "update:"+id {
		t.Fatal(audits)
	}
	call("query", "local", `{"pageNum":0,"pageSize":15}`, "201")
	call("save", "local", `[]`, "201")
	call("save", "local", strings.ReplaceAll(source, `{"stepName":"操作完成","stepType":"script","execUser":"ops","script":"echo okay","context":"${plan.id}"}`, `{"stepName":"容器就绪","stepType":"startStep"}`), "201")
}

func TestAppModelConcurrentDuplicate(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	registerModelMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	var wait sync.WaitGroup
	codes := make(chan string, 8)
	for range 8 {
		wait.Go(func() {
			out, err := modelRequest(m, "save", "owner", `{"amName":"并发","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`)
			if err != nil {
				codes <- err.Error()
				return
			}
			codes <- out.String("code")
		})
	}
	wait.Wait()
	close(codes)
	counts := map[string]int{}
	for code := range codes {
		counts[code]++
	}
	if counts["200"] != 1 || counts["201"] != 7 {
		t.Fatal(counts)
	}
}
