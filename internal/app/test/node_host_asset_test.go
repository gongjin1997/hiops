package app_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/catalog"
)

const (
	enrolledHostSecret = "credential-generated-on-the-enrolled-host"
	mainHostApp        = "enrollment-installed-app"
	mainHostsPath      = testNativeAPI + "/environments/main/hosts"
)

func hostAssetDocs(t *testing.T, db *sql.DB, app string) []map[string]any {
	t.Helper()
	rows, err := db.Query(`SELECT payload FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'appid'=$1 ORDER BY seq`, app)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err = json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		out = append(out, doc)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func insertHostAsset(t *testing.T, db *sql.DB, app, id, name, address, lifecycle string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO cmdb_instances(kind,id,payload)
 VALUES('cmdb_host_t',$1,jsonb_build_object('id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text,
 'lifecycle_status',$5::text,'remark','manual remark'))`, id, app, name, address, lifecycle); err != nil {
		t.Fatal(err)
	}
}

// bringOnline uses the ticket the way the agent does: claim, then the first observation.
func bringOnline(t *testing.T, h http.Handler, record agentproto.EnrollRecord, digest string) {
	t.Helper()
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, digest, enrolledHostSecret)), 200)
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, enrolledHostSecret, enrollmentObservation(record, digest)), 200)
}

func reportInventory(t *testing.T, h http.Handler, node, secret, hostname string) {
	t.Helper()
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentAPIPrefix+"/inventory", node, secret,
		agentproto.InventorySnapshot{Hostname: hostname, OS: "linux", Arch: "amd64", CPUCount: 8, MemoryBytes: 16 << 30}), 200)
}

func hostCreateAudits(t *testing.T, db *sql.DB, hostID string) (count int, actor string) {
	t.Helper()
	if err := db.QueryRow(`SELECT count(*),coalesce(max(actor_type||':'||actor_id),'') FROM audit_env_events
 WHERE action='cmdb.host.create' AND resource_id=$1`, hostID).Scan(&count, &actor); err != nil {
		t.Fatal(err)
	}
	return count, actor
}

// 主路-1、D77：机器接入成功后自动登记主机资产，部署规划才能选到它。
func TestEnrollmentRegistersHostAssetPostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	mainDB := mainEnvDB(t, s)
	issue := func(path, name, address string) agentproto.EnrollRecord {
		return issueEnrollmentFixture(t, h, path, admin, nodeEnrollmentInput{Name: name, Address: address, Environment: "staging"})
	}
	var adminID string
	if err := s.DB.QueryRow("SELECT id FROM iam_users WHERE username='admin'").Scan(&adminID); err != nil {
		t.Fatal(err)
	}

	record := issue(enrollmentTestPath, "es-01", "192.0.2.41")
	expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, "", record.Token, enrollmentClaim(record, digest, enrolledHostSecret)), 200)
	if docs := hostAssetDocs(t, mainDB, mainHostApp); len(docs) != 0 {
		t.Fatalf("machine registered before it came online: %v", docs)
	}
	bringOnline(t, h, record, digest)
	docs := hostAssetDocs(t, mainDB, mainHostApp)
	if len(docs) != 1 {
		t.Fatalf("got %d host assets, want 1", len(docs))
	}
	created := docs[0]
	for key, want := range map[string]any{
		"host_name": "es-01", "host_innerip": "192.0.2.41", "go_node_id": record.NodeID, "go_node_environment": "staging",
		"channel_type": catalog.HostChannelAgent, "lifecycle_status": catalog.HostLifecycleActive, "agent_status": "true",
		"status": true, "agent": true, "created_by": adminID,
	} {
		if created[key] != want {
			t.Fatalf("host asset %s=%v, want %v", key, created[key], want)
		}
	}
	hostID, _ := created["id"].(string)
	var linked string
	if err := s.DB.QueryRow("SELECT host_asset_id FROM node_agents WHERE id=$1", record.NodeID).Scan(&linked); err != nil || linked != hostID {
		t.Fatalf("node links asset %q, want %q (%v)", linked, hostID, err)
	}
	if count, actor := hostCreateAudits(t, s.DB, hostID); count != 1 || actor != "user:"+adminID {
		t.Fatalf("host create audit: count=%d actor=%q", count, actor)
	}

	// The asset list, from which planning picks hosts, shows the machine online at once.
	var listed struct {
		Items []struct {
			ID, HostName, Address, GoNodeID string
			GoNodeOnline                    bool
		}
	}
	identityRequest(t, h, "GET", mainHostsPath, nil, admin, 200, &listed)
	if len(listed.Items) != 1 || listed.Items[0].ID != hostID || listed.Items[0].GoNodeID != record.NodeID || !listed.Items[0].GoNodeOnline {
		t.Fatalf("host list: %+v", listed.Items)
	}

	// Replaying the observation and reporting inventory keep the one asset and fill it.
	bringOnline(t, h, record, digest)
	reportInventory(t, h, record.NodeID, enrolledHostSecret, "es-01")
	docs = hostAssetDocs(t, mainDB, mainHostApp)
	if len(docs) != 1 || docs[0]["id"] != hostID || engineeringInt(docs[0]["cpu"]) != 8 || docs[0]["os_info"] != "linux" {
		t.Fatalf("after inventory: %v", docs)
	}
	if source := mapField(mapField(docs[0], "_field_sources"), "cpu")["source"]; source != catalog.FieldSourceCollected {
		t.Fatalf("cpu source %v", source)
	}

	// A machine whose asset was registered by hand is linked, not duplicated.
	insertHostAsset(t, mainDB, mainHostApp, "by-hand", "db-01", "192.0.2.42", "planned")
	byHand := issue(enrollmentTestPath, "db-01", "192.0.2.42")
	bringOnline(t, h, byHand, digest)
	docs = hostAssetDocs(t, mainDB, mainHostApp)
	if len(docs) != 2 || docs[1]["id"] != "by-hand" || docs[1]["go_node_id"] != byHand.NodeID ||
		docs[1]["remark"] != "manual remark" || docs[1]["lifecycle_status"] != catalog.HostLifecycleActive {
		t.Fatalf("asset registered by hand: %v", docs)
	}
	if count, _ := hostCreateAudits(t, s.DB, "by-hand"); count != 0 {
		t.Fatal("linking an existing asset was audited as a creation")
	}

	// The same machine in another environment gets that environment's own asset.
	other := createProjectionEnvironment(t, h, admin, "主机登记第二环境")
	otherDB, err := s.OpenEnvironmentDB(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	foreign := issue(testNativeAPI+"/environments/"+other+"/node-enrollments", "es-01", "192.0.2.41")
	bringOnline(t, h, foreign, digest)
	otherDocs := hostAssetDocs(t, otherDB, other)
	if len(otherDocs) != 1 || otherDocs[0]["go_node_id"] != foreign.NodeID || otherDocs[0]["id"] == hostID {
		t.Fatalf("second environment: %v", otherDocs)
	}
	if docs = hostAssetDocs(t, mainDB, mainHostApp); len(docs) != 2 || docs[0]["go_node_id"] != record.NodeID {
		t.Fatalf("second environment changed the first: %v", docs)
	}
}

// 主路-1：主机资产里的记录和要接入的机器对不上时，签发就拒绝并说明是哪一条，不留下选不到的节点。
func TestEnrollmentRefusesConflictingHostAssetPostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	mainDB := mainEnvDB(t, s)
	insertHostAsset(t, mainDB, mainHostApp, "known", "web-01", "192.0.2.51", "active")
	insertHostAsset(t, mainDB, mainHostApp, "old", "cache-01", "192.0.2.52", "retired")
	in := func(name, address string) nodeEnrollmentInput {
		return nodeEnrollmentInput{Name: name, Address: address, Environment: "staging"}
	}
	for _, c := range []struct {
		label, name, address, field string
		mentions                    []string
	}{
		{"same name, other address", "web-01", "192.0.2.61", "address", []string{"web-01", "192.0.2.51", "192.0.2.61"}},
		{"same address, other name", "web-02", "192.0.2.51", "name", []string{"web-01", "web-02", "192.0.2.51"}},
		{"name differs by case", "WEB-01", "192.0.2.51", "name", []string{"web-01", "WEB-01"}},
		{"IPv4-mapped address", "web-03", "::ffff:192.0.2.51", "name", []string{"web-01", "web-03"}},
		{"name too long", strings.Repeat("n", 65), "192.0.2.62", "name", []string{"64"}},
	} {
		var refused struct {
			Error struct {
				Code    string
				Details struct {
					Fields []struct{ Field, Message string }
				}
			}
		}
		identityRequest(t, h, "POST", enrollmentTestPath, in(c.name, c.address), admin, 422, &refused)
		if refused.Error.Code != "VALIDATION_FAILED" || len(refused.Error.Details.Fields) != 1 || refused.Error.Details.Fields[0].Field != c.field {
			t.Fatalf("%s: %+v", c.label, refused)
		}
		for _, text := range c.mentions {
			if !strings.Contains(refused.Error.Details.Fields[0].Message, text) {
				t.Fatalf("%s: message %q does not mention %s", c.label, refused.Error.Details.Fields[0].Message, text)
			}
		}
	}
	var nodes, tickets int
	if err := s.DB.QueryRow("SELECT (SELECT count(*) FROM node_agents),(SELECT count(*) FROM node_enrollments)").Scan(&nodes, &tickets); err != nil || nodes != 0 || tickets != 0 {
		t.Fatalf("refused tickets left %d nodes and %d tickets (%v)", nodes, tickets, err)
	}

	// A retired asset does not hold its name and address (A-01).
	retired := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, in("cache-01", "192.0.2.52"))
	bringOnline(t, h, retired, digest)
	docs := hostAssetDocs(t, mainDB, mainHostApp)
	if len(docs) != 3 || docs[1]["go_node_id"] != nil || docs[1]["lifecycle_status"] != "retired" ||
		docs[2]["host_name"] != "cache-01" || docs[2]["go_node_id"] != retired.NodeID {
		t.Fatalf("retired asset: %v", docs)
	}

	// The longest Linux host name can be enrolled and registered.
	longName := strings.Repeat("n", 64)
	long := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, in(longName, "192.0.2.63"))
	bringOnline(t, h, long, digest)
	if docs = hostAssetDocs(t, mainDB, mainHostApp); len(docs) != 4 || docs[3]["host_name"] != longName {
		t.Fatalf("64-character host name: %v", docs)
	}

	// A conflicting asset added after the ticket was issued does not stop the machine
	// from coming online. It is registered by a later report, once that asset is gone.
	late := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, in("late-01", "192.0.2.64"))
	insertHostAsset(t, mainDB, mainHostApp, "intruder", "late-02", "192.0.2.64", "active")
	bringOnline(t, h, late, digest)
	assertEnrollmentNodeState(t, s.DB, late.NodeID, tokenDigest(enrolledHostSecret), true)
	reportInventory(t, h, late.NodeID, enrolledHostSecret, "late-01")
	if docs = hostAssetDocs(t, mainDB, mainHostApp); len(docs) != 5 || docs[4]["id"] != "intruder" || docs[4]["go_node_id"] != nil {
		t.Fatalf("conflicting asset was changed: %v", docs)
	}
	identityRequest(t, h, "POST", mainHostsPath+"/batch-delete", map[string]any{"ids": []string{"intruder"}}, admin, 200, nil)
	reportInventory(t, h, late.NodeID, enrolledHostSecret, "late-01")
	if docs = hostAssetDocs(t, mainDB, mainHostApp); len(docs) != 5 || docs[4]["host_name"] != "late-01" || docs[4]["go_node_id"] != late.NodeID {
		t.Fatalf("machine was not registered after the conflict was resolved: %v", docs)
	}
}

// 主路-1：升级前已经在线、但主机资产里没有的节点，由资产上报补登记；删除或退役的主机不会被上报带回来。
func TestReportingNodeGetsHostAssetPostgres(t *testing.T) {
	s, h, admin, _ := enrollmentFixture(t)
	mainDB := mainEnvDB(t, s)
	addNode := func(id, name, address string) {
		t.Helper()
		if _, err := s.DB.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen)
 VALUES($1,'main',$2,$3,'staging',$4,now())`, id, name, address, tokenDigest(enrolledHostSecret)); err != nil {
			t.Fatal(err)
		}
	}
	addNode("online-node", "app-01", "192.0.2.71")
	for range 2 {
		reportInventory(t, h, "online-node", enrolledHostSecret, "app-01")
		docs := hostAssetDocs(t, mainDB, mainHostApp)
		if len(docs) != 1 || docs[0]["host_name"] != "app-01" || docs[0]["go_node_id"] != "online-node" ||
			docs[0]["go_node_environment"] != "staging" || engineeringInt(docs[0]["cpu"]) != 8 || docs[0]["created_by"] != "system" {
			t.Fatalf("reporting node: %v", docs)
		}
	}
	hostID, _ := hostAssetDocs(t, mainDB, mainHostApp)[0]["id"].(string)
	if count, actor := hostCreateAudits(t, s.DB, hostID); count != 1 || actor != "system:system" {
		t.Fatalf("host create audit: count=%d actor=%q", count, actor)
	}

	// The agent on a deleted host keeps reporting until it is uninstalled.
	identityRequest(t, h, "POST", mainHostsPath+"/batch-delete", map[string]any{"ids": []string{hostID}}, admin, 200, nil)
	reportInventory(t, h, "online-node", enrolledHostSecret, "app-01")
	if docs := hostAssetDocs(t, mainDB, mainHostApp); len(docs) != 0 {
		t.Fatalf("a report brought the deleted host back: %v", docs)
	}

	// Conflicts are left for a person, and the report is still accepted.
	insertHostAsset(t, mainDB, mainHostApp, "known", "app-02", "192.0.2.72", "active")
	addNode("conflicting-node", "app-03", "192.0.2.72")
	reportInventory(t, h, "conflicting-node", enrolledHostSecret, "app-03")
	docs := hostAssetDocs(t, mainDB, mainHostApp)
	if len(docs) != 1 || docs[0]["id"] != "known" || docs[0]["go_node_id"] != nil {
		t.Fatalf("conflicting node: %v", docs)
	}

	// A retired asset with the same name and address stays as it is; the machine gets a new one.
	insertHostAsset(t, mainDB, mainHostApp, "old", "app-04", "192.0.2.74", "retired")
	addNode("returning-node", "app-04", "192.0.2.74")
	reportInventory(t, h, "returning-node", enrolledHostSecret, "app-04")
	docs = hostAssetDocs(t, mainDB, mainHostApp)
	if len(docs) != 3 || docs[1]["id"] != "old" || docs[1]["go_node_id"] != nil || docs[1]["cpu"] != nil || docs[2]["go_node_id"] != "returning-node" {
		t.Fatalf("returning node: %v", docs)
	}
}
