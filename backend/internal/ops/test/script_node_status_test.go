package ops_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/ops"
	"hiops/internal/ops/scriptread"
	"hiops/internal/testkit"
)

const statusPath = "/api/v1/environments/main/ops/scripts/script-demo/node-status"
const statesPath = statusPath + "?q=Set%20%25_&limit=20"
const currentDigest = "72f3a0b50e81309cd1082cd86e5550fdd65d91491c09756b3c4bab984b767a34"

type statusFixture struct {
	db  *sql.DB
	who string
	mux *http.ServeMux
}

func statusSQL(t *testing.T, db *sql.DB, text string, args ...any) {
	t.Helper()
	if _, err := db.Exec(text, args...); err != nil {
		t.Fatal(err)
	}
}

func insertAcks(t *testing.T, db *sql.DB) {
	t.Helper()
	statusSQL(t, db, `INSERT INTO ops_script_registry_meta(app_id,revision) VALUES ('main',9);
      INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status,registry_revision,approved_at)
      VALUES ('script-demo','main','sample','shell','registry-demo',encode(sha256('registry-demo'::bytea),'hex'),'approved',7,'2026-10-01Z');
      INSERT INTO ops_node_script_sync(node_id,environment_id,node_name,synced_revision,synced_at,synced_digests)
      SELECT id,'main',name,CASE WHEN id='node-003' THEN 6 ELSE 7 END,'2026-10-02 03:04:05+00',
          CASE WHEN id='node-002' THEN jsonb_build_array(repeat('b',64))
          ELSE jsonb_build_array(repeat('b',64),encode(sha256('registry-demo'::bytea),'hex')) END
      FROM node_agents WHERE id IN ('node-001','node-002','node-003','node-221')`)
}

const nodesSelect = ` SELECT 'node-'||lpad(i::text,3,'0'),'main',
       CASE WHEN i=221 THEN 'End %_Node' WHEN i<5 THEN 'Set %_0'||i::text ELSE 'Agent-'||i::text END`

// No node addresses, credentials, client, job tables or signing material.
func newStatusFixture(t *testing.T) *statusFixture {
	t.Helper()
	f := &statusFixture{db: testkit.Postgres(t), who: "viewer", mux: http.NewServeMux()}
	f.db.SetMaxOpenConns(1)
	statusSQL(t, f.db, `CREATE TABLE env_storages(environment_id text,namespace text);
      CREATE TABLE env_environments(id text);
      CREATE TABLE iam_users(id text,is_admin bool,account_status text);
      CREATE TABLE iam_memberships(environment_id text,user_id text,level text);
      CREATE TABLE ops_scripts(id text PRIMARY KEY,appid text,script_name text,type text,content text,sha256 text,script_status text,registry_revision bigint,approved_at timestamptz);
      CREATE TABLE ops_script_registry_meta(app_id text PRIMARY KEY,revision bigint);
      CREATE TABLE node_agents(id text PRIMARY KEY,environment_id text,name text,disabled_at timestamptz,retired_at timestamptz,script_signing_key_rotated_at timestamptz);
      CREATE TABLE ops_node_script_sync(node_id text PRIMARY KEY,environment_id text,node_name text,synced_revision bigint,synced_digests jsonb,synced_at timestamptz);
      INSERT INTO env_storages VALUES ('main',current_schema());
      INSERT INTO env_environments VALUES ('main'),('foreign');
      INSERT INTO iam_users VALUES ('viewer',false,'active'),('other',false,'active'),('admin',true,'active');
      INSERT INTO iam_memberships VALUES ('main','viewer','read'),('main','other','read'),('foreign','viewer','read');
      INSERT INTO node_agents(id,environment_id,name)`+nodesSelect+` FROM generate_series(1,221) i;
      INSERT INTO node_agents(id,environment_id,name) SELECT 'bad-'||i::text,'foreign','Set %_01' FROM generate_series(1,225) i;
      INSERT INTO node_agents VALUES ('a','main','disabled',now(),null,null),('b','main','retired',null,now(),null)`)
	insertAcks(t, f.db)
	a := ops.ScriptRegistryAPI{Routes: httpx.NewRouteRegistry(nil),
		ProjectAuth: func(w http.ResponseWriter, _ *http.Request, minimum perm.Level) (httpx.Actor, bool) {
			if minimum != perm.LevelRead {
				t.Fatal("wrong minimum level")
			}
			if f.who == "" {
				httpx.Fail(w, 401, "请登录")
				return httpx.Actor{}, false
			}
			return httpx.Actor{ID: f.who, SubjectType: "user"}, true
		}, OpenEnvDB: func(context.Context, string) (*sql.DB, error) { return f.db, nil }}
	a.RegisterRoutes(f.mux)
	return f
}

