package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/store"
)

func TestUnifiedExecMixedAgentAndSaltBatchAndStackOpsPostgres(t *testing.T) {
	ctx := t.Context()
	credKey := strings.Repeat("5a", 32)
	s, h := projectionServer(t, Options{
		Delivery: delivery.Options{CredentialKey: credKey},
	})
	ts := httptest.NewServer(h)
	defer ts.Close()
	admin := loginProjectionUser(t, h, "admin")

	const (
		agentNodeID = "unified-agent-node"
		agentHost   = "unified-agent-host"
		agentIP     = "10.22.0.10"
		agentToken  = "unified-agent-token-0123456789abcdef"
		saltHost    = "unified-salt-host"
		saltIP      = "10.22.0.20"
		saltAssetID = "asset-unified-salt-1"
		scriptID    = "scr-unified-restart"
		scriptBody  = "#!/bin/sh\necho unified-ok\n"
	)

	execSQL := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("SQL failed (%s): %v", q, err)
		}
	}

	// 1. Seed one Go Agent host and one Salt-bound host in the same environment.
	execSQL(`INSERT INTO nodes(id,project_id,name,address,environment,token_hash)
 VALUES($1,'main',$2,$3,'staging',$4)`, agentNodeID, agentHost, agentIP, tokenDigest(agentToken))
	seedSaltHostFixture(t, s, credKey, "https://127.0.0.1:8000", "main", saltAssetID, saltHost, saltIP, saltHost)

	// Seed an approved script in ops_script_t with matching SHA-256 digest and synced node cache.
	scriptDigest := releaseHash([]byte(scriptBody))
	execSQL(`INSERT INTO ops_script_t(id,appid,script_name,script_desc,type,content,sha256,parameters,grade,script_status,created_by,created_date,approved_by,approved_at)
 VALUES($1,'main','统一重启脚本','测试','shell',$2,$3,'[]','1','approved','initial-admin',now(),'initial-admin',now())`, scriptID, scriptBody, scriptDigest)
	execSQL(`INSERT INTO ops_node_script_sync(node_id,project_id,node_name,synced_revision,synced_digests)
 VALUES($1,'main',$2,1,jsonb_build_array($3::text))`, agentNodeID, agentHost, scriptDigest)

	// 2. Submit ONE ops runscript job targeting BOTH the Go Agent host AND the Salt host!
	mode := 0
	var jobOut portalInput
	identityRequest(t, h, http.MethodPost, httpx.LegacyPrefix+"/foundation/api/basicom/runscript/start", portalInput{
		"jobName":     "mixed-channel-batch",
		"taskExeType": "runscript",
		"jobType":     mode,
		"timeout":     300,
		"executeUser": "root",
		"agentTag":    0,
		"serverList": []portalInput{
			{"hostName": agentHost, "ip1": agentIP},
			{"hostName": saltHost, "ip1": saltIP},
		},
		"jobParameters": portalInput{
			"scriptType": "shell",
			"script":     scriptBody,
		},
	}, admin, 200, &jobOut)
	if jobOut["code"] != "200" {
		t.Fatalf("mixed-channel runscript job failed: %+v", jobOut)
	}
	mixedJobID := portalText(jobOut, "data")
	var agentTargets, saltTargets int
	if err := s.DB.QueryRowContext(ctx, `SELECT
 count(*) FILTER (WHERE transport='agent' AND node_name=$2),
 count(*) FILTER (WHERE transport='salt' AND node_name=$3)
 FROM `+store.LegacyTablePrefix+`basic_targets WHERE job=$1`, mixedJobID, agentHost, saltHost).Scan(&agentTargets, &saltTargets); err != nil {
		t.Fatal(err)
	}
	if agentTargets != 1 || saltTargets != 1 {
		t.Fatalf("expected 1 agent + 1 salt target in one mixed batch, got agent=%d salt=%d", agentTargets, saltTargets)
	}

	// 3. Configure deployment template "堆栈运维" tab (commands + observe-typed status checks) via /api/v1.
	var saveTpl portalInput
	identityRequest(t, h, http.MethodPost, deploy.Prefix+"/save", portalInput{
		"amName": "统一通道模板", "amVersion": "1.0.0", "amType": "app", "share": "N",
		"steps": []portalInput{{"stepType": "startStep", "stepName": "开始"}},
	}, admin, 200, &saveTpl)
	tplID := portalText(saveTpl, "data")
	if tplID == "" {
		t.Fatalf("save template failed: %+v", saveTpl)
	}

	// Start a local TCP listener for the DB-configured stack status check.
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close()
	go func() {
		for {
			c, err := tcpLn.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	tcpPort := tcpLn.Addr().(*net.TCPAddr).Port

	var savedOps deploy.StackOpsConfig
	identityRequest(t, h, http.MethodPut, fmt.Sprintf("/api/v1/environments/main/deploy/templates/%s/stack-ops?version=1.0.0", tplID), map[string]any{
		"commands": []map[string]any{
			{
				"commandName":    "restart",
				"scriptId":       scriptID,
				"paramMappings":  map[string]string{"TARGET_PORT": "${port}"},
				"timeoutSeconds": 120,
				"execUser":       "root",
			},
		},
		"statusChecks": []map[string]any{
			{
				"name":           "service-tcp",
				"checkType":      string(observe.CheckTypeTCP),
				"config":         map[string]any{"host": "127.0.0.1", "port": tcpPort},
				"timeoutSeconds": 5,
			},
		},
	}, admin, 200, &savedOps)
	if len(savedOps.Commands) != 1 || savedOps.Commands[0].ScriptStatus != "approved" || len(savedOps.StatusChecks) != 1 {
		t.Fatalf("unexpected saved stack ops: %+v", savedOps)
	}

	// Create stack group + two stack instances (one on Go Agent host, one on Salt host).
	var grpOut portalInput
	identityRequest(t, h, http.MethodPost, deploy.StackPrefix+"/addGroup", portalInput{
		"groupName": "统一堆栈组", "appModelId": tplID, "amVersion": "1.0.0", "appStackId": []string{},
	}, admin, 200, &grpOut)
	groupID := portalText(mapField(grpOut, "data"), "groupId")
	var agentStackOut, saltStackOut portalInput
	identityRequest(t, h, http.MethodPost, deploy.StackPrefix+"/addStack", portalInput{
		"hostName": agentHost, "hostIp": agentIP, "port": fmt.Sprintf("%d", tcpPort), "runUser": "root",
		"groupId": groupID, "workPath": "/opt/hiops", "appModelId": tplID, "amVersion": "1.0.0", "command": []portalInput{},
	}, admin, 200, &agentStackOut)
	identityRequest(t, h, http.MethodPost, deploy.StackPrefix+"/addStack", portalInput{
		"hostName": saltHost, "hostIp": saltIP, "port": "9090", "runUser": "root",
		"groupId": groupID, "workPath": "/opt/hiops", "appModelId": tplID, "amVersion": "1.0.0", "command": []portalInput{},
	}, admin, 200, &saltStackOut)
	agentStackID := portalText(agentStackOut, "data")
	saltStackID := portalText(saltStackOut, "data")

	// 4. Trigger stack ops command on BOTH Go Agent stack AND Salt stack via unified /api/v1 endpoint!
	var agentCmdResp, saltCmdResp map[string]any
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/deploy/stacks/%s/ops/commands/restart/run", agentStackID), nil, admin, 200, &agentCmdResp)
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/deploy/stacks/%s/ops/commands/restart/run", saltStackID), nil, admin, 200, &saltCmdResp)
	if agentCmdResp["receipt"].(map[string]any)["channel"] != "agent" {
		t.Fatalf("expected agent channel for agent stack, got %+v", agentCmdResp)
	}
	if saltCmdResp["receipt"].(map[string]any)["channel"] != "salt" {
		t.Fatalf("expected salt channel for salt stack, got %+v", saltCmdResp)
	}

	// 5. Run a real Go Agent and verify DB-configured stack status check executes on the node and updates stack status!
	// Complete any queued runscript target on agentHost first so the real Agent picks up our check immediately.
	execSQL(`UPDATE `+store.LegacyTablePrefix+`basic_targets SET status='success',finished_at=now() WHERE node_name=$1`, agentHost)
	agentDir := t.TempDir()
	agentRoot := filepath.Join(agentDir, "state")
	if err := os.MkdirAll(agentRoot, 0700); err != nil {
		t.Fatal(err)
	}
	reportInv := false
	agentCtx, stopAgent := context.WithCancel(ctx)
	defer stopAgent()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.Run(agentCtx, agent.Options{
			Root:            agentRoot,
			ServerURL:       ts.URL,
			NodeID:          agentNodeID,
			Token:           agentToken,
			PollInterval:    25 * time.Millisecond,
			ReportInventory: &reportInv,
		})
	}()

	var statusResp map[string]any
	identityRequest(t, h, http.MethodPost, fmt.Sprintf("/api/v1/environments/main/deploy/stacks/%s/ops/status/check", agentStackID), nil, admin, 200, &statusResp)
	stopAgent()
	<-agentDone
	if statusResp["verdict"] != observe.VerdictPassed {
		t.Fatalf("expected DB-configured stack status check to pass on real Go Agent, got %+v", statusResp)
	}
	var opsView map[string]any
	identityRequest(t, h, http.MethodGet, fmt.Sprintf("/api/v1/environments/main/deploy/stacks/%s/ops", agentStackID), nil, admin, 200, &opsView)
	if opsView["serviceStatus"] != "normal" || opsView["runningStatus"] != "running" {
		t.Fatalf("expected stack view updated to normal/running, got %+v", opsView)
	}
}
