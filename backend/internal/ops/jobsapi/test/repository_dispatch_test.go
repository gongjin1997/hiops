package jobsapi_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops"
	"hiops/internal/software"
	"hiops/internal/testkit"
)

const repoFiles = jobBase + "/ops/file-dispatch/repository-files"
const repoSearch = repoFiles + "?q=End%20%25_demo&limit=20"
const repoRequest = `{"hosts":["node-demo"],"path":"/opt/hiops/files/demo.conf","executeUser":"runner","group":"ops","mode":420,"repositoryFileId":"repo-221","repositoryFileSha256":"3debe225f3a056bc7c87533886dae7e954b290235801ee292bbfca842673b957"}`
const sampleSHA = "3debe225f3a056bc7c87533886dae7e954b290235801ee292bbfca842673b957"

func addRepositoryFiles(t *testing.T, db *sql.DB) {
	t.Helper()
	testkit.SeedArtifact(t, db, testkit.Artifact{ID: "repo-221", Env: "main", Name: "Demo Settings", Version: "v221", Filename: "End %_demo.conf", Content: []byte("demo=ready\n")})
	testkit.SeedArtifact(t, db, testkit.Artifact{ID: "repo-001", Env: "main", Name: "demo", Version: "v1", Filename: "file-1", Content: []byte("PRIVATE_MARK")})
	jobSQL(t, db, `INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,file_id)
    SELECT 'repo-'||lpad(i::text,3,'0'),'main','release','demo','v'||i,'file-'||i,(SELECT file_id FROM software_artifacts WHERE id='repo-001') FROM generate_series(2,220) i`)
}

func repoFixture(t *testing.T) *jobFixture {
	t.Helper()
	f := newJobFixture(t)
	jobSQL(t, f.db, `INSERT INTO ops_execution_accounts(id,environment_id,name,username) VALUES ('c','main','runner','runner')`)
	addRepositoryFiles(t, f.db)
	// A stored release never changes. The tests below change one, to see that
	// admission still compares the digest it was shown.
	jobSQL(t, f.db, "ALTER TABLE software_artifacts DISABLE TRIGGER immutable_release_software_artifacts")
	return f
}

func repoPage(t *testing.T, f *jobFixture, url string) software.SoftwareFileCandidates {
	t.Helper()
	w := f.expect(t, url, "", "", 200, "")
	var page software.SoftwareFileCandidates
	if json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Items == nil {
		t.Fatal("invalid page")
	}
	normalized, _ := json.Marshal(page)
	if strings.TrimSpace(w.Body.String()) != string(normalized) {
		t.Fatal("unexpected metadata")
	}
	return page
}

func TestOpsRepositoryBinaryPostgres(t *testing.T) {
	checkRepositoryBytes(t, []byte{0, 0xff, 0x80})
}

func TestOpsRepositoryPagesPostgres(t *testing.T) {
	f := repoFixture(t)
	jobSQL(t, f.db, `INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,file_id)
    SELECT 'bad id-'||i,'main','release','invalid','v'||i,'../PRIVATE_MARK',(SELECT file_id FROM software_artifacts WHERE id='repo-001') FROM generate_series(1,225) i`)
	jobSQL(t, f.db, "SET default_transaction_read_only=on")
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
		if i == 12 && (len(p.Items) != 1 || p.NextCursor != "" || p.Items[0].SHA256 != sampleSHA || p.Items[0].SizeBytes != 11 ||
			p.Items[0].Software != "Demo Settings" || p.Items[0].Version != "v221") {
			t.Fatal("last page")
		}
		path = repoFiles + "?cursor=" + p.NextCursor
	}
	if n != 221 {
		t.Fatal(n)
	}
	for _, path := range []string{repoSearch, repoFiles + "?q=REPO-221", repoFiles + "?q=demo%20settings", repoFiles + "?q=V221"} {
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
	t.Log("evidence 225 invalid rows ahead, 221 files in 12 pages, last item by file name, software name and id, empty page and 200 limit, read only")
}