func statusRead(t *testing.T, h http.Handler, cookie *http.Cookie, url string, want int, field string) string {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, url, nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	h.ServeHTTP(w, r)
	raw := strings.TrimSpace(w.Body.String())
	if w.Code != want || strings.Contains(raw, "registry-demo") || strings.Contains(raw, strings.Repeat("b", 64)) ||
		strings.Contains(raw, "PRIVATE_MARK") || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("unsafe response or status %d want %d", w.Code, want)
	}
	if field != "" && !strings.Contains(raw, `"field":"`+field+`"`) {
		t.Fatalf("missing field %s", field)
	}
	return raw
}
func (f *statusFixture) get(t *testing.T, url string) scriptread.ScriptNodeStatusPage {
	t.Helper()
	raw := statusRead(t, f.mux, nil, url, 200, "")
	var p scriptread.ScriptNodeStatusPage
	if json.Unmarshal([]byte(raw), &p) != nil || p.Items == nil || p.ScriptID != "script-demo" || p.SHA256 != currentDigest || p.Revision != 7 {
		t.Fatal("header")
	}
	canonical, _ := json.Marshal(p)
	if raw != string(canonical) {
		t.Fatal("unexpected field")
	}
	return p
}

func TestScriptNodeStatesPostgres(t *testing.T) {
	f := newStatusFixture(t)
	p := f.get(t, statesPath)
	if len(p.Items) != 4 || p.NextCursor != "" {
		t.Fatal("search")
	}
	for i, expected := range []string{"included", "missing", "stale", "unknown"} {
		row := p.Items[i]
		if row.State != expected || (i == 3) != (row.SyncedAt == "" && row.SyncedRevision == 0) {
			t.Fatal(i, row.State)
		}
	}
	// The registry advanced for another script. This receipt still covers this registration.
	if p.Items[0].SyncedRevision != 7 || p.Items[0].SyncedAt != "2026-10-02T03:04:05Z" {
		t.Fatal("wrong acknowledgement")
	}
	statusSQL(t, f.db, `UPDATE node_agents SET name='Set %_01' WHERE id='node-004';
     UPDATE ops_node_script_sync SET environment_id='foreign' WHERE node_id='node-002';
     UPDATE ops_node_script_sync SET node_name='old' WHERE node_id='node-003'`)
	p = f.get(t, statesPath)
	for _, row := range p.Items[1:] {
		if row.State != "unknown" || row.SyncedRevision != 0 || row.SyncedAt != "" {
			t.Fatal("foreign or namesake receipt")
		}
	}
	t.Log("evidence four states, registry and script revisions distinguished, namesake wrong id, wrong project and renamed nodes unknown")
}

