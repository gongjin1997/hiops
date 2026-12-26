package jobsapi_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops"
	"hiops/internal/ops/jobsapi"
)

const repoFiles = jobBase + "/ops/file-dispatch/repository-files"
const repoPost = jobBase + "/ops/file-dispatch/from-repository"
const repoSearch = repoFiles + "?q=End%20%25_demo&limit=20"
const repoRequest = `{"hosts":["node-demo"],"path":"/opt/hiops/files/demo.conf","executeUser":"runner","group":"ops","mode":420,"repositoryFileId":"repo-221","repositoryFileSha256":"3debe225f3a056bc7c87533886dae7e954b290235801ee292bbfca842673b957"}`
const sampleSHA = "3debe225f3a056bc7c87533886dae7e954b290235801ee292bbfca842673b957"

func addRepositoryText(t *testing.T, db *sql.DB) {
	t.Helper()
	jobSQL(t, db, `INSERT INTO software_artifacts(id,app_id,project_id,artifact_type,filename,storage_location,storage_kind)
    SELECT 'repo-'||lpad(i::text,3,'0'),'app-demo','app-demo','repository',
        CASE WHEN i=221 THEN 'End %_demo.conf' ELSE 'file-'||i::text END,
        'PRIVATE_MARK/'||i::text,'local' FROM generate_series(1,221) i;
    INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
    SELECT 'app-demo','/'||storage_location,x,sha256(x),'demo' FROM software_artifacts
    CROSS JOIN LATERAL (SELECT convert_to(CASE WHEN id='repo-221' THEN E'demo=ready\n' ELSE 'PRIVATE_MARK' END,'UTF8') x) d
    WHERE app_id='app-demo' AND id LIKE 'repo-%'`)
}

func repoFixture(t *testing.T) *jobFixture {
	t.Helper()
	f := newJobFixture(t)
	jobSQL(t, f.db, `INSERT INTO ops_execution_accounts(id,env_id,name,username) VALUES ('c','main','runner','runner')`)
	jobSQL(t, f.env, `CREATE TABLE software_artifacts(id text PRIMARY KEY,app_id text,project_id text,artifact_type text,
        filename text,storage_location text,storage_kind text,digest text DEFAULT '',size_bytes bigint DEFAULT 0);
        CREATE TABLE software_transfer_files(appid text,pathname text,contents bytea,sha256 bytea,owner_id text,PRIMARY KEY(appid,pathname))`)
	addRepositoryText(t, f.env)
	return f
}

func repoPage(t *testing.T, f *jobFixture, url string) jobsapi.OpsRepositoryFilePage {
	t.Helper()
	w := f.expect(t, url, "", "", 200, "")
	var page jobsapi.OpsRepositoryFilePage
	if json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Items == nil {
		t.Fatal("invalid page")
	}
	normalized, _ := json.Marshal(page)
	if strings.TrimSpace(w.Body.String()) != string(normalized) {
		t.Fatal("unexpected metadata")
	}
	return page
}

func TestOpsRepositoryPagesPostgres(t *testing.T) {
	f := repoFixture(t)
	jobSQL(t, f.env, `INSERT INTO software_artifacts(id,app_id,project_id,artifact_type,filename,storage_location,storage_kind)
    SELECT 'bad-'||i::text,'app-demo','app-demo','repository','PRIVATE_MARK','/broken/'||i::text,'object_store' FROM generate_series(1,225) i;
    INSERT INTO software_transfer_files SELECT 'app-demo','/broken/'||i::text,'binary','stale','demo' FROM generate_series(1,225) i`)
	jobSQL(t, f.env, "SET default_transaction_read_only=on")
	path := repoFiles
	n := 0
	for i := 1; i <= 12; i++ {
		p := repoPage(t, f, path)
		for _, item := range p.Items {
			n++
			if item.ID != fmt.Sprintf("repo-%03d", n) {
				t.Fatalf("unexpected result %d", n)
			}
		}
		if i < 12 && (len(p.Items) != 20 || p.NextCursor == "") {
			t.Fatal("short page")
		}
		if i == 12 && (len(p.Items) != 1 || p.NextCursor != "" || p.Items[0].SHA256 != sampleSHA || p.Items[0].SizeBytes != 11) {
			t.Fatal("last page")
		}
		path = repoFiles + "?cursor=" + p.NextCursor
	}
	if n != 221 {
		t.Fatal(n)
	}
	for _, path := range []string{repoSearch, repoFiles + "?q=REPO-221"} {
		p := repoPage(t, f, path)
		if len(p.Items) != 1 || p.Items[0].ID != "repo-221" || p.NextCursor != "" {
			t.Fatal("search")
		}
	}
	if len(repoPage(t, f, repoFiles+"?q=missing").Items) != 0 {
		t.Fatal("empty page")
	}
	if len(repoPage(t, f, repoFiles+"?limit=200").Items) != 200 {
		t.Fatal("max page")
	}
	f.counts(t, 0)
	t.Log("evidence 225 invalid ahead, 221 verified in 12 pages, last item by literal name and id, empty page and 200 limit, read only")
}

