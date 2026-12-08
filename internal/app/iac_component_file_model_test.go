package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy"
	"hiops/internal/store"
)

func TestModelFileAtomicTransportAndCancelPostgres(t *testing.T) {
	ctx := t.Context()
	data := []byte("registered immutable model snapshot")
	rule := deploy.IACFileRule{Environment: "main", App: "main", User: "1000", Source: "local",
		Reference: "/fixture/model.bin", LocalFile: "/fixture/registered-model.bin",
		Destination: "/opt/hiops/files/model.bin", Mode: "0640", SHA256: releaseHash(data)}
	wire, err := json.Marshal([]deploy.IACFileRule{rule})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := deploy.ParseIACFileRegistry(string(wire))
	if err != nil {
		t.Fatal(err)
	}
	var registration string
	for key := range rules {
		registration = key
	}
	binding := tokenDigest(strings.Join([]string{"iac-file-registration-v1", rule.Environment, rule.App, rule.User,
		rule.Source, rule.Reference, rule.LocalFile, rule.Bucket, rule.Destination, rule.Mode, rule.SHA256}, "\x00"))
	s, h := projectionServer(t, Options{IACFileRules: rules})
	admin := loginProjectionUser(t, h, "admin")
	actor := grantProjectionUser(t, h, admin, "main", "model-file-fixture-actor", "operator")
	const membershipPath = testSystemEnvironments + "/main/members/"
	const action = deploy.DeployPrefix + "/deployApp"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	hosts := []string{"file-fixture-a", "file-fixture-b"}
	for i, host := range hosts {
		exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES($1,'main',$1,'staging',$2,$3,clock_timestamp())`, host, []string{"192.0.2.21", "192.0.2.22"}[i], tokenDigest(host))
	}
	start := func() *sql.Tx {
		t.Helper()
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		return tx
	}
	backend := s.iacAgentBackend().ModelFiles
	tx := start()
	bindings, err := backend.Bind(ctx, tx, rule.Environment, rule.App, actor.ID, action, hosts)
	_ = tx.Rollback()
	if err != nil || len(bindings) != len(hosts) {
		t.Fatalf("cannot bind the two enrolled hosts: %v %v", bindings, err)
	}
	order := deploy.ModelFileOrder{IACFileHandoff: deploy.IACFileHandoff{
		IACAgentBatch: deploy.IACAgentBatch{ID: deploy.ModelFileTransportPrefix + uid(), Environment: rule.Environment,
			App: rule.App, Actor: actor.ID, Timeout: 90, Hosts: hosts, Nodes: bindings},
		Target: rule.Destination, User: rule.User, SHA256: rule.SHA256, Mode: 0640},
		Action: action, ModelJob: "fixture-model-job", ModelTask: "fixture-model-task",
		Registration: registration, Binding: binding, Deadline: time.Now().UTC().Add(90 * time.Second)}
	tx = start()
	if err := deploy.StageVerifiedIACFile(ctx, tx, bytes.NewReader([]byte("wrong bytes")), 11, rule.SHA256); err == nil {
		t.Fatal("digest mismatch passed staging")
	}
	_ = tx.Rollback()
	tx = start()
	if err := deploy.StageVerifiedIACFile(ctx, tx, bytes.NewReader(data), int64(len(data)), rule.SHA256); err != nil {
		t.Fatal(err)
	}
	leases, err := backend.Queue(ctx, tx, order)
	if err != nil || len(leases) != len(hosts) || leases[hosts[0]] == leases[hosts[1]] {
		t.Fatalf("atomic queue failed: %v %v", leases, err)
	}
	assertCount := func(query string, count int) {
		t.Helper()
		var actual int
		if err := s.DB.QueryRowContext(ctx, query, order.ID).Scan(&actual); err != nil || actual != count {
			t.Fatalf("visible queue count %d, want %d: %v", actual, count, err)
		}
	}
	assertCount("SELECT count(*) FROM "+store.LegacyTablePrefix+"basic_jobs WHERE job=$1", 0)
	assertCount("SELECT count(*) FROM "+store.LegacyTablePrefix+"basic_targets WHERE job=$1", 0)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx = start()
	repeated, err := backend.Queue(ctx, tx, order)
	if err != nil || !reflect.DeepEqual(repeated, leases) {
		t.Fatalf("same accepted step changed its assigned leases: %v %v", repeated, err)
	}
	var published string
	var stored []byte
	if err := tx.QueryRowContext(ctx, `SELECT o.content,j.payload FROM ops_job_t o JOIN `+store.LegacyTablePrefix+`basic_jobs j ON j.job=o.job_oid WHERE o.job_oid=$1`, order.ID).Scan(&published, &stored); err != nil ||
		!bytes.Equal(stored, data) || strings.Contains(published, order.ModelTask) || strings.Contains(published, rule.Reference) || strings.Contains(published, binding) {
		t.Fatalf("snapshot bytes or private boundary changed: %v", err)
	}
	observed, err := backend.Observe(ctx, tx, order, leases)
	if err != nil || len(observed) != 2 || observed[hosts[0]].State != "queued" || observed[hosts[1]].Receipt != nil {
		t.Fatalf("queued targets did not retain their confirmed binding: %v %v", observed, err)
	}
	falseLease := map[string]string{hosts[0]: leases[hosts[1]], hosts[1]: leases[hosts[0]]}
	if _, err := backend.Observe(ctx, tx, order, falseLease); err == nil {
		t.Fatal("observation accepted a different host's lease")
	}
	_ = tx.Rollback()
	assertCount("SELECT count(*) FROM "+store.LegacyTablePrefix+"basic_targets WHERE job=$1", 2)

	identityRequest(t, h, http.MethodPut, membershipPath+actor.ID, portalInput{"role": "viewer"}, admin, 200, nil)
	tx = start()
	if _, err := backend.Observe(ctx, tx, order, leases); err == nil {
		t.Fatal("observation retained access after permission revocation")
	}
	if err := backend.Cancel(ctx, tx, order); err != nil {
		t.Fatal(err)
	}
	if err := backend.Cancel(ctx, tx, order); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertCount("SELECT count(*) FROM "+store.LegacyTablePrefix+"basic_targets WHERE job=$1 AND status='canceled'", 2)
	assertCount("SELECT count(*) FROM "+store.LegacyTablePrefix+"basic_jobs WHERE job=$1 AND payload IS NOT NULL", 0)
}