func TestScriptPrecheckAcknowledgementsPostgres(t *testing.T) {
	f := newStatusFixture(t)
	statusSQL(t, f.db, `UPDATE node_agents SET script_signing_key_rotated_at=clock_timestamp() WHERE id='node-221';
 UPDATE ops_node_script_sync SET node_name='renamed' WHERE node_id='node-002';`)
	tx, err := f.db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	hosts := []string{"Set %_03", "Set %_01", "Set %_02", "End %_Node", "disabled", "retired", "unknown"}
	got, err := ops.PrecheckScriptTargetsTx(t.Context(), tx, "main", "script-demo", hosts)
	if err != nil || got.Ready || got.Digest != currentDigest || len(got.Nodes) != len(hosts) || len(got.MissingNodes) != len(hosts)-1 {
		t.Fatalf("precheck: %+v %v", got, err)
	}
	for i, row := range got.Nodes {
		if row.HostName != hosts[i] || row.Registered != (i == 1) || row.Registered != (row.Reason == "") {
			t.Errorf("%d: %+v", i, row)
		}
	}
	if strings.Join(got.MissingNodes, ",") != "Set %_03,Set %_02,End %_Node,disabled,retired,unknown" {
		t.Fatal(got.MissingNodes)
	}
	got, err = ops.PrecheckScriptTargetsTx(t.Context(), tx, "main", "script-demo", hosts[1:2])
	if err != nil || !got.Ready || got.Nodes[0].NodeID != "node-001" {
		t.Fatalf("valid registration: %+v %v", got, err)
	}
}

func TestScriptNodeInvalidReceiptsPostgres(t *testing.T) {
	f := newStatusFixture(t)
	for _, expr := range []string{"synced_digests=synced_digests||synced_digests", "synced_revision=0", "synced_revision=10", "synced_digests='{}'", "synced_digests='null'",
		"synced_digests=synced_digests||'[null]'", "synced_digests=synced_digests||'[42]'", "synced_digests=synced_digests||'[\u0022bad\u0022]'",
		"synced_at='infinity'", "synced_at=null", "synced_at=now()+interval '1 day'"} {
		statusSQL(t, f.db, "UPDATE ops_node_script_sync SET "+expr+" WHERE node_id='node-001'")
		row := f.get(t, statesPath).Items[0]
		if row.State != "unknown" || row.SyncedAt != "" || row.SyncedRevision != 0 {
			t.Fatal(expr)
		}
		statusSQL(t, f.db, `UPDATE ops_node_script_sync SET synced_at='2026-10-02 03:04:05Z',synced_revision=7,synced_digests=jsonb_build_array($1::text) WHERE node_id='node-001'`, currentDigest)
	}
	statusSQL(t, f.db, `UPDATE ops_node_script_sync SET synced_at='2026-09-30Z' WHERE node_id='node-001';
      UPDATE node_agents SET script_signing_key_rotated_at='2026-10-03Z' WHERE id='node-002'`)
	p := f.get(t, statesPath)
	if p.Items[0].State != "stale" || p.Items[1].State != "stale" {
		t.Fatal("pre-registration or pre-rotation receipt")
	}
	t.Log("evidence invalid, future or incomplete acknowledgement unknown, earlier than registration or key rotation stale")
}

func TestScriptNodePagesPostgres(t *testing.T) {
	f := newStatusFixture(t)
	statusSQL(t, f.db, "SET default_transaction_read_only=on")
	path := statusPath
	count := 0
	var end scriptread.ScriptNodeConfirmation
	for page := 1; page <= 12; page++ {
		p := f.get(t, path)
		if page < 12 && (len(p.Items) != 20 || p.NextCursor == "") || page == 12 && (len(p.Items) != 1 || p.NextCursor != "") {
			t.Fatal("page boundary", page)
		}
		for _, row := range p.Items {
			count++
			if row.NodeID != fmt.Sprintf("node-%03d", count) {
				t.Fatal("order", count)
			}
			end = row
		}
		path = statusPath + "?cursor=" + p.NextCursor
	}
	if count != 221 || end.State != "included" {
		t.Fatal("last")
	}
	for _, q := range []string{"End%20%25_Node", "NODE-221"} {
		p := f.get(t, statusPath+"?q="+q)
		if len(p.Items) != 1 || p.Items[0] != end || p.NextCursor != "" {
			t.Fatal("search")
		}
	}
	if len(f.get(t, statusPath+"?q=none").Items) != 0 || len(f.get(t, statusPath+"?limit=200").Items) != 200 {
		t.Fatal("limits")
	}
	t.Log("evidence read-only 225 foreign plus disabled retired inventory-retired ahead, 221 in 12 pages, name and id equal last, empty and 200")
}