func TestOpsRepositoryCursorPostgres(t *testing.T) {
	f := repoFixture(t)
	p := repoPage(t, f, repoFiles+"?limit=1")
	next := repoFiles + "?cursor=" + p.NextCursor
	for raw, field := range map[string]string{"?q=a&q=b": "q", "?q=%00": "q", "?q=%ff": "q", "?limit=0": "limit", "?limit=201": "limit",
		"?cursor=bad": "cursor", "?cursor=" + p.NextCursor + "&q=other": "cursor", "?cursor=" + p.NextCursor + "x": "cursor", "?appId=foreign": "query"} {
		f.expect(t, repoFiles+raw, "", "", 400, field)
	}
	f.actor = "bob"
	f.expect(t, next, "", "", 400, "cursor")
	f.actor = "alice"
	f.app = "other"
	f.expect(t, next, "", "", 400, "cursor")
	f.app = "app-demo"
	f.expect(t, strings.Replace(next, "main", "other", 1), "", "", 400, "cursor")
	f.expect(t, strings.Replace(repoFiles, "main", "other", 1), "", "", 404, "")
	jobSQL(t, f.db, `UPDATE iam_memberships SET level='read'`)
	f.expect(t, next, "", "", 403, "")
	f.expect(t, repoPost, "key", repoRequest, 403, "")
	f.actor = "admin"
	f.expect(t, repoFiles, "", "", 404, "")
	f.expect(t, repoPost, "key", repoRequest, 404, "")
	f.actor = ""
	f.expect(t, repoFiles, "", "", 401, "")
	f.counts(t, 0)
	t.Log("evidence cursor bound to actor environment application and query, grants checked each page, admin without membership refused")
}

func TestOpsRepositoryAdmissionPostgres(t *testing.T) {
	f := repoFixture(t)
	p := repoPage(t, f, repoFiles+"?limit=1")
	req := strings.Replace(repoRequest, "demo.conf", "PRIVATE_MARK.conf", 1)
	req = strings.Replace(req, "repo-221", p.Items[0].ID, 1)
	req = strings.Replace(req, sampleSHA, p.Items[0].SHA256, 1)
	req = `{"policy":{"retryCount":2},` + req[1:]
	jobSQL(t, f.db, `UPDATE env_environments SET environment_class='production'`)
	f.expect(t, repoPost, "key", req, 422, "")
	f.counts(t, 0)
	req = `{"confirmEnvironment":"Demo",` + req[1:]
	w := f.expect(t, repoPost, "key", req, 202, "")
	step := f.inspect(t, w)
	var in struct {
		Content, Path, User, Group string
		Hosts                      []string
		Mode                       int
	}
	if json.Unmarshal(step.Input, &in) != nil || step.StepKey != execution.StepRepositoryFile || step.ExecutorType != "sendFile" ||
		step.Policy.RetryCount != 2 || in.Content != "PRIVATE_MARK" || in.Path != "/opt/hiops/files/PRIVATE_MARK.conf" ||
		in.User != "runner" || in.Group != "ops" || in.Mode != 420 || len(in.Hosts) != 1 || in.Hosts[0] != "node-demo" {
		t.Fatal("private input mismatch")
	}
	jobSQL(t, f.env, "DELETE FROM software_transfer_files")
	again := f.expect(t, repoPost, "key", req, 202, "")
	if w.Body.String() != again.Body.String() || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatal("idempotency")
	}
	f.expect(t, repoPost, "key", repoRequest, 409, "")
	f.expect(t, repoPost, "new", req, 409, "")
	jobSQL(t, f.db, "DELETE FROM iam_memberships")
	f.expect(t, repoPost, "key", req, 404, "")
	f.counts(t, 1)
	t.Log("evidence production confirmation, original bytes owner group mode and retry policy private, 202 detail list events audit cache clean, after deletion only prior replay, revocation denies replay")
}

