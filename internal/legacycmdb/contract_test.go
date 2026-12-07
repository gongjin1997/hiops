package legacycmdb

import (
	"database/sql"
	"encoding/json"
	"fmt"
	_ "github.com/lib/pq"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func modelDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL for PostgreSQL integration")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "cmdb_contract_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err = db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Exec("DROP SCHEMA " + schema + " CASCADE"); db.Close() })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	v := u.Query()
	v.Set("search_path", schema)
	u.RawQuery = v.Encode()
	conn, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err = conn.Exec(Schema); err != nil {
		t.Fatal(err)
	}
	return conn
}

type side struct {
	url string
	ids map[string]string
}

func (c side) req(t *testing.T, method, path string, in any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(in)
	body := string(raw)
	for k, v := range c.ids {
		path = strings.ReplaceAll(path, "$"+k, v)
		body = strings.ReplaceAll(body, "$"+k, v)
	}
	req, err := http.NewRequest(method, c.url+Prefix+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("ops-appid", "cm-app")
	req.Header.Set("appid", "cm-app")
	req.Header.Set("userid", "cm-editor")
	cli := http.Client{Timeout: 12 * time.Second}
	res, err := cli.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if e := json.Unmarshal(b, &out); e != nil || res.StatusCode != 200 {
		t.Fatalf("%s %s HTTP %d %s", method, path, res.StatusCode, string(b))
	}
	return out
}

var cmUUID = regexp.MustCompile("^[a-f0-9]{32}$|^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$")

func (c side) clean(t *testing.T, v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			switch k {
			case "createdDate", "lastUpdatedDate", "created_date", "last_updated_date":
				if item != nil {
					if _, e := time.Parse("2006-01-02 15:04:05", fmt.Sprint(item)); e != nil {
						t.Errorf("unexpected date %v", item)
					}
					val[k] = "@date"
				}
			case "positionX", "positionY":
				if item != nil && item != "" {
					if _, e := strconv.ParseInt(fmt.Sprint(item), 10, 64); e != nil {
						t.Error(e)
					}
					val[k] = "@position"
				}
			default:
				val[k] = c.clean(t, item)
			}
		}
	case []any:
		for i := range val {
			val[i] = c.clean(t, val[i])
		}
	case string:
		for k, id := range c.ids {
			if val == id {
				return "$" + k
			}
		}
	}
	return v
}
func TestReleasedModelingRoutes(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	Register(mux, db, nil)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ends := []side{{srv.URL, map[string]string{}}}
	if j := os.Getenv("LIVEOPS_CMDB_ORACLE_URL"); j != "" {
		ends = append(ends, side{j, map[string]string{}})
	}
	count := 0
	covered := map[string]bool{}
	call := func(method, path string, in any, newID string, good bool) map[string]any {
		t.Helper()
		count++
		covered[method+" "+strings.Split(path, "?")[0]] = true
		var first map[string]any
		for _, e := range ends {
			v := e.req(t, method, path, in)
			if newID != "" && v["ret"] == float64(0) {
				di, ok := v["data"].(map[string]any)
				if !ok {
					t.Fatal(v)
				}
				id, _ := di["id"].(string)
				if !cmUUID.MatchString(id) {
					t.Fatalf("bad id %q", id)
				}
				e.ids[newID] = id
			}
			v = e.clean(t, v).(map[string]any)
			if first == nil {
				first = v
			} else if !reflect.DeepEqual(first, v) {
				t.Errorf("case %d %s %s\nGo %v\nrelease %v", count, method, path, first, v)
			}
		}
		if good != (first["ret"] == float64(0)) {
			t.Fatalf("case %d %s %s: %v", count, method, path, first)
		}
		return first
	}
	group := map[string]any{"uniqueId": "g_native", "groupName": "数据库", "appid": "cm-app"}
	service := map[string]any{"uniqueId": "m_native", "modelName": "实例", "appid": "cm-app", "modelGroup": "g_native", "scope": 1, "type": 1, "icon": "db", "positionX": "100", "positionY": "200"}
	target := map[string]any{"uniqueId": "m_peer", "modelName": "端点", "appid": "cm-app", "modelGroup": "g_native", "scope": 1, "type": 1, "positionX": "7", "positionY": "5"}
	column := map[string]any{"uniqueId": "m_native", "propertyId": "db_name", "propertyName": "数据库名", "fieldType": 1, "source": "0", "order": 4}
	typ := map[string]any{"asstId": "depends_on", "asstName": "依赖", "srcDes": "源", "destDes": "目标", "direction": "src_to_dest"}
	assoc := map[string]any{"srcModel": "m_native", "destModel": "m_peer", "asstType": "depends_on", "mapping": "1:N", "modelAssociationDesc": "使用"}
	call("POST", "/modelgroup", group, "g", true)
	call("POST", "/modelgroup", group, "", false)
	call("GET", "/modelgroup/list?appid=cm-app", nil, "", true)
	group["id"] = "$g"
	group["groupName"] = "中间件"
	call("PUT", "/modelgroup", group, "", true)
	call("POST", "/model", service, "m", true)
	call("POST", "/model", target, "p", true)
	call("GET", "/model/list?appid=cm-app&uniqueId=m_native", nil, "", true)
	service["id"] = "$m"
	service["modelName"] = "数据实例"
	call("PUT", "/model", service, "", true)
	call("POST", "/modelcolumns", column, "c", true)
	call("POST", "/modelcolumns", column, "", false)
	call("GET", "/modelcolumns/list?uniqueId=m_native", nil, "", true)
	column["id"] = "$c"
	column["propertyName"] = "数据库标识"
	call("PUT", "/modelcolumns", column, "", true)
	call("POST", "/modelcolumns/update/order", []any{map[string]any{"id": "$c", "order": 2}}, "", true)
	call("POST", "/association", typ, "t", true)
	call("POST", "/association", typ, "", false)
	call("GET", "/association/list?appId=cm-app", nil, "", true)
	typ["id"] = "$t"
	typ["asstName"] = "服务依赖"
	typ["appId"] = "cm-app"
	call("PUT", "/association", typ, "", true)
	call("POST", "/modelassociation", assoc, "a", true)
	call("POST", "/modelassociation", assoc, "", false)
	call("GET", "/modelassociation/list?appId=cm-app&srcModel=m_native", nil, "", true)
	assoc["id"] = "$a"
	assoc["modelAssociationDesc"] = "读写"
	call("PUT", "/modelassociation", assoc, "", true)
	for key, want := range map[string]int{"modelgroup": 1, "model": 2, "modelcolumns": 1, "association": 1, "modelassociation": 1} {
		var got int
		if err := db.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind=$1", key).Scan(&got); err != nil || got != want {
			t.Fatalf("%s=%d err=%v", key, got, err)
		}
	}
	var order int
	if err := db.QueryRow("SELECT (payload->>'order')::int FROM legacy_cmdb_documents WHERE kind='modelcolumns' AND id=$1", ends[0].ids["c"]).Scan(&order); err != nil || order != 2 {
		t.Fatal(order, err)
	}
	for _, rec := range []struct{ k, id string }{{"modelassociation", "a"}, {"association", "t"}, {"modelcolumns", "c"}, {"model", "m"}, {"model", "p"}, {"modelgroup", "g"}} {
		call("DELETE", "/"+rec.k+"?id=$"+rec.id, nil, "", true)
	}
	call("GET", "/modelgroup/list?appid=cm-app", nil, "", true)
	call("PUT", "/association", typ, "", false)
	call("DELETE", "/modelassociation?id=missing", nil, "", false)
	if len(covered) != 21 {
		t.Fatal("unexpected route count", len(covered))
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM legacy_cmdb_documents").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	t.Logf("%d CMDB HTTP scenarios on %d released operations, %d independent implementations", count, len(covered), len(ends))
}