func TestOpsRepositoryCursorPostgres(t *testing.T) {
	f := repoFixture(t)
	p := repoPage(t, f, repoFiles+"?limit=1")
	next := repoFiles + "?cursor=" + p.NextCursor
	for raw, field := range map[string]string{"?q=a&q=b": "q", "?q=%00": "q", "?q=%ff": "q", "?limit=0": "limit", "?limit=201": "limit",
		"?cursor=bad": "cursor", "?cursor=" + p.NextCursor + "&q=other": "cursor", "?cursor=" + p.NextCursor + "x": "cursor", "?appId=foreign": "query",
		"?pageSize=20": "query", "?before=" + p.NextCursor: "query", "?page=2": "query"} {
		f.expect(t, repoFiles+raw, "", "", 400, field)
	}
	f.actor = "bob"
	f.expect(t, next, "", "", 400, "cursor")
	f.actor = "alice"
	f.expect(t, strings.Replace(next, "main", "other", 1), "", "", 400, "cursor")
	if len(repoPage(t, f, strings.Replace(repoFiles, "main", "other", 1)).Items) != 0 {
		t.Fatal("files of another environment")
	}
	jobSQL(t, f.db, `UPDATE iam_memberships SET level='read'`)
	f.expect(t, next, "", "", 403, "")
	f.expect(t, filePost, "key", repoRequest, 403, "")
	f.actor = "admin"
	f.expect(t, repoFiles, "", "", 404, "")
	f.expect(t, filePost, "key", repoRequest, 404, "")
	f.actor = ""
	f.expect(t, repoFiles, "", "", 401, "")
	f.counts(t, 0)
	t.Log("evidence cursor bound to actor, environment and query, grants checked each page, admin without membership refused")
}

func TestOpsRepositoryAdmissionPostgres(t *testing.T) {
	f := repoFixture(t)
	p := repoPage(t, f, repoFiles+"?limit=1")
	req := strings.Replace(repoRequest, "demo.conf", "PRIVATE_MARK.conf", 1)
	req = strings.Replace(req, "repo-221", p.Items[0].ID, 1)
	req = strings.Replace(req, sampleSHA, p.Items[0].SHA256, 1)
	req = `{"policy":{"retryCount":2},` + req[1:]
	jobSQL(t, f.db, `UPDATE env_environments SET environment_class='production'`)
	f.expect(t, filePost, "key", req, 422, "")
	f.counts(t, 0)
	req = `{"confirmEnvironment":"main",` + req[1:]
	w := f.expect(t, filePost, "key", req, 202, "")
	step := f.inspect(t, w)
	var in execution.FileInput
	if json.Unmarshal(step.Input, &in) != nil || step.StepKey != execution.StepOpsFile || step.ExecutorType != "sendFile" ||
		step.Policy.RetryCount != 2 || in.UploadID != "" || in.RepositoryFileID != p.Items[0].ID || in.RepositoryFileSHA256 != p.Items[0].SHA256 || in.Path != "/opt/hiops/files/PRIVATE_MARK.conf" ||
		in.User != "runner" || in.Group != "ops" || in.Mode == nil || *in.Mode != 420 || len(in.Hosts) != 1 || in.Hosts[0] != "node-demo" {
		t.Fatal("private input mismatch")
	}
	jobSQL(t, f.db, "DELETE FROM software_artifacts")
	again := f.expect(t, filePost, "key", req, 202, "")
	if w.Body.String() != again.Body.String() || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatal("idempotency")
	}
	f.expect(t, filePost, "key", repoRequest, 409, "")
	f.expect(t, filePost, "new", req, 409, "")
	jobSQL(t, f.db, "DELETE FROM iam_memberships")
	f.expect(t, filePost, "key", req, 404, "")
	f.counts(t, 1)
	t.Log("evidence production confirmation, pinned reference owner group mode and retry policy private, 202 detail list events audit cache clean, after deletion only prior replay, revocation denies replay")
}

