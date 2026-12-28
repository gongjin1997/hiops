package ops_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"hiops/cmd/hiops-agent/cli"
	"hiops/internal/agentproto"
	"hiops/internal/delivery/engineering"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit"
)

func TestScriptRegistrationWordingOffline(t *testing.T) {
	if got := ops.ScriptStatusLabel(ops.ScriptStatusApproved); got != "已登记" {
		t.Fatalf("approved label got %q, want 已登记", got)
	}

	// 2. Builtin script step description uses registration wording.
	var foundScript bool
	for _, desc := range execution.BuiltinStepTypes {
		if desc.Type == "script" {
			foundScript = true
			if !strings.Contains(desc.Description, "已登记脚本") || strings.Contains(desc.Description, "批准") {
				t.Fatalf("builtin script description still uses legacy wording: %q", desc.Description)
			}
		}
	}
	if !foundScript {
		t.Fatal("missing builtin script step descriptor")
	}

	// 3. Observe script check missing script identifier uses registration wording.
	def := observe.CheckDefinition{
		Name:      "脚本检查",
		CheckType: observe.CheckTypeScript,
		Config:    observe.CheckConfig{},
	}
	err := observe.ValidateCheck(&def, false).Err()
	if err == nil || !strings.Contains(err.Error(), "缺少已登记脚本标识") || strings.Contains(err.Error(), "批准") {
		t.Fatalf("observe script check error unexpected: %v", err)
	}

	// Both plain and parameterized commands require a registered script.
	routes := httpx.NewRouteRegistry(nil)
	svc := jobsapi.NewService(jobsapi.Options{Routes: routes})
	svc.RegisterRoutes(http.NewServeMux())
	var foundCmdRoute bool
	for _, rt := range routes.Specs() {
		if rt.OperationID == "executeOpsCommand" {
			foundCmdRoute = true
			if !strings.Contains(rt.Summary, "已登记脚本") || !strings.Contains(rt.Summary, "参数声明") || strings.Contains(rt.Summary, "批准") {
				t.Fatalf("executeOpsCommand summary unexpected: %q", rt.Summary)
			}
		}
	}
	if !foundCmdRoute {
		t.Fatal("executeOpsCommand route not registered")
	}

	// 5. hiops-agent CLI help keeps the release trust list wording.
	var helpBuf bytes.Buffer
	if err := cli.Run(context.Background(), []string{"--help"}, strings.NewReader(""), &helpBuf); err != nil {
		t.Fatalf("cli --help failed: %v", err)
	}
	helpText := helpBuf.String()
	if want := "--supervisor-trust <文件>     本地版本号到 SHA-256 摘要的批准清单文件"; !strings.Contains(helpText, want) {
		t.Fatalf("cli --help missing expected line %q", want)
	}
}

