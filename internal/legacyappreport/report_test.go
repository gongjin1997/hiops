package legacyappreport

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"liveops/internal/legacysystem"
)

const (
	appModel    = "dp_appmodel_t"
	appJob      = "dp_appmodel_job_t"
	resModel    = "op_service_model_t"
	resStack    = "op_service_t"
	fixtureApp  = "tenant-a"
	fixtureUser = "Alice"
)

type document struct {
	family  string
	id      string
	payload json.RawMessage
}

func doc(family, id, payload string) document {
	return document{family: family, id: id, payload: json.RawMessage(payload)}
}

var fixtures = []document{
	doc(appModel, "a1", `{"amType":"app","appId":"tenant-a","createBy":"Alice"}`),
	doc(appModel, "a2", `{"amType":"app","appId":"TENANT-A","createBy":"alice","share":"Y"}`),
	doc(appModel, "a3", `{"amType":"app","appId":"tenant-a","createBy":"Bob"}`),
	doc(appModel, "a4", `{"amType":"app","appId":"tenant-b","createBy":"Bob","share":"y"}`),
	doc(appModel, "a5", `{"amType":"app","appId":"tenant-b","createBy":"Alice","share":"N"}`),
	doc(appModel, "a6", `{"amType":"app","share":"Y"}`),
	doc(appModel, "a7", `{"amType":"app","appId":"tenant-a"}`),
	doc(appModel, "a8", `{"amType":"APP","appId":"tenant-a","createBy":"Alice"}`),
	doc(appModel, "c1", `{"amType":"cluster","appId":"tenant-a","createBy":"Alice"}`),
	doc(appModel, "c2", `{"amType":"cluster","appId":"tenant-b","createBy":"Bob","share":"Y"}`),
	doc(appModel, "c3", `{"amType":"cluster","appId":"tenant-a","createBy":"Bob"}`),
	doc(appModel, "c4", `{"amType":"cluster","appId":"tenant-b","createBy":"Eve"}`),
	doc(appJob, "j1", `{"appId":"tenant-a","status":"success"}`),
	doc(appJob, "j2", `{"appId":"tenant-a","status":"SUCCESS","parentId":""}`),
	doc(appJob, "j3", `{"appId":"tenant-a","status":"FaIl","parentId":null}`),
	doc(appJob, "j4", `{"appId":"tenant-a","status":"timeout"}`),
	doc(appJob, "j5", `{"appId":"tenant-a"}`),
	doc(appJob, "j6", `{"appId":"tenant-a","status":"stop"}`),
	doc(appJob, "j7", `{"appId":"tenant-a","status":"running"}`),
	doc(appJob, "j8", `{"appId":"tenant-a","status":"fail","parentId":"j1"}`),
	doc(appJob, "j9", `{"appId":"tenant-a","status":"fail","parentId":" "}`),
	doc(appJob, "j10", `{"appId":"TENANT-A","status":"fail"}`),
	doc(appJob, "j11", `{"appId":"tenant-b","status":"success"}`),
	doc(appJob, "j12", `{"status":"fail"}`),
	doc(resModel, "om1", `{"appId":"tenant-a","createBy":"Alice"}`),
	doc(resModel, "om2", `{"appId":"tenant-a","createBy":"alice"}`),
	doc(resModel, "om3", `{"appId":"TENANT-A","createBy":"Alice"}`),
	doc(resModel, "om4", `{"appId":"tenant-b","createBy":"Bob"}`),
	doc(resModel, "om5", `{"appId":"tenant-c"}`),
	doc(resStack, "os1", `{"appId":"tenant-a","status":"success"}`),
	doc(resStack, "os2", `{"appId":"tenant-a","status":"fail"}`),
	doc(resStack, "os3", `{"appId":"tenant-a","status":"timeout"}`),
	doc(resStack, "os4", `{"appId":"tenant-a","status":"stop"}`),
	doc(resStack, "os5", `{"appId":"tenant-a","status":"SUCCESS"}`),
	doc(resStack, "os6", `{"appId":"tenant-a"}`),
	doc(resStack, "os7", `{"appId":"tenant-a","status":"pending"}`),
	doc(resStack, "os8", `{"appId":"tenant-a","status":"success","parentId":"os1"}`),
	doc(resStack, "os9", `{"appId":"TENANT-A","status":"success"}`),
	doc(resStack, "os10", `{"appId":"tenant-b","status":"fail"}`),
	doc(resStack, "os11", `{"status":"fail"}`),
}