func TestOpsRepositoryInvalidationPostgres(t *testing.T) {
	f := repoFixture(t)
	for _, tc := range []struct{ prefix, field string }{
		{`"content":"PRIVATE_MARK"`, "body"}, {`"uploadId":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`, "uploadId"}, {`"uploadId":null`, "uploadId"}, {`"Content":""`, "body"}, {`"filePath":"/PRIVATE_MARK"`, "body"}, {`"repositoryFileId":"x"`, "repositoryFileId"}, {`"appId":"foreign"`, "body"}} {
		f.expect(t, filePost, "bad", "{"+tc.prefix+","+repoRequest[1:], 422, tc.field)
	}
	for old, bad := range map[string][2]string{"node-demo": {"", "hosts"}, "repo-221": {"../x", "repositoryFileId"}, sampleSHA: {strings.ToUpper(sampleSHA), "repositoryFileSha256"},
		"/opt/hiops/files/demo.conf": {"/tmp/../PRIVATE_MARK", "path"}, "runner": {"away", "executeUser"}, `"group":"ops"`: {`"group":"a/b"`, "group"}, "420": {"512", "mode"}} {
		f.expect(t, filePost, "bad", strings.Replace(repoRequest, old, bad[0], 1), 422, bad[1])
	}
	for _, change := range []string{"file_id='missing'", "environment_id='other'", "artifact_type='kitting'"} {
		testkit.RequireForeignKeyViolation(t, f.db, "UPDATE software_artifacts SET "+change+" WHERE id='repo-221'")
	}
	jobSQL(t, f.db, `UPDATE software_artifacts SET filename='../bad' WHERE id='repo-221'`)
	f.expect(t, filePost, "bad", repoRequest, 409, "")
	if len(repoPage(t, f, repoFiles+"?q=repo-221").Items) != 0 {
		t.Fatal("invalid filename")
	}
	jobSQL(t, f.db, `UPDATE software_artifacts SET filename='End %_demo.conf', file_id=(SELECT file_id FROM software_artifacts WHERE id='repo-001') WHERE id='repo-221'`)
	f.expect(t, filePost, "bad", repoRequest, 409, "")
	if p := repoPage(t, f, repoSearch); len(p.Items) != 1 || p.Items[0].SHA256 == sampleSHA {
		t.Fatal("replacement")
	}
	jobSQL(t, f.db, `DELETE FROM software_artifacts WHERE id='repo-221'`)
	f.expect(t, filePost, "bad", repoRequest, 409, "")
	f.counts(t, 0)
	t.Log("evidence mixed source and bad fields refused, changed digest, foreign environment, bad filename and deleted files unavailable without admission")
}

func TestOpsRepositoryWhileWaitingPostgres(t *testing.T) {
	f := repoFixture(t)
	f.db.SetMaxOpenConns(2)
	for _, change := range []bool{false, true} {
		tx, err := f.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err = tx.Exec("SELECT 1 FROM software_artifacts WHERE environment_id='main' AND id='repo-221' FOR UPDATE"); err != nil {
			t.Fatal(err)
		}
		ch := make(chan int, 1)
		go func() { ch <- f.do(filePost, "wait", repoRequest).Code }()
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
				t.Fatal("artifact lock not observed")
			}
			time.Sleep(10 * time.Millisecond)
		}
		statement := "UPDATE iam_memberships SET level='read'"
		want := 403
		if change {
			statement = "UPDATE software_artifacts SET file_id=(SELECT file_id FROM software_artifacts WHERE id='repo-001') WHERE id='repo-221'"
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
	checkRepositoryBytes(t, bytes.Repeat([]byte{0xff}, (32<<20)+1))
}

