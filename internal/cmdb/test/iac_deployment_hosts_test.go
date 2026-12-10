package cmdb_test

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"sync"
	"testing"
)

func deploymentHostTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is required")
	}
	main, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { main.Close() })
	schema := "iac_hosts_" + newID(true)
	if _, err := main.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { main.Exec("DROP SCHEMA " + schema + " CASCADE") })
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	kv := parsed.Query()
	kv.Set("search_path", schema)
	parsed.RawQuery = kv.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(Schema); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestIACDeploymentHostLeases(t *testing.T) {
	db := deploymentHostTestDB(t)
	ctx := t.Context()
	const env, app, actor = "env", "app", "operator"
	transact := func(f func(*sql.Tx) error) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit()
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	reserve := func(job string, hosts ...DeploymentHost) error {
		return transact(func(tx *sql.Tx) error { return ReserveDeploymentHosts(ctx, tx, env, app, job, actor, hosts) })
	}
	release := func(job string) error {
		return transact(func(tx *sql.Tx) error { return ReleaseDeploymentHosts(ctx, tx, env, app, job, actor) })
	}
	count := func(name string, wanted int) {
		t.Helper()
		var n int
		must(db.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'appid'=$2 AND payload->>'host_name'=$3",
			hostKind, app, name).Scan(&n))
		if n != wanted {
			t.Fatalf("%s host count=%d want=%d", name, n, wanted)
		}
	}
	binding := func(job string, host DeploymentHost, wanted bool) {
		t.Helper()
		must(transact(func(tx *sql.Tx) error {
			got, ok, err := DeploymentHostBinding(ctx, tx, env, app, job, actor, host.Name)
			if ok != wanted || ok && got != host {
				t.Fatalf("binding=%+v available=%v want=%v", got, ok, wanted)
			}
			return err
		}))
	}

	host := DeploymentHost{Name: "leased", Address: "192.0.2.11", NodeBinding: "node-11", Cleanup: true}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, job := range []string{"job-one", "job-two"} {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- reserve(job, host) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(err)
	}
	count(host.Name, 1)
	must(reserve("job-one", host))
	binding("job-one", host, true)
	must(transact(func(tx *sql.Tx) error {
		visible, err := readHosts(ctx, tx, app, doc{}, &pageInfo{PageNumber: 1, PageSize: 10})
		if err == nil && (len(visible) != 1 || visible[0].Str("host_name") != host.Name) {
			t.Fatalf("portal-visible asset differs: %+v", visible)
		}
		return err
	}))
	must(transact(func(tx *sql.Tx) error { return ReleaseDeploymentHosts(ctx, tx, "other-env", app, "job-one", actor) }))
	must(transact(func(tx *sql.Tx) error { return ReleaseDeploymentHosts(ctx, tx, env, app, "job-one", "other-actor") }))
	binding("job-one", host, true)
	must(release("job-one"))
	binding("job-one", host, false)
	count(host.Name, 1)
	must(release("job-one"))
	must(release("job-two"))
	count(host.Name, 0)

	keep := DeploymentHost{Name: "keep", Address: "192.0.2.12", NodeBinding: "node-12", Cleanup: true}
	must(reserve("drop-keep", keep))
	keep.Cleanup = false
	must(reserve("keep-first", keep))
	must(release("keep-first"))
	must(release("drop-keep"))
	count(keep.Name, 1)
	preexisting := DeploymentHost{Name: "existing", Address: "192.0.2.13", NodeBinding: "node-13", Cleanup: true}
	must(transact(func(tx *sql.Tx) error {
		_, err := saveManagedHost(ctx, tx, app, "manual", doc{"host_name": preexisting.Name, "host_innerip": preexisting.Address, "group_id": "manual"})
		return err
	}))
	must(reserve("borrow", preexisting))
	must(release("borrow"))
	must(release("historical-job"))
	count(preexisting.Name, 1)

	conflicting := DeploymentHost{Name: "same-address", Address: preexisting.Address, NodeBinding: "other-node", Cleanup: true}
	fresh := DeploymentHost{Name: "a-before-conflict", Address: "192.0.2.14", NodeBinding: "node-14", Cleanup: true}
	must(transact(func(tx *sql.Tx) error {
		if err := ReserveDeploymentHosts(ctx, tx, env, app, "rollback", actor, []DeploymentHost{fresh, conflicting}); err == nil {
			t.Fatal("different name for existing address accepted")
		}
		return nil
	}))
	count(fresh.Name, 0)
	must(reserve("protected", fresh))
	if err := reserve("duplicate-name", DeploymentHost{Name: fresh.Name, Address: "192.0.2.82", NodeBinding: "other", Cleanup: true}); err == nil {
		t.Fatal("different address for same host accepted")
	}
	if err := reserve("duplicate-node", DeploymentHost{Name: fresh.Name, Address: fresh.Address, NodeBinding: "other", Cleanup: true}); err == nil {
		t.Fatal("different node for active host accepted")
	}
	_, err := db.Exec("UPDATE legacy_cmdb_documents SET payload=payload||jsonb_build_object('host_innerip','192.0.2.15') WHERE kind=$1 AND payload->>'host_name'=$2", hostKind, fresh.Name)
	must(err)
	binding("protected", fresh, false)
	must(release("protected"))
	count(fresh.Name, 1)

	manual := DeploymentHost{Name: "manual", Address: "192.0.2.16", NodeBinding: "node-16", Cleanup: true}
	must(reserve("manual-job", manual))
	_, err = db.Exec("UPDATE legacy_cmdb_documents SET payload=payload||jsonb_build_object('description','manual edit') WHERE kind=$1 AND payload->>'host_name'=$2", hostKind, manual.Name)
	must(err)
	must(release("manual-job"))
	count(manual.Name, 1)

	attached := DeploymentHost{Name: "attached", Address: "192.0.2.17", NodeBinding: "node-17", Cleanup: true}
	must(reserve("attached-job", attached))
	must(transact(func(tx *sql.Tx) error {
		return persist(ctx, tx, systemUserHost, doc{"id": "manual-user-link", "appid": app, "host_name": attached.Name}, true)
	}))
	must(release("attached-job"))
	count(attached.Name, 1)

	var private int
	must(db.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind IN ($1,$2)", deploymentHostAssetKind, deploymentHostJobKind).Scan(&private))
	if private != 0 {
		t.Fatalf("released deployment leaves %d private records", private)
	}
}

