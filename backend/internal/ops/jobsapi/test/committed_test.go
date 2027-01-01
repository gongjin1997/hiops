package jobsapi_test

import (
	"hiops/internal/testkit"
	"net/http/httptest"
	"strings"
	"testing"
)

const filePost = jobBase + "/ops/file-dispatch"

func uploadRequest(t *testing.T, f *jobFixture) string {
	id := testkit.StageDispatch(t, f.db, "main", "alice", "PRIVATE_BODY")
	return `{"hosts":["node"],"path":"/tmp/PRIVATE_MARK","uploadId":"` + id + `","executeUser":"local"}`
}

func TestOpsCommittedResponsePostgres(t *testing.T) {
	f := newJobFixture(t)
	request := uploadRequest(t, f)
	first := f.expect(t, filePost, "send", request, 202, "")
	step := f.inspect(t, first)
	if step.StepKey != "file-dispatch" || step.ExecutorType != "sendFile" || !strings.Contains(string(step.Input), "PRIVATE_MARK") || strings.Contains(string(step.Input), "PRIVATE_BODY") || !strings.Contains(string(step.Input), "uploadId") {
		t.Fatal("wrong file input")
	}
	// A lost response must replay the original receipt without dispatching again.
	retry := f.expect(t, filePost, "send", request, 202, "")
	if retry.Header().Get("Idempotency-Replayed") != "true" || retry.Body.String() != first.Body.String() {
		t.Fatal("missing replay")
	}
	f.expect(t, filePost, "send", strings.Replace(request, "node", "other", 1), 409, "")
	var match bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM audit_env_events WHERE environment_id='main' AND actor_id='alice'
 AND action='ops.file_dispatch.create' AND resource_type='ops_job' AND resource_id=$1 AND outcome='success'
 AND detail='{"targets":1}'::jsonb)`, step.RunID).Scan(&match); err != nil || !match {
		t.Fatal("missing audit", err)
	}
	f.counts(t, 1)
}

func TestDispatchSourcesPostgres(t *testing.T) {
	f := newJobFixture(t)
	request := uploadRequest(t, f)
	f.expect(t, filePost, "", request, 400, "")
	f.expect(t, filePost, "bad", strings.Replace(request, "local", "unknown", 1), 422, "executeUser")
	field := `"uploadId":"` + strings.Split(request, `"uploadId":"`)[1][:32] + `"`
	for source, want := range map[string]string{`"content":"PRIVATE_MARK"`: "body", `"repositoryFileId":"x"`: "repositoryFileSha256", `"uploadId":"../x"`: "uploadId", `"uploadId":null`: "uploadId", `"uploadId":""`: "uploadId"} {
		f.expect(t, filePost, "bad", strings.Replace(request, field, source, 1), 422, want)
	}
	for _, id := range []string{testkit.StageDispatch(t, f.db, "main", "bob", "PRIVATE_BODY"), testkit.StageDispatch(t, f.db, "other", "alice", "PRIVATE_BODY"), strings.Repeat("9", 32)} {
		f.expect(t, filePost, "foreign", strings.Replace(request, field, `"uploadId":"`+id+`"`, 1), 409, "")
	}
	f.counts(t, 0)
}

func TestOpsJobAdmissionAtomicPostgres(t *testing.T) {
	for _, mode := range []string{"audit write", "commit", "omitted row"} {
		t.Run(mode, func(t *testing.T) {
			f := newJobFixture(t)
			ddl := `CREATE FUNCTION refuse_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic audit fault'; END $$;`
			if mode == "omitted row" {
				ddl = strings.Replace(ddl, "RAISE EXCEPTION 'synthetic audit fault'", "RETURN NULL", 1)
			}
			if mode == "commit" {
				ddl += `CREATE CONSTRAINT TRIGGER failed_audit AFTER INSERT ON audit_env_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse_admission()`
			} else {
				ddl += `CREATE TRIGGER failed_audit BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION refuse_admission()`
			}
			jobSQL(t, f.db, ddl)
			request := uploadRequest(t, f)
			f.expect(t, filePost, "atomic", request, 500, "")
			var pending int
			if err := f.db.QueryRow(`SELECT count(*) FROM artifact_files WHERE published_at IS NULL AND sealed_at IS NOT NULL AND purpose='file-dispatch'`).Scan(&pending); err != nil || pending != 1 {
				t.Fatal("upload was not rolled back", err)
			}
			f.counts(t, 0)
			var n int
			if err := f.db.QueryRow(`SELECT count(*) FROM exec_target_locks`).Scan(&n); err != nil || n != 0 {
				t.Fatal("held locks after rollback", err)
			}
		})
	}
}

func TestOpsAccountAuditAtomicPostgres(t *testing.T) {
	for _, mode := range []string{"audit failure", "skip write", "skip audit", "commit failure"} {
		t.Run(mode, func(t *testing.T) {
			f := newJobFixture(t)
			ctx := t.Context()
			ddl := `
   INSERT INTO ops_execution_accounts(id,environment_id,name,username) VALUES('held','main','prior','operator');
   CREATE FUNCTION skip_test_record() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
   CREATE FUNCTION deny_test_record() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic audit write'; END $$;`
			switch mode {
			case "audit failure":
				ddl += `CREATE TRIGGER deny_insert BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION deny_test_record()`
			case "commit failure":
				ddl += `CREATE CONSTRAINT TRIGGER deny_insert AFTER INSERT ON audit_env_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION deny_test_record()`
			case "skip write":
				ddl += `CREATE TRIGGER skip_change BEFORE INSERT OR UPDATE ON ops_execution_accounts FOR EACH ROW EXECUTE FUNCTION skip_test_record()`
			case "skip audit":
				ddl += `CREATE TRIGGER skip_insert BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION skip_test_record()`
			}
			jobSQL(t, f.db, ddl)
			for _, method := range []string{"POST", "DELETE"} {
				url := jobBase + "/ops/accounts"
				body := `{"name":"new","username":"operator"}`
				want := 500
				if method == "DELETE" {
					url += "/held"
					body = ""
					if mode == "skip write" {
						want = 404
					}
				}
				req := httptest.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				f.mux.ServeHTTP(w, req)
				var total, live, audits int
				if err := f.db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE id='held' AND deleted_at IS NULL AND username='operator' AND name='prior'),
     (SELECT count(*) FROM audit_env_events) FROM ops_execution_accounts WHERE username='operator'`).Scan(&total, &live, &audits); err != nil {
					t.Fatal(err)
				}
				if w.Code != want || total != 1 || live != 1 || audits != 0 || strings.Contains(w.Body.String(), "synthetic audit write") {
					t.Errorf("%s HTTP %d rows=%d unchanged=%d audits=%d", method, w.Code, total, live, audits)
				}
			}
		})
	}
}