func checkRepositoryBytes(t *testing.T, body []byte) {
	t.Helper()
	f := repoFixture(t)
	digest := testkit.SeedArtifact(t, f.db, testkit.Artifact{ID: "binary", Env: "main", Filename: "binary.bin", Content: body})
	p := repoPage(t, f, repoFiles+"?q=binary")
	if len(p.Items) != 1 || p.Items[0].SizeBytes != int64(len(body)) || p.Items[0].SHA256 != digest {
		t.Fatal("binary metadata")
	}
	req := strings.NewReplacer("repo-221", "binary", sampleSHA, digest).Replace(repoRequest)
	w := f.expect(t, filePost, "key", req, 202, "")
	step := f.inspect(t, w)
	var in execution.FileInput
	if len(step.Input) > 1024 || json.Unmarshal(step.Input, &in) != nil || in.UploadID != "" || in.RepositoryFileID != "binary" || in.RepositoryFileSHA256 != digest {
		t.Fatal("job should store a reference independent of payload size")
	}
	f.counts(t, 1)
}

func TestOpsRepositoryPublicReceipt(t *testing.T) {
	fp := ops.FileDispatchFingerprint + strings.Repeat("a", 64)
	project := func(r agentproto.OperationResult) agentproto.OperationResult {
		return ops.PublicStackConfigResult(fp, r)
	}
	original := agentproto.OperationResult{Success: true, SHA256: sampleSHA, Message: "/PRIVATE_MARK", FileUser: "PRIVATE_MARK"}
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
	if strings.Contains(string(raw), "PRIVATE_MARK") {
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
		if got := project(noted).Message; got != "文件已分发；"+note {
			t.Fatalf("backup note: %q", got)
		}
	}
	noted.Message = "/PRIVATE_MARK；原文件已在同目录备份，文件名后缀为 .backup-../PRIVATE_MARK"
	if got := project(noted).Message; got != "文件已分发" {
		t.Fatalf("backup note leaked: %q", got)
	}
	t.Log("evidence same-result projection matches, state and successful digest conflict, failure cancellation omit sha and untrusted fields")
}

func TestOpsRepositoryContract(t *testing.T) {
	const base = "/environments/{environment}/ops/file-dispatch"
	doc, specs := app.CollectOpenAPIWithSpecs()
	if p := openapi.ValidateDomainWriteContracts(specs, doc, func(s httpx.RouteSpec) bool { return s.Pattern == base }); len(p) != 0 {
		t.Fatal(p)
	}
	for path, method := range map[string]string{"/repository-files": "get", "": "post", "/uploads": "post", "/uploads/{upload}/parts/{offset}/{sha256}": "put", "/uploads/{upload}": "delete"} {
		op := doc.Paths[base+path][method].(map[string]any)
		if op["x-hiops-permissions"].([]string)[0] != perm.PermOpsDispatchExecute {
			t.Fatal("permission")
		}
	}
	get, _ := json.Marshal(doc.Paths[base+"/repository-files"]["get"])
	if !bytes.Contains(get, []byte("#/components/schemas/SoftwareFileCandidates")) || doc.Components.Schemas["OpsRepositoryFilePage"] != nil {
		t.Fatal("模板和运维分发应使用相同的仓库候选结构")
	}
	props := doc.Components.Schemas["FileDispatchRequest"].(map[string]any)["properties"].(map[string]any)
	for _, k := range []string{"uploadId", "path"} {
		if props[k].(map[string]any)["writeOnly"] != true {
			t.Fatal("public field", k)
		}
	}
	for _, v := range []struct {
		key, typ string
		hide     bool
	}{{"file-dispatch", "sendFile", true}, {"file-dispatch", "script", false}, {"other", "sendFile", true}} {
		step := execution.Step{StepKey: v.key, ExecutorType: v.typ, Input: json.RawMessage(`{"path":"/PRIVATE_MARK"}`)}
		data, err := json.Marshal(step)
		if err != nil || strings.Contains(string(data), "PRIVATE_MARK") == v.hide || len(step.Input) == 0 {
			t.Fatal("projection")
		}
	}
}
