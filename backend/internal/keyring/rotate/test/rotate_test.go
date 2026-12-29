package rotate_test

import (
	"encoding/base64"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/site"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/environment"
	"hiops/internal/environment/dbconn"
	"hiops/internal/environment/filestore"
	"hiops/internal/iam/sso"
	"hiops/internal/iam/totp"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/notification"
	"hiops/internal/ops"
	"hiops/internal/recordformat"
	"hiops/internal/testkit"
)

// One value of every sealed column is written with the old key. After the
// rotation all of them open with the new key alone.
func TestEverySealedColumnRotatesPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Platform(t)
	env := testkit.AddEnvironment(t, db, "east")
	oldKey, newKey := randomKey(t), randomKey(t)
	before, _ := connectionRing(t, "old", map[string]string{"old": oldKey})
	_, both := connectionRing(t, "new", map[string]string{"old": oldKey, "new": newKey})
	after, fresh := connectionRing(t, "new", map[string]string{"new": newKey})
	for _, q := range []string{
		`INSERT INTO iam_users(id,username,name,password_hash) VALUES('u1','u1','u1','x')`,
		`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status) VALUES('proj','east','proj','prod','deploy','draft')`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.ExecContext(ctx, `INSERT INTO config_files(id,application,file_name,current_version) VALUES('f1','g','app.conf',1)`); err != nil {
		t.Fatal(err)
	}
	registry := environment.EnvRegistryConfiguration{URL: "https://registry.invalid", Namespace: "ns", TokenRealm: "realm", Mode: "basic", CACertPEM: "ca", AllowInsecureHTTP: true}
	bytea := func(sealed []byte) any { return sealed }
	plain := func(sealed []byte) any { return base64.StdEncoding.EncodeToString(sealed) }
	marked := func(sealed []byte) any { return "sealed:" + base64.StdEncoding.EncodeToString(sealed) }
	param := func(sealed []byte) any {
		return recordformat.ParameterPrefix + base64.RawStdEncoding.EncodeToString(sealed)
	}
	fixtures := map[string]struct {
		owner  string
		form   func([]byte) any
		insert string
	}{
		"env_registries.sealed_credentials": {environment.RegistrySecretOwner("east", registry), bytea,
			`INSERT INTO env_registries(environment_id,registry_url,registry_namespace,token_realm,auth_mode,ca_cert_pem,allow_insecure_http,sealed_credentials,revision)
 VALUES('east','https://registry.invalid','ns','realm','basic','ca',true,$1,1)`},
		"env_integrations.secret_enc": {environment.IntegrationSecretOwner("east", "k8s_cluster"), bytea,
			`INSERT INTO env_integrations(scope,kind,secret_enc) VALUES('east','k8s_cluster',$1)`},
		"env_file_stores.sealed": {filestore.SecretOwner("s1", "east", "https://s3.invalid", "files", "r1"), bytea,
			`INSERT INTO env_file_stores(id,environment_id,name,revision,endpoint,bucket,region,sealed) VALUES('s1','east','files',1,'https://s3.invalid','files','r1',$1)`},
		"env_database_connections.sealed": {dbconn.SecretOwner("east", "db1", "orders", "orders_db", "3"), bytea,
			`INSERT INTO env_database_connections(id,environment_id,name,dbname,sealed,revision,updated_by) VALUES('db1','east','orders','orders_db',$1,3,'u1')`},
		"iam_sso_providers.secret_ciphertext": {sso.SecretOwner("oidc"), bytea,
			`INSERT INTO iam_sso_providers(id,kind,secret_ciphertext) VALUES('sso','oidc',$1)`},
		"iam_mfa.secret_ciphertext": {totp.SecretOwner("u1"), bytea,
			`INSERT INTO iam_mfa(user_id,secret_ciphertext) VALUES('u1',$1)`},
		"node_agents.script_signing_key_enc": {ops.ScriptKeyOwner("n1"), bytea,
			`INSERT INTO node_agents(id,environment_id,name,address,token_hash,script_signing_key_enc) VALUES('n1','east','n1','10.0.0.1','h1',$1)`},
		"node_agents.script_signing_key_prev_enc": {ops.PreviousScriptKeyOwner("n2"), bytea,
			`INSERT INTO node_agents(id,environment_id,name,address,token_hash,script_signing_key_prev_enc) VALUES('n2','east','n2','10.0.0.2','h2',$1)`},
		"notification_channels.url_enc": {notification.URLOwner("c1"), bytea,
			`INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes,url_enc) VALUES('c1','c1','c1','webhook',false,'{task}',$1)`},
		"notification_channels.signing_enc": {notification.SigningOwner("c2"), bytea,
			`INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes,signing_enc) VALUES('c2','c2','c2','webhook',false,'{task}',$1)`},
		"delivery_site_param_values.value_text": {site.ParamSecretOwner("east", "prod", "environment", "", "DB_PASSWORD"), marked,
			`INSERT INTO delivery_site_param_values(id,environment_id,product,param_key,value_text,sensitive) VALUES('p1','east','prod','DB_PASSWORD',$1,true)`},
		"delivery_v2_param_snapshots.values_enc": {site.SnapshotSecretOwner("s1"), marked,
			`INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc) VALUES('s1','proj','d',$1)`},
		"deploy_template_passwords.sealed": {deployapi.PasswordOwner("east", "tpl", "digest"), bytea,
			`INSERT INTO deploy_template_passwords(id,template_id,step_digest,sealed) VALUES('pw1','tpl','digest',$1)`},
		"env_api_call_rules.credentials_encrypted": {apicall.RuleSecretOwner("east", "r1"), plain,
			`INSERT INTO env_api_call_rules(id,name,https_prefix,auth_type,credentials_encrypted) VALUES('r1','r1','https://api.invalid/','bearer',$1)`},
		"delivery_parameters.key_value": {parameter.SecretOwner("service", "east", "orders", "DB_PASSWORD"), param,
			`INSERT INTO delivery_parameters(id,key_name,key_value,sensitive,parameter_type,appid,mapping) VALUES('v1','DB_PASSWORD',$1,true,'service','east','orders')`},
		"config_items.secret": {configcenter.ItemSecretOwner("east", "i1"), bytea,
			`INSERT INTO config_items(id,key,sensitive,secret) VALUES('i1','K',true,$1)`},
		"config_file_revisions.contents": {configcenter.FileSecretOwner("f1"), bytea,
			`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('f1',1,'f1:1',$1,'sealed')`},
	}
	for name, f := range fixtures {
		sealed, err := keyring.SealCredential(before, f.owner, "secret of "+name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.ExecContext(ctx, f.insert, f.form(sealed)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Values that are not sealed are not touched.
	for _, q := range []string{
		`INSERT INTO delivery_site_param_values(id,environment_id,product,param_key,value_text) VALUES('p2','east','prod','PORT','8080')`,
		`INSERT INTO delivery_parameters(id,key_name,key_value,parameter_type,appid) VALUES('v2','PORT','8080','global','east')`,
		`INSERT INTO config_items(id,key,value) VALUES('i2','PORT','8080')`,
	} {
		if _, err := env.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	names := slices.Sorted(maps.Keys(fixtures))
	perColumn := func(stores []rotate.StoreCount, count func(rotate.StoreCount) int64) {
		t.Helper()
		var seen []string
		for _, s := range stores {
			if n := count(s); n == 1 {
				seen = append(seen, s.Store)
			} else if n != 0 || s.Scope != "env:main" {
				t.Errorf("%s %s: %d values, want 1", s.Scope, s.Store, n)
			}
		}
		slices.Sort(seen)
		if !slices.Equal(seen, names) {
			t.Fatalf("columns differ\n got %v\nwant %v", seen, names)
		}
	}
	all := int64(len(fixtures))
	if v, err := rotate.VerifyAll(ctx, db, fresh); err != nil || v.Failed != all || v.OK() {
		t.Fatalf("before the rotation: err=%v report=%+v", err, v)
	}
	if v, err := rotate.VerifyAll(ctx, db, both); err != nil || v.Old != all || !v.OK() {
		t.Fatalf("with both keys: err=%v report=%+v", err, v)
	}
	r, err := rotate.RotateAll(ctx, db, both, 1)
	if err != nil || r.TotalRotated != all {
		t.Fatalf("rotation: err=%v report=%+v", err, r)
	}
	perColumn(r.Stores, func(s rotate.StoreCount) int64 { return s.Rotated })
	v, err := rotate.VerifyAll(ctx, db, fresh)
	if err != nil || v.Active != all || v.Old != 0 || !v.OK() {
		t.Fatalf("after the rotation: err=%v report=%+v", err, v)
	}
	perColumn(v.Stores, func(s rotate.StoreCount) int64 { return s.Active })
	if r, err := rotate.RotateAll(ctx, db, both, 1); err != nil || r.TotalRotated != 0 {
		t.Fatalf("second rotation: err=%v rotated=%d", err, r.TotalRotated)
	}
	// 遗漏标记的非空敏感参数也必须报错，不能被轮换检查漏掉。
	if _, err := db.ExecContext(ctx, `UPDATE delivery_site_param_values SET value_text='unsealed' WHERE id='p1'`); err != nil {
		t.Fatal(err)
	}
	if v, err := rotate.VerifyAll(ctx, db, fresh); err != nil || v.Failed != 1 || v.OK() {
		t.Errorf("malformed parameter not reported: err=%v failed=%d", err, v.Failed)
	}
	var raw []byte
	if err := env.QueryRowContext(ctx, `SELECT secret FROM config_items WHERE id='i1'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if got, err := keyring.OpenCredential(after, configcenter.ItemSecretOwner("east", "i1"), raw); err != nil || got != "secret of config_items.secret" {
		t.Fatalf("wrong value after the rotation: %q %v", got, err)
	}
}

// Everything that seals a value is either rotated or short-lived work. A new
// place that seals values has to be added to one of the two lists.
func TestEverySealingFileIsKnown(t *testing.T) {
	rotated := []string{
		"configcenter/items.go", "delivery/parameter/api_v1.go", "delivery/site/planning.go",
		"deploy/api/step_wire.go", "deploy/apicall/rules.go", "environment/dbconn/connection.go", "environment/filestore/http.go", "environment/integrations_k8s.go", "environment/integrations_store.go",
		"environment/system_registry.go", "iam/auth_policy.go", "iam/sso/sso.go", "iam/totp/totp.go", "notification/channels.go", "ops/script_signing_key.go",
	}
	inFlight := []string{"deploy/apicall/platform_scope.go", "deploy/configupdate/rows.go", "ops/collect/frames/frames.go"}
	call := regexp.MustCompile(`\.(SealCredential|SealBytes|SealSecret|sealSecret)\(`)
	var found []string
	root := filepath.Join("..", "..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.Contains(path, "/test/") || strings.Contains(path, "/testkit/") {
			return err
		}
		src, err := os.ReadFile(path)
		if err == nil && call.Match(src) {
			rel, _ := filepath.Rel(root, path)
			found = append(found, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	known := slices.Sorted(slices.Values(slices.Concat(rotated, inFlight)))
	slices.Sort(found)
	if !slices.Equal(found, known) {
		t.Fatalf("files that seal values changed: add the column to sealedColumns, or the work to inFlight\n got %v\nwant %v", found, known)
	}
}