func TestScriptNodeCursorAndRevocationPostgres(t *testing.T) {
	f := newStatusFixture(t)
	cursor := f.get(t, statusPath+"?limit=1").NextCursor
	next := statusPath + "?cursor=" + cursor
	for tail, field := range map[string]string{"?q=a&q=b": "q", "?q=%00": "q", "?limit=201": "limit", "?limit=0": "limit", "?cursor=bad": "cursor", "?cursor=" + cursor + "x": "cursor", "?cursor=" + cursor + "&q=other": "cursor", "?app=foreign": "query"} {
		statusRead(t, f.mux, nil, statusPath+tail, 400, field)
	}
	for _, pair := range [][2]string{{"script-demo", "other"}, {"main", "foreign"}} {
		statusRead(t, f.mux, nil, strings.Replace(next, pair[0], pair[1], 1), 400, "cursor")
	}
	statusSQL(t, f.db, "UPDATE ops_scripts SET appid='foreign' WHERE id='script-demo'")
	statusRead(t, f.mux, nil, statusPath, 404, "")
	statusSQL(t, f.db, "UPDATE ops_scripts SET appid='main' WHERE id='script-demo'")
	f.who = "other"
	statusRead(t, f.mux, nil, next, 400, "cursor")
	f.who = "admin"
	statusRead(t, f.mux, nil, statusPath, 404, "")
	f.who = ""
	statusRead(t, f.mux, nil, statusPath, 401, "")
	f.who = "viewer"
	statusSQL(t, f.db, `UPDATE ops_scripts SET registry_revision=8`)
	statusRead(t, f.mux, nil, next, 409, "")
	statusSQL(t, f.db, `UPDATE iam_users SET account_status='inactive' WHERE id='viewer'`)
	statusRead(t, f.mux, nil, next, 403, "")
	statusSQL(t, f.db, "DELETE FROM iam_memberships")
	statusRead(t, f.mux, nil, next, 404, "")
	t.Log("evidence cursor bound to script environment query and user, script changed 409, inactive and removed users denied")
}

func TestScriptNodeInvalidRegistrationPostgres(t *testing.T) {
	f := newStatusFixture(t)
	for _, expr := range []string{"content='PRIVATE_MARK'", "script_status='revoked'", "type='unknown'", "registry_revision=0", "registry_revision=10"} {
		statusSQL(t, f.db, "UPDATE ops_scripts SET "+expr)
		statusRead(t, f.mux, nil, statusPath, 409, "")
		statusSQL(t, f.db, "UPDATE ops_scripts SET content='registry-demo',type='shell',script_status='approved',registry_revision=7")
	}
	statusSQL(t, f.db, "DELETE FROM ops_scripts")
	statusRead(t, f.mux, nil, statusPath, 404, "")
	statusSQL(t, f.db, "ALTER TABLE ops_scripts RENAME COLUMN content TO private_mark")
	statusRead(t, f.mux, nil, statusPath, 500, "")
	t.Log("evidence invalid scripts never confirmed, stale digest and revisions 409, deleted 404, DB error sanitized")
}

func TestScriptNodeContract(t *testing.T) {
	const path = "/environments/{environment}/ops/scripts/{scriptId}/node-status"
	doc, specs := app.CollectOpenAPIWithSpecs()
	n := 0
	for _, s := range specs {
		if s.Pattern == path {
			n++
			if s.Method != "GET" || s.Scope != httpx.ScopeEnvironment || s.Permission != perm.PermOpsRecordRead || s.Idempotent || s.Request != nil {
				t.Fatal("scope")
			}
		}
	}
	if n != 1 || len(doc.Paths[path]) != 1 || doc.Paths[path]["get"] == nil {
		t.Fatal("route")
	}
}
