package release_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/testkit"

	"github.com/lib/pq"
)

const (
	releaseURLCanary    = "https://minio-private.internal.invalid:9000/secret-bucket/release/pkg.bin?X-Amz-Signature=SYNTHETIC_S3_SIG_9941&AWSAccessKeyId=SYNTHETIC_AKIA_7731"
	releaseSecretCanary = "SYNTHETIC_S3_SIG_9941"
	releaseAKIACanary   = "SYNTHETIC_AKIA_7731"
	releasePathCanary   = "/var/lib/private-hiops-canary/secret-artifact.bin"
	releaseSQLCanary    = "SYNTHETIC_RELEASE_SQL_CANARY_6612"
)

type releaseArtifactFaultConn struct {
	tokenHash       string
	storageKind     string
	storageLocation string
	artifactBody    []byte
	artifactDigest  string
	artifactSize    int64
	missingDigest   bool
	lookupErr       error
}

type releaseStubRows struct {
	cols   []string
	values [][]driver.Value
	idx    int
}

func (r *releaseStubRows) Columns() []string { return r.cols }
func (r *releaseStubRows) Close() error      { return nil }
func (r *releaseStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.idx])
	r.idx++
	return nil
}

func (c *releaseArtifactFaultConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *releaseArtifactFaultConn) Driver() driver.Driver                        { return nil }
func (c *releaseArtifactFaultConn) Close() error                                 { return nil }
func (c *releaseArtifactFaultConn) Prepare(string) (driver.Stmt, error)          { panic("unused") }
func (c *releaseArtifactFaultConn) Begin() (driver.Tx, error)                    { return c, nil }
func (c *releaseArtifactFaultConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return c, nil
}
func (c *releaseArtifactFaultConn) Commit() error   { return nil }
func (c *releaseArtifactFaultConn) Rollback() error { return nil }
func (c *releaseArtifactFaultConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}

func (c *releaseArtifactFaultConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "SELECT environment_id,token_hash FROM node_agents"):
		return &releaseStubRows{cols: []string{"environment_id", "token_hash"}, values: [][]driver.Value{{"main", c.tokenHash}}}, nil
	case strings.Contains(q, "SELECT token_hash FROM node_agents"):
		return &releaseStubRows{cols: []string{"token_hash"}, values: [][]driver.Value{{c.tokenHash}}}, nil
	case strings.Contains(q, "FROM release_tasks t JOIN release_records r"):
		return &releaseStubRows{
			cols:   []string{"id", "artifact_id", "artifact_sha256", "artifact_size", "max_concurrent_downloads"},
			values: [][]driver.Value{{"rel-1", "art-1", c.artifactDigest, c.artifactSize, int64(0)}},
		}, nil
	case strings.Contains(q, "to_regclass('env_storages')"):
		return &releaseStubRows{cols: []string{"ok"}, values: [][]driver.Value{{false}}}, nil
	case strings.Contains(q, "FROM env_storages"):
		return &releaseStubRows{cols: []string{"namespace"}}, nil
	case strings.Contains(q, "FROM software_artifacts"):
		if c.lookupErr != nil {
			return nil, c.lookupErr
		}
		digest := c.artifactDigest
		if c.missingDigest {
			digest = ""
		}
		return &releaseStubRows{
			cols:   []string{"storage_kind", "storage_location", "size_bytes", "digest", "body"},
			values: [][]driver.Value{{c.storageKind, c.storageLocation, c.artifactSize, digest, c.artifactBody}},
		}, nil
	default:
		return &releaseStubRows{cols: []string{"ok"}}, nil
	}
}

func releaseHasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestReleaseArtifactStreamSafeErrorsOffline(t *testing.T) {
	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prev) })

	const (
		nodeToken = "synthetic-node-token-e03"
		leaseTok  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	payload := []byte("synthetic-release-artifact-payload")
	digest := release.ReleaseHash(payload)
	tokenHash := release.ReleaseHash([]byte(nodeToken))

	newMux := func(conn *releaseArtifactFaultConn, opener func(context.Context, string, string) (io.ReadCloser, error)) http.Handler {
		db := sql.OpenDB(conn)
		t.Cleanup(func() { _ = db.Close() })
		svc := &release.Service{
			DB:                      db,
			RecordAgentInventory:    func(http.ResponseWriter, *http.Request) {},
			OpenObjectStoreArtifact: opener,
		}
		mux := http.NewServeMux()
		svc.RegisterRoutes(mux)
		return audit.RequestContextMiddleware(mux)
	}

	call := func(h http.Handler, lease, auth, reqID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/agent/v1/tasks/task-1/artifact", nil)
		req.Header.Set("X-Node-ID", "node-1")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		if lease != "" {
			req.Header.Set("X-Lease-Token", lease)
		}
		if reqID != "" {
			req.Header.Set(httpx.RequestIDHeader, reqID)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	t.Run("contentMustMatchSnapshot", func(t *testing.T) {
		path := t.TempDir() + "/short.bin"
		if err := os.WriteFile(path, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name, kind, location string
			missingDigest        bool
			body                 []byte
		}{
			{"emptyDigest", "inline", "", true, payload},
			{"changedBody", "inline", "", false, append([]byte("X"), payload[1:]...)},
			{"localSize", "local", path, false, nil},
			{"missingObject", "object_store", "", false, payload},
			{"unknownStorage", "other", "", false, payload},
		} {
			t.Run(tc.name, func(t *testing.T) {
				conn := &releaseArtifactFaultConn{tokenHash: tokenHash, storageKind: tc.kind, storageLocation: tc.location,
					artifactDigest: digest, artifactSize: int64(len(payload)), artifactBody: tc.body, missingDigest: tc.missingDigest}
				w := call(newMux(conn, nil), leaseTok, "Bearer "+nodeToken, "rel-storage")
				if w.Code != http.StatusConflict || w.Header().Get("Content-Disposition") != "" || strings.Contains(w.Body.String(), string(payload)) {
					t.Fatalf("invalid content: %d %s", w.Code, w.Body.String())
				}
			})
		}
	})

	t.Run("objectStoreErrorNeverLeaksURLOrCredentials", func(t *testing.T) {
		logBuf.Reset()
		conn := &releaseArtifactFaultConn{
			tokenHash: tokenHash, storageKind: "object_store", storageLocation: "s3://secret-bucket/release/pkg.bin",
			artifactDigest: digest, artifactSize: int64(len(payload)),
		}
		h := newMux(conn, func(context.Context, string, string) (io.ReadCloser, error) {
			return nil, &url.Error{
				Op:  "Get",
				URL: releaseURLCanary,
				Err: errors.New("tls: dial tcp 10.20.30.40:9000: connect: connection refused"),
			}
		})
		w := call(h, leaseTok, "Bearer "+nodeToken, "rel-stream-001")
		if w.Code != http.StatusConflict {
			t.Fatalf("status=%d want 409: %s", w.Code, w.Body.String())
		}
		if w.Header().Get(httpx.RequestIDHeader) != "rel-stream-001" {
			t.Fatalf("X-Request-Id=%q", w.Header().Get(httpx.RequestIDHeader))
		}
		var env httpx.ErrorEnvelope
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != httpx.ErrCodeConflict || env.Error.Message != "无法从对象存储读取制品流" || !releaseHasHan(env.Error.Message) {
			t.Fatalf("unexpected error envelope: %+v", env)
		}
		if !strings.Contains(logBuf.String(), "id=rel-stream-001") {
			t.Fatalf("expected request ID in log, got %q", logBuf.String())
		}
		combined := w.Body.String() + logBuf.String() + fmt.Sprint(w.Header())
		for _, forbidden := range []string{releaseURLCanary, releaseSecretCanary, releaseAKIACanary, "minio-private", "secret-bucket", "10.20.30.40", "connection refused"} {
			if strings.Contains(combined, forbidden) {
				t.Fatalf("leaked %q in response/log: body=%s log=%s", forbidden, w.Body.String(), logBuf.String())
			}
		}
	})

	t.Run("objectStoreChannelMissingPreservesBusinessMessage", func(t *testing.T) {
		conn := &releaseArtifactFaultConn{
			tokenHash: tokenHash, storageKind: "object_store", storageLocation: "s3://secret-bucket/release/pkg.bin",
			artifactDigest: digest, artifactSize: int64(len(payload)),
		}
		h := newMux(conn, nil)
		w := call(h, leaseTok, "Bearer "+nodeToken, "rel-stream-002")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "未配置对象存储流式下载通道") {
			t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("objectStoreSuccessStreamsExactBytes", func(t *testing.T) {
		conn := &releaseArtifactFaultConn{
			tokenHash: tokenHash, storageKind: "object_store", storageLocation: "s3://bucket/pkg.bin",
			artifactDigest: digest, artifactSize: int64(len(payload)),
		}
		h := newMux(conn, func(context.Context, string, string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(payload)), nil
		})
		w := call(h, leaseTok, "Bearer "+nodeToken, "rel-stream-003")
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), payload) {
			t.Fatalf("expected 200 with exact payload, got %d %q", w.Code, w.Body.String())
		}
	})

	t.Run("localFileOpenErrorNeverLeaksFilesystemPath", func(t *testing.T) {
		logBuf.Reset()
		conn := &releaseArtifactFaultConn{
			tokenHash: tokenHash, storageKind: "local", storageLocation: releasePathCanary,
			artifactDigest: digest, artifactSize: int64(len(payload)),
		}
		h := newMux(conn, nil)
		w := call(h, leaseTok, "Bearer "+nodeToken, "rel-stream-004")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "无法读取本地制品文件") {
			t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logBuf.String(), "id=rel-stream-004") {
			t.Fatalf("expected request ID in log, got %q", logBuf.String())
		}
		if strings.Contains(w.Body.String()+logBuf.String(), releasePathCanary) {
			t.Fatalf("leaked local path canary: body=%s log=%s", w.Body.String(), logBuf.String())
		}
	})

	t.Run("artifactDBLookupFaultSanitized", func(t *testing.T) {
		logBuf.Reset()
		conn := &releaseArtifactFaultConn{
			tokenHash: tokenHash, storageKind: "inline", artifactDigest: digest, artifactSize: int64(len(payload)),
			lookupErr: &pq.Error{Code: "XX000", Message: releaseSQLCanary},
		}
		h := newMux(conn, nil)
		w := call(h, leaseTok, "Bearer "+nodeToken, "rel-stream-005")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "制品内容与发布快照不一致") {
			t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logBuf.String(), "id=rel-stream-005") {
			t.Fatalf("expected request ID in log, got %q", logBuf.String())
		}
		if strings.Contains(w.Body.String()+logBuf.String(), releaseSQLCanary) || strings.Contains(w.Body.String(), "pq:") {
			t.Fatalf("leaked SQL canary: body=%s log=%s", w.Body.String(), logBuf.String())
		}
	})

	t.Run("invalidLeaseAndAuthPreserved", func(t *testing.T) {
		conn := &releaseArtifactFaultConn{tokenHash: tokenHash}
		h := newMux(conn, nil)
		wBadLease := call(h, "short-lease", "Bearer "+nodeToken, "rel-stream-006")
		if wBadLease.Code != http.StatusConflict || !strings.Contains(wBadLease.Body.String(), "租约无效") {
			t.Fatalf("expected 409 invalid lease, got %d %s", wBadLease.Code, wBadLease.Body.String())
		}
		wBadAuth := call(h, leaseTok, "Bearer wrong-token", "rel-stream-007")
		if wBadAuth.Code != http.StatusUnauthorized || !strings.Contains(wBadAuth.Body.String(), "节点身份无效") {
			t.Fatalf("expected 401 unauthorized, got %d %s", wBadAuth.Code, wBadAuth.Body.String())
		}
	})
}

func TestReleaseArtifactStreamPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prev) })

	const (
		nodeToken = "pg-node-token-e03"
		leaseTok  = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	)
	payload := []byte("pg-verified-release-artifact-bytes")
	digest := release.ReleaseHash(payload)
	tokenHash := release.ReleaseHash([]byte(nodeToken))
	leaseHash := release.ReleaseHash([]byte(leaseTok))

	ddl := `
CREATE TABLE env_storages(environment_id text, namespace text);
CREATE TABLE node_agents(id text PRIMARY KEY, environment_id text, environment text, token_hash text, disabled_at timestamptz);
CREATE TABLE release_records(id text PRIMARY KEY, environment_id text, environment text, artifact_id text, artifact_sha256 text, artifact_size bigint, max_concurrent_downloads int, cancel_requested bool);
CREATE TABLE release_tasks(id text PRIMARY KEY, release_id text, node_id text, status text, lease_hash text, lease_until timestamptz);
CREATE TABLE software_artifacts(id text PRIMARY KEY, environment_id text, artifact_type text, storage_kind text, storage_location text, size_bytes bigint, digest text, body bytea);
`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO node_agents VALUES ('node-pg','main','prod',$1,NULL)`, tokenHash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO release_records VALUES ('rel-pg','main','prod','art-obj',$1,$2,0,false)`, digest, len(payload)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO release_tasks VALUES ('task-pg','rel-pg','node-pg','running',$1,clock_timestamp()+interval '5 minutes')`, leaseHash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO software_artifacts VALUES ('art-obj','main','release','object_store','s3://private-bucket/app/bin',$1,$2,NULL)`, len(payload), digest); err != nil {
		t.Fatal(err)
	}

	var openerErr error
	svc := &release.Service{
		DB:                   db,
		RecordAgentInventory: func(http.ResponseWriter, *http.Request) {},
		OpenObjectStoreArtifact: func(context.Context, string, string) (io.ReadCloser, error) {
			if openerErr != nil {
				return nil, openerErr
			}
			return io.NopCloser(bytes.NewReader(payload)), nil
		},
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	h := audit.RequestContextMiddleware(mux)

	do := func(reqID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/agent/v1/tasks/task-pg/artifact", nil)
		req.Header.Set("X-Node-ID", "node-pg")
		req.Header.Set("Authorization", "Bearer "+nodeToken)
		req.Header.Set("X-Lease-Token", leaseTok)
		req.Header.Set(httpx.RequestIDHeader, reqID)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// Normal object_store stream succeeds.
	okResp := do("pg-rel-ok")
	if okResp.Code != http.StatusOK || !bytes.Equal(okResp.Body.Bytes(), payload) {
		t.Fatalf("expected 200 payload, got %d %q", okResp.Code, okResp.Body.String())
	}

	// Faulty object_store stream returns 409 safe Chinese with ZERO URL/secret leak!
	logBuf.Reset()
	openerErr = fmt.Errorf("object store failed GET %s: access denied", releaseURLCanary)
	failResp := do("pg-rel-fail")
	if failResp.Code != http.StatusConflict || !strings.Contains(failResp.Body.String(), "无法从对象存储读取制品流") {
		t.Fatalf("expected safe 409, got %d %s", failResp.Code, failResp.Body.String())
	}
	if failResp.Header().Get(httpx.RequestIDHeader) != "pg-rel-fail" || !strings.Contains(logBuf.String(), "id=pg-rel-fail") {
		t.Fatalf("missing request ID correlation: header=%q log=%q", failResp.Header().Get(httpx.RequestIDHeader), logBuf.String())
	}
	if strings.Contains(failResp.Body.String()+logBuf.String(), releaseSecretCanary) || strings.Contains(failResp.Body.String()+logBuf.String(), "minio-private") {
		t.Fatalf("object store error leaked: body=%s log=%s", failResp.Body.String(), logBuf.String())
	}
}
