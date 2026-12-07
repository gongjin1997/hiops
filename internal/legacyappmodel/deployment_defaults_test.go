package legacyappmodel

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
)

func TestAppModelLocalDeploymentDefaultsAcrossEntrypoints(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + legacyconfigcenter.Schema + legacydelivery.Schema + legacydelivery.PreparationSchema + `
CREATE TABLE projects(id text PRIMARY KEY,local_deployment_parameters boolean NOT NULL);
INSERT INTO projects VALUES('local-scope',true);`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	credential := strings.Repeat("32", 32)
	const source, secondary = "sealed-local-default-fixture", "second-member-default-fixture"
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, record := range []struct{ app, key, value string }{
		{"owner", "local-flag", source}, {"foreign", "local-flag", "foreign-local-default-fixture"},
		{"owner", "secondary.flag", secondary}, {"owner", "unrelated", "unrelated-local-fixture"},
	} {
		result, err := legacydelivery.StoreDeploymentGlobalParameter(ctx, tx, "", "fixture", legacydelivery.DeploymentGlobalParameter{
			App: record.app, Key: record.key, Value: &record.value, Encrypt: new(true),
		}, credential)
		if err != nil || result.Code != "200" {
			t.Fatal("failed to install a protected fixture default", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	allowed := true
	authorize := func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
		return allowed && actor == "trusted-account", nil
	}
	grantAction := func(_ context.Context, _ *sql.Tx, actor, _ string, _ bool) (bool, error) {
		return allowed && actor == "trusted-account", nil
	}
	const env, app, actor = "local-scope", "owner", "trusted-account"
	s := service{db: db, credentialKey: credential, parameterEnvironment: env, parameterApp: app}
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, StorageSources{
		CredentialKey: credential, ParameterEnvironment: env, ParameterApp: app,
		AuthorizeParameterDefaults: authorize, AuthorizeProtectedParameterDefaults: authorize,
		AuthorizeStackDeploy: grantAction,
	})
	call := appDeployFixture(t, mux)
	const steps = `[{"stepType":"updateConfig","stepName":"write","configs":[{"pid":"param-local","name":"Local","key":"local-result","type":"string","value":"${local_flag}"}]},
 {"stepType":"startStep","stepName":"end","fixture":"${local_flag}"}]`
	model := call("POST", Prefix+"/save", app, fmt.Sprintf(`{"amName":"installed","amVersion":"1","share":"N","amType":"app","defaultFlageId":"global","steps":%s}`, steps), "200").string("data")
	other := call("POST", Prefix+"/save", app, fmt.Sprintf(`{"amName":"second","amVersion":"1","share":"N","amType":"app","defaultFlageId":"global","steps":%s}`,
		strings.ReplaceAll(steps, "local_flag", "secondary_flag")), "200").string("data")
	group := func() string {
		call("POST", GroupPrefix+"/save", app, fmt.Sprintf(`{"groupName":"owned","groupVersion":"1","serviceName":"svc","microService":"svc",
 "amMembers":[{"amId":%q,"aliaName":"first"},{"amId":%q,"aliaName":"second"}]}`, model, other), "200")
		return call("POST", GroupPrefix+"/query", app, `{"groupName":"owned"}`, "200").objects("data")[0].string("id")
	}()
	deployment := fmt.Sprintf(`{"amId":%q,"jobName":"direct","regions":"default","timeOut":30}`, model)
	allowed = false
	call("POST", DeployPrefix+"/deployApp", app, deployment, "201")
	allowed = true
	direct := call("POST", DeployPrefix+"/deployApp", app, deployment, "200").string("jobId")
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	scope := DeliveryRuntimeScope{
		Action: "engineering fixture", CredentialKey: credential, Environment: env,
		EnvironmentApp: app, AuthorizeDefaults: authorize, AuthorizeProtectedDefaults: authorize,
		AuthorizeStackDeploy: grantAction,
	}
	engineer, _, err := RunDeliveryModelWithRuntime(ctx, tx, app, actor, model, "engineering model", "default", nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	override, _, err := RunDeliveryModelWithRuntime(ctx, tx, app, actor, model, "engineering mapped value", "default",
		[]map[string]any{{"name": "local_flag", "type": "string", "value": "engineering-explicit-fixture"}}, scope)
	if err != nil {
		t.Fatal(err)
	}
	groupRun, _, err := RunDeliveryGroupWithRuntime(ctx, tx, app, actor, group, "engineering group", nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	run, err := findDocument(ctx, tx, modelGroupJobFamily, groupRun, "id", app, false)
	if err != nil {
		t.Fatal(err)
	}
	members := run.objects("groupMembers")
	if len(members) != 2 {
		t.Fatal("expected two independently defaulted member jobs")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ id, key, value string }{
		{direct, "local_flag", source}, {engineer, "local_flag", source},
		{override, "local_flag", "engineering-explicit-fixture"},
		{members[0].string("jobId"), "local_flag", source}, {members[1].string("jobId"), "secondary_flag", secondary},
	} {
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		work, found, err := s.readRuntimeWork(ctx, tx, want.id, app)
		tx.Rollback()
		if err != nil || !found || work.inputs[want.key].string("value") != want.value {
			t.Fatalf("entry %s did not capture expected default %q: found=%v err=%v", want.id, want.value, found, err)
		}
	}
}
