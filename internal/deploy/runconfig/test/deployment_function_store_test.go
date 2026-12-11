package runconfig_test

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"testing"

	"hiops/internal/configcenter"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func TestDeploymentFunctionEnvironmentReadsPostgres(t *testing.T) {
	db := modelDB(t)
	_, err := db.Exec(configcenter.DictionarySchema + configcenter.UnifiedDictionarySchema + wire.ProjectSchema + preparation.PreparationSchema + store.EnvTableRenamesDDL + `
CREATE TABLE env_environments(id text PRIMARY KEY,local_deployment_parameters boolean NOT NULL);
INSERT INTO env_environments VALUES ('env-a',true);
INSERT INTO config_dictionaries(id,namespace,code,name,ext_value1) VALUES
 ('d1','platform','label','label','  abc  '),('d2','platform','blank','blank',''),('d3','platform','unset','unset',NULL),
 ('d4','platform','ref','ref','IAC_PARAM(label)'),('d5','platform','emptyRef','emptyRef','IAC_PARAM(noSuchKey)'),
 ('d6','platform','privateRef','privateRef','IAC_PARAM(private)'),('d7','platform','legacyRef','legacyRef','IAC_PARAM(legacy)'),
 ('d8','platform','sealed','sealed','` + httpx.LegacySecretPrefix + `fixture');
INSERT INTO config_dictionaries(id,namespace,code,name,ext_value1,created_at)
 VALUES ('d9','platform','newest','newest','newest row',now()+interval '1 hour');
INSERT INTO delivery_parameter_versions
 (id,key_name,key_value,appid,parameter_type,version_tag,version_time,last_updated_time,encrypt_tag) VALUES
 ('a','label','other app','owner','global','last',1,now(),NULL),
 ('b','label','first','ALL','global','last',1,now()-interval '2 days',NULL),
 ('c','label','  shared  ','ALL','global','last',1,now()-interval '1 day',NULL),
 ('d','label','old snapshot','ALL','global','saved',1,now(),NULL),
 ('e','label','not global','ALL','service','last',1,now(),NULL),
 ('f','private','fixture','ALL','global','last',1,now(),'true'),
 ('g','legacy','SM4GCM:fixture','ALL','global','last',1,now(),NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	dictionaryAllowed, globalAllowed := true, true
	s := contract.Service{
		ParameterEnvironment: "env-a", ParameterApp: "owner",
		AuthorizeDeploymentDictionary: func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
			return dictionaryAllowed && actor == "deployer", nil
		},
		AuthorizeParameterDefaults: func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
			return globalAllowed && actor == "deployer", nil
		},
	}
	scope := runconfig.DeploymentFunctionScope{Environment: "env-a", App: "owner", Actor: "deployer", StepType: "elbCreate"}
	ctx := context.Background()
	resolver := runconfig.New(s).DeploymentFunctionResolver(tx)
	check := func(current runconfig.DeploymentFunctionScope, expression, want string, problem error) {
		t.Helper()
		got, err := runconfig.ResolveDeploymentFunctionText(ctx, expression, current, resolver)
		if !errors.Is(err, problem) || got != want {
			t.Fatalf("unexpected deployment function result for %q: correct value=%t error=%v", expression, got == want, err)
		}
	}
	check(scope, "{Fn::envVal(label)}", "  abc  ", nil)
	check(scope, "{Fn::envVal()}", "newest row", nil)
	check(scope, "{Fn::envVal(blank)}", "", nil)
	check(scope, "{Fn::envVal(unset)}", "", runconfig.ErrDeploymentFunctionValue)
	check(scope, "{Fn::envVal(missing)}", "", runconfig.ErrDeploymentFunctionValue)
	check(scope, "{Fn::envVal(ref)}", "  shared  ", nil)
	check(scope, "{Fn::envVal(emptyRef)}", "", nil)
	for _, code := range []string{"privateRef", "legacyRef", "sealed"} {
		check(scope, "{Fn::envVal("+code+")}", "", runconfig.ErrDeploymentFunctionCapability)
	}
	foreign := scope
	foreign.Environment = "env-b"
	check(foreign, "{Fn::envVal(label)}", "", runconfig.ErrDeploymentFunctionCapability)
	foreign = scope
	foreign.App = "other-app"
	check(foreign, "{Fn::envVal(label)}", "", runconfig.ErrDeploymentFunctionCapability)
	foreign = scope
	foreign.Actor = "other-user"
	check(foreign, "{Fn::envVal(label)}", "", runconfig.ErrDeploymentFunctionCapability)
	dictionaryAllowed = false
	check(scope, "{Fn::envVal(label)}", "", runconfig.ErrDeploymentFunctionCapability)
	dictionaryAllowed, globalAllowed = true, false
	check(scope, "{Fn::envVal(label)}", "  abc  ", nil)
	check(scope, "{Fn::envVal(ref)}", "", runconfig.ErrDeploymentFunctionCapability)
	globalAllowed = true
	if _, err := tx.Exec(`UPDATE env_environments SET local_deployment_parameters=false WHERE id='env-a'`); err != nil {
		t.Fatal(err)
	}
	check(scope, "{Fn::envVal(ref)}", "", runconfig.ErrDeploymentFunctionCapability)
	check(scope, "{Fn::envVal(label)}", "  abc  ", nil)
}
