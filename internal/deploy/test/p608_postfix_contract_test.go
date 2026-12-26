package deploy_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type p608PFMap = map[string]any

type p608PFErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func p608PFExecSQL(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func p608PFReadFieldErrors(t *testing.T, resp *http.Response) (int, p608PFErrorEnvelope) {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	var env p608PFErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode error envelope (HTTP %d, body=%s): %v", resp.StatusCode, string(raw), err)
	}
	return resp.StatusCode, env
}

func p608PFAssert422FieldMsg(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, headers map[string]string, wantField, wantSubstr string) {
	t.Helper()
	status, env := p608PFReadFieldErrors(t, h.DoRaw(method, path, body, headers))
	if status != http.StatusUnprocessableEntity || env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("%s %s returned HTTP %d (%s), want 422 VALIDATION_FAILED (fields=%+v)", method, path, status, env.Error.Code, env.Error.Details.Fields)
	}
	for _, f := range env.Error.Details.Fields {
		if f.Field == wantField {
			if wantSubstr != "" && !strings.Contains(f.Message, wantSubstr) {
				t.Fatalf("%s %s field %s message=%q, want substring %q", method, path, wantField, f.Message, wantSubstr)
			}
			return
		}
	}
	t.Fatalf("%s %s expected field %s (substr %q), got %+v", method, path, wantField, wantSubstr, env.Error.Details.Fields)
}

func p608PFDeploymentState(t *testing.T, db *sql.DB) string {
	t.Helper()
	var state string
	err := db.QueryRow(`SELECT jsonb_build_array(
		(SELECT count(*) FROM deploy_stacks WHERE family='dp_stack_v1'),
		(SELECT count(*) FROM exec_runs),
		(SELECT count(*) FROM exec_steps),
		(SELECT count(*) FROM exec_targets),
		(SELECT count(*) FROM exec_attempts))::text`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func p608PFCreateMemberClient(t *testing.T, h *sampleproduct.ClusterHarness, username, name, level string) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var created struct {
		Account           struct{ ID string } `json:"account"`
		TemporaryPassword string              `json:"temporaryPassword"`
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{
		"username": username,
		"name":     name,
	}, http.StatusCreated, &created)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+created.Account.ID, map[string]string{
		"level": level,
	}, http.StatusOK, nil)

	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil
	login := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{
			"username": username,
			"password": pass,
		}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = c
			case httpx.CSRFCookieName:
				member.CSRFCookie = c
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("member login failed: HTTP %d", res.StatusCode)
		}
	}
	login(created.TemporaryPassword)
	permanent := "P608PfPass9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{
		"current": created.TemporaryPassword,
		"new":     permanent,
	}, http.StatusOK, nil)
	login(permanent)
	return &member, created.Account.ID
}

func p608PFRegisterScript(t *testing.T, h *sampleproduct.ClusterHarness, name, content, execUser string, paramRules map[string]string, waitSync bool) ops.ScriptRecord {
	t.Helper()
	var rec ops.ScriptRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts", map[string]any{
		"scriptName":  name,
		"scriptDesc":  "P6-08 修后门禁脚本 " + name,
		"type":        "shell",
		"content":     content,
		"executeUser": execUser,
		"paramRules":  paramRules,
		"grade":       "ordinary",
	}, http.StatusCreated, &rec)
	if rec.Status != ops.ScriptStatusApproved {
		t.Fatalf("expected approved script, got %+v", rec)
	}
	if !waitSync {
		return rec
	}
	hosts := h.AgentNames()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var pre ops.ScriptPrecheckResult
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/scripts/precheck", map[string]any{
			"scriptId":    rec.ID,
			"targetHosts": hosts,
		}, http.StatusOK, &pre)
		if pre.Ready && len(pre.MissingNodes) == 0 {
			return rec
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for real agents to sync script %s (%s)", name, rec.ID)
	return rec
}

func p608PFDrainAdvance(t *testing.T, h *sampleproduct.ClusterHarness, runID string) {
	t.Helper()
	for range 8 {
		changed, err := h.Server.ExecutionService().AdvanceRun(t.Context(), runID)
		if err != nil {
			t.Fatalf("AdvanceRun(%s): %v", runID, err)
		}
		if !changed {
			return
		}
	}
}

func p608PFWaitStackTerminal(t *testing.T, h *sampleproduct.ClusterHarness, stackID string, timeout time.Duration) deployapi.StackRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var st deployapi.StackRecord
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+stackID, nil, http.StatusOK, &st)
		switch st.Status {
		case string(execution.StatusSucceeded), string(execution.StatusFailed), string(execution.StatusCancelled), string(execution.StatusManualIntervention):
			return st
		}
		if st.ExecutionRunID != "" {
			_, _ = h.Server.ExecutionService().AdvanceRun(t.Context(), st.ExecutionRunID)
		}
		time.Sleep(120 * time.Millisecond)
	}
	var last deployapi.StackRecord
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+stackID, nil, http.StatusOK, &last)
	t.Fatalf("stack %s did not reach terminal state within %s (last=%s)", stackID, timeout, last.Status)
	return last
}

func p608PFRegisterSyntheticAgent(t *testing.T, h *sampleproduct.ClusterHarness, host string, idx int) {
	t.Helper()
	tok := "p608pf-agent-" + host
	p608PFExecSQL(t, h.DB, `INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen)
		VALUES($1,$2,$1,$3,'staging',$4,now())`, host, h.EnvID, fmt.Sprintf("192.0.2.%d", 40+idx), store.TokenDigest(tok))
}

func p608PFAckSignedRegistry(t *testing.T, h *sampleproduct.ClusterHarness, host string, keyByte byte, digests []string) {
	t.Helper()
	envDB := h.EnvDB()
	key := bytes.Repeat([]byte{keyByte}, agentproto.ScriptSigningKeyBytes)
	tx, err := envDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := ops.BuildSignedScriptRegistryTx(t.Context(), tx, h.EnvID, h.EnvID, host, "staging", key, 1, false)
	_ = tx.Rollback()
	if err != nil {
		t.Fatalf("BuildSignedScriptRegistryTx(%s): %v", host, err)
	}
	if err := agentproto.VerifyScriptRegistry(&bundle, host, key, 1); err != nil {
		t.Fatalf("VerifyScriptRegistry(%s): %v", host, err)
	}
	signed := map[string]bool{}
	for _, entry := range bundle.Scripts {
		signed[entry.Digest] = true
	}
	for _, d := range digests {
		if !signed[d] {
			t.Fatalf("digest %s missing in signed bundle for %s", d, host)
		}
	}
	body, _ := json.Marshal(agentproto.ScriptRegistryAck{Revision: bundle.Revision, KeyVersion: 1, Digests: digests})
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.ScriptRegistryAckPath, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer p608pf-agent-"+host)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("ack %s got HTTP %d: %s", host, resp.StatusCode, string(raw))
	}
}

