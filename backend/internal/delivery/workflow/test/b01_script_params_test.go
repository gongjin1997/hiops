package workflow_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB01SiteParamsReachHostScriptsPostgres verifies all B01 requirements against real hiops-agent:
//  1. sample-erp 1.1.0 order-api receives ORDER_RATE_LIMIT=250 (no :-default fallback) and prints rate_limit=250;
//  2. Parameter value with spaces and Chinese arrives verbatim;
//  3. Manifest with reserved env key (PATH) is rejected on import with the key listed in the error;
//  4. Upgrading to 1.1.0 with the SAME script SHA-256 but an added parameter creates a new registration revision
//     and delivers the new parameter to the already-synced Agent;
//  5. Parameter exceeding 2048 bytes fails clearly with file-delivery hint.
func TestB01SiteParamsReachHostScriptsPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()

	// ---- Case 3: Reserved env key PATH rejected on import ----
	artBody := "cfg=1\n"
	artSHA := sha256Hex(artBody)
	scBody := "#!/bin/sh\nset -eu\necho ok\n"
	scSHA := sha256Hex(scBody)
	relBadKey := writeManifestFixture(t, h.KitRoot, "b01-bad-key/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b01-bad-key",
		"name":          "非法参数名测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "art-1", "type": "package", "name": "a.conf", "service_name": "app-a", "version": "1.0.0",
			"path": "/a.conf", "checksum_sha256": artSHA, "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "app-a", "app": "b01-bad-key", "tier": "M1", "deployMode": "template",
			"artifactRefs": []string{"art-1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 300,
		}},
		"parameters": []map[string]any{{
			"key": "PATH", "scope": "environment", "type": "string", "required": true, "description": "非法保留键",
		}},
		"scripts": []map[string]any{{
			"name": "app-a-deploy", "service": "app-a", "type": "shell", "path": "/deploy.sh", "sha256": scSHA,
			"params": []string{"PATH"},
		}},
	}, map[string]string{"/a.conf": artBody, "/deploy.sh": scBody})

	badKeyResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": relBadKey,
	}, nil)
	badKeyBody, _ := io.ReadAll(badKeyResp.Body)
	_ = badKeyResp.Body.Close()
	if badKeyResp.StatusCode == http.StatusCreated {
		t.Fatal("Case 3: expected manifest with PATH param key to be rejected")
	}
	if !strings.Contains(string(badKeyBody), "PATH") {
		t.Fatalf("Case 3: expected error message to list offending key PATH, got: %s", string(badKeyBody))
	}

	// ---- Case 1: sample-erp 1.1.0 ORDER_RATE_LIMIT=250 arrives in real agent job output ----
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v110)
	// Z5: version scripts auto-register on import with B01 param_rules.

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v110.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "report-worker", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "18080"},
			{"key": "ORDER_RATE_LIMIT", "scope": "service", "service": "order-api", "value": "250"},
		},
	}, http.StatusOK, nil)

	var pre110 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, &pre110)
	if !pre110.GateSatisfied {
		t.Fatalf("Case 1 precheck failed: %+v", pre110)
	}

	var proj1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b01-sample-110",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v110.ID,
	}, http.StatusCreated, &proj1)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)

	settled1 := waitProjectSettled(t, h, proj1.ID, 30*time.Second)
	if settled1.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("Case 1: expected pending_acceptance, got %s (%+v)", settled1.Status, settled1.Summary)
	}

	var orderOut string
	if err := h.DB.QueryRowContext(ctx, `SELECT coalesce(t.output_json::text, '') || ' ' || coalesce(t.error_message, '')
FROM exec_targets t
JOIN exec_steps s ON s.id = t.step_id
WHERE t.run_id = $1 AND s.executor_type = 'script' AND s.name LIKE 'order-api%' LIMIT 1`, settled1.ExecutionRunID).Scan(&orderOut); err != nil {
		t.Fatalf("Case 1: query order-api target output: %v", err)
	}
	if !strings.Contains(orderOut, "rate_limit=250") {
		t.Fatalf("Case 1: expected real agent output to contain rate_limit=250, got: %s", orderOut)
	}

	// ---- Case 2 & 4: Spaces + Chinese value verbatim, AND same script digest upgraded with an added param ----
	// Use the EXACT SAME script file & SHA-256 in v1.0.0 and v1.1.0!
	sameScript := "#!/bin/sh\nset -eu\nprintf 'site=[%s] extra=[%s] tag=[%s] act=[%s] svc=[%s] ver=[%s] host=[%s]\\n' \"${SITE_LABEL}\" \"${EXTRA_TAG-unset}\" \"${RELEASE_TAG-unset}\" \"${HIOPS_ACTION}\" \"${HIOPS_SERVICE}\" \"${HIOPS_VERSION}\" \"${HIOPS_HOST}\"\n"
	sameScriptSHA := sha256Hex(sameScript)
	artV1 := "payload-v1\n"
	artV2 := "payload-v2\n"

	relUpg1 := writeManifestFixture(t, h.KitRoot, "b01-upg/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b01-upg",
		"name":          "同摘要加参数产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "art-1", "type": "package", "name": "svc.conf", "service_name": "echo-svc", "version": "1.0.0",
			"path": "/svc.conf", "checksum_sha256": sha256Hex(artV1), "size": len(artV1),
		}},
		"services": []map[string]any{{
			"name": "echo-svc", "app": "b01-upg", "tier": "M1", "deployMode": "template",
			"artifactRefs": []string{"art-1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 300,
		}},
		"parameters": []map[string]any{{
			"key": "SITE_LABEL", "scope": "environment", "type": "string", "required": true, "description": "现场标签", "defaultValue": "site-fallback",
		}},
		"scripts": []map[string]any{{
			"name": "echo-svc-deploy", "service": "echo-svc", "type": "shell", "path": "/deploy.sh", "sha256": sameScriptSHA,
			"params": []string{"SITE_LABEL"},
		}},
	}, map[string]string{"/svc.conf": artV1, "/deploy.sh": sameScript})

	var upgV1 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relUpg1}, http.StatusCreated, &upgV1)

	chineseVal := "华东 生产 集群-01"
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b01-upg",
		"versionId": upgV1.ID,
		"bindings": []map[string]any{
			{"serviceName": "echo-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "SITE_LABEL", "scope": "environment", "value": chineseVal},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": upgV1.ID}, http.StatusCreated, nil)

	var projU1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b01-upg-1.0.0", "product": "b01-upg", "scenario": workflow.ScenarioDeploy, "targetVersionId": upgV1.ID,
	}, http.StatusCreated, &projU1)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projU1.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projU1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	sU1 := waitProjectSettled(t, h, projU1.ID, 30*time.Second)
	if sU1.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("Case 2: v1.0.0 deploy failed: %+v", sU1.Summary)
	}
	var outU1 string
	if err := h.DB.QueryRowContext(ctx, `SELECT coalesce(t.output_json::text,'') FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id WHERE t.run_id=$1 AND s.executor_type='script' LIMIT 1`, sU1.ExecutionRunID).Scan(&outU1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outU1, "site=["+chineseVal+"]") {
		t.Fatalf("Case 2: expected Chinese + space value verbatim in output, got: %s", outU1)
	}
	if !strings.Contains(outU1, "act=[install]") || !strings.Contains(outU1, "svc=[echo-svc]") || !strings.Contains(outU1, "ver=[1.0.0]") || !strings.Contains(outU1, "host=["+h.Agents[0].Name+"]") {
		t.Fatalf("Case 2: expected HIOPS_* fixed platform vars in output, got: %s", outU1)
	}

	// Now import v1.1.0 with the EXACT SAME script SHA-256, adding EXTRA_TAG parameter!
	relUpg2 := writeManifestFixture(t, h.KitRoot, "b01-upg/1.1.0", map[string]any{
		"formatVersion": 2,
		"product":       "b01-upg",
		"name":          "同摘要加参数产品",
		"version":       "1.1.0",
		"upgradeFrom":   []string{"1.0.0"},
		"artifactory": []map[string]any{{
			"id": "art-1", "type": "package", "name": "svc.conf", "service_name": "echo-svc", "version": "1.1.0",
			"path": "/svc.conf", "checksum_sha256": sha256Hex(artV2), "size": len(artV2),
		}},
		"services": []map[string]any{{
			"name": "echo-svc", "app": "b01-upg", "tier": "M1", "deployMode": "template",
			"artifactRefs": []string{"art-1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 300,
		}},
		"parameters": []map[string]any{
			{"key": "SITE_LABEL", "scope": "environment", "type": "string", "required": true, "description": "现场标签", "defaultValue": "site-fallback"},
			{"key": "EXTRA_TAG", "scope": "service", "service": "echo-svc", "type": "string", "required": true, "description": "新增参数"},
			{"key": "RELEASE_TAG", "scope": "service", "service": "echo-svc", "type": "string", "required": true, "defaultValue": "release 1.1.0"},
		},
		"scripts": []map[string]any{{
			"name": "echo-svc-deploy", "service": "echo-svc", "type": "shell", "path": "/deploy.sh", "sha256": sameScriptSHA,
			"params": []string{"SITE_LABEL", "EXTRA_TAG", "RELEASE_TAG"},
		}},
	}, map[string]string{"/svc.conf": artV2, "/deploy.sh": sameScript})

	var upgV2 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relUpg2}, http.StatusCreated, &upgV2)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b01-upg",
		"versionId": upgV2.ID,
		"bindings": []map[string]any{
			{"serviceName": "echo-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "SITE_LABEL", "scope": "environment", "value": chineseVal},
			{"key": "EXTRA_TAG", "scope": "service", "service": "echo-svc", "value": "新增参数-2026"},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": upgV2.ID}, http.StatusCreated, nil)

	var projU2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b01-upg-1.1.0", "product": "b01-upg", "scenario": workflow.ScenarioUpgrade, "targetVersionId": upgV2.ID,
	}, http.StatusCreated, &projU2)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projU2.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projU2.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	sU2 := waitProjectSettled(t, h, projU2.ID, 30*time.Second)
	if sU2.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("Case 4: v1.1.0 upgrade with same script digest + new param failed: %+v", sU2.Summary)
	}
	var outU2 string
	if err := h.DB.QueryRowContext(ctx, `SELECT coalesce(t.output_json::text,'') FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id WHERE t.run_id=$1 AND s.executor_type='script' LIMIT 1`, sU2.ExecutionRunID).Scan(&outU2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outU2, "site=["+chineseVal+"] extra=[新增参数-2026] tag=[release 1.1.0]") || !strings.Contains(outU2, "act=[upgrade]") {
		t.Fatalf("Case 4: expected explicit SITE_LABEL, EXTRA_TAG, frozen RELEASE_TAG and act=upgrade in output, got: %s", outU2)
	}

	// ---- Case 5: Parameter > 2048 bytes fails clearly with file-delivery hint ----
	longVal := strings.Repeat("x", 2050)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "b01-upg",
		"versionId": upgV2.ID,
		"bindings": []map[string]any{
			{"serviceName": "echo-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "SITE_LABEL", "scope": "environment", "value": longVal},
			{"key": "EXTRA_TAG", "scope": "service", "service": "echo-svc", "value": "ok"},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": upgV2.ID}, http.StatusCreated, nil)
	var projLong workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b01-long-param", "product": "b01-upg", "scenario": workflow.ScenarioDeploy, "targetVersionId": upgV2.ID,
	}, http.StatusCreated, &projLong)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projLong.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projLong.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	sLong := waitProjectSettled(t, h, projLong.ID, 30*time.Second)
	if sLong.Status != workflow.StatusFailed {
		t.Fatalf("Case 5: expected project with >2048 byte param to fail, got %s", sLong.Status)
	}
	var errMsg string
	_ = h.DB.QueryRowContext(ctx, `SELECT coalesce(last_error,'') FROM delivery_v2_plan_items WHERE project_id=$1 LIMIT 1`, projLong.ID).Scan(&errMsg)
	if !strings.Contains(errMsg, "2048") || !strings.Contains(errMsg, "文件") {
		t.Fatalf("Case 5: expected error mentioning 2048 bytes and file delivery hint, got: %q", errMsg)
	}
}