const (
	deployFixture   = `{"code":"200","data":{"myAppReport":{"total":7,"authMy":4,"my":2},"myClusterReport":{"total":4,"authMy":2,"my":1},"myJobReport":{"total":7,"success":2,"fail":1,"other":4}}}`
	resourceFixture = `{"code":"200","data":{"openSerModelReport":{"allModels":5,"appIdModels":2,"myCreateModels":1},"openSerLogsReport":{"all":8,"success":2,"fail":2,"stop":1,"other":3}}}`

	invalidPageFixture = `{"code":"201","msg":"pageNum或pageSize参数必须大于0的正整数!"}`
	brokenModelFixture = `{"code":"201","msg":"业务执行失败1!null"}`
)

func TestReportRequestValidation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		query      bool
	}{
		{"empty-object", `{}`, 200, true},
		{"positive-pages", `{"pageNum":"+0001","pageSize":2147483647}`, 200, true},
		{"one-page-missing", `{"pageSize":-1}`, 200, true},
		{"one-page-blank", `{"pageNum":"","pageSize":-1}`, 200, true},
		{"one-page-null", `{"pageNum":null,"pageSize":-1}`, 200, true},
		{"zero-page", `{"pageNum":0,"pageSize":5}`, 200, false},
		{"text-page", `{"pageNum":"five","pageSize":5}`, 200, false},
		{"fractional-page", `{"pageNum":1.5,"pageSize":5}`, 200, false},
		{"page-space", `{"pageNum":" 1","pageSize":5}`, 200, false},
		{"page-overflow", `{"pageNum":2147483648,"pageSize":5}`, 200, false},
		{"no-body", ``, 400, false},
		{"bad-json", `{"pageNum":`, 400, false},
		{"non-object", `[]`, 400, false},
		{"null-body", `null`, 400, false},
		{"extra-body", `{} {}`, 400, false},
		{"large-body", `{"value":"` + strings.Repeat("a", 1<<20) + `"}`, 413, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queried := false
			mux := reportHandler(func(_ *http.Request, app, actor string) (any, error) {
				if app != fixtureApp || actor != fixtureUser {
					t.Errorf("query used identity %q/%q", app, actor)
				}
				queried = true
				return struct{}{}, nil
			})
			r := httptest.NewRequest(http.MethodPost, DeployPath, strings.NewReader(tc.body))
			r.Header.Set("appid", fixtureApp)
			r.Header.Set("userid", fixtureUser)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != tc.status || queried != tc.query {
				t.Fatalf("status %d, queried %t, response %s", w.Code, queried, w.Body.String())
			}
			if w.Code == 200 && !tc.query {
				assertSameJSON(t, invalidPageFixture, w.Body.String())
			}
		})
	}
}

func TestReportRequiresIdentity(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, nil, func(next http.Handler) http.Handler { return next })
	for _, path := range []string{DeployPath, ResourcePath, DeployPath + "/", ResourcePath + "/"} {
		t.Run(path, func(t *testing.T) {
			for _, key := range []string{"", "appid", "userid"} {
				r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
				if key != "" {
					r.Header.Set(key, "fixture-principal")
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, r)
				if w.Code != http.StatusForbidden {
					t.Fatalf("expected 403 with only %q set, got %d", key, w.Code)
				}
			}
		})
	}
}

type reportCase struct {
	name, path, app, user, body, want string
	status                            int
}

func primaryCase(name, path, body, want string) reportCase {
	return reportCase{name, path, fixtureApp, fixtureUser, body, want, http.StatusOK}
}

