package app

import (
	"database/sql"
	"encoding/json"
	"errors"

	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/ops"
)

func TestFoundationSaltRecoveryAndDestinationOrderPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	ctx, s := t.Context(), f.server
	app := s.LegacyAppID()
	const source, destination = "salt://file/orders/site.conf", "/opt/hiops/files/orders/site.conf"
	const asset, host, address = "queue-site-asset", "queue-site-host", "192.0.2.242"
	digest := strings.Repeat("b", 64)
	f.exec(`INSERT INTO node_salt_masters(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE
 VALUES(782,'https://127.0.0.1:1','192.0.2.241','fixture',decode('0011','hex'),'{}','fixture','fixture')`)
	f.exec(`INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object(
 'id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text,'pip','782'))`, asset, app, host, address)
	f.exec(`INSERT INTO node_salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 VALUES($1,$2,$3,$4,782,'orders-minion',$5)`, app, asset, host, address, f.actor)
	f.exec(`INSERT INTO node_salt_file_rules(app_id,asset_id,source,destination,sha256,grant_id,master_revision,actor)
 SELECT app_id,asset_id,$3,$4,$5,grant_id,1,$6 FROM node_salt_minion_bindings WHERE app_id=$1 AND asset_id=$2`, app, asset, source, destination, digest, f.actor)
	parent := func(job string) {
		t.Helper()
		f.exec(`INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date)
 VALUES($1,$1,$2,'file','running','{}',300,0,'0',$3,$3,clock_timestamp(),clock_timestamp())`, job, app, f.actor)
		f.exec(`INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline,digest)
 VALUES($1,'sendfile','{"mode":416}',$2,'fixture',clock_timestamp()+interval '5 minutes',$3)`, job, f.actor, digest)
		f.exec(`INSERT INTO ops_tasks(id,job_oid,task_type,status) VALUES($1||'-task',$1,'file','new')`, job)
		f.exec(`INSERT INTO ops_basic_targets(id,job,task,transport,node_name,address,environment,ordinal,status)
 VALUES($1||'-target',$1,$1||'-task','salt',$2,$3,'main',1,'queued')`, job, host, address)
		f.exec(`INSERT INTO node_basic_salt_targets(target,app_id,asset_id,grant_id,master_id,master_revision,minion_id,rule_version,source,destination,sha256)
 SELECT $1||'-target',r.app_id,r.asset_id,r.grant_id,b.master_id,r.master_revision,b.minion_id,r.rule_version,r.source,r.destination,r.sha256
 FROM node_salt_file_rules r JOIN node_salt_minion_bindings b ON r.grant_id=b.grant_id WHERE r.app_id=$2 AND r.asset_id=$3`, job, app, asset)
	}
	parent("ordinary-one")
	first, err := s.claimFoundationSalt(ctx)
	if err != nil || first.Job() != "ordinary-one" || first.Phase() != "delivery" || first.Child() != "" {
		t.Fatalf("first claim: %v %s", err, first.Phase())
	}
	parent("ordinary-two")
	if _, err := s.claimFoundationSalt(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("concurrent task acquired the same file during delivery: %v", err)
	}
	// A separate system settings request is admitted while the ordinary
	// operation owns the destination. It must not preempt or deadlock its child.
	api := f.envServer().NodeService().NewOriginalAgentAPI()
	other, err := api.SubmitSaltFile(f.browser(), node.SaltScope{External: map[string]int64{first.Grant(): 1}},
		node.SaltActionInput{Client: "local_async", Args: []string{source, destination}, Targets: json.RawMessage(`["queue-site-host"]`)})
	if err != nil {
		t.Fatal(err)
	}
	otherJID := other["return"].([]httpx.PortalInput)[0]["jid"].(string)
	if _, err := s.claimSaltFile(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("normal independent JID bypassed the destination claim: %v", err)
	}
	f.exec("UPDATE node_basic_salt_targets SET claim_until=clock_timestamp()-interval '1 second' WHERE target=$1", first.ID())
	recovered, err := s.claimFoundationSalt(ctx)
	if err != nil || recovered.ID() != first.ID() || recovered.Claim() == first.Claim() {
		t.Fatal("expired claim not recovered", err)
	}
	if err := s.foundationSaltDelivery(ctx, first); !errors.Is(err, ops.ErrFoundationSaltClaimLost) {
		t.Fatal("old claim could still enqueue", err)
	}
	if err := s.foundationSaltDelivery(ctx, recovered); err != nil {
		t.Fatal(err)
	}
	if err := s.foundationSaltDelivery(ctx, recovered); !errors.Is(err, ops.ErrFoundationSaltClaimLost) {
		t.Fatal("replayed claim could enqueue a second child", err)
	}
	child, err := s.claimSaltFile(ctx)
	if err != nil || !child.Foundation() || child.Job() == otherJID {
		t.Fatalf("expected the parent's sole Salt child: %s %v", child.Job(), err)
	}
	if _, err := s.currentSaltFileAuthority(ctx, child); err != nil {
		t.Fatal("current parent didn't authorize its child", err)
	}
	envDB := mainEnvDB(t, s)
	var count int
	if err := envDB.QueryRow("SELECT count(*) FROM node_salt_file_jobs").Scan(&count); err != nil || count != 2 {
		t.Fatal("unexpected job count", count, err)
	}
	// Expire the parent after its child has been claimed but before the
	// network call. Reusing the Salt claim must not contact the destination.
	f.exec("UPDATE ops_basic_jobs SET deadline=clock_timestamp()-interval '1 second' WHERE job=$1", first.Job())
	if outcome := s.runSaltFileWork(ctx, child); outcome.State() != "failed" || !strings.Contains(outcome.Reason(), "授权") {
		t.Fatalf("expired parent was allowed to dispatch: %+v", outcome)
	}
	if worked, err := s.ExpireBasicJobs(ctx); err != nil || !worked {
		t.Fatal("parent expiration", err)
	}
	var status, phase string
	if err := envDB.QueryRow(`SELECT t.status,p.phase FROM ops_basic_targets t JOIN node_basic_salt_targets p ON p.target=t.id WHERE t.id=$1`, first.ID()).Scan(&status, &phase); err != nil || status != "fail" || phase != "finished" {
		t.Fatal("expired target retained an active phase", status, phase, err)
	}
}
