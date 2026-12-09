package deploy

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/httpx"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery"
)

func TestDeploymentFunctionEnvironmentReadsPostgres(t *testing.T) {
	db := modelDB(t)
	_, err := db.Exec(configcenter.DictionarySchema + configcenter.UnifiedDictionarySchema + delivery.Schema + delivery.PreparationSchema + `
CREATE TABLE projects(id text PRIMARY KEY,local_deployment_parameters boolean NOT NULL);
INSERT INTO projects VALUES ('env-a',true);
INSERT INTO config_dictionaries(id,namespace,code,name,ext_value1) VALUES
 ('d1','platform','label','label','  abc  '),('d2','platform','blank','blank',''),('d3','platform','unset','unset',NULL),
 ('d4','platform','ref','ref','IAC_PARAM(label)'),('d5','platform','emptyRef','emptyRef','IAC_PARAM(noSuchKey)'),
 ('d6','platform','privateRef','privateRef','IAC_PARAM(private)'),('d7','platform','legacyRef','legacyRef','IAC_PARAM(legacy)'),
 ('d8','platform','sealed','sealed','` + httpx.LegacySecretPrefix + `fixture');
INSERT INTO config_dictionaries(id,namespace,code,name,ext_value1,created_at)
 VALUES ('d9','platform','newest','newest','newest row',now()+interval '1 hour');
INSERT INTO legacy_deploy_parameter_version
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
	s := service{
		parameterEnvironment: "env-a", parameterApp: "owner",
		authorizeDeploymentDictionary: func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
			return dictionaryAllowed && actor == "deployer", nil
		},
		authorizeParameterDefaults: func(_ context.Context, _ *sql.Tx, actor string) (bool, error) {
			return globalAllowed && actor == "deployer", nil
		},
	}
	scope := DeploymentFunctionScope{Environment: "env-a", App: "owner", Actor: "deployer", StepType: "elbCreate"}
	ctx := context.Background()
	resolver := s.deploymentFunctionResolver(tx)
	check := func(current DeploymentFunctionScope, expression, want string, problem error) {
		t.Helper()
		got, err := resolveDeploymentFunctionText(ctx, expression, current, resolver)
		if !errors.Is(err, problem) || got != want {
			t.Fatalf("unexpected deployment function result for %q: correct value=%t error=%v", expression, got == want, err)
		}
	}
	check(scope, "{Fn::envVal(label)}", "  abc  ", nil)
	check(scope, "{Fn::envVal()}", "newest row", nil)
	check(scope, "{Fn::envVal(blank)}", "", nil)
	check(scope, "{Fn::envVal(unset)}", "", errDeploymentFunctionValue)
	check(scope, "{Fn::envVal(missing)}", "", errDeploymentFunctionValue)
	check(scope, "{Fn::envVal(ref)}", "  shared  ", nil)
	check(scope, "{Fn::envVal(emptyRef)}", "", nil)
	for _, code := range []string{"privateRef", "legacyRef", "sealed"} {
		check(scope, "{Fn::envVal("+code+")}", "", errDeploymentFunctionCapability)
	}
	foreign := scope
	foreign.Environment = "env-b"
	check(foreign, "{Fn::envVal(label)}", "", errDeploymentFunctionCapability)
	foreign = scope
	foreign.App = "other-app"
	check(foreign, "{Fn::envVal(label)}", "", errDeploymentFunctionCapability)
	foreign = scope
	foreign.Actor = "other-user"
	check(foreign, "{Fn::envVal(label)}", "", errDeploymentFunctionCapability)
	dictionaryAllowed = false
	check(scope, "{Fn::envVal(label)}", "", errDeploymentFunctionCapability)
	dictionaryAllowed, globalAllowed = true, false
	check(scope, "{Fn::envVal(label)}", "  abc  ", nil)
	check(scope, "{Fn::envVal(ref)}", "", errDeploymentFunctionCapability)
	globalAllowed = true
	if _, err := tx.Exec(`UPDATE projects SET local_deployment_parameters=false WHERE id='env-a'`); err != nil {
		t.Fatal(err)
	}
	check(scope, "{Fn::envVal(ref)}", "", errDeploymentFunctionCapability)
	check(scope, "{Fn::envVal(label)}", "  abc  ", nil)
}