func TestReportPostgres(t *testing.T) {
	db := reportTestDB(t)
	oracle := startReportOracle(t)
	goHTTP := httptest.NewServer(reportTestHandler(db))
	defer goHTTP.Close()

	setDocuments := func(t *testing.T, docs []document) {
		t.Helper()
		populateDocuments(t, db, docs)
		if oracle != nil {
			oracle.setDocuments(docs)
		}
	}
	check := func(t *testing.T, tc reportCase) {
		t.Helper()
		t.Run(tc.name, func(t *testing.T) {
			status, body := callReport(t, goHTTP.URL, true, tc)
			if status != tc.status {
				t.Fatalf("Go status %d want %d. %s", status, tc.status, body)
			}
			if tc.want != "" {
				assertSameJSON(t, tc.want, body)
			}
			if oracle != nil {
				originalStatus, originalBody := callReport(t, oracle.URL, false, tc)
				if originalStatus != status {
					t.Fatalf("original status %d, Go %d. Original %s Go %s", originalStatus, status, originalBody, body)
				}
				if status == http.StatusOK {
					assertSameJSON(t, originalBody, body)
				}
			}
		})
	}

	setDocuments(t, fixtures)
	for _, tc := range []reportCase{
		primaryCase("deployment-home", DeployPath, `{}`, deployFixture),
		primaryCase("resource-home", ResourcePath, `{}`, resourceFixture),
		primaryCase("deployment-alias", DeployPath+"/", `{}`, deployFixture),
		primaryCase("resource-alias", ResourcePath+"/", `{}`, resourceFixture),
		primaryCase("deployment-query-filters-ignored", DeployPath, `{"appId":"unused","amType":"cluster","status":"fail","pageNum":2,"pageSize":1}`, deployFixture),
		primaryCase("resource-query-filters-ignored", ResourcePath, `{"appId":"unused","status":"fail","pageNum":"2","pageSize":"1"}`, resourceFixture),
		primaryCase("deployment-invalid-pages", DeployPath, `{"pageNum":0,"pageSize":3}`, invalidPageFixture),
		primaryCase("resource-invalid-pages", ResourcePath, `{"pageNum":2,"pageSize":"x"}`, invalidPageFixture),
		primaryCase("one-paging-field", DeployPath, `{"pageSize":-3}`, deployFixture),
		{"deployment-alternate-application", DeployPath, "tenant-b", "Bob", `{}`, `{"code":"200","data":{"myAppReport":{"total":7,"authMy":3,"my":1},"myClusterReport":{"total":4,"authMy":1,"my":1},"myJobReport":{"total":1,"success":1,"fail":0,"other":0}}}`, 200},
		{"resource-alternate-application", ResourcePath, "tenant-b", "Bob", `{}`, `{"code":"200","data":{"openSerModelReport":{"allModels":5,"appIdModels":1,"myCreateModels":1},"openSerLogsReport":{"all":1,"success":0,"fail":1,"stop":0,"other":0}}}`, 200},
		{"deployment-absent-body", DeployPath, fixtureApp, fixtureUser, ``, ``, 400},
		{"resource-null-body", ResourcePath, fixtureApp, fixtureUser, `null`, ``, 400},
		{"resource-invalid-body", ResourcePath, fixtureApp, fixtureUser, `[]`, ``, 400},
	} {
		check(t, tc)
	}

	updated := doc(appJob, "j1", `{"appId":"tenant-a","status":"fail"}`)
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=$1 WHERE family=$2 AND id=$3`, updated.payload, updated.family, updated.id); err != nil {
		t.Fatal(err)
	}
	changed := append([]document(nil), fixtures...)
	for i := range changed {
		if changed[i].family == updated.family && changed[i].id == updated.id {
			changed[i] = updated
		}
	}
	if oracle != nil {
		oracle.setDocuments(changed)
	}
	check(t, primaryCase("report-reads-committed-update", DeployPath, `{}`, `{"code":"200","data":{"myAppReport":{"total":7,"authMy":4,"my":2},"myClusterReport":{"total":4,"authMy":2,"my":1},"myJobReport":{"total":7,"success":1,"fail":2,"other":4}}}`))

	var count int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc`).Scan(&count); err != nil || count != len(fixtures) {
		t.Fatalf("report changed stored documents: count %d, err %v", count, err)
	}

	setDocuments(t, []document{doc(resModel, "broken", `{"createBy":"Alice"}`)})
	check(t, primaryCase("missing-model-application", ResourcePath, `{}`, brokenModelFixture))
	setDocuments(t, []document{doc(resModel, "broken", `{"appId":"tenant-a","createBy":null}`)})
	check(t, primaryCase("null-model-creator", ResourcePath, `{}`, brokenModelFixture))

	setDocuments(t, nil)
	check(t, primaryCase("empty-deployment", DeployPath, `{}`, `{"code":"200","data":{"myAppReport":{"total":0,"authMy":0,"my":0},"myClusterReport":{"total":0,"authMy":0,"my":0},"myJobReport":{"total":0,"success":0,"fail":0,"other":0}}}`))
	check(t, primaryCase("empty-resources", ResourcePath, `{}`, `{"code":"200","data":{"openSerModelReport":{"allModels":0,"appIdModels":0,"myCreateModels":0},"openSerLogsReport":{"all":0,"success":0,"fail":0,"stop":0,"other":0}}}`))

	setDocuments(t, windowDocuments())
	check(t, primaryCase("deployment-dao-windows", DeployPath, `{}`, `{"code":"200","data":{"myAppReport":{"total":9999,"authMy":0,"my":1},"myClusterReport":{"total":0,"authMy":0,"my":0},"myJobReport":{"total":1,"success":1,"fail":0,"other":0}}}`))
	check(t, primaryCase("resource-dao-windows", ResourcePath, `{}`, `{"code":"200","data":{"openSerModelReport":{"allModels":9999,"appIdModels":1,"myCreateModels":1},"openSerLogsReport":{"all":10,"success":0,"fail":0,"stop":1,"other":9}}}`))
}

