package foundation

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"maps"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/ops"
	"hiops/internal/ops/scriptread"
	"hiops/internal/store"
)

//go:embed redis/install.py
var redisInstall string

//go:embed redis/check.py
var redisCheck string

//go:embed redis/LICENSE
var redisLicense string

//go:embed redis/redis.conf
var redisConfig string

type preset struct {
	FoundationPreset
	install, check ops.OpsScriptMutationRequest
	defaults       map[string]string
}

func presets() []preset {
	const port = `(?:102[4-9]|10[3-9][0-9]|1[1-9][0-9]{2}|[2-9][0-9]{3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])`
	return []preset{{
		FoundationPreset: FoundationPreset{Code: "redis-local-7.4", Name: "Redis 单机", Version: "7.4.12",
			Description: "open-hand/middleware 单机配置。Linux 与 Python 3。安装另需本机 Docker、对应执行权限和可用的固定镜像。仅回环访问，独立持久卷，无认证，供同机演练。可接入已有 Redis 7.4 单机。",
			Outputs:     []string{"REDIS_HOST", "REDIS_PORT"}, LocalOnly: true},
		install: ops.OpsScriptMutationRequest{Name: "hiops.redis74.install", Description: "在所选节点启动独立 Redis 7.4.12 容器", Type: "python",
			Content:    strings.NewReplacer("@REDIS_LICENSE@", redisLicense, "@REDIS_CONFIG@", strings.TrimSpace(redisConfig)).Replace(redisInstall),
			ParamRules: map[string]string{InstanceParam: `[a-f0-9]{32}`, "REDIS_PORT": port}},
		check: ops.OpsScriptMutationRequest{Name: "hiops.redis74.check", Description: "只读核对 Redis 7.4 单机的 PING 和服务信息", Type: "python",
			Content: redisCheck, ParamRules: map[string]string{"REDIS_HOST": `127\.0\.0\.1`, "REDIS_PORT": port}},
		defaults: map[string]string{"REDIS_PORT": "6379", "REDIS_HOST": "127.0.0.1"},
	}}
}

func Presets() []FoundationPreset {
	var out []FoundationPreset
	for _, p := range presets() {
		out = append(out, p.FoundationPreset)
	}
	return out
}

// 只复用同环境完全一致的有效登记。人工撤销、同名异文或执行身份变化均不替换。
func ensureScript(ctx context.Context, tx *sql.Tx, env, actor string, in ops.OpsScriptMutationRequest) (ops.ScriptRecord, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM ops_scripts WHERE environment_id=$1 AND script_name=$2`, env, in.Name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ops.CreateScriptTx(ctx, tx, env, actor, in)
	}
	if err != nil {
		return ops.ScriptRecord{}, err
	}
	row, err := ops.GetScriptTx(ctx, tx, env, id)
	if err != nil {
		return row, err
	}
	if row.Status != scriptread.Approved || row.Content != in.Content || row.Digest != agentproto.ScriptContentDigest(in.Content) ||
		row.Type != in.Type || row.ExecuteUser != in.ExecuteUser || !maps.Equal(row.ParamRules, in.ParamRules) {
		return row, ops.BasicInvalid("内置脚本 " + in.Name + " 与现有登记不一致，请先核对脚本")
	}
	return row, nil
}

func (s *FoundationSetup) resolvePreset(ctx context.Context, tx *sql.Tx, env, actor string) (map[string]string, error) {
	if s.Preset == "" {
		return nil, nil
	}
	if s.InstallScriptID != "" || s.CheckScriptID != "" || s.Name != "" || s.Version != "" || s.Description != "" || s.LocalOnly || len(s.Outputs) != 0 || s.CheckRevision != 0 || s.InstallRevision != 0 {
		return nil, ops.BasicInvalid("启用内置软件只需选择软件与执行账号")
	}
	for _, p := range presets() {
		if p.Code != s.Preset {
			continue
		}
		if err := store.LockScripts(ctx, tx, env, false); err != nil {
			return nil, err
		}
		install, err := ensureScript(ctx, tx, env, actor, p.install)
		if err != nil {
			return nil, err
		}
		check, err := ensureScript(ctx, tx, env, actor, p.check)
		if err != nil {
			return nil, err
		}
		s.Name, s.Version, s.Description, s.LocalOnly, s.Outputs = p.Name, p.Version, p.Description, p.LocalOnly, slices.Clone(p.Outputs)
		s.InstallScriptID, s.InstallRevision = install.ID, install.Revision
		s.CheckScriptID, s.CheckRevision = check.ID, check.Revision
		return p.defaults, nil
	}
	return nil, ops.BasicInvalid("请选择当前支持的内置软件")
}
