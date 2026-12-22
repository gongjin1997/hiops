package stackparams_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"hiops/internal/testkit/sampleproduct"
)

type obj = map[string]any
type selection = stackparams.StackParameterPreviewRequest
type preview = stackparams.StackParameterPreview

func base(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID + "/deploy"
}
func stacks(h *sampleproduct.ClusterHarness) string   { return base(h) + "/stacks" }
func endpoint(h *sampleproduct.ClusterHarness) string { return stacks(h) + "/parameter-preview" }

func exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}
func call(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, in any, status int, out any, headers map[string]string) []byte {
	t.Helper()
	res := h.DoRaw(method, path, in, headers)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status {
		var e httpx.ErrorEnvelope
		_ = json.Unmarshal(data, &e)
		t.Fatalf("HTTP %s got %d want %d code %s", method, res.StatusCode, status, e.Error.Code)
	}
	if strings.HasSuffix(path, "parameter-preview") && status == 200 && !strings.Contains(res.Header.Get("Cache-Control"), "no-store") {
		t.Fatal("cacheable preview")
	}
	if !strings.HasSuffix(path, "templates") {
		for _, bad := range []string{"private-marker", "secretEncB64", "config_items", "delivery_parameter_versions", "secretValue", "encryptedValue", "password_hash", "credentialKey"} {
			if bytes.Contains(data, []byte(bad)) {
				t.Fatal("sensitive data in response")
			}
		}
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		t.Fatal("bad JSON")
	}
	return data
}

