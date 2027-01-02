package foundation

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/artifact"
	"hiops/internal/ops"
	"hiops/internal/ops/scriptread"
	"hiops/internal/store"
)

type preset struct {
	FoundationPreset
	install, check ops.ScriptSettings
	sources        map[string]string
	defaults       map[string]string
}

const servicePort = `(?:102[4-9]|10[3-9][0-9]|1[1-9][0-9]{2}|[2-9][0-9]{3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])`

// Assemble immutable source snapshots once. Reading a catalog never needs
// to concatenate the runtime and the engine's scripts again.
var builtins = []preset{
	redisContainerPreset(), postgresPreset(), redisBinaryPreset(), rabbitPreset(),
	sqlPreset("MySQL", "8.4.13", "mysql84"), sqlPreset("MariaDB", "11.8.9", "maria118"),
	clickHousePreset(), kubernetesPreset(), imagePreset(),
}

func redisContainerPreset() preset {
	return preset{
		FoundationPreset: FoundationPreset{Code: "redis-local-7.4", Name: "Redis 容器单机", Version: "7.4.12",
			Description: "open-hand/middleware 单机配置。Linux 与 Python 3。安装另需本机 Docker、对应执行权限和可用的固定镜像。仅回环访问，独立持久卷，无认证，供同机演练。可接入已有 Redis 7.4 单机。",
			Outputs:     []string{"REDIS_HOST", "REDIS_PORT"}, LocalOnly: true},
		install: ops.ScriptSettings{Name: "hiops.redis74.install", Description: "在所选节点启动独立 Redis 7.4.12 容器", Type: "python",
			ParamRules: map[string]string{InstanceParam: `[a-f0-9]{32}`, "REDIS_PORT": servicePort}},
		check: ops.ScriptSettings{Name: "hiops.redis74.check", Description: "只读核对 Redis 7.4 单机的 PING 和服务信息", Type: "python",
			ParamRules: map[string]string{"REDIS_HOST": `127\.0\.0\.1`, "REDIS_PORT": servicePort}},
		sources:  map[string]string{"hiops.redis74.install": strings.NewReplacer("@REDIS_LICENSE@", script("redis/LICENSE"), "@REDIS_CONFIG@", strings.TrimSpace(script("redis/redis.conf"))).Replace(script("redis/install.py")), "hiops.redis74.check": script("redis/probe.py") + "\n" + script("redis/check.py")},
		defaults: map[string]string{"REDIS_PORT": "6379", "REDIS_HOST": "127.0.0.1"},
	}
}

func Presets() []FoundationPreset {
	var out []FoundationPreset
	for _, p := range builtins {
		entry := p.FoundationPreset
		entry.Outputs = slices.Clone(entry.Outputs)
		out = append(out, entry)
	}
	return out
}

// Stage missing built-ins before taking the deployment model lock.
// A concurrent setup may win. Discard only the private, unused files.
type PresetFiles struct {
	artifact.Batch
	ids map[string]string
}

func (files *PresetFiles) StagePreset(ctx context.Context, code string) error {
	for _, p := range builtins {
		if p.Code != code {
			continue
		}
		files.ids = map[string]string{}
		for name, source := range p.sources {
			var found bool
			if err := files.Store.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts WHERE environment_id=$1 AND script_name=$2)`, files.Owner.Env, name).Scan(&found); err != nil {
				return err
			}
			if found {
				continue
			}
			f, err := files.Stage(ctx, strings.NewReader(source))
			if err != nil {
				return err
			}
			files.ids[name] = f.ID
		}
		return nil
	}
	return ops.BasicInvalid("请选择当前支持的内置软件")
}

// 只复用同环境完全一致的有效登记。人工撤销、同名异文或执行身份变化均不替换。
func (files *PresetFiles) ensureScript(ctx context.Context, tx *sql.Tx, env, actor string, in ops.ScriptSettings, source string) (ops.ScriptSummary, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM ops_scripts WHERE environment_id=$1 AND script_name=$2`, env, in.Name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		f, err := artifact.Publish(ctx, tx, files.Owner, files.ids[in.Name])
		if err != nil {
			return ops.ScriptSummary{}, err
		}
		if !f.Nonblank || f.SHA256 != agentproto.ScriptContentDigest(source) {
			return ops.ScriptSummary{}, artifact.ErrIntegrity
		}
		in.ParamRules = maps.Clone(in.ParamRules)
		return ops.CreateScriptTx(ctx, tx, env, actor, files.Store.Key, scriptread.File{ID: f.ID, Digest: f.SHA256, Scope: env, Size: f.Size}, in)
	}
	if err != nil {
		return ops.ScriptSummary{}, err
	}
	row, err := ops.GetScriptTx(ctx, tx, env, id)
	if err != nil {
		return row, err
	}
	if row.Status != scriptread.Approved || row.DigestMismatch || row.Digest != agentproto.ScriptContentDigest(source) ||
		row.Type != in.Type || row.ExecuteUser != in.ExecuteUser || !maps.Equal(row.ParamRules, in.ParamRules) {
		return row, ops.BasicInvalid("内置脚本 " + in.Name + " 与现有登记不一致，请先核对脚本")
	}
	return row, nil
}

func (s *FoundationSetup) resolvePreset(ctx context.Context, tx *sql.Tx, env, actor string, files *PresetFiles) (map[string]string, error) {
	if s.Preset == "" {
		return nil, nil
	}
	if s.InstallScriptID != "" || s.CheckScriptID != "" || s.Name != "" || s.Version != "" || s.Description != "" || s.LocalOnly || len(s.Outputs) != 0 || s.CheckRevision != 0 || s.InstallRevision != 0 {
		return nil, ops.BasicInvalid("启用内置软件只需选择软件与执行账号")
	}
	for _, p := range builtins {
		if p.Code != s.Preset {
			continue
		}
		if p.RequiredUser != "" && s.ExecuteUser != p.RequiredUser {
			return nil, ops.BasicInvalid("该方案须使用 " + p.RequiredUser + " 执行账号")
		}
		if err := store.LockScripts(ctx, tx, env, false); err != nil {
			return nil, err
		}
		install, err := files.ensureScript(ctx, tx, env, actor, p.install, p.sources[p.install.Name])
		if err != nil {
			return nil, err
		}
		check, err := files.ensureScript(ctx, tx, env, actor, p.check, p.sources[p.check.Name])
		if err != nil {
			return nil, err
		}
		s.Name, s.Version, s.Description, s.LocalOnly, s.Outputs = p.Name, p.Version, p.Description, p.LocalOnly, slices.Clone(p.Outputs)
		s.InstallScriptID, s.InstallRevision = install.ID, install.Revision
		s.CheckScriptID, s.CheckRevision = check.ID, check.Revision
		return maps.Clone(p.defaults), nil
	}
	return nil, ops.BasicInvalid("请选择当前支持的内置软件")
}
