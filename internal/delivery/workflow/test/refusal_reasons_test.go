package workflow_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// A refusal says what to change. Only failures the user cannot act on, such as
// a database error, answer with a general sentence.
func TestDeliveryRefusalsNameTheReasonPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	const script, conf = "#!/bin/sh\nsleep 3\n", "es\n"
	rel := writeManifestFixture(t, h.KitRoot, "es/1.0.0", map[string]any{
		"formatVersion": 2, "product": "es", "version": "1.0.0",
		"artifactory": []map[string]any{{"id": "es", "type": "package", "name": "es.conf", "service_name": "es",
			"version": "1.0.0", "path": "/es.conf", "checksum_sha256": sha256Hex(conf), "size": len(conf)}},
		"services": []map[string]any{{"name": "es", "app": "es", "tier": "M1", "deployMode": "release", "artifactRefs": []string{"es"}}},
		"scripts": []map[string]any{{"name": "es-install", "service": "es", "action": "install", "type": "shell",
			"path": "/install.sh", "sha256": sha256Hex(script)}},
	}, map[string]string{"/install.sh": script, "/es.conf": conf})
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)

	base := "/api/v1/environments/" + h.EnvID
	projects := base + "/delivery/projects"
	refused := func(path string, body map[string]any, status int, want string) {
		t.Helper()
		resp := h.DoRaw(http.MethodPost, path, body, nil)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var got struct {
			Error struct{ Message string }
		}
		if err := json.Unmarshal(raw, &got); err != nil || resp.StatusCode != status || got.Error.Message != want {
			t.Fatalf("POST %s: HTTP %d %s\nwant %d %q", path, resp.StatusCode, raw, status, want)
		}
	}
	create := func(name, scenario string) workflow.Project {
		t.Helper()
		var proj workflow.Project
		h.API(http.MethodPost, projects, map[string]any{"name": name, "product": "es", "scenario": scenario, "targetVersionId": pv.ID},
			http.StatusCreated, &proj)
		return proj
	}

	refused(base+"/site/prechecks", map[string]any{"versionId": "none"}, http.StatusUnprocessableEntity, "产品版本不存在")
	first := create("first", workflow.ScenarioDeploy)
	refused(projects, map[string]any{"name": "first", "product": "es", "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID},
		http.StatusConflict, "本环境已有同名的交付工程，请换一个名称")
	grow := create("grow", workflow.ScenarioScaleOut)
	refused(projects+"/"+grow.ID+"/plan", nil, http.StatusUnprocessableEntity, "没有可以部署的服务，请在部署规划里给服务选目标主机")

	host := h.Agents[0].Name
	h.API(http.MethodPut, base+"/site/plan", map[string]any{"product": "es", "versionId": pv.ID,
		"bindings": []map[string]any{{"serviceName": "es", "hosts": []string{host}}}}, http.StatusOK, nil)
	h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, nil)

	// Two projects install the same service on the same host.
	second := create("second", workflow.ScenarioDeploy)
	for _, proj := range []workflow.Project{first, second} {
		h.API(http.MethodPost, projects+"/"+proj.ID+"/plan", nil, http.StatusOK, nil)
	}
	h.API(http.MethodPost, projects+"/"+first.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &first)
	refused(projects+"/"+second.ID+"/actions/start", map[string]any{}, http.StatusConflict,
		"服务 es 在 "+host+" 上正由执行“first (全量部署 1.0.0)”占用，请等它结束后再提交")
	if done := waitProjectSettled(t, h, first.ID, 30*time.Second); done.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("the first project ended as %s", done.Status)
	}

	if _, err := h.DB.Exec(`UPDATE delivery_live_inventory SET previous_version='0.9.0',previous_version_id='' WHERE env_id=$1`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	back := create("back", workflow.ScenarioRollback)
	if _, err := h.DB.Exec(`UPDATE delivery_v2_projects SET target_version_id='',target_version='' WHERE id=$1`, back.ID); err != nil {
		t.Fatal(err)
	}
	refused(projects+"/"+back.ID+"/plan", nil, http.StatusUnprocessableEntity, "服务 es 的上一版本 0.9.0 不存在或无法唯一确定，无法生成回滚计划")
	if _, err := h.DB.Exec(`UPDATE delivery_v2_projects SET target_version_id='gone' WHERE id=$1`, back.ID); err != nil {
		t.Fatal(err)
	}
	refused(projects+"/"+back.ID+"/plan", nil, http.StatusUnprocessableEntity, "目标产品版本不存在")

	// An error the user cannot act on keeps its details out of the answer.
	if _, err := h.DB.Exec(`ALTER TABLE delivery_live_inventory RENAME TO delivery_live_inventory_away`); err != nil {
		t.Fatal(err)
	}
	resp := h.DoRaw(http.MethodPost, projects+"/"+second.ID+"/plan", nil, nil)
	defer resp.Body.Close()
	if raw, _ := io.ReadAll(resp.Body); resp.StatusCode < 400 || strings.Contains(string(raw), "delivery_live_inventory") {
		t.Fatalf("HTTP %d %s", resp.StatusCode, raw)
	}
}