func seed(t *testing.T, h *sampleproduct.ClusterHarness, params []obj) selection {
	t.Helper()
	tpl := obj{"name": "fixture", "version": "v1", "steps": []obj{{"key": "s", "type": "startStep", "name": "start"}}, "parameters": params}
	var saved struct{ ID, Revision, Version string }
	call(t, h, "POST", base(h)+"/templates", tpl, 201, &saved, nil)
	return selection{TemplateID: saved.ID, TemplateVersion: saved.Version, TemplateRevision: saved.Revision, ConfigLabelIDs: []string{}, ManualKeys: []string{}}
}
func ordinary(t *testing.T, h *sampleproduct.ClusterHarness) selection {
	return seed(t, h, []obj{
		{"key": "enabled", "type": "bool", "defaultValue": "true"},
		{"key": "region", "type": "string", "required": true, "defaultValue": "default"},
		{"key": "port", "type": "string", "defaultValue": "80"},
		{"key": "nodes", "type": "host"},
		{"key": "local_cfg", "type": "string"},
	})
}
func label(t *testing.T, h *sampleproduct.ClusterHarness, id, name string) {
	t.Helper()
	exec(t, h.EnvDB(), `INSERT INTO config_labels(id,payload) VALUES($1,jsonb_build_object('id',$1::text,'name',$2::text,'appId',$3::text,'envId',$4::text))`, id, name, h.EnvServer().LegacyAppID(), h.EnvID)
}
func item(t *testing.T, h *sampleproduct.ClusterHarness, id, l, key, kind, value string) {
	t.Helper()
	b, _ := json.Marshal(obj{"id": id, "paramsId": id, "appId": h.EnvServer().LegacyAppID(), "envId": h.EnvID, "key": key, "name": key, "confId": l, "labelId": l, "type": kind, "sensitive": false, "value": value})
	exec(t, h.EnvDB(), `INSERT INTO config_items(id,payload) VALUES($1,$2::jsonb) ON CONFLICT(id) DO UPDATE SET payload=excluded.payload`, id, string(b))
}
func global(t *testing.T, h *sampleproduct.ClusterHarness, key, value, encrypt string) {
	t.Helper()
	exec(t, h.EnvDB(), `INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,appid,version_tag,version_time,encrypt_tag)
 VALUES($1,$1,$2,'global',$3,'last',1,$4) ON CONFLICT(id) DO UPDATE SET key_value=excluded.key_value,encrypt_tag=excluded.encrypt_tag`, key, value, h.EnvServer().LegacyAppID(), encrypt)
}
func local(t *testing.T, h *sampleproduct.ClusterHarness, on bool) {
	exec(t, h.DB, `UPDATE env_environments SET local_deployment_parameters=$1 WHERE id=$2`, on, h.EnvID)
}
func read(t *testing.T, h *sampleproduct.ClusterHarness, in selection) preview {
	t.Helper()
	var p preview
	raw := call(t, h, "POST", endpoint(h), in, 200, &p, nil)
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || p.TemplateRevision != in.TemplateRevision || p.ParameterSourceRevision == "" || p.Items == nil {
		t.Fatal("invalid preview")
	}
	return p
}
func submit(in selection, p preview, values obj) obj {
	return obj{"templateId": in.TemplateID, "templateVersion": in.TemplateVersion, "templateRevision": in.TemplateRevision,
		"parameterSourceRevision": p.ParameterSourceRevision, "configLabelIds": in.ConfigLabelIDs, "name": "example", "parameters": values}
}
func count(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	var s string
	err := h.EnvDB().QueryRow(`SELECT jsonb_build_array((SELECT count(*) FROM deploy_stacks),(SELECT count(*) FROM exec_runs),
 (SELECT count(*) FROM audit_env_events WHERE action='deploy.stack.create' AND outcome='success'),
 (SELECT count(*) FROM ops_basic_jobs),(SELECT count(*) FROM api_idempotency_keys))::text`).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func expect(t *testing.T, p preview, key, source, value string) {
	t.Helper()
	for _, it := range p.Items {
		if it.Key != key {
			continue
		}
		if it.Source != source || it.Value != value || it.Missing != (source == "missing" || source == "conflict") || (it.Issue != "") != (source == "conflict") {
			t.Fatal("incorrect projection for", key, it.Source)
		}
		if (source == "label") != (it.LabelID != "" && it.LabelName != "") {
			t.Fatal("label projection")
		}
		return
	}
	t.Fatal("missing key", key)
}

func TestStackSourcesPrecedencePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	in := ordinary(t, h)
	label(t, h, "L1", "一组")
	label(t, h, "L2", "二组")
	item(t, h, "r1", "L1", "region", "string", "east")
	item(t, h, "r2", "L2", "region", "string", "west")
	item(t, h, "node", "L1", "nodes", "hosts", `["node1","node2"]`)
	item(t, h, "skip", "L1", "unrelated", "string", "private-marker")
	global(t, h, "region", "global", "0")
	global(t, h, "enabled", "false", "0")
	global(t, h, "nodes", "a;b c", "0")
	global(t, h, "local.cfg", "dot", "0")
	global(t, h, "local-cfg", "dash", "0")
	local(t, h, false)
	before := count(t, h)
	p := read(t, h, in)
	expect(t, p, "enabled", "default", "true")
	expect(t, p, "region", "default", "default")
	expect(t, p, "nodes", "missing", "")
	local(t, h, true)
	g := read(t, h, in)
	expect(t, g, "enabled", "global", "false")
	expect(t, g, "region", "global", "global")
	expect(t, g, "nodes", "global", "a,b,c")
	expect(t, g, "local_cfg", "global", "dash")
	if p.ParameterSourceRevision == g.ParameterSourceRevision {
		t.Fatal("same token across modes")
	}
	in.ConfigLabelIDs = []string{"L1"}
	in.ManualKeys = []string{"enabled"}
	a := read(t, h, in)
	expect(t, a, "enabled", "manual", "")
	expect(t, a, "region", "label", "east")
	expect(t, a, "port", "default", "80")
	expect(t, a, "nodes", "label", "node1,node2")
	expect(t, a, "local_cfg", "missing", "")
	if len(a.Items) != 5 || a.Items[1].LabelID != "L1" || a.Items[1].LabelName != "一组" {
		t.Fatal("wrong selected label")
	}
	in.ConfigLabelIDs = []string{"L1", "L2"}
	b := read(t, h, in)
	expect(t, b, "region", "conflict", "")
	in.ConfigLabelIDs = []string{"L2", "L1"}
	if read(t, h, in).ParameterSourceRevision != b.ParameterSourceRevision {
		t.Fatal("ordering chose a winner")
	}
	in.ManualKeys = []string{"region", "enabled"}
	c := read(t, h, in)
	expect(t, c, "region", "manual", "")
	if before != count(t, h) {
		t.Fatal("preview wrote data")
	}
	t.Log("evidence manual keys without values, two-label conflict in either order, scoped host list, global switch and normalized spelling, no global fallback under a label")
}

func TestStackSourcesProtectedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	in := ordinary(t, h)
	label(t, h, "L1", "bound")
	in.ConfigLabelIDs = []string{"L1"}
	before := count(t, h)
	for _, patch := range []string{
		`{"sensitive":true}`, `{"sensitive":"false"}`, `{"sensitive":null}`, `{"secretValue":"private-marker"}`, `{"secretEncB64":""}`,
		`{"type":"pwd"}`, `{"type":"json"}`, `{"type":"hosts"}`, `{"encrypt":true}`,
		`{"appId":"outside"}`, `{"appId":null}`, `{"envId":"elsewhere"}`, `{"labelId":"outside"}`, `{"confId":"outside"}`, `{"paramsId":"other"}`,
	} {
		item(t, h, "p", "L1", "region", "string", "private-marker")
		exec(t, h.EnvDB(), `UPDATE config_items SET payload=payload||$1::jsonb WHERE id='p'`, patch)
		expect(t, read(t, h, in), "region", "conflict", "")
	}
	item(t, h, "p", "L1", "region", "string", "AESGCM:private-marker")
	expect(t, read(t, h, in), "region", "conflict", "")
	for _, prefix := range []string{recordformat.V1().Envelope.Parameter, "hiops:v27:"} {
		item(t, h, "p", "L1", "region", "string", prefix+"private-marker")
		expect(t, read(t, h, in), "region", "conflict", "")
	}
	in.ConfigLabelIDs = []string{}
	local(t, h, true)
	global(t, h, "region", "private-marker", "1")
	global(t, h, "enabled", "not-bool", "0")
	p := read(t, h, in)
	expect(t, p, "region", "conflict", "")
	expect(t, p, "enabled", "conflict", "")
	for _, prefix := range []string{httpx.LegacySecretPrefix, recordformat.V1().Envelope.Parameter, "hiops:v27:"} {
		global(t, h, "region", prefix+"private-marker", "0")
		expect(t, read(t, h, in), "region", "conflict", "")
	}
	if before != count(t, h) {
		t.Fatal("protected preview wrote data")
	}
	protected := seed(t, h, []obj{{"key": "hidden", "type": "string", "sensitive": true, "defaultValue": "private-marker"}})
	expect(t, read(t, h, protected), "hidden", "conflict", "")
	protected.ManualKeys = []string{"hidden"}
	expect(t, read(t, h, protected), "hidden", "conflict", "")
	t.Log("evidence sensitive and encrypted fields, ownership aliases, malformed globals and sensitive template defaults unavailable without substitution")
}

func TestStackSourcesLegacyProtection(t *testing.T) {
	doc := obj{"stepParams": []any{obj{"name": "old", "sensitive": true}}, "declaredVars": []any{obj{"varName": "other", "encrypted": true}}, "parameters": []any{obj{"key": "safe", "sensitive": false}, obj{"key": "unknown", "sensitive": nil}}}
	denied := stackparams.ProtectedKeys(doc)
	if len(denied) != 3 || !denied["old"] || !denied["other"] || !denied["unknown"] {
		t.Fatal("lost protection")
	}
}

func TestStackSourcesSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	in := ordinary(t, h)
	label(t, h, "one", "one")
	in.ConfigLabelIDs = []string{"one"}
	p := read(t, h, in)
	tx, err := h.EnvDB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO config_items(id,payload) VALUES('pending','{}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	// A read-only preview may still see the previous committed snapshot.
	if next := read(t, h, in); next.ParameterSourceRevision != p.ParameterSourceRevision {
		t.Fatal("dirty preview")
	}
	before := count(t, h)
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	if before != count(t, h) {
		t.Fatal("concurrent write bypassed admission")
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	exec(t, h.EnvDB(), `ALTER TABLE delivery_parameter_versions RENAME TO unavailable_parameters`)
	local(t, h, false)
	in.ConfigLabelIDs = []string{}
	expect(t, read(t, h, in), "region", "default", "default")
	local(t, h, true)
	call(t, h, "POST", endpoint(h), in, 500, nil, nil)
	in.ConfigLabelIDs = []string{"one"}
	expect(t, read(t, h, in), "region", "default", "default")
	t.Log("evidence concurrent source table write causes admission conflict without waiting, disabled globals and specific labels skip global storage")
}
