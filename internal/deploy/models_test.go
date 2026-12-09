package deploy

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/lib/pq"
	"hiops/internal/software"
	"hiops/internal/store"
)

func modelDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "appmodel_test_" + uuid()
	if _, err := admin.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	const deployDocDDL = `CREATE TABLE IF NOT EXISTS ` + store.LegacyTablePrefix + `deployment_doc (
 family text NOT NULL, id text NOT NULL, payload jsonb NOT NULL CHECK(jsonb_typeof(payload)='object'), seq bigint GENERATED ALWAYS AS IDENTITY, PRIMARY KEY(family,id)
);`
	if _, err := db.Exec(deployDocDDL + Schema + software.UnifiedArtifactSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func modelRequest(m http.Handler, action, app, body string) (document, error) {
	r := httptest.NewRequest(http.MethodPost, Prefix+"/"+action, strings.NewReader(body))
	r.Header.Set("appid", app)
	r.Header.Set("userid", "trusted-account")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	var out document
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP %d: %s", w.Code, w.Body)
	}
	return out, json.Unmarshal(w.Body.Bytes(), &out)
}

func TestAppModelLifecycle(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	var audits []string
	Register(m, db, func(h http.Handler) http.Handler { return h }, func(_ *http.Request, action, target string) {
		audits = append(audits, action+":"+target)
	})
	call := func(action, app, body, code string) document {
		t.Helper()
		out, err := modelRequest(m, action, app, body)
		if err != nil || out.string("code") != code {
			t.Fatalf("%s: got %v, %v, want %s", action, out, err, code)
		}
		return out
	}
	source := `{"amName":"部署基础","amVersion":"1.0","appId":"spoofed","createBy":"spoofed","share":"Y","amType":"app","steps":[{"stepName":"容器就绪","stepType":"startStep","hostInfos":"${nodes}"},{"stepName":"操作完成","stepType":"script","execUser":"ops","script":"echo okay","context":"${plan.id}"}]}`
	id := call("save", "local", source, "200").string("data")
	if len(id) != 32 {
		t.Fatal(id)
	}
	call("save", "local", source, "201")
	private := strings.ReplaceAll(strings.ReplaceAll(source, `"部署基础"`, `"隐藏"`), `"Y"`, `"N"`)
	privateID := call("save", "foreign", private, "200").string("data")
	query := call("query", "local", `{"amName":"部署","amVersion":1,"pageNum":"1","pageSize":15,"amType":"app","hasStart":true}`, "200")
	if query["total"] != float64(1) {
		t.Fatal(query)
	}
	model := query.objects("data")[0]
	if model.string("appId") != "local" || model.string("createBy") != "trusted-account" || len(model.objects("steps")) != 1 || !reflect.DeepEqual(model.objects("steps")[0]["params"], []any{"nodes"}) {
		t.Fatal(model)
	}
	query = call("query", "foreign", fmt.Sprintf(`{"amIds":"bad,%s"}`, id), "200")
	if len(query.objects("data")) != 1 {
		t.Fatal(query)
	}
	cluster := fmt.Sprintf(`{"amName":"组合","amVersion":"1.0","share":"N","amType":"cluster","steps":[{"stepName":"装入基础模板","stepType":"app","amType":"app","amId":%q,"stepParams":[]}]}`, id)
	clusterID := call("save", "local", cluster, "200").string("data")
	call("save", "local", strings.ReplaceAll(cluster, id, privateID), "201")
	groupSource := fmt.Sprintf(`{"appId":"local","amMembers":[{"amId":%q}],"packageFile":"historical-name"}`, id)
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES ('dp_appmodelgroup_t','group-test',$1)`, groupSource); err != nil {
		t.Fatal(err)
	}

	updated := fmt.Sprintf(`{"amId":%q,"amName":"部署重命名","appId":"foreign","amType":"cluster","steps":[{"stepName":"容器就绪","stepType":"startStep","hostInfos":"${replacement}"}]}`, id)
	call("update", "foreign", updated, "201")
	call("update", "local", updated, "200")
	model = call("query", "local", fmt.Sprintf(`{"amId":%q}`, id), "200").objects("data")[0]
	if model.string("amType") != "app" || model.string("amName") != "部署重命名" || model.string("appId") != "local" {
		t.Fatal(model)
	}
	ref := call("query", "local", fmt.Sprintf(`{"amId":%q}`, clusterID), "200").objects("data")[0].objects("steps")[0]
	if ref.string("amName") != "部署重命名" || ref.objects("stepParams")[0].string("name") != "replacement" {
		t.Fatal(ref)
	}
	var valid bool
	if err := db.QueryRow(`SELECT NOT payload ? 'packageFile' FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE family='dp_appmodelgroup_t' AND id='group-test'`).Scan(&valid); err != nil || !valid {
		t.Fatal(valid, err)
	}

	call("delete", "local", fmt.Sprintf(`{"amIds":[%q,%q]}`, id, privateID), "201")
	if len(call("query", "local", fmt.Sprintf(`{"amId":%q}`, id), "200").objects("data")) != 1 {
		t.Fatal("partially deleted mixed-app batch")
	}
	call("delete", "local", fmt.Sprintf(`{"amIds":[%q]}`, id), "200")
	ref = call("query", "local", fmt.Sprintf(`{"amId":%q}`, clusterID), "200").objects("data")[0].objects("steps")[0]
	if ref.string("isError") == "" {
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
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	var wait sync.WaitGroup
	codes := make(chan string, 8)
	for range 8 {
		wait.Go(func() {
			out, err := modelRequest(m, "save", "owner", `{"amName":"并发","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`)
			if err != nil {
				codes <- err.Error()
				return
			}
			codes <- out.string("code")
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
