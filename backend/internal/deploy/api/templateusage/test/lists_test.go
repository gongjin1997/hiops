package templateusage_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/testkit"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy/api/templateusage"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type row struct {
	ID, Name, Version, UpdatedByName string
	DeployCount                      int64
	Current                          bool
	Members                          []json.RawMessage
}

func lists(h *sampleproduct.ClusterHarness) (templates, groups string) {
	base := "/api/v1/environments/" + h.EnvID + "/deploy/"
	return base + "templates", base + "run-groups"
}

func exec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, h *sampleproduct.ClusterHarness, url string, status int) []byte {
	t.Helper()
	r := h.DoRaw("GET", url, nil, nil)
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil || r.StatusCode != status {
		t.Fatalf("GET %s: status %d, want %d: %s", url, r.StatusCode, status, b)
	}
	return b
}

// page reads one page and checks its totals.
func page(t *testing.T, h *sampleproduct.ClusterHarness, url string, total, tab, want int) []row {
	t.Helper()
	var out struct {
		Items           []row
		Total, TabTotal int
	}
	if err := json.Unmarshal(read(t, h, url, 200), &out); err != nil || out.Total != total || out.TabTotal != tab || len(out.Items) != want {
		t.Fatalf("GET %s: total=%d tab=%d rows=%d, want %d %d %d (%v)", url, out.Total, out.TabTotal, len(out.Items), total, tab, want, err)
	}
	return out.Items
}

// reader is a signed-in member with read permission in one environment.
func reader(t *testing.T, h *sampleproduct.ClusterHarness, id, env string) *sampleproduct.ClusterHarness {
	t.Helper()
	session := store.UID()
	exec(t, h.DB, `INSERT INTO iam_users(id,username,name,password_hash) VALUES($1,$1,'读者','fixture')`, id)
	exec(t, h.DB, `INSERT INTO iam_memberships(environment_id,user_id,level) VALUES($1,$2,'read')`, env, id)
	exec(t, h.DB, `INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,$2,clock_timestamp()+interval '1 hour')`, store.TokenDigest(session), id)
	user := *h
	user.AdminCookie, user.CSRFCookie = &http.Cookie{Name: httpx.SessionCookieName, Value: session}, nil
	return &user
}

// seed adds 221 templates t-1… and 113 run groups g-1…. Template t-1 also has
// an older version. Three stacks use it.
func seed(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	testkit.ExecEnv(t, h.DB, h.EnvID,
		`INSERT INTO deploy_templates(environment_id,id,current_version) SELECT $1, 't-'||n,CASE WHEN n=1 THEN 'Build.Tail' ELSE 'v2' END FROM generate_series(1,221)n ORDER BY n`,
		`INSERT INTO deploy_template_versions(environment_id,template_id,revision,version,live,name,parameters,steps,created_at,updated_by,updated_at)
 SELECT $1, 't-'||n,'r'||n,CASE WHEN n=1 THEN 'Build.Tail' ELSE 'v2' END,true,CASE WHEN n=1 THEN 'End %_Note' ELSE 'Template '||n END,
  '[]','[{"key":"start","name":"start","type":"startStep"}]',now(),'editor',now() FROM generate_series(1,221)n`,
		`INSERT INTO deploy_template_versions(environment_id,template_id,revision,version,live,name,parameters,steps,created_at,updated_at)
 VALUES($1,'t-1','r-old','old',true,'HistoryOnly','[]','[]',now()-interval '1 day',now())`,
		`INSERT INTO deploy_run_groups(environment_id,id,name,current_version,revision) SELECT $1, 'g-'||n,CASE WHEN n=1 THEN 'End %_Group' ELSE 'Group '||n END,'1','r' FROM generate_series(1,113)n ORDER BY n`,
		`INSERT INTO deploy_run_group_versions(environment_id,group_id,version,members,updated_at)
 SELECT $1, 'g-'||n,'1','[{"key":"m1","templateId":"t-1","templateVersion":"Build.Tail","name":"MemberOnly"}]',now() FROM generate_series(1,113)n`,
		`INSERT INTO deploy_stacks(environment_id,id,name,template_id,template_version,run_group_id,members,execution_run_id,created_at) VALUES
  ($1,'direct','direct','t-1','Build.Tail','','[]','run-1',now()),
  ($1,'member','member','','','g-1','[{"templateId":"t-1","templateVersion":"Build.Tail"},{"templateId":"t-1","templateVersion":"Build.Tail"}]','run-2',now()),
  ($1,'older','older','t-1','old','','[]','run-3',now())`)
}

func TestListPagesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	templates, groups := lists(h)
	for _, endpoint := range []string{templates, groups} {
		page(t, h, endpoint, 0, 0, 0)
	}
	seed(t, h)
	exec(t, h.DB, `INSERT INTO iam_users(id,username,name,password_hash) VALUES('editor','editor-login','林小明','fixture')`)
	exec(t, h.DB, `INSERT INTO iam_memberships(environment_id,user_id,level) VALUES($1,'editor','read')`, h.EnvID)
	viewer := reader(t, h, "viewer", h.EnvID)
	for _, tc := range []struct {
		endpoint, prefix string
		total            int
	}{{templates, "t-", 221}, {groups, "g-", 113}} {
		seen := 0
		for n := 1; seen < tc.total; n++ {
			for _, item := range page(t, viewer, fmt.Sprintf("%s?page=%d&pageSize=50", tc.endpoint, n), tc.total, tc.total, min(50, tc.total-seen)) {
				if item.ID != fmt.Sprintf("%s%d", tc.prefix, tc.total-seen) {
					t.Fatalf("gap or duplicate at %s", item.ID)
				}
				seen++
			}
		}
		page(t, viewer, tc.endpoint, tc.total, tc.total, 100)
		page(t, viewer, tc.endpoint+"?page=100000&pageSize=200", tc.total, tc.total, 0)
		// The search is literal and ignores case and outer spaces.
		found := page(t, viewer, tc.endpoint+"?q="+url.QueryEscape(" %_ "), 1, tc.total, 1)
		if found[0].ID != tc.prefix+"1" {
			t.Fatalf("search found %s", found[0].ID)
		}
		for _, q := range []string{"HistoryOnly", "MemberOnly"} {
			page(t, viewer, tc.endpoint+"?q="+q, 0, tc.total, 0)
		}
	}
	first := page(t, viewer, templates+"?q=build.TAIL", 1, 221, 1)[0]
	if first.DeployCount != 2 || first.UpdatedByName != "林小明" || first.Version != "Build.Tail" {
		t.Fatalf("current version: %+v", first)
	}
	var versions struct{ Items []row }
	if err := json.Unmarshal(read(t, viewer, templates+"/t-1/versions", 200), &versions); err != nil || len(versions.Items) != 2 {
		t.Fatalf("versions: %v", err)
	}
	for _, v := range versions.Items {
		if v.Current != (v.Version == "Build.Tail") || v.DeployCount != map[string]int64{"Build.Tail": 2, "old": 1}[v.Version] {
			t.Fatalf("version %+v", v)
		}
	}
	// Another environment keeps its own rows.
	other := *h
	other.EnvID = "main"
	otherTemplates, otherGroups := lists(&other)
	page(t, &other, otherTemplates, 0, 0, 0)
	page(t, &other, otherGroups, 0, 0, 0)
	// Duplicate IDs (including versions and deployments) must not multiply
	// a join. Only the other environment loses the direct deployment.
	seed(t, &other)
	testkit.ExecEnv(t, h.DB, other.EnvID,
		`UPDATE deploy_template_versions SET name='Sibling' WHERE environment_id=$1 AND template_id='t-1' AND live AND version='Build.Tail'`,
		`UPDATE deploy_run_groups SET name='Sibling' WHERE environment_id=$1 AND id='g-1'`,
		`DELETE FROM deploy_stacks WHERE environment_id=$1 AND id='direct'`)
	if it := page(t, &other, otherTemplates+"?q=Sibling", 1, 221, 1)[0]; it.ID != "t-1" || it.DeployCount != 1 || it.UpdatedByName != "" {
		t.Fatalf("other template: %+v", it)
	}
	page(t, &other, otherGroups+"?q=Sibling", 1, 113, 1)
	page(t, viewer, templates+"?q=Sibling", 0, 221, 0)
	page(t, viewer, groups+"?q=Sibling", 0, 113, 0)
	if it := page(t, viewer, templates+"?q=build.TAIL", 1, 221, 1)[0]; it.Name != first.Name || it.DeployCount != first.DeployCount || it.UpdatedByName != first.UpdatedByName {
		t.Fatalf("local template changed after editing sibling: %+v", it)
	}
}

func TestListRefusalsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seed(t, h)
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	stranger := reader(t, h, "stranger", "main")
	templates, groups := lists(h)
	for _, endpoint := range []string{templates, groups} {
		for _, q := range []string{"page=0", "page=-1", "page=100001", "page=bad", "pageSize=201", "pageSize=0", "pageSize=x", "q=%00"} {
			var e httpx.ErrorEnvelope
			if json.Unmarshal(read(t, h, endpoint+"?"+q, 400), &e) != nil || e.Error.Code != httpx.ErrCodeBadRequest || e.Error.Details["field"] != strings.Split(q, "=")[0] {
				t.Fatalf("parameter error for %s: %+v", q, e)
			}
		}
		// Access is checked before the parameters.
		read(t, stranger, endpoint+"?page=0", 404)
		read(t, &guest, endpoint+"?page=0", 401)
	}
	exec(t, h.DB, `ALTER TABLE deploy_stacks RENAME TO gone`)
	if raw := read(t, h, templates, 500); bytes.Contains(raw, []byte("deploy_stacks")) || bytes.Contains(raw, []byte(`"items"`)) {
		t.Fatalf("partial or raw answer: %s", raw)
	}
}

// Totals, rows and counts come from one snapshot.
func TestListSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.DB
	add := func(tx *sql.Tx, id string) {
		if _, err := tx.Exec(`WITH t AS (INSERT INTO deploy_templates(environment_id,id,current_version) VALUES($1,$2,'v1'))
 INSERT INTO deploy_template_versions(environment_id,template_id,revision,version,live,name,parameters,steps,created_at,updated_at) VALUES($1,$2,'r','v1',true,$2,'[]','[]',now(),now())`, h.EnvID, id); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	add(tx, "first")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if tx, err = db.BeginTx(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`LOCK TABLE deploy_stacks IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	templates, _ := lists(h)
	done := make(chan *http.Response, 1)
	go func() { done <- h.DoRaw("GET", templates, nil, nil) }()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='deploy_stacks'::regclass AND NOT granted AND mode='AccessShareLock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the list did not reach the stacks")
		}
	}
	add(tx, "second")
	if _, err := tx.Exec(`INSERT INTO deploy_stacks(environment_id,id,name,template_id,template_version,execution_run_id,created_at) VALUES($1,'s','s','first','v1','run',now())`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	res := <-done
	defer res.Body.Close()
	var before struct {
		Items           []row
		Total, TabTotal int
	}
	if json.NewDecoder(res.Body).Decode(&before) != nil || before.Total != 1 || len(before.Items) != 1 || before.Items[0].DeployCount != 0 {
		t.Fatalf("mixed snapshot: %+v", before)
	}
	if after := page(t, h, templates, 2, 2, 2); after[1].ID != "first" || after[1].DeployCount != 1 {
		t.Fatalf("next snapshot: %+v", after)
	}
}

func TestMemberNamesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.DB
	exec(t, h.DB, `INSERT INTO iam_users(id,username,name,password_hash,account_status) VALUES
 ('editor','login-a','林小明','fixture','active'),('viewer','login-b','读者','fixture','active'),
 ('elsewhere','login-c','别处','fixture','active'),('inactive','login-d','停用','fixture','disabled'),
 ('blank','login-e','  ','fixture','active'),('number','login-f','0123456789abcdef0123456789abcdef','fixture','active'),
 ('login','login-g',' LOGIN-G ','fixture','active'),('same','login-h','same','fixture','active'),
 ('embedded','login-i','姓名 abcdef0123456789abcdef0123456789','fixture','active'),
 ('bidi','login-j','姓名'||chr(8238),'fixture','active'),('outsider','login-k','外人','fixture','active')`)
	exec(t, h.DB, `INSERT INTO iam_memberships(environment_id,user_id,level)
 SELECT CASE WHEN id='elsewhere' THEN 'main' ELSE $1 END,id,'read' FROM iam_users WHERE username LIKE 'login-%' AND id<>'outsider'`, h.EnvID)
	ids := []string{"editor", "editor", "elsewhere", "inactive", "blank", "number", "login", "same", "embedded", "bidi", "outsider", "missing", ""}
	check := func(env, viewer, member, want string) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		names, err := templateusage.MemberNames(t.Context(), tx, env, viewer, ids)
		if err != nil || names[member] != want || want == "" && len(names) > 0 || len(names) > 1 {
			t.Fatalf("names %v, want %q (%v)", names, want, err)
		}
	}
	check(h.EnvID, "viewer", "editor", "林小明")
	check(h.EnvID, "outsider", "editor", "")
	check("main", "elsewhere", "elsewhere", "别处")
	check("main", "viewer", "elsewhere", "")
	exec(t, h.DB, `UPDATE iam_users SET name='林晓明' WHERE id='editor'`)
	check(h.EnvID, "viewer", "editor", "林晓明")
	exec(t, h.DB, `DELETE FROM iam_memberships WHERE user_id='editor' AND environment_id=$1`, h.EnvID)
	check(h.EnvID, "viewer", "editor", "")
}