func reportTestHandler(db *sql.DB) http.Handler {
	mux := http.NewServeMux()
	Register(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// These fixture fields stand in for the project's authenticated middleware.
			r.Header.Set("appid", r.Header.Get("X-Fixture-Application"))
			r.Header.Set("userid", r.Header.Get("X-Fixture-Actor"))
			next.ServeHTTP(w, r)
		})
	})
	return mux
}

func callReport(t *testing.T, base string, goSide bool, tc reportCase) (int, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, base+tc.path, strings.NewReader(tc.body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	if goSide {
		r.Header.Set("X-Fixture-Application", tc.app)
		r.Header.Set("X-Fixture-Actor", tc.user)
	}
	r.Header.Set("appid", tc.app)
	r.Header.Set("userid", tc.user)
	c := &http.Client{Timeout: 20 * time.Second}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func assertSameJSON(t *testing.T, want, got string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal([]byte(want), &a); err != nil {
		t.Fatalf("invalid expected JSON %q: %v", want, err)
	}
	if err := json.Unmarshal([]byte(got), &b); err != nil {
		t.Fatalf("invalid actual JSON %q: %v", got, err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("want %s\ngot  %s", want, got)
	}
}

func reportTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	schema := fmt.Sprintf("app_report_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Errorf("drop fixture schema: %v", err)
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
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(legacysystem.DashboardSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func populateDocuments(t *testing.T, db *sql.DB, docs []document) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`TRUNCATE liveops_deployment_doc RESTART IDENTITY`); err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(pq.CopyIn("liveops_deployment_doc", "family", "id", "payload"))
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	for _, doc := range docs {
		if _, err := stmt.Exec(doc.family, doc.id, string(doc.payload)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := stmt.Exec(); err != nil {
		t.Fatal(err)
	}
	if err := stmt.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func windowDocuments() []document {
	docs := make([]document, 0, 30016)
	for i := 1; i <= 9999; i++ {
		id := fmt.Sprintf("fixture-%05d", i)
		date := time.Date(2025, 1, 1, 0, 0, i, 0, time.UTC).Format(time.DateTime)
		if i < 9999 {
			docs = append(docs,
				doc(appModel, id, fmt.Sprintf(`{"amType":"app","appId":"tenant-b","lasteUpadteDate":%q}`, date)),
				doc(appJob, id, fmt.Sprintf(`{"appId":"tenant-a","parentId":"root","status":"fail","createDate":%q}`, date)),
				doc(resModel, id, fmt.Sprintf(`{"appId":"tenant-b","createTime":%q}`, date)),
			)
		}
		if i <= 10 {
			docs = append(docs, doc(resStack, id, fmt.Sprintf(`{"appId":"tenant-a","status":"pending","createTime":%q}`, date)))
		}
	}
	return append(docs,
		doc(appModel, "old", `{"amType":"app","appId":"tenant-b","share":"Y","lasteUpadteDate":"2024-01-01 00:00:00"}`),
		doc(appModel, "new", `{"amType":"app","appId":"tenant-a","createBy":"Alice","lasteUpadteDate":"2025-12-01 00:00:00"}`),
		doc(appJob, "old", `{"appId":"tenant-a","status":"fail","createDate":"2024-01-01 00:00:00"}`),
		doc(appJob, "new", `{"appId":"tenant-a","status":"success","createDate":"2025-12-01 00:00:00"}`),
		doc(appJob, "newer-foreign", `{"appId":"tenant-b","status":"fail","createDate":"2025-12-02 00:00:00"}`),
		doc(resModel, "old", `{"appId":"tenant-a","createBy":"Alice","createTime":"2024-01-01 00:00:00"}`),
		doc(resModel, "new", `{"appId":"tenant-a","createBy":"Alice","createTime":"2025-12-01 00:00:00"}`),
		doc(resStack, "old", `{"appId":"tenant-a","status":"fail","createTime":"2024-01-01 00:00:00"}`),
		doc(resStack, "new", `{"appId":"tenant-a","status":"stop","createTime":"2025-12-01 00:00:00"}`),
		doc(resStack, "newer-foreign", `{"appId":"tenant-b","status":"fail","createTime":"2025-12-02 00:00:00"}`),
	)
}