func TestIACDeploymentHostAllowsOnlyVerifiedInventoryChanges(t *testing.T) {
	db := deploymentHostTestDB(t)
	ctx := t.Context()
	run := func(name string, verified bool) {
		t.Helper()
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		host := DeploymentHost{Name: name, Address: "192.0.2.19", NodeBinding: "node-19", Cleanup: true}
		if err := ReserveDeploymentHosts(ctx, tx, "env", "app", name, "actor", []DeploymentHost{host}); err != nil {
			t.Fatal(err)
		}
		if verified {
			err = persist(ctx, tx, nodeAssetInventory, doc{"id": "node-19", "appid": "app", "registeredName": name, "registeredAddress": host.Address,
				"snapshot": doc{"os": "linux", "arch": "amd64", "cpuCount": 4, "memoryBytes": 100}}, true)
			if err != nil {
				t.Fatal(err)
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE legacy_cmdb_documents SET payload=payload||
		  '{"status":true,"agent":true,"agent_status":"true","os_info":"linux","uname":"amd64","cpu":4,"memory_size":100}'::jsonb
		  WHERE kind=$1 AND payload->>'host_name'=$2`, hostKind, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := ReleaseDeploymentHosts(ctx, tx, "env", "app", name, "actor"); err != nil {
			t.Fatal(err)
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'host_name'=$2)", hostKind, name).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists == verified {
			t.Fatalf("verified inventory=%v host exists=%v", verified, exists)
		}
	}
	run("verified", true)
	run("manual-observation", false)
}
