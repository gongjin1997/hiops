package stack_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/store"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
)

func modelStackFixtureOrigin(t *testing.T, db *sql.DB, app string) stack.ModelStackOrigin {
	t.Helper()
	o := stack.ModelStackOrigin{App: app, Actor: "trusted-account", Job: contract.UUID(), Task: contract.UUID(), Model: contract.UUID()}
	job, err := json.Marshal(contract.Document{"jobId": o.Job, "appId": app, "createBy": o.Actor, "amId": o.Model,
		"taskList": []contract.Document{{"taskId": o.Task, "taskType": contract.CatalogStepType}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES($1,$2,$3)`, contract.ModelJobFamily, o.Job, job); err != nil {
		t.Fatal(err)
	}
	return o
}

func fixtureStackRecordSpec() contract.Document {
	return contract.Document{"port": "4321", "processRule": "fixture-rule", "workPath": "/fixture/work",
		"runUser": "fixture", "logPath": "/fixture/log", "command": []contract.Document{{"name": "read detail", "script": "fixture-display-text"}}}
}

func TestCreateStackRecordsPartialAndRepeatedPostgres(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	first := modelStackFixtureOrigin(t, db, "owner")
	second := modelStackFixtureOrigin(t, db, "owner")
	foreign := modelStackFixtureOrigin(t, db, "foreign")
	now := time.Now()
	spec := fixtureStackRecordSpec()
	host := stack.ModelStackHost{LogID: contract.UUID(), Name: "registered-node", Address: "192.0.2.19"}
	name := "stack literal " + "$" + "{label}"
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	group := func(origin stack.ModelStackOrigin, label string) string {
		t.Helper()
		row, err := stack.SaveModelStackGroup(ctx, tx, origin, label, now)
		if err != nil || row.String("groupId") == "" {
			t.Fatalf("could not keep an original group name: %v", err)
		}
		return row.String("groupId")
	}
	member := func(origin stack.ModelStackOrigin, gid string, fields contract.Document, target stack.ModelStackHost) string {
		t.Helper()
		id, err := stack.SaveModelStackHost(ctx, tx, origin, gid, fields, target, now)
		if err != nil || id == "" {
			t.Fatalf("could not save the original host: %v", err)
		}
		return id
	}
	one := group(first, name)
	firstMember := member(first, one, spec, host)
	if group(first, name) != one || member(first, one, spec, host) != firstMember {
		t.Fatal("replay allocated a new group or member")
	}
	var business contract.ModelError
	if _, err := stack.SaveModelStackGroup(ctx, tx, second, name, now); !errors.As(err, &business) {
		t.Fatalf("different job incorrectly reused a duplicate group: %v", err)
	}
	two := group(second, "another group")
	if _, err := stack.SaveModelStackHost(ctx, tx, second, one, spec, host, now); !errors.As(err, &business) {
		t.Fatal("another job used an earlier job's group", err)
	}
	if _, err := stack.SaveModelStackHost(ctx, tx, second, two, spec, host, now); !errors.As(err, &business) ||
		!strings.Contains(err.Error(), "hostIp+port+appid") {
		t.Fatal("same app/IP/port did not retain its original conflict", err)
	}
	member(second, two, spec, stack.ModelStackHost{LogID: contract.UUID(), Name: "default", Address: "default"})
	member(second, two, spec, stack.ModelStackHost{LogID: contract.UUID(), Name: "alias-node", Address: "legacy-address-label"})
	otherPort := fixtureStackRecordSpec()
	otherPort["port"] = "4322"
	host.LogID = contract.UUID()
	member(second, two, otherPort, host)
	member(foreign, group(foreign, name), spec, host)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var hosts, groups int
	if err := db.QueryRow(`SELECT
count(*) FILTER (WHERE family=$1 AND payload->>'appId'='owner'),
count(*) FILTER (WHERE family=$2 AND payload->>'appId'='owner')
FROM `+store.LegacyTablePrefix+`deployment_doc`, contract.StackDataFamily, contract.StackGroupFamily).Scan(&hosts, &groups); err != nil || hosts != 4 || groups != 2 {
		t.Fatalf("wrong number of committed records: %d %d %v", hosts, groups, err)
	}
	mux := http.NewServeMux()
	registerStackMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	query := call("POST", contract.StackPrefix+"/queryGroup", "owner", fmt.Sprintf(`{"groupId":%q,"appModelId":%q}`, one, first.Model), "200")
	rows := query.Objects("data")
	if len(rows) != 1 || rows[0].String("groupName") != name || fmt.Sprint(rows[0]["appStackId"]) != "["+first.Job+"]" {
		t.Fatal("original job source was projected as a membership list")
	}
	edit := func(app, model string, items []string, code string) {
		t.Helper()
		raw, _ := json.Marshal(contract.Document{"groupId": one, "groupName": name, "appModelId": model, "appStackId": items})
		call("POST", contract.StackPrefix+"/addGroup", app, string(raw), code)
	}
	edit("owner", first.Model, []string{first.Job}, "200")
	edit("owner", first.Model, []string{second.Job}, "201")
	edit("owner", second.Model, []string{first.Job}, "201")
	edit("foreign", first.Model, []string{first.Job}, "201")
	list := func(app string) []contract.Document {
		return call("POST", contract.StackPrefix+"/queryStack", app, fmt.Sprintf(`{"groupId":%q}`, one), "200").Objects("data")
	}
	rows = list("owner")
	if len(rows) != 1 || rows[0].String("stackId") != firstMember || rows[0].String("port") != "4321" ||
		rows[0].String("modelJobId") != first.Job || rows[0].Objects("command")[0].String("script") != "fixture-display-text" ||
		rows[0].Objects("command")[0].String("type") != "script" {
		t.Fatal("original member directory lost its scope or display metadata")
	}
	if len(list("foreign")) != 0 {
		t.Fatal("other app observed model stack members")
	}
	call("POST", contract.StackPrefix+"/delGroup", "owner", fmt.Sprintf(`{"ids":[%q]}`, one), "200")
	if len(list("owner")) != 1 {
		t.Fatal("deleting a model stack group cascaded to its member")
	}
	call("POST", contract.StackPrefix+"/delStack", "owner", fmt.Sprintf(`{"ids":[%q]}`, firstMember), "200")
	if len(list("owner")) != 0 {
		t.Fatal("orphan member could not be deleted")
	}
}

func TestCreateStackRecordsSerializeAndRollbackPostgres(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	o := modelStackFixtureOrigin(t, db, "owner")
	host := stack.ModelStackHost{LogID: contract.UUID(), Name: "fixture-node", Address: "192.0.2.61"}
	now := time.Now()
	write := func() (string, error) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return "", err
		}
		defer tx.Rollback()
		group, err := stack.SaveModelStackGroup(ctx, tx, o, "parallel model", now)
		if err != nil {
			return "", err
		}
		id, err := stack.SaveModelStackHost(ctx, tx, o, group.String("groupId"), fixtureStackRecordSpec(), host, now)
		if err != nil {
			return "", err
		}
		return id, tx.Commit()
	}
	type result struct {
		id  string
		err error
	}
	var workers sync.WaitGroup
	results := make(chan result, 2)
	for range 2 {
		workers.Go(func() {
			id, err := write()
			results <- result{id, err}
		})
	}
	workers.Wait()
	left, right := <-results, <-results
	if left.id == "" || left.id != right.id || left.err != nil || right.err != nil {
		t.Fatalf("concurrent retry duplicated its original records: %v / %v", left.err, right.err)
	}
	if _, err := db.Exec(`CREATE FUNCTION fail_model_stack_host() RETURNS trigger AS $$BEGIN
 IF NEW.family='dp_stack_data_t' AND NEW.payload->>'hostName'='db-error' THEN
 RAISE EXCEPTION 'fixture database failure';
 END IF;
 RETURN NEW;
 END$$ LANGUAGE plpgsql;
CREATE TRIGGER fail_model_stack_host BEFORE INSERT ON ` + store.LegacyTablePrefix + `deployment_doc FOR EACH ROW EXECUTE FUNCTION fail_model_stack_host()`); err != nil {
		t.Fatal(err)
	}
	other := modelStackFixtureOrigin(t, db, "owner")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	group, err := stack.SaveModelStackGroup(ctx, tx, other, "transaction rollback", now)
	if err != nil {
		t.Fatal(err)
	}
	gid := group.String("groupId")
	if _, err := stack.SaveModelStackHost(ctx, tx, other, gid, fixtureStackRecordSpec(), stack.ModelStackHost{LogID: contract.UUID(), Name: "valid", Address: "192.0.2.62"}, now); err != nil {
		t.Fatal(err)
	}
	_, err = stack.SaveModelStackHost(ctx, tx, other, gid, fixtureStackRecordSpec(), stack.ModelStackHost{LogID: contract.UUID(), Name: "db-error", Address: "192.0.2.63"}, now)
	var business contract.ModelError
	if err == nil || errors.As(err, &business) {
		t.Fatal("database exception was treated as a recoverable host business error")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc
 WHERE family IN ($1,$2) AND payload->>'modelJobId'=$3`, contract.StackGroupFamily, contract.StackDataFamily, other.Job).Scan(&count); err != nil || count != 0 {
		t.Fatalf("a group or earlier host survived transaction rollback: %d %v", count, err)
	}
}

func TestImportedModelStackGroupKeepsJobReferencePostgres(t *testing.T) {
	db := modelDB(t)
	origin := modelStackFixtureOrigin(t, db, "owner")
	group, member := contract.UUID(), contract.UUID()
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload)
 VALUES ($1,$2,jsonb_build_object('appId','owner','appModelId',$3::text,'groupName','old literal group','appStackId',jsonb_build_array($4::text))),
 ($5,$6,jsonb_build_object('appId','owner','groupId',$2::text,'hostName','legacy','hostIp','default','port','4312'))`,
		contract.StackGroupFamily, group, origin.Model, origin.Job, contract.StackDataFamily, member); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerStackMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	selector := fmt.Sprintf(`{"groupId":%q}`, group)
	view := call("POST", contract.StackPrefix+"/queryGroup", "owner", selector, "200").Objects("data")
	if len(view) != 1 || fmt.Sprint(view[0]["appStackId"]) != "["+origin.Job+"]" {
		t.Fatal("imported job source did not retain its original projection")
	}
	call("POST", contract.StackPrefix+"/delGroup", "owner", fmt.Sprintf(`{"ids":[%q]}`, group), "200")
	view = call("POST", contract.StackPrefix+"/queryStack", "owner", selector, "200").Objects("data")
	if len(view) != 1 || view[0].String("stackId") != member {
		t.Fatal("imported group source did not retain its orphan members")
	}
	call("POST", contract.StackPrefix+"/delStack", "owner", fmt.Sprintf(`{"ids":[%q]}`, member), "200")
}