func TestOpsModelAndCheckScriptRegistrationWordingPostgres(t *testing.T) {
	ctx := context.Background()
	db := testkit.Postgres(t)
	statusSQL(t, db, `
CREATE TABLE IF NOT EXISTS env_storages (environment_id text PRIMARY KEY, namespace text NOT NULL);
CREATE TABLE IF NOT EXISTS ops_scripts (
	id text PRIMARY KEY,
	appid text NOT NULL DEFAULT '',
	script_name text NOT NULL DEFAULT '',
	script_desc text NOT NULL DEFAULT '',
	type text NOT NULL DEFAULT 'shell',
	content text NOT NULL DEFAULT '',
	sha256 text NOT NULL DEFAULT '',
	execute_user text NOT NULL DEFAULT '',
	param_rules jsonb NOT NULL DEFAULT '{}'::jsonb,
	grade text NOT NULL DEFAULT 'ordinary',
	script_status text NOT NULL DEFAULT '',
	approved_by text NOT NULL DEFAULT '',
	approved_at timestamptz,
	revoked_by text NOT NULL DEFAULT '',
	revoked_at timestamptz,
	revoke_comment text NOT NULL DEFAULT '',
	registry_revision bigint NOT NULL DEFAULT 0,
	created_by text NOT NULL DEFAULT '',
	created_date timestamptz NOT NULL DEFAULT now(),
	last_updated_by text NOT NULL DEFAULT '',
	last_updated_date timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS ops_script_registry_meta (
	app_id text PRIMARY KEY,
	revision bigint NOT NULL DEFAULT 0,
	updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS ops_node_script_sync (
	node_id text PRIMARY KEY,
	environment_id text NOT NULL DEFAULT '',
	node_name text NOT NULL DEFAULT '',
	synced_revision bigint NOT NULL DEFAULT 0,
	synced_digests jsonb NOT NULL DEFAULT '[]'::jsonb,
	synced_at timestamptz
);
CREATE TABLE IF NOT EXISTS node_agents (
	id text PRIMARY KEY,
	environment_id text NOT NULL,
	name text NOT NULL,
	address text NOT NULL DEFAULT '192.0.2.10',
	disabled_at timestamptz,
	retired_at timestamptz
);
INSERT INTO env_storages(environment_id,namespace) VALUES('main',current_schema());
INSERT INTO node_agents(id,environment_id,name) VALUES('node-1','main','host-unsynced');
INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,execute_user,script_status,approved_at,registry_revision)
VALUES
  ('scr-ok','main','ok-script','shell','echo ok',encode(sha256('echo ok'::bytea),'hex'),'runner','approved',now(),2),
  ('scr-tampered','main','tampered-script','shell','echo changed',encode(sha256('echo orig'::bytea),'hex'),'runner','approved',now(),3),
  ('scr-revoked','main','revoked-script','shell','echo revoked',encode(sha256('echo revoked'::bytea),'hex'),'runner','revoked',now(),4);`)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	// 1. ops.ListScriptsTx digest-mismatch warning uses "内容与登记时不一致" while keeping status="approved".
	list, err := ops.ListScriptsTx(ctx, tx, "main", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var checkedTampered bool
	for _, rec := range list {
		if rec.ID == "scr-tampered" {
			checkedTampered = true
			if rec.Status != ops.ScriptStatusApproved || !rec.DigestMismatch || rec.Warning != "内容与登记时不一致" {
				t.Fatalf("unexpected tampered record: %+v", rec)
			}
		}
	}
	if !checkedTampered {
		t.Fatal("scr-tampered missing from ListScriptsTx")
	}

	// 2. ops.PrecheckScriptTargetsTx missing-node reason & hint use "登记" (no "批准").
	pre, err := ops.PrecheckScriptTargetsTx(ctx, tx, "main", "scr-ok", "shell", "echo ok", []string{"host-unsynced"})
	if err != nil {
		t.Fatal(err)
	}
	if pre.Ready || !strings.Contains(pre.Reason, "尚未同步已登记脚本") || strings.Contains(pre.Reason, "批准") ||
		!strings.Contains(pre.ActionHint, "核对脚本登记与下发状态") || strings.Contains(pre.ActionHint, "批准") {
		t.Fatalf("unexpected precheck result: %+v", pre)
	}

	// 3. delivery/engineering.BuildServiceCheckWork non-approved & digest-mismatch use registration wording.
	engSvc := &engineering.Service{}
	if _, err := tx.ExecContext(ctx, "UPDATE ops_scripts SET script_name='ok-script' WHERE id='scr-revoked'"); err != nil {
		t.Fatal(err)
	}
	work, err := engSvc.BuildServiceCheckWork(ctx, tx, "main", observe.CheckDefinition{CheckType: observe.CheckTypeScript, Config: observe.CheckConfig{ScriptID: "scr-ok"}})
	if err != nil || work.ScriptType != "shell" || work.ScriptDigest != agentproto.ScriptContentDigest("echo ok") {
		t.Fatalf("registration ID did not resolve the intended same-name row: %v", err)
	}
	for _, id := range []string{"ok-script", work.ScriptDigest} {
		if _, err := engSvc.BuildServiceCheckWork(ctx, tx, "main", observe.CheckDefinition{CheckType: observe.CheckTypeScript, Config: observe.CheckConfig{ScriptID: id}}); err == nil {
			t.Fatal("name or digest was accepted as a registration ID")
		}
	}
	_, err = engSvc.BuildServiceCheckWork(ctx, tx, "main", observe.CheckDefinition{
		CheckType: observe.CheckTypeScript,
		Config:    observe.CheckConfig{ScriptID: "scr-revoked"},
	})
	if err == nil || !strings.Contains(err.Error(), "尚未登记为可执行") || strings.Contains(err.Error(), "批准") {
		t.Fatalf("BuildServiceCheckWork revoked error unexpected: %v", err)
	}
	_, err = engSvc.BuildServiceCheckWork(ctx, tx, "main", observe.CheckDefinition{
		CheckType: observe.CheckTypeScript,
		Config:    observe.CheckConfig{ScriptID: "scr-tampered"},
	})
	if err == nil || !strings.Contains(err.Error(), "内容与登记时不一致") || strings.Contains(err.Error(), "批准") {
		t.Fatalf("BuildServiceCheckWork tampered error unexpected: %v", err)
	}

}
