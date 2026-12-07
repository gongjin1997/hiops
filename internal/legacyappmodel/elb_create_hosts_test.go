package legacyappmodel

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"
)

func TestELBCreateResolveOwnedEC2(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	s := service{db: db}
	seed := func(t *testing.T, family, id string, row document) {
		t.Helper()
		tx, err := s.lockWrites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := saveDocument(ctx, tx, family, id, row); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	scopeA := ELBCreateCloudScope{AppID: "cloud-a", ProjectID: "project-a", Account: "create-a", AccountName: "account-a", Region: "hc_region-a", SecurityArea: "private-a"}
	scopeB := ELBCreateCloudScope{AppID: "cloud-b", ProjectID: "project-b", Account: "create-b", AccountName: "account-b", Region: "hc_region-b", SecurityArea: "private-b"}
	ready := func(id, host, address string) document {
		return document{"id": id, "host_name": host, "ip_address": address, "providerPhase": "ready"}
	}
	receipt := func(app, id, status string, scope ELBCreateCloudScope, instances ...document) document {
		return document{"appId": app, "id": id, "status": status, "ec2List": instances,
			"appid": scope.AppID, "projectId": scope.ProjectID, "account": scope.Account, "accountName": scope.AccountName,
			"region": scope.Region, "securityArea": scope.SecurityArea}
	}
	a := receipt("env-a", "owned-a", "running", scopeA, ready("instance-a", "shared-host", "192.0.2.1"), ready("extra-a", "extra-host", "192.0.2.2"))
	seed(t, ec2TaskFamily, "owned-a", a)
	b := receipt("env-b", "owned-b", "success", scopeB, document{"id": "instance-b", "host_name": "shared-host", "ip_address": "198.51.100.1", "status": "ACTIVE"})
	seed(t, ec2TaskFamily, "owned-b", b)
	seed(t, ec2TaskFamily, "unowned", receipt("", "unowned", "success", ELBCreateCloudScope{AppID: "env-a"}, ready("id", "unowned-host", "192.0.2.41")))
	seed(t, ec2TaskFamily, "unready", receipt("env-a", "unready", "running", scopeA, document{"id": "id", "host_name": "unready-host", "ip_address": "192.0.2.42", "providerPhase": "provision"}))
	seed(t, ec2TaskFamily, "other-scope", receipt("env-a", "other-scope", "running", scopeB, ready("id", "other-host", "192.0.2.43")))

	seed(t, modelFamily, "destination-model", document{"appId": "env-a", "assAmIds": []string{"source_model"}})
	seed(t, modelJobFamily, "source-job", document{"appId": "env-a", "amId": "source_model", "groupId": "group-a", "status": "success",
		"inputParams": []document{{"key": "hosts", "type": "hosts", "value": []document{
			{"hostName": "extra-host", "ip": "192.0.2.2", "ec2TaskId": "owned-a"},
			{"hostName": "shared-host", "ip": "192.0.2.1", "ec2TaskId": "owned-a", "instanceId": "instance-a", "auth": "omit-password", "appid": "forged-cloud"},
		}}, {"key": "serverPort", "type": "string", "value": "8080"}}})
	run := document{"id": "group-a", "appId": "env-a", "groupMembers": []any{map[string]any{"jobId": "source-job"}}}
	job := document{"appId": "env-a", "amId": "destination-model", "groupId": "group-a"}
	work := runtimeWork{appID: "env-a", inputs: map[string]document{
		"manual":     {"type": "hosts", "value": []document{{"hostName": "manual-host", "ip": "192.0.2.3"}}},
		"listenPort": {"type": "string", "value": "443"},
		"suffix":     {"type": "string", "value": "legacy"},
		"path":       {"type": "string", "value": "/health"},
	}}
	spec := document{"relatedEc2": "${source_model.hosts[1,0]}${manual}", "outParam": "vip",
		"listeners": `[{"name":"listen-${suffix}","listenerPort":"${listenPort}","protocol":"tcp","backendPort":"${source_model.serverPort}","algorithm":"1","sessionStickyType":"1","healthCheckUrl":"${path}/ready"}]`,
		"appId":     "caller-app", "projectId": "caller-project", "account": "caller-account", "authorization": "caller-token"}
	resolve := func(t *testing.T, app string, job, run document, work runtimeWork, spec document) (ELBCreateCloudScope, ELBCreateInput, []elbCreateHostBinding, error) {
		t.Helper()
		tx, err := s.lockWrites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return s.resolveELBCreateStep(ctx, tx, app, job, run, work, spec)
	}
	expectedScope, in, directory, err := resolve(t, "env-a", job, run, work, spec)
	if err != nil || expectedScope != scopeA || in.OutParam != "vip" || len(directory) != 2 || directory[0].InstanceID != "instance-a" || len(in.Listeners) != 1 {
		t.Fatalf("wrong group or first EC2 host: %#v %#v %#v, %v", expectedScope, in, directory, err)
	}
	if got, want := in.Backends, []ELBCreateBackend{{"shared-host", "192.0.2.1"}, {"extra-host", "192.0.2.2"}, {"manual-host", "192.0.2.3"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("wrong host selection order: %#v", got)
	}
	if got := in.Listeners[0]; got.Name != "listen-legacy" || got.ListenerPort != 443 || got.BackendPort != 8080 || got.HealthCheckURL != "/health/ready" {
		t.Fatalf("wrong scalar resolution: %#v", got)
	}
	registration, err := NewELBCreateProvider("env-a", ELBCreateProviderConfig{Endpoint: "https://elb.example.test", LocalApp: "env-a",
		HICEnvironment: "env-a", HICRegion: "region-a", Scopes: []ELBCreateScopeRegistration{{ELBCreateCloudScope: scopeA,
			BackendCIDRs: []string{"192.0.2.0/24"}, Authorization: "registered-fixture"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithELBCreateProvider(registration)
	in.TaskID = "local-task"
	if err := p.PrepareELBCreate("env-a", registration.binding, expectedScope, in); err != nil {
		t.Fatal("registered two EC2 backends and an explicit address", err)
	}
	in.Backends[2].IP = "203.0.113.8"
	if err := p.PrepareELBCreate("env-a", registration.binding, expectedScope, in); !errors.Is(err, errELBCreateScope) {
		t.Fatal("explicit address outside registration accepted", err)
	}

	recheck := func(t *testing.T, expected []elbCreateHostBinding) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return s.checkELBCreateHosts(ctx, tx, "env-a", expected)
	}
	if err := recheck(t, directory); err != nil {
		t.Fatal("unchanged binding rejected", err)
	}
	for key, value := range map[string]string{"appid": "other-app", "account": "other-account", "accountName": "other-name", "projectId": "other-project", "region": "other-region", "securityArea": "other-area"} {
		t.Run("changed-"+key, func(t *testing.T) {
			modified := maps.Clone(a)
			modified[key] = value
			seed(t, ec2TaskFamily, "owned-a", modified)
			defer seed(t, ec2TaskFamily, "owned-a", a)
			if err := recheck(t, directory); !errors.Is(err, errELBCreateScope) {
				t.Fatal("changed scope accepted", err)
			}
		})
	}
	for _, tc := range []struct{ id, ip, owner string }{{"different-instance", "192.0.2.1", "env-a"}, {"instance-a", "192.0.2.99", "env-a"}, {"instance-a", "192.0.2.1", "env-b"}} {
		t.Run("changed-directory-"+tc.id+"-"+tc.ip+"-"+tc.owner, func(t *testing.T) {
			seed(t, ec2TaskFamily, "owned-a", receipt(tc.owner, "owned-a", "running", scopeA, ready(tc.id, "shared-host", tc.ip)))
			defer seed(t, ec2TaskFamily, "owned-a", a)
			if err := recheck(t, directory); !errors.Is(err, errELBCreateScope) {
				t.Fatal("changed directory accepted", err)
			}
		})
	}

	ownOnly := maps.Clone(spec)
	ownOnly["relatedEc2"] = "${manual}"
	ownOnly["listeners"] = `[{"name":"basic-listener","listenerPort":443,"backendPort":8080,"protocol":"tcp","algorithm":"1","sessionStickyType":"1"}]`
	localWork := func(app string, hosts ...document) runtimeWork {
		return runtimeWork{appID: app, inputs: map[string]document{"manual": {"type": "hosts", "value": hosts}}}
	}
	bindingByName := func(app string) (ELBCreateCloudScope, ELBCreateInput, []elbCreateHostBinding, error) {
		return resolve(t, app, document{"appId": app}, nil, localWork(app, document{"hostName": "shared-host"}), ownOnly)
	}
	for _, tc := range []struct {
		app, address string
		scope        ELBCreateCloudScope
	}{{"env-a", "192.0.2.1", scopeA}, {"env-b", "198.51.100.1", scopeB}} {
		gotScope, got, bindings, err := bindingByName(tc.app)
		if err != nil || gotScope != tc.scope || len(got.Backends) != 1 || got.Backends[0].IP != tc.address {
			t.Fatal("wrong service environment for name-only form", tc.app, err)
		}
		if tc.app == "env-a" {
			seed(t, ec2TaskFamily, "duplicate", receipt("env-a", "duplicate", "success", scopeA, ready("duplicate-instance", "shared-host", "192.0.2.7")))
			if err := recheck(t, bindings); !errors.Is(err, errELBCreateScope) {
				t.Fatal("a newly ambiguous name was accepted at the write boundary", err)
			}
			if _, _, _, err := bindingByName(tc.app); !errors.Is(err, errELBCreateScope) {
				t.Fatal("an ambiguous name was accepted", err)
			}
		}
	}
	first := document{"hostName": "shared-host", "ip": "192.0.2.1", "ec2TaskId": "owned-a", "instanceId": "instance-a"}
	for _, tc := range []struct {
		name  string
		hosts []document
	}{
		{"other local environment", []document{{"hostName": "shared-host", "ip": "198.51.100.1", "ec2TaskId": "owned-b"}}},
		{"forged task ID", []document{{"hostName": "shared-host", "ip": "192.0.2.1", "ec2TaskId": "forged"}}},
		{"valid task ID with wrong IP", []document{{"hostName": "shared-host", "ip": "192.0.2.99", "ec2TaskId": "owned-a"}}},
		{"valid task ID with wrong host", []document{{"hostName": "manual-host", "ip": "192.0.2.1", "ec2TaskId": "owned-a"}}},
		{"forged instance ID", []document{{"hostName": "shared-host", "ip": "192.0.2.1", "ec2TaskId": "owned-a", "instanceId": "forged"}}},
		{"pending instance", []document{{"hostName": "unready-host", "ec2TaskId": "unready"}}},
		{"ownerless cloud ID matching local app", []document{{"hostName": "unowned-host", "ec2TaskId": "unowned"}}},
		{"later host with forged ID", []document{first, {"hostName": "manual-host", "ip": "192.0.2.3", "ec2TaskId": "owned-a"}}},
		{"later host with different cloud scope", []document{first, {"hostName": "other-host", "ip": "192.0.2.43", "ec2TaskId": "other-scope"}}},
		{"group has conflicting data for same host", []document{first, {"hostName": "shared-host", "ip": "192.0.2.99", "ec2TaskId": "owned-a"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := resolve(t, "env-a", job, nil, localWork("env-a", tc.hosts...), ownOnly); !errors.Is(err, errELBCreateScope) {
				t.Fatal("invalid backend accepted", err)
			}
		})
	}
	t.Run("batch matches stay in request order", func(t *testing.T) {
		const batchSize = 128
		var hosts []document
		var instancesA, instancesB []document
		for i := range batchSize {
			host, address := fmt.Sprintf("batch-%03d", i), fmt.Sprintf("192.0.2.%d", i+20)
			instance := ready("instance-"+host, host, address)
			if i%2 == 0 {
				instancesA = append(instancesA, instance)
				hosts = append(hosts, document{"hostName": host, "ip": address, "ec2TaskId": "task-z", "instanceId": "instance-" + host})
			} else {
				instancesB = append(instancesB, instance)
				hosts = append(hosts, document{"hostName": host})
			}
		}
		seed(t, ec2TaskFamily, "task-z", receipt("env-a", "task-z", "running", scopeA, instancesA...))
		seed(t, ec2TaskFamily, "task-a", receipt("env-a", "task-a", "running", scopeA, instancesB...))
		seed(t, ec2TaskFamily, "task-foreign-duplicate", receipt("env-b", "task-foreign-duplicate", "running", scopeB, ready("foreign", "batch-001", "198.51.100.17")))
		seed(t, ec2TaskFamily, "task-local-duplicate", receipt("env-a", "task-local-duplicate", "running", scopeA, ready("duplicate", "batch-000", "192.0.2.200")))
		resolved, in, bindings, err := resolve(t, "env-a", job, nil, localWork("env-a", hosts...), ownOnly)
		if err != nil || resolved != scopeA || len(bindings) != batchSize || len(in.Backends) != batchSize {
			t.Fatalf("batch resolution failed for %d hosts: returned %d with %v", batchSize, len(bindings), err)
		}
		for i, host := range hosts {
			address := fmt.Sprintf("192.0.2.%d", i+20)
			want := ELBCreateBackend{HostName: host.string("hostName"), IP: address}
			if in.Backends[i] != want || bindings[i].Backend != want || bindings[i].LookupTaskID != host.string("ec2TaskId") {
				t.Fatalf("lookup index %d returned the wrong backend or selector", i)
			}
		}
		if err := recheck(t, bindings); err != nil {
			t.Fatal("complete batch failed to recheck", err)
		}
		seed(t, ec2TaskFamily, "task-local-duplicate", receipt("env-a", "task-local-duplicate", "running", scopeA, ready("duplicate", "batch-001", "192.0.2.200")))
		if err := recheck(t, bindings); !errors.Is(err, errELBCreateScope) {
			t.Fatal("newly ambiguous name in middle of batch accepted", err)
		}
		if _, _, _, err := resolve(t, "env-a", job, nil, localWork("env-a", hosts...), ownOnly); !errors.Is(err, errELBCreateScope) {
			t.Fatal("batch resolution accepted an ambiguous name", err)
		}
		seed(t, ec2TaskFamily, "task-local-duplicate", receipt("env-a", "task-local-duplicate", "running", scopeA, ready("duplicate", "batch-000", "192.0.2.200")))
		seed(t, ec2TaskFamily, "task-z", receipt("env-a", "task-z", "running", scopeA, instancesA[1:]...))
		if err := recheck(t, bindings); !errors.Is(err, errELBCreateScope) {
			t.Fatal("missing explicit task match was replaced by another same-name host", err)
		}
	})
}