func TestOpsRepositoryInvalidationPostgres(t *testing.T) {
	f := repoFixture(t)
	for _, prefix := range []string{`"content":"PRIVATE_MARK"`, `"content":null`, `"Content":""`, `"filePath":"/PRIVATE_MARK"`, `"repositoryFileId":"x"`, `"appId":"foreign"`} {
		f.expect(t, repoPost, "bad", "{"+prefix+","+repoRequest[1:], 400, "")
	}
	for old, bad := range map[string][2]string{"node-demo": {"", "hosts"}, "repo-221": {"../x", "repositoryFileId"}, sampleSHA: {strings.ToUpper(sampleSHA), "repositoryFileSha256"},
		"/opt/hiops/files/demo.conf": {"/tmp/../PRIVATE_MARK", "path"}, "runner": {"away", "executeUser"}, `"group":"ops"`: {`"group":"a/b"`, "group"}, "420": {"512", "mode"}} {
		f.expect(t, repoPost, "bad", strings.Replace(repoRequest, old, bad[0], 1), 422, bad[1])
	}
	f.app = "foreign"
	f.expect(t, repoPost, "bad", repoRequest, 409, "")
	f.app = "app-demo"
	for _, change := range []string{"project_id='other'", "app_id='elsewhere'", "artifact_type='kitting'", "storage_kind='inline'", "storage_location='/delivery/f'",
		"size_bytes=99", "digest='stale'", "filename='../bad'"} {
		jobSQL(t, f.env, "UPDATE software_artifacts SET "+change+" WHERE id='repo-221'")
		f.expect(t, repoPost, "bad", repoRequest, 409, "")
		if len(repoPage(t, f, repoSearch).Items) != 0 {
			t.Fatal(change)
		}
		jobSQL(t, f.env, `UPDATE software_artifacts SET project_id='app-demo',app_id='app-demo',artifact_type='repository',storage_kind='local',
            storage_location='PRIVATE_MARK/221',size_bytes=0,digest='',filename='End %_demo.conf' WHERE id='repo-221'`)
	}
	for _, body := range [][]byte{{0}, {0xff}, []byte("changed")} {
		sum := sha256.Sum256(body)
		jobSQL(t, f.env, `UPDATE software_transfer_files SET contents=$1,sha256=$2 WHERE pathname='/PRIVATE_MARK/221'`, body, sum[:])
		f.expect(t, repoPost, "bad", repoRequest, 409, "")
		p := repoPage(t, f, repoSearch)
		newReq := strings.Replace(repoRequest, sampleSHA, hex.EncodeToString(sum[:]), 1)
		if len(body) == 1 {
			if len(p.Items) != 0 {
				t.Fatal("binary file offered")
			}
			f.expect(t, repoPost, "bad", newReq, 409, "")
		} else if len(p.Items) != 1 || p.Items[0].SHA256 == sampleSHA {
			t.Fatal("replacement")
		}
	}
	jobSQL(t, f.env, `DELETE FROM software_artifacts WHERE id='repo-221'`)
	f.expect(t, repoPost, "bad", repoRequest, 409, "")
	f.counts(t, 0)
	t.Log("evidence mixed source and bad fields refused, changed digest, foreign project and app, binary, NUL and deleted files unavailable without admission")
}

