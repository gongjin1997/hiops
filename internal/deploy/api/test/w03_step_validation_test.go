package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/store"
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

// TestW03RejectEmptyUnknownStepsAndLegacyFormatStackPostgres reproduces W03:
//   - Saving/updating templates with empty or unknown step types must return 422 identifying the step.
//   - Zero-step templates cannot create stacks (422).
//   - Legacy-format templates (stepType instead of type) must return 422 on stack creation & run-group execution,
//     never silently falling back to startStep and reporting success.
func TestW03RejectEmptyUnknownStepsAndLegacyFormatStackPostgres(t *testing.T) {
	ctx := context.Background()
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

	// 4. Legacy-format template stored directly in deploy_templates (stepType instead of type) -> stack creation MUST return 422!
	legacyID := store.UID()
	legacyPayload := `{"amName":"旧格式模板","amVersion":"1.0.0","steps":[{"stepType":"script","stepName":"安装脚本"},{"stepType":"sendFile","stepName":"发文件"}]}`
	envDB, err := h.Server.OpenEnvironmentDB(ctx, h.EnvID)
	if err != nil {
		t.Fatalf("OpenEnvironmentDB: %v", err)
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2)`, legacyID, legacyPayload); err != nil {
		t.Fatalf("seed legacy template: %v", err)
	}

	resp = h.DoRaw(http.MethodPost, base+"/stacks", map[string]any{
		"name":       "旧格式模板建堆栈",
		"templateId": legacyID,
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("create stack from legacy-format template: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}

	// 5. Run group referencing legacy-format template -> execute MUST return 422!
	var rg deployapi.RunGroupRecord
	h.API(http.MethodPost, base+"/run-groups", map[string]any{
		"name": "含旧模板运行组",
		"members": []map[string]any{
			{"key": "m1", "templateId": legacyID, "name": "旧模板成员"},
		},
	}, http.StatusCreated, &rg)
	resp = h.DoRaw(http.MethodPost, base+"/run-groups/"+rg.ID+"/execute", map[string]any{
		"name": "旧模板运行组执行",
	}, nil)
	msg = readErrMessage(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(msg, "第 1 步") {
		t.Fatalf("execute run-group with legacy-format template: status=%d msg=%q, want 422 mentioning 第 1 步", resp.StatusCode, msg)
	}
}
