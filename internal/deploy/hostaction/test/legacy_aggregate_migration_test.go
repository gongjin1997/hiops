package hostaction_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/ops"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func mustJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertJSONBEqual(t *testing.T, db *sql.DB, label, query string, args []any, wantJSON string) {
	t.Helper()
	var equal bool
	var got string
	err := db.QueryRowContext(t.Context(),
		`WITH got AS (`+query+`) SELECT (SELECT val FROM got) = $`+fmt.Sprintf("%d", len(args)+1)+`::jsonb, COALESCE((SELECT val::text FROM got), '<null>')`,
		append(args, wantJSON)...,
	).Scan(&equal, &got)
	if err != nil {
		t.Fatalf("%s query failed: %v", label, err)
	}
	if !equal {
		t.Fatalf("%s mismatch:\n got: %s\nwant: %s", label, got, wantJSON)
	}
}

func TestW05MigrationV187UpgradePermissionsIdempotencyAndNoLossPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	ctx := context.Background()

	// 1. Verify append-only migration numbering & per-environment declaration.
	all := app.SchemaMigrations()
	at := slices.IndexFunc(all, func(m store.Migration) bool { return m.Version == 187 })
	if at < 1 {
		t.Fatalf("v187 migration not registered: count=%d", len(all))
	}
	last := all[at]
	prev := all[at-1]
	if prev.Version != 186 || last.Version != 187 || !last.PerEnvironment || last.DDL != hostaction.LegacyAggregateStepsSchema {
		t.Fatalf("unexpected v187 migration registration: prev=%d last=%d perEnv=%v matchDDL=%v",
			prev.Version, last.Version, last.PerEnvironment, last.DDL == hostaction.LegacyAggregateStepsSchema)
	}

	// 2. Build a real pre-upgrade v186 database with a registered environment schema at v186.
	db := testkit.FreshDB(t, dsn)
	var upTo186 []store.Migration
	for _, m := range all {
		if m.Version <= 186 {
			upTo186 = append(upTo186, m)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, upTo186); err != nil {
		_ = tx.Rollback()
		t.Fatalf("apply control migrations 1..186: %v", err)
	}
	var baseSchema string
	if err := tx.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&baseSchema); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	envID := "before"
	envNS := store.EnvSchemaPrefix + store.TokenDigest(baseSchema + "\x00" + envID)[:32]
	if _, err := tx.ExecContext(ctx, `INSERT INTO env_environments(id, name) VALUES($1, '升级前环境') ON CONFLICT DO NOTHING`, envID); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO env_storages(environment_id, namespace, schema_version) VALUES($1,$2,186)`, envID, envNS); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS "`+envNS+`"`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := store.WithEnvironmentTables(ctx, tx, envNS, func() error {
		for _, m := range upTo186 {
			if !m.PerEnvironment {
				continue
			}
			if _, err := tx.ExecContext(ctx, m.DDL); err != nil {
				return fmt.Errorf("env migration %d: %w", m.Version, err)
			}
		}
		return nil
	}); err != nil {
		_ = tx.Rollback()
		t.Fatalf("provision v186 env schema: %v", err)
	}

	// Seed deterministic lossless legacy fileOps/userOps templates + ambiguous/custom templates into v186 env schema.
	detFilePayload := mustJSONString(t, doc{
		"amId": "det-file", "amName": "确定文件迁移样例", "amVersion": "1.0", "appId": "main",
		"customTopField": "keep-top-meta",
		"steps": []doc{
			{
				"stepType": "fileOps", "stepName": "复制配置", "key": "f-copy", "disable": false,
				"dependsOn": []string{"init"}, "policy": doc{"timeoutSeconds": 120}, "timeOut": 120,
				"stepId": "sid-copy", "description": "保留步骤描述",
				"action": "copyFile", "hostInfos": []string{"node-a"}, "executeUser": "runner",
				"fileParams": []doc{{"sourcePath": "/opt/src/a.conf", "targetPath": "/opt/dst/a.conf"}},
			},
			{
				"stepType": "fileOps", "stepName": "无鉴别唯一dstPath复制", "key": "f-copy-unique",
				"hosts": "node-a,node-b", "execUser": "runner",
				"sourcePath": "/opt/src/b.conf", "dstPath": "/opt/dst/b.conf",
			},
			{
				"stepType": "fileOps", "stepName": "删除临时文件", "key": "f-del",
				"op": "delete", "hosts": []string{"node-a"}, "execUser": "runner",
				"targetPath": "/opt/dst/old.tmp",
			},
			{
				"type": "fileOps", "name": "嵌套文本替换", "key": "f-sed", "description": "嵌套保留",
				"config": doc{
					"hosts": []string{"node-a"}, "execUser": "runner",
					"fileParams": []doc{
						{"profilePath": "/opt/dst/a.conf", "sourceContent": "OLD", "targetContent": "NEW"},
						{"filePath": "/opt/dst/a.conf", "key": "DROP_ME", "value": ""},
					},
				},
			},
			{
				"stepType": "fileOps", "stepName": "无鉴别解压", "key": "f-unzip",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"sourcePath": "/opt/pkg/app.zip", "uncompressDir": "/opt/app",
			},
			{
				"stepType": "fileOps", "stepName": "修改权限属主", "key": "f-perm",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"fileParams": []doc{{"targetPath": "/opt/dst/a.conf", "permissions": "0640", "user": "appuser", "group": "appgrp"}},
			},
			{
				"stepType": "startStep", "stepName": "保留兄弟步骤", "key": "init", "customSibling": 42,
			},
		},
	})

	detUserPayload := mustJSONString(t, doc{
		"amId": "det-user", "amName": "确定账号迁移样例", "amVersion": "1.0", "appId": "main",
		"steps": []doc{
			{
				"stepType": "userOps", "stepName": "建组", "key": "u-ag",
				"action": "addGroup", "hostInfos": []string{"node-a"}, "executeUser": "runner",
				"groupName": "appgrp", "gid": 2048,
			},
			{
				"stepType": "userOps", "stepName": "删组", "key": "u-dg",
				"operation": "deleteGroup", "hosts": []string{"node-a"}, "execUser": "runner",
				"groupName": "appgrp",
			},
			{
				"stepType": "userOps", "stepName": "建用户明文旧口令", "key": "u-au-plain",
				"opType": "createUser", "hosts": []string{"node-a"}, "execUser": "runner",
				"userName": "appuser", "groupName": "appgrp", "password": secret,
			},
			{
				"type": "userOps", "name": "建用户密文凭据", "key": "u-au-sealed",
				"config": doc{
					"action": "addUser", "hosts": []string{"node-a"}, "execUser": "runner",
					"userName": "appuser2", "v1HostCredential": "sealed-blob-synthetic",
				},
			},
			{
				"stepType": "userOps", "stepName": "删用户", "key": "u-du",
				"subType": "removeUser", "hosts": []string{"node-a"}, "execUser": "runner",
				"userName": "appuser",
			},
			{
				"stepType": "userOps", "stepName": "改用户组", "key": "u-uu",
				"action": "modifyUser", "hosts": []string{"node-a"}, "execUser": "runner",
				"userName": "appuser", "groupName": "newgrp",
			},
		},
	})

	// Component templates (dp_component_t, ops_component_template_t without content, and raw content untouched).
	compNative := mustJSONString(t, doc{
		"name": "comp-fileops", "appId": "main",
		"steps": []doc{{
			"stepType": "fileOps", "stepName": "组件复制", "key": "c1",
			"action": "copy", "hosts": []string{"node-a"}, "execUser": "runner",
			"srcPath": "/opt/a", "destPath": "/opt/b",
		}},
	})
	compOpsSteps := mustJSONString(t, doc{
		"name": "ops-comp-fileops", "appId": "main",
		"steps": []doc{{
			"stepType": "userOps", "stepName": "组件删组", "key": "c2",
			"action": "delGroup", "hosts": []string{"node-a"}, "execUser": "runner",
			"groupName": "oldgrp",
		}},
	})
	compOpsWithContent := mustJSONString(t, doc{
		"name": "ops-comp-raw", "appId": "main",
		"contentType": "JSON", "content": `{"steps":[{"stepType":"fileOps","action":"delete","filePath":"/opt/x"}]}`,
		"steps": []doc{{
			"stepType": "fileOps", "stepName": "混存原文不动", "key": "c3",
			"action": "delete", "filePath": "/opt/x",
		}},
	})

	// Versioned template history with BOTH versions[] and immutable v1Revisions archive.
	archivedRevStep := doc{
		"stepType": "fileOps", "stepName": "归档旧步骤不可改", "key": "arch-1",
		"action": "copyFile", "hosts": []string{"node-a"}, "execUser": "runner",
		"srcPath": "/opt/old", "destPath": "/opt/new",
	}
	versionedPayload := mustJSONString(t, doc{
		"id": "ver-tpl", "appId": "main", "latestVersion": "2.0",
		"versions": []doc{
			{
				"amId": "ver-tpl", "amName": "历史模板", "amVersion": "1.0", "appId": "main",
				"steps": []doc{{
					"stepType": "fileOps", "stepName": "v1复制", "key": "v1-copy",
					"action": "copyFile", "hosts": []string{"node-a"}, "execUser": "runner",
					"srcPath": "/opt/v1/a", "destPath": "/opt/v1/b",
				}},
			},
			{
				"amId": "ver-tpl", "amName": "历史模板", "amVersion": "2.0", "appId": "main",
				"steps": []doc{{
					"stepType": "userOps", "stepName": "v2建组", "key": "v2-grp",
					"action": "addGroup", "hosts": []string{"node-a"}, "execUser": "runner",
					"groupName": "v2grp",
				}},
			},
		},
		"v1Revisions": doc{
			"frozen-rev-digest-1": doc{
				"amId": "ver-tpl", "amName": "历史模板", "amVersion": "1.0", "appId": "main",
				"steps": []doc{archivedRevStep},
			},
		},
	})

	// Ambiguous, conflicting, custom, and malformed steps: ALL MUST remain byte-for-byte untouched!
	ambiguousCases := map[string]string{
		"amb-empty-fileops": mustJSONString(t, doc{
			"amId": "amb-empty-fileops", "amName": "无操作fileOps", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "stepName": "空操作", "key": "a1", "hosts": []string{"node-a"}, "execUser": "runner"}},
		}),
		"amb-src-tgt-no-action": mustJSONString(t, doc{
			"amId": "amb-src-tgt-no-action", "amName": "双路径缺鉴别", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "stepName": "双路径多义", "key": "a2", "hosts": []string{"node-a"}, "execUser": "runner", "sourcePath": "/opt/a.tgz", "targetPath": "/opt/b"}},
		}),
		"amb-filepath-only": mustJSONString(t, doc{
			"amId": "amb-filepath-only", "amName": "单路径缺鉴别", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "stepName": "单路径多义", "key": "a3", "hosts": []string{"node-a"}, "execUser": "runner", "filePath": "/opt/x"}},
		}),
		"amb-unsupported-action": mustJSONString(t, doc{
			"amId": "amb-unsupported-action", "amName": "非5.15子动作", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "stepName": "建目录", "key": "a4", "action": "mkdir", "filePath": "/opt/dir", "hosts": []string{"node-a"}, "execUser": "runner"}},
		}),
		"amb-conflict-disc": mustJSONString(t, doc{
			"amId": "amb-conflict-disc", "amName": "鉴别键冲突", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "stepName": "双鉴别", "key": "a5", "action": "copyFile", "op": "deleteFile", "srcPath": "/opt/a", "destPath": "/opt/b"}},
		}),
		"amb-alias-collision": mustJSONString(t, doc{
			"amId": "amb-alias-collision", "amName": "别名冲突", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "stepName": "别名冲突", "key": "a6", "action": "copyFile", "fileParams": []doc{{"srcPath": "/opt/a", "sourcePath": "/opt/a", "destPath": "/opt/b"}}}},
		}),
		"amb-custom-ext": mustJSONString(t, doc{
			"amId": "amb-custom-ext", "amName": "含自定义脚本与扩展字段", "amVersion": "1.0", "appId": "main",
			"steps": []doc{
				{"stepType": "fileOps", "stepName": "自定义脚本", "key": "a7a", "action": "copyFile", "script": private, "srcPath": "/opt/a", "destPath": "/opt/b"},
				{"stepType": "fileOps", "stepName": "扩展属性", "key": "a7b", "action": "copyFile", "backup": true, "srcPath": "/opt/a", "destPath": "/opt/b"},
			},
		}),
		"amb-mixed-rows": mustJSONString(t, doc{
			"amId": "amb-mixed-rows", "amName": "混合行类型", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "stepName": "混合行", "key": "a8", "fileParams": []doc{
				{"filePath": "/opt/a", "oldStr": "x", "newStr": "y"},
				{"filePath": "/opt/b", "mode": "0644"},
			}}},
		}),
		"amb-group-no-owner": mustJSONString(t, doc{
			"amId": "amb-group-no-owner", "amName": "缺属主仅组名", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "stepName": "仅group", "key": "a9", "action": "updatePermissions", "filePath": "/opt/a", "group": "appgrp"}},
		}),
		"amb-userops-no-disc": mustJSONString(t, doc{
			"amId": "amb-userops-no-disc", "amName": "账号操作缺鉴别", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "userOps", "stepName": "缺鉴别", "key": "a10", "hosts": []string{"node-a"}, "execUser": "runner", "userName": "appuser", "groupName": "appgrp"}},
		}),
		"amb-userops-command": mustJSONString(t, doc{
			"amId": "amb-userops-command", "amName": "旧自由命令userOps", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "userOps", "stepName": "自由命令", "key": "a11", "hosts": []string{"node-a"}, "execUser": "runner", "command": "useradd demo", "note": "keep"}},
		}),
		"amb-userops-unknown-field": mustJSONString(t, doc{
			"amId": "amb-userops-unknown-field", "amName": "账号含未知属性", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "userOps", "stepName": "未知属性", "key": "a12", "action": "addUser", "userName": "appuser", "password": secret, "homeDir": "/home/appuser"}},
		}),
		"amb-userops-both-creds": mustJSONString(t, doc{
			"amId": "amb-userops-both-creds", "amName": "明密文凭据冲突", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "userOps", "stepName": "双凭据", "key": "a13", "action": "addUser", "userName": "appuser", "password": secret, "v1HostCredential": "sealed"}},
		}),
		"amb-mixed-wire": mustJSONString(t, doc{
			"amId": "amb-mixed-wire", "amName": "混用两种步骤格式", "amVersion": "1.0", "appId": "main",
			"steps": []doc{{"stepType": "fileOps", "type": "fileOps", "action": "delete", "filePath": "/opt/x", "config": doc{"filePath": "/opt/x"}}},
		}),
	}

	if err := store.WithEnvironmentTables(ctx, tx, envNS, func() error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES
			('dp_appmodel_t', 'det-file', $1::jsonb),
			('dp_appmodel_t', 'det-user', $2::jsonb),
			('dp_component_t', 'comp-fileops', $3::jsonb),
			('ops_component_template_t', 'ops-comp-fileops', $4::jsonb),
			('ops_component_template_t', 'ops-comp-raw', $5::jsonb)`,
			detFilePayload, detUserPayload, compNative, compOpsSteps, compOpsWithContent); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_versions(id, payload) VALUES('ver-tpl', $1::jsonb)`, versionedPayload); err != nil {
			return err
		}
		for id, raw := range ambiguousCases {
			if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2::jsonb)`, id, raw); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		_ = tx.Rollback()
		t.Fatalf("seed v186 legacy templates: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// 3. Least-privilege non-superuser permission test on a separate cloned schema.
	// Proves v187 requires ONLY USAGE on schema + SELECT/UPDATE on deploy_templates & deploy_template_versions
	// (NO superuser, NO CREATE on schema, NO CREATE FUNCTION, NO TEMP privilege).
	roleName := "hiops_v187_minpriv_" + store.TokenDigest(fmt.Sprintf("%d", time.Now().UnixNano()))[:12]
	permSchema := "env_v187_perm_" + store.TokenDigest(roleName)[:12]
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), `DROP SCHEMA IF EXISTS "`+permSchema+`" CASCADE`)
		_, _ = db.ExecContext(context.Background(), `DROP ROLE IF EXISTS "`+roleName+`"`)
	})
	if _, err := db.ExecContext(ctx, `CREATE ROLE "`+roleName+`" NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT`); err != nil {
		t.Fatalf("create least-privilege role: %v", err)
	}
	if _, err := db.ExecContext(ctx, `REVOKE CREATE ON SCHEMA public FROM "`+roleName+`"`); err != nil {
		t.Fatalf("revoke public create: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE SCHEMA "`+permSchema+`";
		CREATE TABLE "`+permSchema+`".deploy_templates (LIKE "`+envNS+`".deploy_templates INCLUDING ALL);
		CREATE TABLE "`+permSchema+`".deploy_template_versions (LIKE "`+envNS+`".deploy_template_versions INCLUDING ALL);
		INSERT INTO "`+permSchema+`".deploy_templates SELECT * FROM "`+envNS+`".deploy_templates;
		INSERT INTO "`+permSchema+`".deploy_template_versions SELECT * FROM "`+envNS+`".deploy_template_versions;
		REVOKE ALL ON SCHEMA "`+permSchema+`" FROM PUBLIC, "`+roleName+`";
		GRANT USAGE ON SCHEMA "`+permSchema+`" TO "`+roleName+`";
		GRANT SELECT, UPDATE ON "`+permSchema+`".deploy_templates, "`+permSchema+`".deploy_template_versions TO "`+roleName+`";`); err != nil {
		t.Fatalf("setup least-privilege schema: %v", err)
	}
	permTx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := permTx.ExecContext(ctx, `SET LOCAL ROLE "`+roleName+`"`); err != nil {
		_ = permTx.Rollback()
		t.Fatalf("switch to least-privilege role: %v", err)
	}
	if _, err := permTx.ExecContext(ctx, `SET LOCAL search_path TO "`+permSchema+`"`); err != nil {
		_ = permTx.Rollback()
		t.Fatalf("set least-privilege search_path: %v", err)
	}
	if _, err := permTx.ExecContext(ctx, hostaction.LegacyAggregateStepsSchema); err != nil {
		_ = permTx.Rollback()
		t.Fatalf("v187 failed under least-privilege non-superuser role: %v", err)
	}
	if err := permTx.Commit(); err != nil {
		t.Fatal(err)
	}
	var permConverted string
	if err := db.QueryRowContext(ctx, `SELECT payload->'steps'->0->>'stepType' FROM "`+permSchema+`".deploy_templates WHERE family='dp_appmodel_t' AND id='det-file'`).Scan(&permConverted); err != nil || permConverted != "copyFile" {
		t.Fatalf("least-privilege migration did not convert det-file: got=%q err=%v", permConverted, err)
	}

	// 4. Run real platform upgrade from v186 -> v187 via app.New.
	opts := app.Options{EnvironmentDSN: dsn, AdminPassword: "Synthetic-V187-Upgrade!27"}
	opts.Delivery.CredentialKey = strings.Repeat("69", 32)
	srv, err := app.New(ctx, db, opts)
	if err != nil {
		t.Fatalf("app.New upgrade v186->v187 failed: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	// Later migrations run in the same upgrade, so expect the latest version.
	latest := all[len(all)-1].Version
	var ctrlVer, envVer int
	if err := db.QueryRowContext(ctx, `SELECT max(version) FROM store_schema_versions`).Scan(&ctrlVer); err != nil || ctrlVer != latest {
		t.Fatalf("expected control schema version %d, got %d (err=%v)", latest, ctrlVer, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT schema_version FROM env_storages WHERE environment_id=$1`, envID).Scan(&envVer); err != nil || envVer != latest {
		t.Fatalf("expected env_storages schema_version %d, got %d (err=%v)", latest, envVer, err)
	}

	envDB, err := srv.OpenEnvironmentDB(ctx, envID)
	if err != nil {
		t.Fatal(err)
	}

	// 5. Verify deterministic lossless conversions & preserved metadata / siblings.
	wantDetFile := mustJSONString(t, doc{
		"amId": "det-file", "amName": "确定文件迁移样例", "amVersion": "1.0", "appId": "main",
		"customTopField": "keep-top-meta",
		"steps": []doc{
			{
				"stepType": "copyFile", "stepName": "复制配置", "key": "f-copy", "disable": false,
				"dependsOn": []string{"init"}, "policy": doc{"timeoutSeconds": 120}, "timeOut": 120,
				"stepId": "sid-copy", "description": "保留步骤描述",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"fileParams": []doc{{"srcPath": "/opt/src/a.conf", "destPath": "/opt/dst/a.conf"}},
			},
			{
				"stepType": "copyFile", "stepName": "无鉴别唯一dstPath复制", "key": "f-copy-unique",
				"hosts": "node-a,node-b", "execUser": "runner",
				"fileParams": []doc{{"srcPath": "/opt/src/b.conf", "destPath": "/opt/dst/b.conf"}},
			},
			{
				"stepType": "deleteFile", "stepName": "删除临时文件", "key": "f-del",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"fileParams": []doc{{"filePath": "/opt/dst/old.tmp"}},
			},
			{
				"type": "sedProfile", "name": "嵌套文本替换", "key": "f-sed", "description": "嵌套保留",
				"config": doc{
					"hosts": []string{"node-a"}, "execUser": "runner",
					"fileParams": []doc{
						{"filePath": "/opt/dst/a.conf", "oldStr": "OLD", "newStr": "NEW"},
						{"filePath": "/opt/dst/a.conf", "oldStr": "DROP_ME", "newStr": ""},
					},
				},
			},
			{
				"stepType": "uncompress", "stepName": "无鉴别解压", "key": "f-unzip",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"fileParams": []doc{{"filePath": "/opt/pkg/app.zip", "destPath": "/opt/app"}},
			},
			{
				"stepType": "updatePermissions", "stepName": "修改权限属主", "key": "f-perm",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"fileParams": []doc{{"filePath": "/opt/dst/a.conf", "mode": "0640", "owner": "appuser:appgrp"}},
			},
			{
				"stepType": "startStep", "stepName": "保留兄弟步骤", "key": "init", "customSibling": 42,
			},
		},
	})
	assertJSONBEqual(t, envDB, "det-file converted", `SELECT payload AS val FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, []any{"det-file"}, wantDetFile)

	wantDetUser := mustJSONString(t, doc{
		"amId": "det-user", "amName": "确定账号迁移样例", "amVersion": "1.0", "appId": "main",
		"steps": []doc{
			{
				"stepType": "addGroup", "stepName": "建组", "key": "u-ag",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"groupName": "appgrp", "gid": "2048",
			},
			{
				"stepType": "delGroup", "stepName": "删组", "key": "u-dg",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"groupName": "appgrp",
			},
			{
				"stepType": "addUser", "stepName": "建用户明文旧口令", "key": "u-au-plain",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"userName": "appuser", "groupName": "appgrp", "password": secret,
			},
			{
				"type": "addUser", "name": "建用户密文凭据", "key": "u-au-sealed",
				"config": doc{
					"hosts": []string{"node-a"}, "execUser": "runner",
					"userName": "appuser2", "v1HostCredential": "sealed-blob-synthetic",
				},
			},
			{
				"stepType": "delUser", "stepName": "删用户", "key": "u-du",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"userName": "appuser",
			},
			{
				"stepType": "updateUser", "stepName": "改用户组", "key": "u-uu",
				"hosts": []string{"node-a"}, "execUser": "runner",
				"userName": "appuser", "groupName": "newgrp",
			},
		},
	})
	assertJSONBEqual(t, envDB, "det-user converted", `SELECT payload AS val FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, []any{"det-user"}, wantDetUser)

	// Components: converted vs raw content untouched.
	var compType, opsCompType string
	if err := envDB.QueryRowContext(ctx, `SELECT payload->'steps'->0->>'stepType' FROM deploy_templates WHERE family='dp_component_t' AND id='comp-fileops'`).Scan(&compType); err != nil || compType != "copyFile" {
		t.Fatalf("dp_component_t conversion failed: %q err=%v", compType, err)
	}
	if err := envDB.QueryRowContext(ctx, `SELECT payload->'steps'->0->>'stepType' FROM deploy_templates WHERE family='ops_component_template_t' AND id='ops-comp-fileops'`).Scan(&opsCompType); err != nil || opsCompType != "delGroup" {
		t.Fatalf("ops_component_template_t conversion failed: %q err=%v", opsCompType, err)
	}
	assertJSONBEqual(t, envDB, "ops-comp-raw untouched", `SELECT payload AS val FROM deploy_templates WHERE family='ops_component_template_t' AND id=$1`, []any{"ops-comp-raw"}, compOpsWithContent)

	// Versioned template history: versions[0] & versions[1] converted, v1Revisions immutable & byte-identical.
	var v0Type, v1Type string
	if err := envDB.QueryRowContext(ctx, `SELECT payload->'versions'->0->'steps'->0->>'stepType', payload->'versions'->1->'steps'->0->>'stepType' FROM deploy_template_versions WHERE id='ver-tpl'`).Scan(&v0Type, &v1Type); err != nil || v0Type != "copyFile" || v1Type != "addGroup" {
		t.Fatalf("deploy_template_versions conversion failed: v0=%q v1=%q err=%v", v0Type, v1Type, err)
	}
	wantArchived := mustJSONString(t, doc{
		"frozen-rev-digest-1": doc{
			"amId": "ver-tpl", "amName": "历史模板", "amVersion": "1.0", "appId": "main",
			"steps": []doc{archivedRevStep},
		},
	})
	assertJSONBEqual(t, envDB, "v1Revisions untouched", `SELECT payload->'v1Revisions' AS val FROM deploy_template_versions WHERE id=$1`, []any{"ver-tpl"}, wantArchived)

	// 6. Verify ALL 14 ambiguous/custom/conflicting rows remained byte-for-byte untouched in DB (anti-data-loss).
	for id, raw := range ambiguousCases {
		assertJSONBEqual(t, envDB, "ambiguous untouched "+id, `SELECT payload AS val FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, []any{id}, raw)
	}

	// 7. Strict idempotency proof: capture (ctid, xmin, payload) for every row, re-run v187 DDL, verify ZERO rows updated.
	snapshotRows := func() map[string]string {
		out := map[string]string{}
		rows, err := envDB.QueryContext(ctx, `
			SELECT 'T:'||family||':'||id, ctid::text||'|'||xmin::text||'|'||payload::text FROM deploy_templates
			UNION ALL
			SELECT 'V:'||id, ctid::text||'|'||xmin::text||'|'||payload::text FROM deploy_template_versions`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				t.Fatal(err)
			}
			out[k] = v
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	beforeSecondRun := snapshotRows()
	if _, err := envDB.ExecContext(ctx, hostaction.LegacyAggregateStepsSchema); err != nil {
		t.Fatalf("second idempotent execution of v187 failed: %v", err)
	}
	afterSecondRun := snapshotRows()
	if len(beforeSecondRun) != len(afterSecondRun) {
		t.Fatalf("row count changed on second v187 run: %d -> %d", len(beforeSecondRun), len(afterSecondRun))
	}
	for k, want := range beforeSecondRun {
		if afterSecondRun[k] != want {
			t.Fatalf("v187 not idempotent on %s:\n before: %s\n  after: %s", k, want, afterSecondRun[k])
		}
	}
	t.Log("evidence v187 upgrade (186->187), least-privilege non-superuser execution, 10 concrete conversions, v1Revisions immutability, 14 ambiguous raw preservations, and zero-row-change idempotency all verified")
}

func TestW05MigratedLegacyAggregateExecutabilityAndAmbiguityGuardPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	db := h.EnvDB()
	appID := h.EnvServer().LegacyAppID()
	envBase := "/api/v1/environments/" + h.EnvID
	deployBase := envBase + "/deploy"

	curUser, err := user.Current()
	if err != nil || curUser.Username == "" {
		t.Fatalf("resolve current OS user: %v", err)
	}
	execUser := curUser.Username
	node1, node2 := h.Agents[0].Name, h.Agents[1].Name

	// Prepare real isolated temp files & zip archive for all 5 file operations on BOTH real agents.
	workDir := t.TempDir()
	srcFile := filepath.Join(workDir, "src.conf")
	dstFile := filepath.Join(workDir, "copied.conf")
	delFile := filepath.Join(workDir, "to-delete.tmp")
	zipFile := filepath.Join(workDir, "bundle.zip")
	unzipDir := filepath.Join(workDir, "extracted")
	if err := os.WriteFile(srcFile, []byte("mode=LEGACY_TOKEN\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(delFile, []byte("obsolete\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(unzipDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZipFixture(t, zipFile, "migrated.txt", "unzip-from-legacy-fileops")

	// Seed a real legacy fileOps template covering all 5 concrete 5.15 file operations,
	// a legacy userOps template covering all 5 concrete user/group operations (with legacy plaintext password),
	// and two ambiguous legacy templates (fileOps & userOps).
	seqPolicy := doc{"batchSize": 1, "timeoutSeconds": 60}
	legacyFileTpl := mustJSONString(t, doc{
		"amId": "mig-exec-fileops", "amName": "旧文件聚合五步模板", "amVersion": "1.0", "appId": appID,
		"steps": []doc{
			{
				"stepType": "fileOps", "stepName": "复制样本文件", "key": "s-copy", "policy": seqPolicy,
				"action": "copyFile", "hostInfos": []string{node1, node2}, "executeUser": execUser,
				"fileParams": []doc{{"sourcePath": srcFile, "targetPath": dstFile}},
			},
			{
				"stepType": "fileOps", "stepName": "替换配置文本", "key": "s-sed", "policy": seqPolicy,
				"dependsOn": []string{"s-copy"}, "hosts": []string{node1, node2}, "execUser": execUser,
				"profilePath": dstFile, "sourceContent": "LEGACY_TOKEN", "targetContent": "MIGRATED_OK",
			},
			{
				"type": "fileOps", "name": "收紧文件权限", "key": "s-perm", "policy": seqPolicy,
				"dependsOn": []string{"s-sed"},
				"config": doc{
					"hosts": []string{node1, node2}, "execUser": execUser,
					"fileParams": []doc{{"targetPath": dstFile, "permissions": "0640"}},
				},
			},
			{
				"stepType": "fileOps", "stepName": "解压归档包", "key": "s-unzip", "policy": seqPolicy,
				"dependsOn": []string{"s-perm"}, "hosts": []string{node1, node2}, "execUser": execUser,
				"sourcePath": zipFile, "uncompressDir": unzipDir,
			},
			{
				"stepType": "fileOps", "stepName": "清理临时文件", "key": "s-del", "policy": seqPolicy,
				"dependsOn": []string{"s-unzip"}, "op": "delete", "hosts": []string{node1, node2}, "execUser": execUser,
				"targetPath": delFile,
			},
		},
	})

	legacyUserTpl := mustJSONString(t, doc{
		"amId": "mig-exec-userops", "amName": "旧账号聚合五步模板", "amVersion": "1.0", "appId": appID,
		"steps": []doc{
			{
				"stepType": "userOps", "stepName": "创建组", "key": "u1",
				"action": "addGroup", "hosts": []string{node1}, "execUser": execUser,
				"groupName": "w05miggrp", "gid": 3021,
			},
			{
				"stepType": "userOps", "stepName": "创建用户", "key": "u2",
				"action": "addUser", "hosts": []string{node1}, "execUser": execUser,
				"userName": "w05migusr", "groupName": "w05miggrp", "password": secret,
			},
			{
				"stepType": "userOps", "stepName": "修改用户", "key": "u3",
				"action": "modifyUser", "hosts": []string{node1}, "execUser": execUser,
				"userName": "w05migusr", "groupName": "w05miggrp",
			},
			{
				"stepType": "userOps", "stepName": "删除用户", "key": "u4",
				"action": "delUser", "hosts": []string{node1}, "execUser": execUser,
				"userName": "w05migusr",
			},
			{
				"stepType": "userOps", "stepName": "删除组", "key": "u5",
				"action": "delGroup", "hosts": []string{node1}, "execUser": execUser,
				"groupName": "w05miggrp",
			},
		},
	})

	ambFileRaw := mustJSONString(t, doc{
		"amId": "amb-live-fileops", "amName": "歧义文件模板", "amVersion": "1.0", "appId": appID,
		"steps": []doc{{
			"stepType": "fileOps", "stepName": "未指明子操作", "key": "amb-f",
			"hosts": []string{node1}, "execUser": execUser, "sourcePath": srcFile, "targetPath": dstFile,
		}},
	})
	ambUserRaw := mustJSONString(t, doc{
		"amId": "amb-live-userops", "amName": "歧义账号模板", "amVersion": "1.0", "appId": appID,
		"steps": []doc{{
			"stepType": "userOps", "stepName": "自由命令账号操作", "key": "amb-u",
			"hosts": []string{node1}, "execUser": execUser, "command": "useradd unsafe", "note": "raw-keep",
		}},
	})

	if _, err := db.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES
		('dp_appmodel_t', 'mig-exec-fileops', $1::jsonb),
		('dp_appmodel_t', 'mig-exec-userops', $2::jsonb),
		('dp_appmodel_t', 'amb-live-fileops', $3::jsonb),
		('dp_appmodel_t', 'amb-live-userops', $4::jsonb)`,
		legacyFileTpl, legacyUserTpl, ambFileRaw, ambUserRaw); err != nil {
		t.Fatal(err)
	}

	// Run migration v187 DDL against the environment schema.
	if _, err := db.ExecContext(ctx, hostaction.LegacyAggregateStepsSchema); err != nil {
		t.Fatalf("apply v187 DDL: %v", err)
	}

	// 1. Reopen migrated fileOps template, verify all 5 concrete 5.15 step types & round-trip edit without field loss.
	var fileTpl map[string]any
	h.API(http.MethodGet, deployBase+"/templates/mig-exec-fileops", nil, http.StatusOK, &fileTpl)
	fileSteps := fileTpl["steps"].([]any)
	wantFileTypes := []string{"copyFile", "sedProfile", "updatePermissions", "uncompress", "deleteFile"}
	if len(fileSteps) != len(wantFileTypes) {
		t.Fatalf("expected %d steps, got %d", len(wantFileTypes), len(fileSteps))
	}
	for i, wantType := range wantFileTypes {
		st := fileSteps[i].(map[string]any)
		if st["type"] != wantType || st["legacyCustom"] == true {
			t.Fatalf("step %d got type=%v legacyCustom=%v want=%s", i, st["type"], st["legacyCustom"], wantType)
		}
	}
	var updatedFileTpl map[string]any
	h.API(http.MethodPut, deployBase+"/templates/mig-exec-fileops", doc{
		"name":             fileTpl["name"],
		"description":      "v187迁移后往返校验",
		"expectedRevision": fileTpl["revision"],
		"steps":            fileSteps,
	}, http.StatusOK, &updatedFileTpl)
	if len(updatedFileTpl["steps"].([]any)) != 5 {
		t.Fatalf("round-trip PUT dropped steps: %+v", updatedFileTpl["steps"])
	}

	// Register compiled host-action scripts, start scheduler, wait for BOTH real agents to sync, and execute!
	digests := make([]string, 0, len(fileSteps))
	for i, rawStep := range updatedFileTpl["steps"].([]any) {
		st := rawStep.(map[string]any)
		rawCfg, _ := json.Marshal(st["config"])
		var m contract.Document
		_ = json.Unmarshal(rawCfg, &m)
		m["stepType"] = st["type"]
		compiled, err := step.CompileRegisteredAction(m)
		if err != nil {
			t.Fatalf("compile migrated step %d (%v): %v", i, st["type"], err)
		}
		var created ops.ScriptRecord
		h.API(http.MethodPost, envBase+"/ops/scripts", ops.OpsScriptMutationRequest{
			Name: fmt.Sprintf("w05-mig-%d-%s", i, st["type"]), Type: "shell", Content: compiled, ExecuteUser: execUser,
		}, http.StatusCreated, &created)
		digests = append(digests, created.Digest)
	}
	waitForDualAgentSync(t, db, h.EnvID, node1, node2, digests)
	stopSched := h.StartScheduler("w05-migrated-fileops")
	defer stopSched()

	var createdStack deployapi.StackRecord
	h.API(http.MethodPost, deployBase+"/stacks", doc{
		"name":            "w05-migrated-fileops",
		"templateId":      "mig-exec-fileops",
		"templateVersion": "1.0",
	}, http.StatusAccepted, &createdStack)
	finalStack := waitStackTerminal(t, h, deployBase, createdStack.ID, 30*time.Second)
	if finalStack.Status != execution.StatusSucceeded {
		t.Fatalf("migrated fileOps stack failed: status=%s run=%+v", finalStack.Status, finalStack.Run)
	}
	verifySameRunReadback(t, h, envBase, createdStack.ID, createdStack.ExecutionRunID, execution.StatusSucceeded, 5)

	// Physical disk readback proving all 5 migrated fileOps operations truly executed via real agents!
	gotDst, err := os.ReadFile(dstFile)
	if err != nil || string(gotDst) != "mode=MIGRATED_OK\n" {
		t.Fatalf("copyFile+sedProfile disk readback mismatch: content=%q err=%v", string(gotDst), err)
	}
	fi, err := os.Stat(dstFile)
	if err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("updatePermissions disk readback mismatch: perm=%#o err=%v", fi.Mode().Perm(), err)
	}
	gotUnzip, err := os.ReadFile(filepath.Join(unzipDir, "migrated.txt"))
	if err != nil || string(gotUnzip) != "unzip-from-legacy-fileops" {
		t.Fatalf("uncompress disk readback mismatch: content=%q err=%v", string(gotUnzip), err)
	}
	if _, err := os.Stat(delFile); !os.IsNotExist(err) {
		t.Fatalf("deleteFile disk readback failed: expected NotExist, got err=%v", err)
	}

	// 2. Migrated userOps template: verify concrete types, zero plaintext leak on GET,
	// legacy plaintext password blocked with 422 until re-entered and sealed (NO host OS account execution!).
	var userTpl map[string]any
	h.API(http.MethodGet, deployBase+"/templates/mig-exec-userops", nil, http.StatusOK, &userTpl)
	clean(t, []byte(mustJSONString(t, userTpl)))
	userSteps := userTpl["steps"].([]any)
	wantUserTypes := []string{"addGroup", "addUser", "updateUser", "delUser", "delGroup"}
	for i, wantType := range wantUserTypes {
		st := userSteps[i].(map[string]any)
		if st["type"] != wantType || st["legacyCustom"] == true {
			t.Fatalf("user step %d got type=%v legacyCustom=%v want=%s", i, st["type"], st["legacyCustom"], wantType)
		}
	}
	addUserCfg := userSteps[1].(map[string]any)["config"].(map[string]any)
	if _, leaked := addUserCfg["password"]; leaked {
		t.Fatalf("legacy plaintext password leaked in GET response: %+v", addUserCfg)
	}
	if addUserCfg["passwordSet"] == true {
		t.Fatalf("unsealed legacy plaintext password must NOT report passwordSet=true")
	}

	// Executing before re-entering password MUST fail with 422 (no new exec_runs!).
	var runsBefore int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs`).Scan(&runsBefore); err != nil {
		t.Fatal(err)
	}
	var plainErr map[string]any
	h.API(http.MethodPost, deployBase+"/stacks", doc{
		"name":            "w05-userops-plain-blocked",
		"templateId":      "mig-exec-userops",
		"templateVersion": "1.0",
	}, http.StatusUnprocessableEntity, &plainErr)
	if !strings.Contains(mustJSONString(t, plainErr), "旧口令需要重新设置") {
		t.Fatalf("expected legacy plaintext password rejection message, got: %s", mustJSONString(t, plainErr))
	}

	// Re-enter password via PUT -> seals into v1HostCredential, GET reports passwordSet=true without leaking plaintext.
	addUserCfg["password"] = "Resealed-Synthetic-W05!99"
	var resealedTpl map[string]any
	h.API(http.MethodPut, deployBase+"/templates/mig-exec-userops", doc{
		"name":             userTpl["name"],
		"expectedRevision": userTpl["revision"],
		"steps":            userSteps,
	}, http.StatusOK, &resealedTpl)
	resealedRaw := mustJSONString(t, resealedTpl)
	clean(t, []byte(resealedRaw))
	if strings.Contains(resealedRaw, "Resealed-Synthetic-W05!99") {
		t.Fatalf("resealed password leaked in PUT response")
	}
	if resealedTpl["steps"].([]any)[1].(map[string]any)["config"].(map[string]any)["passwordSet"] != true {
		t.Fatalf("expected passwordSet=true after re-entering password")
	}
	var dbUserRaw string
	if err := db.QueryRowContext(ctx, `SELECT payload::text FROM deploy_templates WHERE family='dp_appmodel_t' AND id='mig-exec-userops'`).Scan(&dbUserRaw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dbUserRaw, "Resealed-Synthetic-W05!99") || strings.Contains(dbUserRaw, secret) || !strings.Contains(dbUserRaw, "v1HostCredential") {
		t.Fatalf("expected sealed v1HostCredential without plaintext password in DB")
	}

	// 3. Ambiguous legacy fileOps & userOps templates: GET read-only (no secret/command leak),
	// PUT / versions / save-as / stacks / run-groups ALL return 422, ZERO new exec_runs, DB raw untouched!
	for id, wantRaw := range map[string]string{"amb-live-fileops": ambFileRaw, "amb-live-userops": ambUserRaw} {
		var ambGet map[string]any
		h.API(http.MethodGet, deployBase+"/templates/"+id, nil, http.StatusOK, &ambGet)
		ambGetRaw := mustJSONString(t, ambGet)
		if strings.Contains(ambGetRaw, "useradd unsafe") || strings.Contains(ambGetRaw, "raw-keep") {
			t.Fatalf("ambiguous legacy raw command/note leaked on GET %s: %s", id, ambGetRaw)
		}
		h.API(http.MethodPut, deployBase+"/templates/"+id, doc{
			"name":             ambGet["name"],
			"expectedRevision": ambGet["revision"],
			"steps":            ambGet["steps"],
		}, http.StatusUnprocessableEntity, nil)
		h.API(http.MethodPost, deployBase+"/templates/"+id+"/versions", doc{
			"version": "2.0", "steps": ambGet["steps"],
		}, http.StatusUnprocessableEntity, nil)
		h.API(http.MethodPost, deployBase+"/templates/"+id+"/save-as", doc{"name": id + "-copy"}, http.StatusUnprocessableEntity, nil)
		var stackErr map[string]any
		h.API(http.MethodPost, deployBase+"/stacks", doc{"templateId": id, "templateVersion": "1.0"}, http.StatusUnprocessableEntity, &stackErr)
		expectField(t, stackErr, "steps[0].type")
		var rg map[string]any
		h.API(http.MethodPost, deployBase+"/run-groups", doc{
			"name": "rg-" + id, "members": []doc{{"templateId": id, "templateVersion": "1.0"}},
		}, http.StatusCreated, &rg)
		var rgErr map[string]any
		h.API(http.MethodPost, deployBase+"/run-groups/"+rg["id"].(string)+"/execute", doc{}, http.StatusUnprocessableEntity, &rgErr)
		expectField(t, rgErr, "members[0].steps[0].type")
		assertJSONBEqual(t, db, "ambiguous DB raw untouched "+id, `SELECT payload AS val FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, []any{id}, wantRaw)
	}

	var runsAfter int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs`).Scan(&runsAfter); err != nil {
		t.Fatal(err)
	}
	if runsAfter != runsBefore {
		t.Fatalf("blocked userOps/ambiguous requests created unexpected exec_runs: before=%d after=%d", runsBefore, runsAfter)
	}
	t.Logf("evidence migrated 5-step fileOps executed on real dual agents (%s,%s) runId=%s with physical disk readback; migrated userOps masked & resealed safely without OS mutation; ambiguous fileOps/userOps blocked with 422 and raw DB preserved",
		node1, node2, createdStack.ExecutionRunID)
}
