package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"hiops/internal/delivery/version"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func readErrMessage(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	if env.Error.Message != "" {
		return env.Error.Message
	}
	return string(raw)
}

// A template cannot hold steps without a type or of an unknown type, and one
// without steps cannot be deployed.
func TestW03RejectEmptyUnknownStepsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/deploy"

	// 1. Create template with empty step type -> 422 mentioning 第 1 步
	resp := h.DoRaw(http.MethodPost, base+"/templates", map[string]any{
		"name": "空步骤类型模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "未填类型步骤", "type": ""},
		},
	}, nil)
	msg := readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("create template empty step type: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}

	// 2. Create template with unknown step type -> 422 mentioning 第 2 步 and type name
	resp = h.DoRaw(http.MethodPost, base+"/templates", map[string]any{
		"name": "未知步骤类型模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "起始", "type": "startStep"},
			{"key": "s2", "name": "未知动作", "type": "bogusMagicStep"},
		},
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 2 步") || !strings.Contains(msg, "bogusMagicStep") {
		t.Fatalf("create template unknown step type: status=%d msg=%q, want 422 mentioning 第 2 步 and bogusMagicStep", resp.StatusCode, msg)
	}

	// 3. Zero-step template: allowed to save as draft, MUST NOT create a stack (422)
	var emptyTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", map[string]any{
		"name":  "无步骤模板",
		"steps": []map[string]any{},
	}, http.StatusCreated, &emptyTpl)

	// Update template with unknown step type -> 422
	resp = h.DoRaw(http.MethodPut, base+"/templates/"+emptyTpl.ID, map[string]any{
		"name": "无步骤模板",
		"steps": []map[string]any{
			{"key": "s1", "name": "非法", "type": "noSuchExecutor"},
		},
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("update template unknown step type: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}

	resp = h.DoRaw(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "空模板建堆栈",
		"templateId": emptyTpl.ID,
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("create stack from zero-step template: status=%d msg=%q, want 422", resp.StatusCode, msg)
	}
}

func TestLocalTemplateOwnershipPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h) + "/templates"
	steps := []deployapi.TemplateStep{{Type: "startStep", Key: "a", Name: "准备"}}
	local := configSave(t, h, stepMap{"name": "target", "steps": steps})
	before := versionState(t, h)
	for field, value := range (stepMap{"readOnly": true, "sourceVersionId": "product"}) {
		body := stepMap{"name": "local", "steps": steps, field: value}
		h.API(http.MethodPost, base, body, http.StatusBadRequest, nil)
		h.API(http.MethodPut, base+"/"+local, body, http.StatusBadRequest, nil)
	}
	unchangedVersions(t, h, before)
}

// 引入和新增环境都不向模板列表投放产品步骤。现场同名模板保留原来的编号和版本。
func TestProductStepsBelongToProjectPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h) + "/templates"
	local := configSave(t, h, stepMap{"name": "sample-db-init", "steps": []stepMap{{"key": "start", "name": "现场初始化", "type": "startStep"}}})
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json"}, http.StatusCreated, &pv)
	if len(pv.Templates) < 2 || len(pv.Templates["db-init"].Steps) == 0 {
		t.Fatalf("missing product steps: %+v", pv.Templates)
	}
	var here deployapi.DeployTemplateList
	h.API(http.MethodGet, base, nil, http.StatusOK, &here)
	if len(here.Items) != 1 || here.Items[0].ID != local || here.Items[0].Name != "sample-db-init" {
		t.Fatal("import changed local templates")
	}
	var newEnv struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", stepMap{
		"name": "w03-late-env", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage"),
	}, http.StatusCreated, &newEnv)
	var lateList deployapi.DeployTemplateList
	h.API(http.MethodGet, "/api/v1/environments/"+newEnv.ID+"/deploy/templates?page=1&pageSize=50", nil, http.StatusOK, &lateList)

	if len(lateList.Items) != 0 {
		t.Fatal("environment created with copied product templates")
	}
	h.API(http.MethodPost, configURL(h)+"/stacks", stepMap{"templateId": pv.ID}, http.StatusNotFound, nil)
}

func TestEnvironmentTemplateSQLSourcesPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	envBase := "/api/v1/environments/" + h.EnvID
	base := envBase + "/deploy"

	_, dbUser, dbPass, targetSchema := h.PGTargetSchema()
	parsedPG, err := url.Parse(h.DSN)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	pgPort, _ := strconv.Atoi(parsedPG.Port())
	if pgPort == 0 {
		pgPort = 5432
	}
	h.API(http.MethodPost, envBase+"/database-connections", stepMap{
		"name": "target-pg", "host": "127.0.0.1", "port": pgPort,
		"dbname": strings.TrimPrefix(parsedPG.Path, "/"), "username": dbUser, "password": dbPass,
		"settings": []stepMap{{"key": "sslmode", "value": "disable"}, {"key": "currentSchema", "value": targetSchema}},
	}, http.StatusCreated, nil)

	if _, err := h.DB.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE "%s".ordinary_rows (tag text NOT NULL)`, targetSchema)); err != nil {
		t.Fatal(err)
	}

	testkit.SaveDeliveryFile(t, h.DB, h.EnvID, "ordinary/ok.sql", "INSERT INTO ordinary_rows(tag) VALUES ('ORDINARY_OK');")
	raw, err := json.Marshal(stepMap{"connectionRef": "target-pg", "sqlFile": "s3://delivery/ordinary/ok.sql", "sqlVersion": "spoof"})
	if err != nil {
		t.Fatal(err)
	}
	service := h.Server.Execution
	direct, err := service.CreateRun(ctx, execution.CreateRunRequest{
		EnvID: h.EnvID, Kind: execution.KindTemplate, Name: "direct", Actor: "initial-admin", SourceRef: "template:direct",
		Steps: []execution.StepSpec{{Key: "ord-sql", ExecutorType: "sqlTool", Input: raw}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = service.AdvanceRun(ctx, direct.ID)
	stopped, err := service.GetRun(ctx, h.EnvID, direct.ID)
	if err != nil || stopped.Status != execution.StatusFailed {
		t.Fatalf("unbound file executed: %s, %v", stopped.Status, err)
	}
	var ordTpl deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/templates", stepMap{
		"name": "ordinary-sql-tpl",
		"steps": []stepMap{{
			"key": "ord-sql", "name": "普通数据库脚本", "type": "sqlTool",
			"config": stepMap{"connectionRef": "target-pg", "sqlFile": "s3://delivery/ordinary/ok.sql", "sqlVersion": "ord-v1"},
		}},
	}, http.StatusCreated, &ordTpl)
	var ordStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"name": "ord-stack", "templateId": ordTpl.ID}, http.StatusAccepted, &ordStack)
	if ordStack.Status != execution.StatusSucceeded {
		t.Fatalf("ordinary SQL stack failed: status=%s run=%+v", ordStack.Status, ordStack.Run)
	}
	var ordCount int
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".ordinary_rows WHERE tag='ORDINARY_OK'`, targetSchema)).Scan(&ordCount); err != nil || ordCount != 1 {
		t.Fatalf("ordinary SQL write count=%d err=%v", ordCount, err)
	}
	var ordRG deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", stepMap{
		"name": "ord-rg", "members": []stepMap{{"key": "m1", "templateId": ordTpl.ID}},
	}, http.StatusCreated, &ordRG)
	var ordRGStack deployapi.StackRecord
	h.API(http.MethodPost, base+"/stacks", stepMap{"templateKind": "group", "templateId": ordRG.ID}, http.StatusAccepted, &ordRGStack)
	if ordRGStack.Status != execution.StatusSucceeded {
		t.Fatalf("ordinary SQL run-group failed: status=%s run=%+v", ordRGStack.Status, ordRGStack.Run)
	}

	// 连接名可从配置中心的同名环境参数采用。这里验证手填、组合与错误目标。
	binding := stepMap{"name": "select-database", "parameters": []stepMap{{"key": "DB_REF", "type": "string", "required": true}},
		"steps": []stepMap{{"key": "load", "name": "导入", "type": "sqlTool", "config": stepMap{"connectionRef": "${DB_REF}", "sqlContent": "INSERT INTO ordinary_rows(tag) VALUES ('dynamic')"}}}}
	id := configSave(t, h, binding)
	before := versionState(t, h)
	for _, value := range []string{"unregistered", "${another}"} {
		badStep(t, h, "POST", base+"/stacks", stepMap{"templateId": id, "parameters": stepMap{"DB_REF": value}}, "steps[0].config.connectionRef")
	}
	unchangedVersions(t, h, before)
	var g deployapi.RunGroupRecord
	h.API("POST", base+"/run-groups", stepMap{"name": "multi", "members": []stepMap{{"key": "db", "templateId": id}}}, 201, &g)
	for _, request := range []stepMap{{"templateId": id}, {"templateKind": "group", "templateId": g.ID}} {
		request["parameters"] = stepMap{"DB_REF": "target-pg"}
		var stack deployapi.StackRecord
		h.API("POST", base+"/stacks", request, 202, &stack)
		if stack.Status != execution.StatusSucceeded || stack.Run == nil || len(stack.Run.Steps) != 1 || !strings.Contains(string(stack.Run.Steps[0].Input), `"target-pg"`) {
			t.Fatalf("connection not resolved for %s: %s", request["templateId"], stack.Status)
		}
		targets := stack.Run.Steps[0].Targets
		if len(targets) != 1 || targets[0].TargetKind != execution.TargetDatabase || targets[0].TargetKey != "database:/target-pg" {
			t.Fatalf("SQL targets for %s: %+v", request["templateId"], targets)
		}
	}
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".ordinary_rows WHERE tag='dynamic'`, targetSchema)).Scan(&ordCount); err != nil || ordCount != 2 {
		t.Fatalf("resolved SQL count=%d err=%v", ordCount, err)
	}
}

func TestTemplateConnectionDraftPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h)
	body := stepMap{"name": "choose-later", "steps": []stepMap{{"name": "load", "type": "sqlTool", "config": stepMap{"connectionRef": "${REF}", "sqlContent": "SELECT 1"}}}}
	for _, def := range []stepMap{{"key": "OTHER", "type": "string"}, {"key": "REF", "type": "string", "sensitive": true}, {"key": "REF", "type": "host"}, {"key": "REF", "type": "bool"}} {
		body["parameters"] = []stepMap{def}
		badStep(t, h, "POST", base+"/templates", body, "steps[0].config.connectionRef")
	}
	body["parameters"] = []stepMap{{"key": "REF", "type": "string"}}
	configSave(t, h, body)
	body["steps"].([]stepMap)[0]["config"] = stepMap{"connectionRef": "${REF}", "sqlFile": "s3://delivery/a.sql"}
	badStep(t, h, "POST", base+"/templates", body, "steps[0].config.sqlVersion")
	delete(body["steps"].([]stepMap)[0], "config")
	badStep(t, h, "POST", base+"/templates", body, "steps[0].config.connectionRef")
}