func TestOpsRepositoryWhileWaitingPostgres(t *testing.T) {
	f := repoFixture(t)
	var schema string
	if err := f.env.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	for _, change := range []bool{false, true} {
		tx, err := f.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		table := schema + ".software_transfer_files"
		if _, err = tx.Exec("SELECT 1 FROM " + table + " WHERE pathname='/PRIVATE_MARK/221' FOR UPDATE"); err != nil {
			t.Fatal(err)
		}
		ch := make(chan int, 1)
		go func() { ch <- f.do(repoPost, "wait", repoRequest).Code }()
		until := time.Now().Add(5 * time.Second)
		for {
			var waiting bool
			if err = tx.QueryRow(`SELECT EXISTS(SELECT FROM pg_locks WHERE pid<>pg_backend_pid() AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			if time.Now().After(until) {
				t.Fatal("transfer lock not observed")
			}
			time.Sleep(10 * time.Millisecond)
		}
		statement := "UPDATE iam_memberships SET level='read'"
		want := 403
		if change {
			statement = "UPDATE " + table + " SET contents='changed',sha256=sha256('changed'::bytea) WHERE pathname='/PRIVATE_MARK/221'"
			want = 409
		}
		if _, err = tx.Exec(statement); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if got := <-ch; got != want {
			t.Fatal(got)
		}
		jobSQL(t, f.db, "UPDATE iam_memberships SET level='operate'")
		f.counts(t, 0)
	}
	t.Log("evidence grant loss and valid replacement under lock rejected at admission, zero writes")
}

func TestOpsRepositorySizePostgres(t *testing.T) {
	f := repoFixture(t)
	setSize := func(n int) string {
		t.Helper()
		var digest string
		err := f.env.QueryRow(`WITH data AS (SELECT convert_to(repeat('a',$1),'UTF8') AS x)
            UPDATE software_transfer_files SET contents=x,sha256=sha256(x) FROM data
            WHERE pathname='/PRIVATE_MARK/221' RETURNING encode(sha256,'hex')`, n).Scan(&digest)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	over := setSize(contract.MaxArchive + 1)
	if len(repoPage(t, f, repoSearch).Items) != 0 {
		t.Fatal("oversize")
	}
	f.expect(t, repoPost, "key", strings.Replace(repoRequest, sampleSHA, over, 1), 409, "")
	digest := setSize(contract.MaxArchive)
	p := repoPage(t, f, repoSearch)
	if len(p.Items) != 1 || p.Items[0].SizeBytes != contract.MaxArchive || p.Items[0].SHA256 != digest {
		t.Fatal("exact size")
	}
	f.counts(t, 0)
	t.Log("evidence 32 MiB verified candidate, one excess byte excluded and rejected")
}

func TestOpsRepositoryPublicReceipt(t *testing.T) {
	fp := ops.RepositoryFileFingerprint + strings.Repeat("a", 64)
	project := func(r agentproto.OperationResult) agentproto.OperationResult {
		return ops.PublicStackConfigResult(fp, r)
	}
	original := agentproto.OperationResult{Success: true, SHA256: sampleSHA, Message: "/PRIVATE_MARK", FileMode: "PRIVATE_MARK", FileUser: "PRIVATE_MARK", OwnerPrimaryGroup: true}
	success := project(original)
	conflicting := original
	conflicting.Canceled = true
	if success.Equal(project(conflicting)) {
		t.Fatal("conflicting flags")
	}
	changed := original
	changed.Message = "different private text"
	if !success.Equal(project(changed)) || !success.Success || success.SHA256 != sampleSHA {
		t.Fatal("success replay")
	}
	changed.SHA256 = strings.Repeat("b", 64)
	if success.Equal(project(changed)) {
		t.Fatal("accepted changed digest")
	}
	changed.Success = false
	fail := project(changed)
	changed.Canceled = true
	cancel := project(changed)
	if success.Equal(fail) || success.Equal(cancel) || fail.Equal(cancel) || fail.SHA256 != "" || cancel.SHA256 != "" || !cancel.Canceled {
		t.Fatal("status conflict")
	}
	raw, _ := json.Marshal([]agentproto.OperationResult{success, fail, cancel})
	if strings.Contains(string(raw), "PRIVATE_MARK") || strings.Contains(string(raw), "ownerPrimaryGroup") {
		t.Fatal("receipt leak")
	}
	if !original.Equal(ops.PublicStackConfigResult("unrelated", original)) {
		t.Fatal("other transport changed")
	}
	// 备份说明可以给人看，但只认节点程序的固定格式，不能借它带出目标路径。
	noted := original
	for _, existed := range []bool{true, false} {
		note := agentproto.BackupNote("0123abcd", existed)
		noted.Message = "/PRIVATE_MARK；" + note
		if got := project(noted).Message; got != "仓库文件已分发；"+note {
			t.Fatalf("backup note: %q", got)
		}
	}
	noted.Message = "/PRIVATE_MARK；原文件已在同目录备份，文件名后缀为 .backup-../PRIVATE_MARK"
	if got := project(noted).Message; got != "仓库文件已分发" {
		t.Fatalf("backup note leaked: %q", got)
	}
	t.Log("evidence same-result projection matches, state and successful digest conflict, failure cancellation omit sha and untrusted fields")
}

func TestOpsRepositoryContract(t *testing.T) {
	const base = "/environments/{project}/ops/file-dispatch/"
	doc, specs := app.CollectOpenAPIWithSpecs()
	if p := openapi.ValidateDomainWriteContracts(specs, doc, func(s httpx.RouteSpec) bool { return s.Pattern == base+"from-repository" }); len(p) != 0 {
		t.Fatal(p)
	}
	for path, method := range map[string]string{"repository-files": "get", "from-repository": "post"} {
		op := doc.Paths[base+path][method].(map[string]any)
		if op["x-hiops-permissions"].([]string)[0] != perm.PermOpsDispatchExecute {
			t.Fatal("permission")
		}
	}
	props := doc.Components.Schemas["OpsRepositoryDispatchRequest"].(map[string]any)["properties"].(map[string]any)
	if props["content"] != nil || props["path"].(map[string]any)["writeOnly"] != true {
		t.Fatal("public fields")
	}
	for _, v := range []struct {
		key, typ string
		hide     bool
	}{{"file-dispatch", "sendFile", false}, {"file-from-repository", "sendFile", true}, {"file-from-repository", "script", false}} {
		step := execution.Step{StepKey: v.key, ExecutorType: v.typ, Input: json.RawMessage(`{"path":"/PRIVATE_MARK"}`)}
		data, err := json.Marshal(step)
		if err != nil || strings.Contains(string(data), "PRIVATE_MARK") == v.hide || len(step.Input) == 0 {
			t.Fatal("projection")
		}
	}
}
