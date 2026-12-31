package stackparams_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"hiops/internal/configcenter"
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
		for _, bad := range []string{"private-marker", "secretEncB64", "config_items", "secretValue", "encryptedValue", "password_hash", "credentialKey"} {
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
	exec(t, h.DB, `INSERT INTO config_labels(environment_id,id,name) VALUES($1,$2,$3)`, h.EnvID, id, name)
}
func item(t *testing.T, h *sampleproduct.ClusterHarness, id, l, key, value string) {
	t.Helper()
	exec(t, h.DB, `INSERT INTO config_items(environment_id,id,label_id,key,value) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(environment_id,id) DO UPDATE SET value=excluded.value,sensitive=false,secret=NULL`, h.EnvID, id, l, key, value)
}
func envValue(t *testing.T, h *sampleproduct.ClusterHarness, key, value string, sensitive bool) {
	t.Helper()
	exec(t, h.DB, `INSERT INTO config_items(environment_id,id,key,value,sensitive,secret)
 VALUES($1,$2,$2,CASE WHEN $4 THEN '' ELSE $3 END,$4,CASE WHEN $4 THEN 'x'::bytea END)
 ON CONFLICT(environment_id,id) DO UPDATE SET value=excluded.value,secret=excluded.secret,sensitive=excluded.sensitive,revision=config_items.revision+1`, h.EnvID, key, value, sensitive)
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
	out := obj{"templateId": in.TemplateID, "templateVersion": in.TemplateVersion, "templateRevision": in.TemplateRevision,
		"serviceName": in.ServiceName, "parameterSourceRevision": p.ParameterSourceRevision, "configLabelIds": in.ConfigLabelIDs, "name": "example", "parameters": values}
	if in.TemplateKind != "" {
		out["templateKind"] = in.TemplateKind
	}
	return out
}
func count(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	var s string
	err := h.DB.QueryRow(`SELECT jsonb_build_array((SELECT count(*) FROM deploy_stacks),(SELECT count(*) FROM exec_runs),
 (SELECT count(*) FROM audit_env_events WHERE action='deploy.stack.create' AND outcome='success'),
 (SELECT count(*) FROM ops_jobs),(SELECT count(*) FROM api_idempotency_keys))::text`).Scan(&s)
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
	item(t, h, "r1", "L1", "region", "east")
	item(t, h, "r2", "L2", "region", "west")
	item(t, h, "node", "L1", "nodes", "node1;node2")
	item(t, h, "skip", "L1", "unrelated", "private-marker")
	envValue(t, h, "region", "global", false)
	envValue(t, h, "enabled", "false", false)
	envValue(t, h, "nodes", "a;b c", false)
	envValue(t, h, "local.cfg", "dot", false)
	envValue(t, h, "local-cfg", "dash", false)
	before := count(t, h)
	g := read(t, h, in)
	expect(t, g, "enabled", "environment", "false")
	expect(t, g, "region", "environment", "global")
	expect(t, g, "nodes", "environment", "a,b,c")
	expect(t, g, "local_cfg", "missing", "")
	exec(t, h.DB, `INSERT INTO config_items(environment_id,id,service_name,key,value) VALUES($1,'s-region','orders','region','near'), ($1,'s-port','orders','port','8010'),($1,'t-port','other','port','9090')`, h.EnvID)
	in.ServiceName = "orders"
	svc := read(t, h, in)
	expect(t, svc, "port", "service", "8010")
	expect(t, svc, "region", "service", "near")
	expect(t, svc, "enabled", "environment", "false")
	if g.ParameterSourceRevision == svc.ParameterSourceRevision {
		t.Fatal("service was not bound")
	}
	in.ConfigLabelIDs = []string{"L1"}
	in.ManualKeys = []string{"enabled"}
	a := read(t, h, in)
	expect(t, a, "enabled", "manual", "")
	expect(t, a, "region", "label", "east")
	expect(t, a, "port", "service", "8010")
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
	t.Log("evidence manual keys without values, two-label conflict in either order, scoped host list, exact spelling and service fallback under a label")
}

func TestStackSourcesProtectedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	in := ordinary(t, h)
	label(t, h, "L1", "bound")
	in.ConfigLabelIDs = []string{"L1"}
	before := count(t, h)
	item(t, h, "p", "L1", "region", "private-marker")
	exec(t, h.DB, `UPDATE config_items SET sensitive=true,secret='x',value='' WHERE id='p'`)
	expect(t, read(t, h, in), "region", "conflict", "")
	item(t, h, "p", "L1", "region", "AESGCM:private-marker")
	expect(t, read(t, h, in), "region", "conflict", "")
	for _, prefix := range []string{recordformat.V1().Envelope.Parameter, "hiops:v27:"} {
		item(t, h, "p", "L1", "region", prefix+"private-marker")
		expect(t, read(t, h, in), "region", "conflict", "")
	}
	in.ConfigLabelIDs = []string{}
	envValue(t, h, "region", "private-marker", true)
	envValue(t, h, "enabled", "not-bool", false)
	p := read(t, h, in)
	expect(t, p, "region", "conflict", "")
	expect(t, p, "enabled", "conflict", "")
	for _, prefix := range []string{"hiops:v1:", recordformat.V1().Envelope.Parameter, "hiops:v27:"} {
		envValue(t, h, "region", prefix+"private-marker", false)
		expect(t, read(t, h, in), "region", "conflict", "")
	}
	if before != count(t, h) {
		t.Fatal("protected preview wrote data")
	}
	protected := seed(t, h, []obj{{"key": "hidden", "type": "string", "sensitive": true, "defaultValue": "private-marker"}})
	expect(t, read(t, h, protected), "hidden", "conflict", "")
	protected.ManualKeys = []string{"hidden"}
	expect(t, read(t, h, protected), "hidden", "conflict", "")
	t.Log("evidence sensitive and encrypted values, malformed globals and sensitive template defaults unavailable without substitution")
}

func TestStackSourcesSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	in := ordinary(t, h)
	label(t, h, "one", "one")
	in.ConfigLabelIDs = []string{"one"}
	p := read(t, h, in)
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := configcenter.LockChanges(t.Context(), tx, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO config_items(environment_id,id,key,value) VALUES($1,'pending','pending','x')`, h.EnvID); err != nil {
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
	// 切换到同值的服务，或同值更新后仍须重新确认。
	in.ServiceName = "orders"
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
	in.ServiceName = ""
	envValue(t, h, "region", "east", false)
	p = read(t, h, in)
	expect(t, p, "region", "environment", "east")
	envValue(t, h, "region", "east", false)
	call(t, h, "POST", stacks(h), submit(in, p, obj{}), 409, nil, nil)
}