func p608PFClaimAgentWork(t *testing.T, h *sampleproduct.ClusterHarness, host string) *agentproto.OperationWork {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.OperationPrefix+"claim", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer p608pf-agent-"+host)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("claim %s got HTTP %d: %s", host, resp.StatusCode, string(raw))
	}
	var out struct {
		Work *agentproto.OperationWork `json:"work"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Work
}

func p608PFReportAgentResult(t *testing.T, h *sampleproduct.ClusterHarness, host string, work *agentproto.OperationWork, success bool, msg string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"success": success, "message": msg})
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.OperationPrefix+work.ID+"/result", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Node-ID", host)
	req.Header.Set("Authorization", "Bearer p608pf-agent-"+host)
	req.Header.Set("X-Lease-Token", work.Lease)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("report %s got HTTP %d: %s", host, resp.StatusCode, string(raw))
	}
}

// TestP608PostFixF1ScriptTemplateVarsAndRulesPostgres enforces the post-fix P6-08/F1 contract
// on isolated PG16 with two real hiops-agent processes:
//   - single-pass expansion of declared non-sensitive template vars at stack admission for both params & scriptParams
//   - plain literals without "${" remain unchanged and are validated against ops_scripts.param_rules at save time
//   - undeclared, sensitive (including run-group sibling sensitive override), malformed, nested, and deployment-function refs are rejected (422)
//   - expanded values failing param_rules regex and omitted required registered params are rejected at stack admission (422, zero exec_runs created)
//   - valid literals and expanded vars are physically received identically by both real nodes.
func TestP608PostFixF1ScriptTemplateVarsAndRulesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	stopSched := h.StartScheduler("p608-pf-f1-sched")
	defer stopSched()

	hosts := h.AgentNames()
	if len(hosts) != 2 {
		t.Fatalf("expected 2 real agents, got %v", hosts)
	}
	execUser := sampleproduct.CurrentOSUser(t)
	envBase := "/api/v1/environments/" + h.EnvID + "/deploy"
	envDB := h.EnvDB()
	outDir := t.TempDir()
	if err := os.Chmod(outDir, 0o755); err != nil {
		t.Fatal(err)
	}

	strictScript := fmt.Sprintf("#!/bin/sh\nset -eu\nprintf 'MARKER=%%s\\nOPT=%%s\\nHOST=%%s\\n' \"$SP608_MARKER\" \"${SP608_OPT:-}\" \"$HIOPS_HOST\" > %s/strict-${HIOPS_HOST}.txt\nprintf 'STRICT_OK:%%s' \"$SP608_MARKER\"\n", outDir)
	strictRec := p608PFRegisterScript(t, h, "p608-pf-f1-strict", strictScript, execUser, map[string]string{
		"SP608_MARKER": "^[A-Za-z0-9._-]{1,64}$",
		"SP608_OPT":    "^[A-Za-z0-9._$:,-]{0,96}$",
		"HIOPS_HOST":   "^[A-Za-z0-9._-]{1,64}$",
	}, true)

	// 1. Template-save rejection guards (strictly 422 before persisting template).
	saveGuards := []struct {
		label      string
		params     []p608PFMap
		cfg        p608PFMap
		wantField  string
		wantSubstr string
	}{
		{
			label: "mixed-formats",
			cfg: p608PFMap{
				"scriptId":     strictRec.ID,
				"execUser":     execUser,
				"hosts":        hosts,
				"params":       map[string]string{"SP608_MARKER": "ok"},
				"scriptParams": []p608PFMap{{"key": "SP608_MARKER", "value": "ok"}},
			},
			wantField:  "steps[0].config.scriptParams",
			wantSubstr: "一种脚本参数格式",
		},
		{
			label: "undeclared-script-key",
			cfg: p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    hosts,
				"params":   map[string]string{"NOT_DECLARED": "ok"},
			},
			wantField:  "steps[0].config.params",
			wantSubstr: "未在脚本中登记",
		},
		{
			label: "invalid-literal-params",
			cfg: p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    hosts,
				"params":   map[string]string{"SP608_MARKER": "bad value!"},
			},
			wantField:  "steps[0].config.params",
			wantSubstr: "参数值不符合已登记格式",
		},
		{
			label: "invalid-literal-scriptParams",
			cfg: p608PFMap{
				"scriptId":     strictRec.ID,
				"execUser":     execUser,
				"hosts":        hosts,
				"scriptParams": []p608PFMap{{"key": "SP608_MARKER", "value": "bad value!"}},
			},
			wantField:  "steps[0].config.scriptParams[0].value",
			wantSubstr: "参数值不符合已登记格式",
		},
		{
			label: "undeclared-template-var-params",
			cfg: p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    hosts,
				"params":   map[string]string{"SP608_MARKER": "${ABSENT_VAR}"},
			},
			wantField:  "steps[0].config.params",
			wantSubstr: "模板参数未声明",
		},
		{
			label: "undeclared-template-var-scriptParams",
			cfg: p608PFMap{
				"scriptId":     strictRec.ID,
				"execUser":     execUser,
				"hosts":        hosts,
				"scriptParams": []p608PFMap{{"key": "SP608_MARKER", "value": "${ABSENT_VAR}"}},
			},
			wantField:  "steps[0].config.scriptParams[0].value",
			wantSubstr: "模板参数未声明",
		},
		{
			label:  "sensitive-template-var-params",
			params: []p608PFMap{{"key": "SECRET_VAL", "type": "string", "sensitive": true}},
			cfg: p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    hosts,
				"params":   map[string]string{"SP608_MARKER": "${SECRET_VAL}"},
			},
			wantField:  "steps[0].config.params",
			wantSubstr: "不能引用敏感模板参数",
		},
		{
			label:  "sensitive-template-var-scriptParams",
			params: []p608PFMap{{"key": "SECRET_VAL", "type": "string", "sensitive": true}},
			cfg: p608PFMap{
				"scriptId":     strictRec.ID,
				"execUser":     execUser,
				"hosts":        hosts,
				"scriptParams": []p608PFMap{{"key": "SP608_MARKER", "value": "${SECRET_VAL}"}},
			},
			wantField:  "steps[0].config.scriptParams[0].value",
			wantSubstr: "不能引用敏感模板参数",
		},
		{
			label:  "malformed-var-ref",
			params: []p608PFMap{{"key": "GOOD_VAR", "type": "string"}},
			cfg: p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    hosts,
				"params":   map[string]string{"SP608_MARKER": "${GOOD_VAR"},
			},
			wantField:  "steps[0].config.params",
			wantSubstr: "变量引用格式无效",
		},
		{
			label: "deployment-function-rejected",
			cfg: p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    hosts,
				"params":   map[string]string{"SP608_MARKER": "{Fn::envVal(FOO)}"},
			},
			wantField:  "steps[0].config.params",
			wantSubstr: "仅支持引用已声明的非敏感模板参数",
		},
	}
	for _, g := range saveGuards {
		body := p608PFMap{
			"name":    "p608-pf-f1-guard-" + g.label,
			"version": "1",
			"steps":   []p608PFMap{{"key": "s1", "name": g.label, "type": "script", "config": g.cfg}},
		}
		if len(g.params) > 0 {
			body["parameters"] = g.params
		}
		p608PFAssert422FieldMsg(t, h, http.MethodPost, envBase+"/templates", body, nil, g.wantField, g.wantSubstr)
	}

	// 2. Plain literals without "${" (including bare "$") stay unchanged for BOTH params & scriptParams.
	for _, tc := range []struct {
		label  string
		cfg    p608PFMap
		marker string
		opt    string
	}{
		{
			label:  "literal-map",
			marker: "plain-map-ok",
			opt:    "cost$100:raw",
			cfg: p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    "${TARGET_HOSTS}",
				"params":   map[string]string{"SP608_MARKER": "plain-map-ok", "SP608_OPT": "cost$100:raw"},
			},
		},
		{
			label:  "literal-array",
			marker: "plain-arr-ok",
			opt:    "price$200:raw",
			cfg: p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    "${TARGET_HOSTS}",
				"scriptParams": []p608PFMap{
					{"key": "SP608_MARKER", "value": "plain-arr-ok"},
					{"key": "SP608_OPT", "value": "price$200:raw"},
				},
			},
		},
	} {
		var tpl deployapi.TemplateRecord
		h.API(http.MethodPost, envBase+"/templates", p608PFMap{
			"name":       "p608-pf-f1-" + tc.label,
			"version":    "1",
			"parameters": []p608PFMap{{"key": "TARGET_HOSTS", "type": "host"}},
			"steps":      []p608PFMap{{"key": "run", "name": tc.label, "type": "script", "config": tc.cfg}},
		}, http.StatusCreated, &tpl)

		var st deployapi.StackRecord
		h.API(http.MethodPost, envBase+"/stacks", p608PFMap{
			"name":            "p608-pf-stack-" + tc.label,
			"templateId":      tpl.ID,
			"templateVersion": tpl.Version,
			"parameters":      map[string]any{"TARGET_HOSTS": strings.Join(hosts, ",")},
		}, http.StatusAccepted, &st)
		done := p608PFWaitStackTerminal(t, h, st.ID, 25*time.Second)
		if done.Status != string(execution.StatusSucceeded) {
			t.Fatalf("%s stack status=%s, want succeeded", tc.label, done.Status)
		}
		for _, host := range hosts {
			raw, err := os.ReadFile(filepath.Join(outDir, "strict-"+host+".txt"))
			if err != nil {
				t.Fatalf("%s missing marker on %s: %v", tc.label, host, err)
			}
			want := fmt.Sprintf("MARKER=%s\nOPT=%s\nHOST=%s\n", tc.marker, tc.opt, host)
			if string(raw) != want {
				t.Fatalf("%s node %s got %q, want %q", tc.label, host, string(raw), want)
			}
		}
	}

	// 3. Declared non-sensitive template vars expand once at stack creation for BOTH params & scriptParams.
	var tplExpandMap deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name":    "p608-pf-f1-expand-map",
		"version": "1",
		"parameters": []p608PFMap{
			{"key": "TARGET_HOSTS", "type": "host"},
			{"key": "MARK_PREFIX", "type": "string"},
			{"key": "FLAG_ON", "type": "bool"},
			{"key": "OPT_TAG", "type": "string"},
		},
		"steps": []p608PFMap{{
			"key": "run", "name": "展开 params", "type": "script",
			"config": p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    "${TARGET_HOSTS}",
				"params": map[string]string{
					"SP608_MARKER": "${MARK_PREFIX}-${FLAG_ON}",
					"SP608_OPT":    "tag:${OPT_TAG}:${TARGET_HOSTS}",
				},
			},
		}},
	}, http.StatusCreated, &tplExpandMap)

	// Reopen template: raw template references must remain unexpanded in stored config.
	var reopenedMap deployapi.TemplateRecord
	h.API(http.MethodGet, envBase+"/templates/"+tplExpandMap.ID, nil, http.StatusOK, &reopenedMap)
	if pm, ok := reopenedMap.Steps[0].Config["params"].(map[string]any); !ok || pm["SP608_MARKER"] != "${MARK_PREFIX}-${FLAG_ON}" {
		t.Fatalf("reopened expand-map params=%#v, want raw ${MARK_PREFIX}-${FLAG_ON}", reopenedMap.Steps[0].Config["params"])
	}

	// 3a. Valid expanded values -> both real agents physically receive expanded values.
	var stackExpandMap deployapi.StackRecord
	h.API(http.MethodPost, envBase+"/stacks", p608PFMap{
		"name":            "p608-pf-stack-expand-map",
		"templateId":      tplExpandMap.ID,
		"templateVersion": tplExpandMap.Version,
		"parameters": map[string]any{
			"TARGET_HOSTS": strings.Join(hosts, ","),
			"MARK_PREFIX":  "rel-v2",
			"FLAG_ON":      true,
			"OPT_TAG":      "canary",
		},
	}, http.StatusAccepted, &stackExpandMap)
	if stackExpandMap.TemplateRevision != tplExpandMap.Revision {
		t.Fatalf("stack revision=%s want %s", stackExpandMap.TemplateRevision, tplExpandMap.Revision)
	}
	var rawInput []byte
	if err := envDB.QueryRowContext(t.Context(), `SELECT input_json FROM exec_steps WHERE run_id=$1 AND step_key='run'`, stackExpandMap.ExecutionRunID).Scan(&rawInput); err != nil {
		t.Fatal(err)
	}
	var stepIn struct {
		Hosts  []string          `json:"hosts"`
		Params map[string]string `json:"params"`
	}
	if err := json.Unmarshal(rawInput, &stepIn); err != nil {
		t.Fatal(err)
	}
	if stepIn.Params["SP608_MARKER"] != "rel-v2-true" || stepIn.Params["SP608_OPT"] != "tag:canary:"+strings.Join(hosts, ",") {
		t.Fatalf("expanded step input params=%+v", stepIn.Params)
	}
	doneExpandMap := p608PFWaitStackTerminal(t, h, stackExpandMap.ID, 25*time.Second)
	if doneExpandMap.Status != string(execution.StatusSucceeded) {
		t.Fatalf("expand-map stack status=%s, want succeeded", doneExpandMap.Status)
	}
	for _, host := range hosts {
		raw, err := os.ReadFile(filepath.Join(outDir, "strict-"+host+".txt"))
		if err != nil {
			t.Fatalf("expand-map missing marker on %s: %v", host, err)
		}
		want := fmt.Sprintf("MARKER=rel-v2-true\nOPT=tag:canary:%s\nHOST=%s\n", strings.Join(hosts, ","), host)
		if string(raw) != want {
			t.Fatalf("expand-map node %s got %q, want %q", host, string(raw), want)
		}
	}

	// 3b. Legacy scriptParams array format single-pass expansion -> reopen preserves array, both nodes receive expanded values.
	var tplExpandArr deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name":    "p608-pf-f1-expand-arr",
		"version": "1",
		"parameters": []p608PFMap{
			{"key": "TARGET_HOSTS", "type": "host"},
			{"key": "MARK_PREFIX", "type": "string"},
		},
		"steps": []p608PFMap{{
			"key": "run", "name": "展开 scriptParams", "type": "script",
			"config": p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    "${TARGET_HOSTS}",
				"scriptParams": []p608PFMap{
					{"key": "SP608_MARKER", "value": "arr-${MARK_PREFIX}"},
					{"key": "SP608_OPT", "value": "plain-arr-lit"},
				},
			},
		}},
	}, http.StatusCreated, &tplExpandArr)

	var reopenedArr deployapi.TemplateRecord
	h.API(http.MethodGet, envBase+"/templates/"+tplExpandArr.ID+"/versions/"+tplExpandArr.Version, nil, http.StatusOK, &reopenedArr)
	if rows, ok := reopenedArr.Steps[0].Config["scriptParams"].([]any); !ok || len(rows) != 2 {
		t.Fatalf("reopened expand-arr scriptParams=%#v", reopenedArr.Steps[0].Config["scriptParams"])
	}
	var stackExpandArr deployapi.StackRecord
	h.API(http.MethodPost, envBase+"/stacks", p608PFMap{
		"name":            "p608-pf-stack-expand-arr",
		"templateId":      tplExpandArr.ID,
		"templateVersion": tplExpandArr.Version,
		"parameters": map[string]any{
			"TARGET_HOSTS": strings.Join(hosts, ","),
			"MARK_PREFIX":  "v3-ok",
		},
	}, http.StatusAccepted, &stackExpandArr)
	doneExpandArr := p608PFWaitStackTerminal(t, h, stackExpandArr.ID, 25*time.Second)
	if doneExpandArr.Status != string(execution.StatusSucceeded) {
		t.Fatalf("expand-arr stack status=%s, want succeeded", doneExpandArr.Status)
	}
	for _, host := range hosts {
		raw, err := os.ReadFile(filepath.Join(outDir, "strict-"+host+".txt"))
		if err != nil {
			t.Fatalf("expand-arr missing marker on %s: %v", host, err)
		}
		want := fmt.Sprintf("MARKER=arr-v3-ok\nOPT=plain-arr-lit\nHOST=%s\n", host)
		if string(raw) != want {
			t.Fatalf("expand-arr node %s got %q, want %q", host, string(raw), want)
		}
	}

	// 4. Stack-admission rejections (strictly 422 BEFORE dispatch, zero state mutation).
	assertStack422 := func(label string, tplID, tplVer string, params map[string]any, wantField, wantSubstr string) {
		t.Helper()
		before := p608PFDeploymentState(t, envDB)
		p608PFAssert422FieldMsg(t, h, http.MethodPost, envBase+"/stacks", p608PFMap{
			"name":            "p608-pf-reject-" + label,
			"templateId":      tplID,
			"templateVersion": tplVer,
			"parameters":      params,
		}, map[string]string{httpx.IdempotencyKeyHeader: store.UID()}, wantField, wantSubstr)
		if after := p608PFDeploymentState(t, envDB); after != before {
			t.Fatalf("%s rejected stack mutated state: before=%s after=%s", label, before, after)
		}
	}

	// 4a. Missing runtime value for referenced template param (reloaded legacy scriptParams uses flat error path).
	assertStack422("missing-ref-value", tplExpandArr.ID, tplExpandArr.Version, map[string]any{
		"TARGET_HOSTS": strings.Join(hosts, ","),
	}, "steps[0].scriptParams[0].value", "提供有效值")

	// 4b. Nested "${...}" inside runtime parameter value (single-pass expansion must refuse).
	assertStack422("nested-var-value-map", tplExpandMap.ID, tplExpandMap.Version, map[string]any{
		"TARGET_HOSTS": strings.Join(hosts, ","),
		"MARK_PREFIX":  "${OPT_TAG}",
		"FLAG_ON":      true,
		"OPT_TAG":      "inner",
	}, "steps[0].params", "不能包含嵌套变量或表达式")

	assertStack422("nested-var-value-arr", tplExpandArr.ID, tplExpandArr.Version, map[string]any{
		"TARGET_HOSTS": strings.Join(hosts, ","),
		"MARK_PREFIX":  "{Fn::randomPass}",
	}, "steps[0].scriptParams[0].value", "不能包含嵌套变量或表达式")

	// 4c. Expanded runtime value violating ops_scripts.param_rules regex -> 422 at stack admission (NOT deferred to Agent).
	assertStack422("expanded-regex-fail-map", tplExpandMap.ID, tplExpandMap.Version, map[string]any{
		"TARGET_HOSTS": strings.Join(hosts, ","),
		"MARK_PREFIX":  "bad space!",
		"FLAG_ON":      true,
		"OPT_TAG":      "ok",
	}, "steps[0].params", "参数值不符合已登记格式")

	assertStack422("expanded-regex-fail-arr", tplExpandArr.ID, tplExpandArr.Version, map[string]any{
		"TARGET_HOSTS": strings.Join(hosts, ","),
		"MARK_PREFIX":  "bad space!",
	}, "steps[0].scriptParams[0].value", "参数值不符合已登记格式")

	// 4d. Omitting required registered script param (SP608_MARKER does not match ""; HIOPS_HOST is platform key and may be omitted).
	var tplMissingReq deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name":       "p608-pf-f1-missing-req",
		"version":    "1",
		"parameters": []p608PFMap{{"key": "TARGET_HOSTS", "type": "host"}},
		"steps": []p608PFMap{{
			"key": "run", "name": "缺必填参数", "type": "script",
			"config": p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    "${TARGET_HOSTS}",
				"params":   map[string]string{"SP608_OPT": "only-optional"},
			},
		}},
	}, http.StatusCreated, &tplMissingReq)
	assertStack422("omitted-required-script-param", tplMissingReq.ID, tplMissingReq.Version, map[string]any{
		"TARGET_HOSTS": strings.Join(hosts, ","),
	}, "steps[0].params", "缺少脚本已登记的必填参数")

	// 4e. Run-group sibling sensitive override: member 1 declares SHARED_TOKEN non-sensitive and references it in script params;
	// member 2 declares SHARED_TOKEN sensitive -> run-group execute MUST reject with 422 and zero exec_runs!
	var tplGrpA, tplGrpB deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name":    "p608-pf-f1-grp-a",
		"version": "1",
		"parameters": []p608PFMap{
			{"key": "TARGET_HOSTS", "type": "host"},
			{"key": "SHARED_TOKEN", "type": "string", "sensitive": false},
		},
		"steps": []p608PFMap{{
			"key": "run", "name": "引用共享参数", "type": "script",
			"config": p608PFMap{
				"scriptId": strictRec.ID,
				"execUser": execUser,
				"hosts":    "${TARGET_HOSTS}",
				"params":   map[string]string{"SP608_MARKER": "${SHARED_TOKEN}"},
			},
		}},
	}, http.StatusCreated, &tplGrpA)
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name":    "p608-pf-f1-grp-b",
		"version": "1",
		"parameters": []p608PFMap{
			{"key": "SHARED_TOKEN", "type": "string", "sensitive": true},
		},
		"steps": []p608PFMap{{"key": "start", "name": "占位", "type": "startStep", "config": p608PFMap{}}},
	}, http.StatusCreated, &tplGrpB)

	var grp deployapi.RunGroupRecord
	h.API(http.MethodPost, envBase+"/run-groups", p608PFMap{
		"name": "p608-pf-f1-sensitive-group",
		"members": []p608PFMap{
			{"key": "m1", "templateId": tplGrpA.ID, "templateVersion": tplGrpA.Version},
			{"key": "m2", "templateId": tplGrpB.ID, "templateVersion": tplGrpB.Version, "dependsOn": []string{"m1"}},
		},
	}, http.StatusCreated, &grp)

	beforeGrp := p608PFDeploymentState(t, envDB)
	p608PFAssert422FieldMsg(t, h, http.MethodPost, envBase+"/run-groups/"+grp.ID+"/execute", p608PFMap{
		"name": "p608-pf-grp-exec-denied",
		"parameters": map[string]any{
			"TARGET_HOSTS": strings.Join(hosts, ","),
			"SHARED_TOKEN": "top-secret-value",
		},
	}, map[string]string{httpx.IdempotencyKeyHeader: store.UID()}, "members[0].steps[0].params", "不能引用敏感模板参数")
	if afterGrp := p608PFDeploymentState(t, envDB); afterGrp != beforeGrp {
		t.Fatalf("rejected run-group mutated deployment state: before=%s after=%s", beforeGrp, afterGrp)
	}
	t.Log("P6-08/F1 post-fix contract verified across 2 real agents")
}

// TestP608PostFixF2BuiltinRegistrationAndAuthzPostgres verifies built-in host step exact registration,
// mismatch guards, expanded-variable digest coupling, viewer 403, and mid-flight revocation fail-closed.
func TestP608PostFixF2BuiltinRegistrationAndAuthzPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envBase := "/api/v1/environments/" + h.EnvID + "/deploy"
	envDB := h.EnvDB()

	p608PFRegisterSyntheticAgent(t, h, "node-a", 1)
	p608PFRegisterSyntheticAgent(t, h, "node-b", 2)

	readStepTypes := func() map[string]execution.ExecutorDescriptor {
		var resp struct {
			Items []execution.ExecutorDescriptor `json:"items"`
		}
		h.API(http.MethodGet, envBase+"/step-types", nil, http.StatusOK, &resp)
		m := make(map[string]execution.ExecutorDescriptor, len(resp.Items))
		for _, it := range resp.Items {
			m[it.Type] = it
		}
		return m
	}

	before := readStepTypes()
	for _, def := range hoststep.Definitions() {
		d, ok := before[def.Type]
		if !ok || d.Available || !strings.Contains(d.UnavailableReason, "Shell 脚本") || d.FixPath != "/console/env/"+h.EnvID+"/ops/scripts" {
			t.Fatalf("before sync step-types[%s] = %+v", def.Type, d)
		}
	}

	unrelated := p608PFRegisterScript(t, h, "p608-pf-unrelated-shell", "echo unrelated", "runner", map[string]string{}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest})
	afterUnrelated := readStepTypes()
	for _, def := range hoststep.Definitions() {
		if d := afterUnrelated[def.Type]; !d.Available || d.UnavailableReason != "" {
			t.Fatalf("after unrelated shell script step-types[%s] = %+v, expected available=true", def.Type, d)
		}
	}

	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name":    "p608-pf-f2-copyfile",
		"version": "1",
		"parameters": []p608PFMap{
			{"key": "TARGET_HOSTS", "type": "host"},
			{"key": "BASE_DIR", "type": "string"},
		},
		"steps": []p608PFMap{{
			"key": "copy", "name": "复制配置", "type": "copyFile",
			"config": p608PFMap{
				"hosts":    "${TARGET_HOSTS}",
				"execUser": "runner",
				"fileParams": []p608PFMap{{
					"srcPath":  "${BASE_DIR}/src.conf",
					"destPath": "${BASE_DIR}/dst.conf",
				}},
			},
		}},
	}, http.StatusCreated, &tpl)

	stackBody := func(baseDir string) p608PFMap {
		return p608PFMap{
			"name":            "p608-pf-f2-stack-" + store.UID()[:6],
			"templateId":      tpl.ID,
			"templateVersion": tpl.Version,
			"parameters": map[string]any{
				"TARGET_HOSTS": "node-a,node-b",
				"BASE_DIR":     baseDir,
			},
		}
	}

	assertStack422 := func(label string, body p608PFMap, wantSubstr string) {
		t.Helper()
		beforeState := p608PFDeploymentState(t, envDB)
		p608PFAssert422FieldMsg(t, h, http.MethodPost, envBase+"/stacks", body, map[string]string{
			httpx.IdempotencyKeyHeader: store.UID(),
		}, "steps[0].config.hosts", wantSubstr)
		if p608PFDeploymentState(t, envDB) != beforeState {
			t.Fatalf("%s rejected stack mutated deployment state", label)
		}
	}

	assertStack422("unregistered", stackBody("/srv/p608-a"), "唯一签名脚本登记")

	compiled, err := step.CompileRegisteredAction(contract.Document{
		"stepType": "copyFile",
		"execUser": "runner",
		"hosts":    []any{"node-a", "node-b"},
		"fileParams": []any{
			map[string]any{"srcPath": "/srv/p608-a/src.conf", "destPath": "/srv/p608-a/dst.conf"},
		},
	})
	if err != nil {
		t.Fatalf("CompileRegisteredAction: %v", err)
	}
	wantDigest := agentproto.ScriptContentDigest(compiled)

	// Different prologue/version, wrong executeUser, non-empty paramRules, partial node sync, duplicate digest -> all 422.
	diffRec := p608PFRegisterScript(t, h, "p608-pf-f2-diff-prologue", strings.Replace(compiled, "set -eu\n", "set -euo pipefail\n", 1), "runner", map[string]string{}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest})
	assertStack422("different-prologue", stackBody("/srv/p608-a"), "唯一签名脚本登记")

	wrongUserRec := p608PFRegisterScript(t, h, "p608-pf-f2-wrong-user", compiled, "otheruser", map[string]string{}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest, wrongUserRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest, wrongUserRec.Digest})
	assertStack422("wrong-execUser", stackBody("/srv/p608-a"), "唯一签名脚本登记")
	p608PFExecSQL(t, envDB, `DELETE FROM ops_scripts WHERE id=$1`, wrongUserRec.ID)

	extraRuleRec := p608PFRegisterScript(t, h, "p608-pf-f2-extra-rules", compiled, "runner", map[string]string{"EXTRA": ".+"}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest, extraRuleRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest, extraRuleRec.Digest})
	assertStack422("extra-paramRules", stackBody("/srv/p608-a"), "唯一签名脚本登记")
	p608PFExecSQL(t, envDB, `DELETE FROM ops_scripts WHERE id=$1`, extraRuleRec.ID)

	exactRec := p608PFRegisterScript(t, h, "p608-pf-f2-exact-a", compiled, "runner", map[string]string{}, false)
	if exactRec.Digest != wantDigest {
		t.Fatalf("registered digest=%s want %s", exactRec.Digest, wantDigest)
	}
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest, exactRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest})
	assertStack422("partial-node-sync", stackBody("/srv/p608-a"), "已同步该登记的 hiops-agent")

	dupRec := p608PFRegisterScript(t, h, "p608-pf-f2-exact-a-dup", compiled, "runner", map[string]string{}, false)
	p608PFAckSignedRegistry(t, h, "node-a", 1, []string{unrelated.Digest, diffRec.Digest, exactRec.Digest})
	p608PFAckSignedRegistry(t, h, "node-b", 2, []string{unrelated.Digest, diffRec.Digest, exactRec.Digest})
	assertStack422("duplicate-approved-digest", stackBody("/srv/p608-a"), "唯一签名脚本登记")
	p608PFExecSQL(t, envDB, `DELETE FROM ops_scripts WHERE id=$1`, dupRec.ID)

	// Exact registration synced on both nodes -> 202 and succeeds; changing ${BASE_DIR} changes digest -> 422.
	var stackOK deployapi.StackRecord
	h.API(http.MethodPost, envBase+"/stacks", stackBody("/srv/p608-a"), http.StatusAccepted, &stackOK)
	p608PFDrainAdvance(t, h, stackOK.ExecutionRunID)
	for _, host := range []string{"node-a", "node-b"} {
		w := p608PFClaimAgentWork(t, h, host)
		if w == nil || w.ScriptDigest != wantDigest || w.User != "runner" || len(w.Parameters) != 0 {
			t.Fatalf("node %s claimed unexpected work: %+v", host, w)
		}
		p608PFReportAgentResult(t, h, host, w, true, "copied")
	}
	p608PFDrainAdvance(t, h, stackOK.ExecutionRunID)
	var readOK deployapi.StackRecord
	h.API(http.MethodGet, envBase+"/stacks/"+stackOK.ID, nil, http.StatusOK, &readOK)
	if readOK.Status != string(execution.StatusSucceeded) {
		t.Fatalf("exact registration stack status=%s, want succeeded", readOK.Status)
	}
	assertStack422("expanded-var-changes-digest", stackBody("/srv/p608-b"), "唯一签名脚本登记")

	// Viewer 403 & mid-flight operator downgrade fail-closed on Claim.
	member, memberID := p608PFCreateMemberClient(t, h, "p608-pf-f2-user", "P608 修后失权", "read")
	member.API(http.MethodGet, envBase+"/step-types", nil, http.StatusOK, nil)
	member.API(http.MethodPost, envBase+"/templates", p608PFMap{"name": "denied", "steps": []p608PFMap{{"type": "startStep", "name": "s"}}}, http.StatusForbidden, nil)
	member.API(http.MethodPost, envBase+"/stacks", stackBody("/srv/p608-a"), http.StatusForbidden, nil)

	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+memberID, map[string]string{"level": "operate"}, http.StatusOK, nil)
	var stackRevoked deployapi.StackRecord
	member.API(http.MethodPost, envBase+"/stacks", stackBody("/srv/p608-a"), http.StatusAccepted, &stackRevoked)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+memberID, map[string]string{"level": "read"}, http.StatusOK, nil)
	for _, host := range []string{"node-a", "node-b"} {
		if w := p608PFClaimAgentWork(t, h, host); w != nil {
			t.Fatalf("revoked operator stack must never issue work for %s, got %+v", host, w)
		}
	}
	p608PFDrainAdvance(t, h, stackRevoked.ExecutionRunID)
	var readRevoked deployapi.StackRecord
	h.API(http.MethodGet, envBase+"/stacks/"+stackRevoked.ID, nil, http.StatusOK, &readRevoked)
	if readRevoked.Status != string(execution.StatusFailed) {
		t.Fatalf("revoked operator stack status=%s, want failed", readRevoked.Status)
	}
	t.Log("P6-08/F2 post-fix registration & authz contract verified")
}

// TestP608PostFixF3RestrictedPythonHintAndSanitizationPostgres enforces the post-fix P6-08/F3 contract:
//  1. GET /deploy/step-types documents PATH=/usr/bin:/bin + /usr/bin/python3 for sedProfile & uncompress (not POSIX steps).
//  2. Missing python3 failures project to the exact closed-set hint while downstream steps cascade to cancelled.
//  3. Non-python3 host-action failures remain sanitized to exact "主机操作失败" without leaking raw stderr/canary paths.
func TestP608PostFixF3RestrictedPythonHintAndSanitizationPostgres(t *testing.T) {
	const wantMissingPythonHint = "主机操作失败：目标节点受限环境（PATH=/usr/bin:/bin）缺少 python3，请确认 /usr/bin/python3 可用"

	// Part 1: Compile & isolated /bin/sh PATH check in t.TempDir().
	tmp := t.TempDir()
	profilePath := filepath.Join(tmp, "app.conf")
	if err := os.WriteFile(profilePath, []byte("KEY=__OLD__\nENV=test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(tmp, "bundle.tar.gz")
	extractDir := filepath.Join(tmp, "out")
	{
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		payload := []byte("hello-p608-pf\n")
		if err := tw.WriteHeader(&tar.Header{Name: "hello.txt", Mode: 0o644, Size: int64(len(payload))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archivePath, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	copyScript, err := step.CompileRegisteredAction(contract.Document{
		"stepType": "copyFile", "execUser": "runner", "hosts": []any{"node-a", "node-b"},
		"fileParams": []any{map[string]any{"srcPath": profilePath, "destPath": filepath.Join(tmp, "copy.conf")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sedScript, err := step.CompileRegisteredAction(contract.Document{
		"stepType": "sedProfile", "execUser": "runner", "hosts": []any{"node-a", "node-b"},
		"fileParams": []any{map[string]any{"filePath": profilePath, "oldStr": "__OLD__", "newStr": "NEW_VAL"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	uncompressScript, err := step.CompileRegisteredAction(contract.Document{
		"stepType": "uncompress", "execUser": "runner", "hosts": []any{"node-a", "node-b"},
		"fileParams": []any{map[string]any{"filePath": archivePath, "destPath": extractDir}},
	})
	if err != nil {
		t.Fatal(err)
	}
	delScript, err := step.CompileRegisteredAction(contract.Document{
		"stepType": "deleteFile", "execUser": "runner", "hosts": []any{"node-a", "node-b"},
		"fileParams": []any{map[string]any{"filePath": filepath.Join(tmp, "cleanup.tmp")}},
	})
	if err != nil {
		t.Fatal(err)
	}

	emptyBin := filepath.Join(tmp, "no-python-bin")
	if err := os.MkdirAll(emptyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if mkdirPath, lerr := exec.LookPath("mkdir"); lerr == nil {
		_ = os.Symlink(mkdirPath, filepath.Join(emptyBin, "mkdir"))
	}
	for _, sc := range []struct{ name, script string }{{"sedProfile", sedScript}, {"uncompress", uncompressScript}} {
		cmd := exec.Command("/bin/sh", "-s")
		cmd.Stdin = strings.NewReader(sc.script)
		cmd.Env = []string{"PATH=" + emptyBin, "LC_ALL=C"}
		out, runErr := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 127 || !strings.Contains(string(out), "python3") {
			t.Fatalf("%s without python3 in PATH: err=%v out=%q, want exit 127 mentioning python3", sc.name, runErr, string(out))
		}
	}
	if pyPath, lerr := exec.LookPath("python3"); lerr == nil {
		pyPathEnv := "PATH=" + filepath.Dir(pyPath) + ":/usr/bin:/bin"
		for _, sc := range []struct{ name, script string }{{"sedProfile", sedScript}, {"uncompress", uncompressScript}} {
			cmd := exec.Command("/bin/sh", "-s")
			cmd.Stdin = strings.NewReader(sc.script)
			cmd.Env = []string{pyPathEnv, "LC_ALL=C"}
			if out, runErr := cmd.CombinedOutput(); runErr != nil {
				t.Fatalf("%s with python3 failed: %v (%s)", sc.name, runErr, string(out))
			}
		}
		gotConf, _ := os.ReadFile(profilePath)
		gotHello, _ := os.ReadFile(filepath.Join(extractDir, "hello.txt"))
		if !strings.Contains(string(gotConf), "KEY=NEW_VAL\n") || strings.TrimSpace(string(gotHello)) != "hello-p608-pf" {
			t.Fatalf("python3 positive check mismatch: conf=%q hello=%q", string(gotConf), string(gotHello))
		}
	}

	// Part 2: PG16 step-types description hint & failure-staging projection (missing python3 vs generic sanitized error).
	h := sampleproduct.NewClusterHarness(t, 0)
	envBase := "/api/v1/environments/" + h.EnvID + "/deploy"
	p608PFRegisterSyntheticAgent(t, h, "node-a", 1)
	p608PFRegisterSyntheticAgent(t, h, "node-b", 2)

	var stResp struct {
		Items []execution.ExecutorDescriptor `json:"items"`
	}
	h.API(http.MethodGet, envBase+"/step-types", nil, http.StatusOK, &stResp)
	byType := map[string]execution.ExecutorDescriptor{}
	for _, it := range stResp.Items {
		byType[it.Type] = it
	}
	for _, pyType := range []string{"sedProfile", "uncompress"} {
		desc := byType[pyType].Description
		if !strings.Contains(desc, "PATH=/usr/bin:/bin") || !strings.Contains(desc, "/usr/bin/python3") {
			t.Fatalf("step-types[%s].description=%q must mention PATH=/usr/bin:/bin and /usr/bin/python3", pyType, desc)
		}
	}
	for _, posixType := range []string{"copyFile", "deleteFile"} {
		if strings.Contains(byType[posixType].Description, "python3") {
			t.Fatalf("POSIX step-types[%s].description=%q should not mention python3", posixType, byType[posixType].Description)
		}
	}

	rCopy := p608PFRegisterScript(t, h, "p608-pf-f3-copy", copyScript, "runner", map[string]string{}, false)
	rSed := p608PFRegisterScript(t, h, "p608-pf-f3-sed", sedScript, "runner", map[string]string{}, false)
	rDel := p608PFRegisterScript(t, h, "p608-pf-f3-del", delScript, "runner", map[string]string{}, false)
	digests := []string{rCopy.Digest, rSed.Digest, rDel.Digest}
	p608PFAckSignedRegistry(t, h, "node-a", 1, digests)
	p608PFAckSignedRegistry(t, h, "node-b", 2, digests)

	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, envBase+"/templates", p608PFMap{
		"name": "p608-pf-f3-staging", "version": "1",
		"steps": []p608PFMap{
			{"key": "s1-copy", "name": "步骤1复制", "type": "copyFile", "config": p608PFMap{
				"hosts": []string{"node-a", "node-b"}, "execUser": "runner",
				"fileParams": []p608PFMap{{"srcPath": profilePath, "destPath": filepath.Join(tmp, "copy.conf")}},
			}},
			{"key": "s2-sed", "name": "步骤2替换", "type": "sedProfile", "config": p608PFMap{
				"hosts": []string{"node-a", "node-b"}, "execUser": "runner",
				"fileParams": []p608PFMap{{"filePath": profilePath, "oldStr": "__OLD__", "newStr": "NEW_VAL"}},
			}},
			{"key": "s3-del", "name": "步骤3删除", "type": "deleteFile", "config": p608PFMap{
				"hosts": []string{"node-a", "node-b"}, "execUser": "runner",
				"fileParams": []p608PFMap{{"filePath": filepath.Join(tmp, "cleanup.tmp")}},
			}},
		},
	}, http.StatusCreated, &tpl)

	runStaging := func(stackName, nodeAMsg, nodeBMsg, wantTargetErr string, forbiddenSubstrs ...string) {
		t.Helper()
		var st deployapi.StackRecord
		h.API(http.MethodPost, envBase+"/stacks", p608PFMap{
			"name": stackName, "templateId": tpl.ID, "templateVersion": tpl.Version,
		}, http.StatusAccepted, &st)

		// Step 1 succeeds on both nodes.
		p608PFDrainAdvance(t, h, st.ExecutionRunID)
		for _, host := range []string{"node-a", "node-b"} {
			w := p608PFClaimAgentWork(t, h, host)
			if w == nil || w.ScriptDigest != rCopy.Digest {
				t.Fatalf("%s step 1 %s unexpected work %+v", stackName, host, w)
			}
			p608PFReportAgentResult(t, h, host, w, true, "ok")
		}

		// Step 2 fails with the test-specific raw agent messages.
		p608PFDrainAdvance(t, h, st.ExecutionRunID)
		for host, msg := range map[string]string{"node-a": nodeAMsg, "node-b": nodeBMsg} {
			w := p608PFClaimAgentWork(t, h, host)
			if w == nil || w.ScriptDigest != rSed.Digest {
				t.Fatalf("%s step 2 %s unexpected work %+v", stackName, host, w)
			}
			p608PFReportAgentResult(t, h, host, w, false, msg)
		}
		p608PFDrainAdvance(t, h, st.ExecutionRunID)

		// Step 3 must never be queued.
		for _, host := range []string{"node-a", "node-b"} {
			if w := p608PFClaimAgentWork(t, h, host); w != nil {
				t.Fatalf("%s step 3 deleteFile must stay cancelled, never queued to %s: %+v", stackName, host, w)
			}
		}

		var done deployapi.StackRecord
		h.API(http.MethodGet, envBase+"/stacks/"+st.ID, nil, http.StatusOK, &done)
		if done.Status != string(execution.StatusFailed) || done.Run == nil || len(done.Run.Steps) != 3 {
			t.Fatalf("%s unexpected terminal stack: %+v", stackName, done)
		}
		if done.Run.Steps[0].Status != execution.StatusSucceeded || done.Run.Steps[1].Status != execution.StatusFailed || done.Run.Steps[2].Status != execution.StatusCancelled {
			t.Fatalf("%s step statuses=[%s,%s,%s], want [succeeded,failed,cancelled]", stackName, done.Run.Steps[0].Status, done.Run.Steps[1].Status, done.Run.Steps[2].Status)
		}
		for _, tgt := range done.Run.Steps[1].Targets {
			if tgt.ErrorMessage != wantTargetErr {
				t.Fatalf("%s step 2 target %s err=%q, want exact %q", stackName, tgt.TargetKey, tgt.ErrorMessage, wantTargetErr)
			}
			for _, bad := range forbiddenSubstrs {
				if strings.Contains(tgt.ErrorMessage, bad) {
					t.Fatalf("%s step 2 target %s leaked %q in %q", stackName, tgt.TargetKey, bad, tgt.ErrorMessage)
				}
			}
		}
		for _, tgt := range done.Run.Steps[2].Targets {
			if tgt.Status != execution.StatusCancelled || !strings.Contains(tgt.ErrorMessage, "前置步骤") {
				t.Fatalf("%s step 3 target %s status=%s err=%q, want cancelled by upstream", stackName, tgt.TargetKey, tgt.Status, tgt.ErrorMessage)
			}
		}
	}

	// Run A: missing python3 -> closed-set diagnostic hint, no raw /bin/sh leak.
	runStaging(
		"p608-pf-f3-missing-py",
		"节点运维脚本失败 /bin/sh: 2: python3: not found",
		"节点受限环境缺少 /usr/bin/python3 解释器",
		wantMissingPythonHint,
		"/bin/sh: 2:",
	)

	// Run B: other host-action failures -> sanitized to exact "主机操作失败", zero raw stderr/canary leak.
	runStaging(
		"p608-pf-f3-other-fail",
		"节点运维脚本失败 permission denied: /etc/p608-canary-secret-9911",
		"节点运维脚本失败 ValueError: internal-stack-trace-canary-8822",
		"主机操作失败",
		"p608-canary-secret-9911", "internal-stack-trace-canary-8822", "permission denied", "ValueError",
	)
	t.Log("P6-08/F3 post-fix closed-set missing-python3 hint & sanitization contract verified")
}

// TestP608PostFixF4APICallRulesCreateUpdateOfflineOutboundPostgres enforces the post-fix P6-08/F4 contract
// 100% offline (zero external network I/O):
//  1. POST /api-call-rules rejects metadata/private/loopback/localhost prefixes offline with 422 (httpsPrefix) and persists 0 rules.
//  2. Valid public HTTPS rule succeeds (201, zero bearer leak in GET), and PUT /api-call-rules/{id} rejects every restricted prefix with 422 leaving the stored rule unchanged.
//  3. System outboundAllowlist admits explicitly allowlisted CIDR on create/update while keeping metadata & unlisted private blocked even if global outboundStrict=false.
//  4. Template save (sendAPI) enforces matching offline rejection for restricted & unmatched prefixes while admitting valid prefix (201).
func TestP608PostFixF4APICallRulesCreateUpdateOfflineOutboundPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	envPrefix := "/api/v1/environments/" + h.EnvID
	rulesURL := envPrefix + "/api-call-rules"
	deployBase := envPrefix + "/deploy"

	viewer, _ := p608PFCreateMemberClient(t, h, "p608-pf-f4-viewer", "P608 规则只读", "read")
	viewer.API(http.MethodGet, rulesURL, nil, http.StatusOK, nil)
	viewer.API(http.MethodPost, rulesURL, map[string]any{
		"name":        "viewer-denied",
		"httpsPrefix": "https://api.example.invalid/v1",
		"authType":    "none",
	}, http.StatusForbidden, nil)

	blockedCases := []struct {
		name      string
		prefix    string
		sampleURL string
		wantMsg   string
	}{
		{"meta-aws", "https://169.254.169.254/latest", "https://169.254.169.254/latest/meta-data/", "出站安全策略"},
		{"rfc1918", "https://10.0.0.1/internal", "https://10.0.0.1/internal/ping", "出站安全策略"},
		{"loopback", "https://127.0.0.1/local", "https://127.0.0.1/local/ping", "出站安全策略"},
		{"localhost", "https://localhost/api", "https://localhost/api/ping", "出站安全策略"},
		{"meta-gcp", "https://metadata.google.internal/v1", "https://metadata.google.internal/v1/instance", "受保护元数据主机"},
	}

	// 1. POST /api-call-rules must reject ALL 5 restricted prefixes offline with 422 on httpsPrefix.
	for _, tc := range blockedCases {
		p608PFAssert422FieldMsg(t, h, http.MethodPost, rulesURL, map[string]any{
			"name":        "p608-pf-" + tc.name,
			"httpsPrefix": tc.prefix,
			"authType":    "none",
		}, nil, "httpsPrefix", tc.wantMsg)
	}

	var emptyList struct {
		Items []apicall.APICallRule `json:"items"`
	}
	h.API(http.MethodGet, rulesURL, nil, http.StatusOK, &emptyList)
	if len(emptyList.Items) != 0 {
		t.Fatalf("expected 0 persisted rules after rejected POSTs, got %d", len(emptyList.Items))
	}

	hasSendAPI := func() bool {
		var resp struct {
			Items []execution.ExecutorDescriptor `json:"items"`
		}
		h.API(http.MethodGet, deployBase+"/step-types", nil, http.StatusOK, &resp)
		for _, it := range resp.Items {
			if it.Type == execution.APICallType {
				return it.Available
			}
		}
		return false
	}
	if hasSendAPI() {
		t.Fatal("sendAPI must stay unavailable when 0 valid rules exist")
	}

	// 2. Valid public rule creates cleanly (201), never leaks bearer secret, and enables sendAPI.
	const syntheticToken = "p608-pf-offline-bearer-secret-never-leaked"
	var validRule apicall.APICallRule
	h.API(http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-valid-public",
		"httpsPrefix": "https://api.example.invalid/v1",
		"authType":    "bearer",
		"credentials": map[string]string{"token": syntheticToken},
	}, http.StatusCreated, &validRule)
	if validRule.ID == "" || !validRule.HasCredentials {
		t.Fatalf("unexpected valid rule: %+v", validRule)
	}
	listResp := h.DoRaw(http.MethodGet, rulesURL, nil, nil)
	listRaw, _ := io.ReadAll(listResp.Body)
	_ = listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK || bytes.Contains(listRaw, []byte(syntheticToken)) {
		t.Fatalf("GET api-call-rules failed (%d) or leaked bearer token", listResp.StatusCode)
	}
	if !hasSendAPI() {
		t.Fatal("sendAPI should become available after adding valid public rule")
	}

	// Viewer PUT on existing rule must be 403.
	viewer.API(http.MethodPut, rulesURL+"/"+validRule.ID, map[string]any{
		"name":        "viewer-put-denied",
		"httpsPrefix": "https://api.example.invalid/v2",
		"authType":    "none",
	}, http.StatusForbidden, nil)

	// 3. PUT /api-call-rules/{id} must reject ALL 5 restricted prefixes offline with 422 and keep stored prefix unchanged.
	for _, tc := range blockedCases {
		p608PFAssert422FieldMsg(t, h, http.MethodPut, rulesURL+"/"+validRule.ID, map[string]any{
			"name":        "p608-pf-put-" + tc.name,
			"httpsPrefix": tc.prefix,
			"authType":    "none",
		}, nil, "httpsPrefix", tc.wantMsg)
	}
	var afterBlockedPut struct {
		Items []apicall.APICallRule `json:"items"`
	}
	h.API(http.MethodGet, rulesURL, nil, http.StatusOK, &afterBlockedPut)
	if len(afterBlockedPut.Items) != 1 || afterBlockedPut.Items[0].HTTPSPrefix != "https://api.example.invalid/v1" {
		t.Fatalf("blocked PUT altered stored rule: %+v", afterBlockedPut.Items)
	}

	// Valid public PUT update succeeds (200).
	var updatedRule apicall.APICallRule
	h.API(http.MethodPut, rulesURL+"/"+validRule.ID, map[string]any{
		"name":        "p608-pf-valid-public-v2",
		"httpsPrefix": "https://api.example.invalid/v2",
		"authType":    "none",
	}, http.StatusOK, &updatedRule)
	if updatedRule.HTTPSPrefix != "https://api.example.invalid/v2" {
		t.Fatalf("updated prefix=%q want https://api.example.invalid/v2", updatedRule.HTTPSPrefix)
	}

	// 4. Outbound allowlist & always-strict parity.
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"10.20.30.40/32"},
	}, http.StatusOK, nil)
	var allowRule apicall.APICallRule
	h.API(http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-allowlisted-cidr",
		"httpsPrefix": "https://10.20.30.40:8443/hooks",
		"authType":    "none",
	}, http.StatusCreated, &allowRule)
	// Unlisted private & metadata remain 422 even with allowlist present.
	p608PFAssert422FieldMsg(t, h, http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-unlisted-private",
		"httpsPrefix": "https://10.0.0.1/internal",
		"authType":    "none",
	}, nil, "httpsPrefix", "出站安全策略")
	p608PFAssert422FieldMsg(t, h, http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-meta-still-blocked",
		"httpsPrefix": "https://169.254.169.254/latest",
		"authType":    "none",
	}, nil, "httpsPrefix", "出站安全策略")

	// Even when global outboundStrict=false, api-call-rules admission stays fail-closed strict (422).
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    false,
		"outboundAllowlist": []string{},
	}, http.StatusOK, nil)
	p608PFAssert422FieldMsg(t, h, http.MethodPost, rulesURL, map[string]any{
		"name":        "p608-pf-strict-even-when-global-off",
		"httpsPrefix": "https://10.0.0.1/internal",
		"authType":    "none",
	}, nil, "httpsPrefix", "出站安全策略")
	p608PFAssert422FieldMsg(t, h, http.MethodPut, rulesURL+"/"+validRule.ID, map[string]any{
		"name":        "p608-pf-put-strict-when-global-off",
		"httpsPrefix": "https://127.0.0.1/local",
		"authType":    "none",
	}, nil, "httpsPrefix", "出站安全策略")
	h.API(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{},
	}, http.StatusOK, nil)

	// 5. Offline template save (sendAPI) rejects restricted & unmatched URLs (422) and accepts matched valid prefix (201).
	saveSendAPI := func(name, targetURL string) *http.Response {
		return h.DoRaw(http.MethodPost, deployBase+"/templates", p608PFMap{
			"name":    name,
			"version": "1",
			"steps": []p608PFMap{{
				"key": "call", "name": name, "type": execution.APICallType,
				"config": p608PFMap{"apiUrl": targetURL, "apiType": "POST"},
			}},
		}, nil)
	}
	for _, tc := range blockedCases {
		status, envErr := p608PFReadFieldErrors(t, saveSendAPI("tpl-"+tc.name, tc.sampleURL))
		if status != http.StatusUnprocessableEntity || len(envErr.Error.Details.Fields) == 0 ||
			envErr.Error.Details.Fields[0].Field != "steps[0].config.apiUrl" ||
			!strings.Contains(envErr.Error.Details.Fields[0].Message, tc.wantMsg) {
			t.Fatalf("template %s got HTTP %d fields=%+v, want 422 steps[0].config.apiUrl (%s)", tc.name, status, envErr.Error.Details.Fields, tc.wantMsg)
		}
	}
	statusOut, errOut := p608PFReadFieldErrors(t, saveSendAPI("tpl-outside", "https://api.example.invalid/outside/ping"))
	if statusOut != http.StatusUnprocessableEntity || len(errOut.Error.Details.Fields) == 0 ||
		errOut.Error.Details.Fields[0].Field != "steps[0].config.apiUrl" ||
		!strings.Contains(errOut.Error.Details.Fields[0].Message, "没有登记接口调用规则") {
		t.Fatalf("outside prefix got HTTP %d fields=%+v", statusOut, errOut.Error.Details.Fields)
	}
	okResp := saveSendAPI("tpl-allowed", "https://api.example.invalid/v2/ping")
	defer okResp.Body.Close()
	if okResp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(okResp.Body)
		t.Fatalf("allowed sendAPI template save got HTTP %d: %s", okResp.StatusCode, string(raw))
	}
	t.Log("P6-08/F4 post-fix offline create/update/allowlist/template outbound admission verified")
}
