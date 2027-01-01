package ops_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/artifact"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

type fileRecorder struct {
	*httptest.ResponseRecorder
	db              *sql.DB
	busy            int
	afterFirstWrite func()
}

func (r *fileRecorder) Write(b []byte) (int, error) {
	r.busy = max(r.busy, r.db.Stats().InUse)
	n, err := r.ResponseRecorder.Write(b)
	if r.afterFirstWrite != nil && r.busy == 0 {
		r.afterFirstWrite()
		r.afterFirstWrite = nil
	}
	return n, err
}

// With a single connection, the file handler must be able to look up the immutable version
// and release its job lock before a slow client consumes the response.
func TestNodeFileTransferPostgres(t *testing.T) {
	db := testkit.Platform(t)
	db.SetMaxOpenConns(1)
	testkit.AddEnvironment(t, db, "east")
	mux := http.NewServeMux()
	(&app.Server{DB: db}).OpsService().RegisterBasicAgent(mux)
	body := strings.Repeat("a", artifact.BlockBytes+7)
	o := artifact.Owner{Actor: "admin", Purpose: "product-version"}
	file, err := (artifact.Store{DB: db}).Stage(t.Context(), o, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	testkit.InTx(t, db, func(tx *sql.Tx) error {
		_, err := artifact.Publish(t.Context(), tx, o, file.ID)
		return err
	})
	sha := store.SHA256Hex([]byte(body))
	lease := strings.Repeat("l", 64)
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := db.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES('node','east','worker','192.0.2.1',$1)`, store.TokenDigest("fixture"))
	exec(`INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES('v','orders','1.0','manifest')`)
	exec(`INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,rel_path,file_id) VALUES('a','v','art','app.jar',$1)`, file.ID)
	exec(`INSERT INTO ops_jobs(environment_id,id,name,kind,requester,fingerprint,parameters,digest,size_bytes,deadline,file_id,file_scope)
 VALUES ('east','j','file','sendfile','op','fp','{"stageArtifact":{"versionId":"v","artifactId":"art"}}',$1,$2,now()+interval '10 minutes',$3,'')`, sha, len(body), file.ID)
	exec(`INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status,lease_hash)
 SELECT environment_id,'target','j',id,name,address,token_hash,'running',$1 FROM node_agents WHERE id='node'`, store.TokenDigest(lease))
	get := func(want int, cancelDuringWrite bool) {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
		defer stop()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, agentproto.OperationPrefix+"target/file", nil)
		req.Header.Set("X-Node-ID", "node")
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("X-Lease-Token", lease)
		rec := &fileRecorder{ResponseRecorder: httptest.NewRecorder(), db: db}
		expected := body
		if cancelDuringWrite {
			expected = body[:artifact.BlockBytes]
			rec.afterFirstWrite = func() {
				exec(`UPDATE ops_job_targets SET cancel_requested_at=now() WHERE environment_id='east' AND id='target'`)
			}
		}
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("download HTTP %d, want %d (%v)", rec.Code, want, ctx.Err())
		}
		if want == 200 && (rec.Body.String() != expected || rec.busy != 0) {
			t.Fatalf("wrote %d bytes with %d connections still in use", rec.Body.Len(), rec.busy)
		}
	}
	get(200, false)
	exec(`UPDATE delivery_version_artifacts SET artifact_id='different' WHERE id='a'`)
	get(409, false)
	exec(`UPDATE ops_jobs SET parameters='{}' WHERE environment_id='east' AND id='j'`)
	get(409, false)
	o = artifact.Owner{Env: "east", Actor: "admin", Purpose: "file-dispatch"}
	local, err := (artifact.Store{DB: db}).Stage(t.Context(), o, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	testkit.InTx(t, db, func(tx *sql.Tx) error { _, err := artifact.Publish(t.Context(), tx, o, local.ID); return err })
	exec(`UPDATE ops_jobs SET file_id=$1,file_scope='east' WHERE environment_id='east' AND id='j'`, local.ID)
	get(200, false)
	get(200, true)
	get(409, false)
}
