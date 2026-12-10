package parameter_test

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"hiops/internal/store"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
	"hiops/internal/testkit"
)

func templateParameterCiphertext(t *testing.T, credential, scope, value string) string {
	t.Helper()
	sealed, err := keyring.SealCredential(credential, scope, value)
	if err != nil {
		t.Fatal(err)
	}
	return wire.ProtectedGlobalPrefix + base64.RawStdEncoding.EncodeToString(sealed)
}

func TestResolveTemplateServiceSnapshot(t *testing.T) {
	credential := strings.Repeat("34", 32)
	const encryptedValue = "synthetic-protected-parameter"
	protected := templateParameterCiphertext(t, credential, "service/STACK-A/Token", encryptedValue)
	tag := "0" // Stored ciphertext carries sensitivity even with an unset or stale marker.
	snapshot := wire.TemplateServiceSnapshot{
		{Name: "spec@ResourceCPU", Mapping: "stack-a", StoredValue: "100m"},
		{Name: "Token", Mapping: "STACK-A", StoredValue: protected, EncryptTag: &tag},
		{Name: "Blank", Mapping: "stack-a", EncryptTag: &tag},
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil || strings.Contains(string(encoded), encryptedValue) {
		t.Fatal("snapshot serialization failed or included a protected value", err)
	}
	var restored wire.TemplateServiceSnapshot
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	values, err := parameter.ResolveTemplateServiceParameters(restored, credential)
	want := []wire.NamedTemplateValue{
		{Name: "spec@ResourceCPU", TemplateValue: wire.TemplateValue{Value: "100m"}},
		{Name: "Token", TemplateValue: wire.TemplateValue{Value: encryptedValue, Sensitive: true}},
		{Name: "Blank"},
	}
	if err != nil || !slices.Equal(values, want) {
		t.Fatal("restored values lost order, blank, or sensitivity", err)
	}
	restored[1].Mapping = "stack-a"
	if _, err := parameter.ResolveTemplateServiceParameters(restored, credential); err == nil {
		t.Fatal("encrypted value opened under a different original mapping")
	}
	legacyTag := "1"
	if _, err := parameter.ResolveTemplateServiceParameters(wire.TemplateServiceSnapshot{{Name: "Token", Mapping: "stack-a", EncryptTag: &legacyTag}}, credential); err == nil {
		t.Fatal("historical encrypted marker was treated as an ordinary blank")
	}
	if empty, err := parameter.ResolveTemplateServiceParameters(nil, ""); err != nil || empty == nil || len(empty) != 0 {
		t.Fatal("empty snapshot requires no credential and resolves to an empty list", err)
	}
}

func TestEngineeringTemplateParameterSnapshotsAndLiveValues(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(wire.ProjectSchema + preparation.CatalogSchema + wire.LogSchema + preparation.PreparationSchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	const app = "fixture-app"
	const token = "synthetic-mapped-token"
	const globalToken = "synthetic-global-token"
	credential := strings.Repeat("35", 32)
	sealedService := templateParameterCiphertext(t, credential, "service/STACK-A/Token", token)
	sealedGlobal := templateParameterCiphertext(t, credential, app+"/GlobalToken", globalToken)
	if _, err := db.Exec(`INSERT INTO delivery_service_specifications
 (id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply) VALUES
 ('spec-local','b','fixture-app','stack-a','Web','100m','500m','200Mi','500Mi',2),
 ('spec-other','a','other-app','stack-a','Web','3','4','4Gi','5Gi',5)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO delivery_parameter_versions
 (id,key_name,key_value,parameter_type,appid,mapping,version_tag,version_time,last_updated_time,encrypt_tag) VALUES
 ('spec-shadow','spec@WebCPU','old format','service','fixture-app','STACK-A','last',1,'2025-01-08','1'),
 ('token','Token',$1,'service','fixture-app','STACK-A','last',1,'2025-01-06','1'),
 ('port-a','route.port','accepted-a','service','fixture-app','stack-a','last',1,'2025-01-04',NULL),
 ('port-b','route.port','accepted-b','service','fixture-app','STACK-B','last',1,'2025-01-05',NULL),
 ('blank','Blank',NULL,'service','fixture-app','stack-a','last',1,'2025-01-03',NULL),
 ('case-alias','ROUTE.Port','case-alias','service','fixture-app','stack-a','last',1,'2025-01-02',NULL),
 ('foreign','Outside','old format','service','other-app','stack-a','last',1,'2025-01-09','1'),
 ('archive','Archived','archived','service','fixture-app','stack-a','project',1,'2025-01-09',NULL),
 ('global-exact','route.port','global-exact','global','fixture-app',NULL,'last',1,'2025-01-07',NULL),
 ('global-alias','route-port','global-alias','global','fixture-app',NULL,'last',1,'2025-01-07',NULL),
 ('global-token','GlobalToken',$2,'global','fixture-app',NULL,'last',1,'2025-01-07','1'),
 ('global-foreign','ForeignGlobal','old format','global','other-app',NULL,'last',1,'2025-01-07','1')`, sealedService, sealedGlobal); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	accept, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer accept.Rollback()
	captured, err := parameter.CaptureTemplateServiceParameters(ctx, accept, app, []string{"StAcK-A", "stack-a", "STACK-B", "missing", ""})
	if err != nil {
		t.Fatal(err)
	}
	if err := accept.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(captured) != 5 || captured["missing"] == nil || len(captured["missing"]) != 0 || captured[""] == nil || len(captured[""]) != 0 {
		t.Fatal("missing and blank mappings must have explicit empty snapshots")
	}
	names := make([]string, 0, len(captured["StAcK-A"]))
	for _, entry := range captured["StAcK-A"] {
		names = append(names, entry.Name)
	}
	wantNames := []string{"spec@WebCPU", "spec@WebCPULimit", "spec@WebMemory", "spec@WebMemoryLimit", "spec@WebReplicas", "Token", "route.port", "Blank"}
	if !slices.Equal(names, wantNames) || !slices.EqualFunc(captured["StAcK-A"], captured["stack-a"], func(a, b wire.TemplateServiceSnapshotEntry) bool {
		return a.Name == b.Name && a.Mapping == b.Mapping && a.StoredValue == b.StoredValue && a.EncryptTag == b.EncryptTag
	}) {
		t.Fatal("capture lost source ordering, original names, or mapping aliases")
	}
	if entries := captured["STACK-B"]; len(entries) != 1 || entries[0].Name != "route.port" || entries[0].StoredValue != "accepted-b" {
		t.Fatal("unrelated mapping removed or replaced selected values")
	}
	entry := captured["StAcK-A"][5]
	if entry.Mapping != "STACK-A" || entry.EncryptTag == nil || *entry.EncryptTag != "1" || entry.StoredValue != sealedService || captured["StAcK-A"][0].EncryptTag != nil {
		t.Fatal("capture failed to preserve the stored representation")
	}
	if _, err := db.Exec(`UPDATE delivery_service_specifications SET cpu_apply='200m' WHERE id='spec-local';
 UPDATE delivery_parameter_versions SET key_value='worker-b' WHERE id='port-b';
 UPDATE delivery_parameter_versions SET key_value='worker-global' WHERE id='global-alias';
 DELETE FROM delivery_parameter_versions WHERE id='token'`); err != nil {
		t.Fatal(err)
	}
	service, err := parameter.ResolveTemplateServiceParameters(captured["stack-a"], credential)
	if err != nil || len(service) != len(wantNames) || service[0].Value != "100m" || service[5].Value != token || !service[5].Sensitive || service[6].Value != "accepted-a" || service[7].Value != "" {
		t.Fatal("captured mapping changed after its sources were edited", err)
	}
	worker, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Rollback()
	globals, err := parameter.ReadTemplateGlobalValues(ctx, worker, app, credential)
	if err != nil || len(globals) != 3 || globals["route-port"].Value != "worker-global" || globals["route.port"].Value != "global-exact" || globals["GlobalToken"] != (wire.TemplateValue{Value: globalToken, Sensitive: true}) {
		t.Fatal("IaC globals lost current value, application scope, or sensitivity", err)
	}
	application, err := parameter.ReadTemplateApplicationValues(ctx, worker, app, credential)
	if err != nil {
		t.Fatal(err)
	}
	appNames := make([]string, 0, len(application))
	normalized := map[string]wire.TemplateValue{}
	normalize := strings.NewReplacer(".", "_", "-", "_")
	for _, value := range application {
		appNames = append(appNames, value.Name)
		normalized[normalize.Replace(value.Name)] = value.TemplateValue
	}
	wantAppNames := []string{"spec@WebCPU", "spec@WebCPULimit", "spec@WebMemory", "spec@WebMemoryLimit", "spec@WebReplicas", "route.port", "Blank", "ROUTE.Port", "GlobalToken", "route-port"}
	if !slices.Equal(appNames, wantAppNames) || application[0].Value != "200m" || application[5].Value != "worker-b" || normalized["route_port"].Value != "worker-global" || normalized["ROUTE_Port"].Value != "case-alias" || normalized["GlobalToken"] != (wire.TemplateValue{Value: globalToken, Sensitive: true}) {
		t.Fatal("AppDeploy values lost current inputs, original key priority, or ordered normalized overrides")
	}
}
