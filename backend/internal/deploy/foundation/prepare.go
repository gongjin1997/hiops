package foundation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/ops"
	"hiops/internal/ops/scriptread"
	"hiops/internal/store"
)

type Blueprint struct {
	FoundationSetup
	InstallScript, CheckScript ops.ScriptSummary
	Defaults                   map[string]string
}

// 基础软件通过登记脚本接收普通配置。需要凭据的脚本应从节点本身的配置读取。
var privateKey = regexp.MustCompile(`(?i)(?:^|_)(?:pass|pwd|auth_?key)(?:_|$)`)

func reserved(key string) bool {
	return key == InstanceParam || key == HostParam || scriptread.IsPlatformParam(key) ||
		scriptread.CredentialParam(key) || privateKey.MatchString(key)
}

func validName(s string) bool {
	return len(s) > 0 && s == strings.TrimSpace(s) && utf8.RuneCountInString(s) <= 80 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func registered(ctx context.Context, tx *sql.Tx, env, id string, rev int64, fallback string) (ops.ScriptSummary, error) {
	row, err := ops.GetScriptTx(ctx, tx, env, id)
	if err != nil {
		return row, err
	}
	if rev <= 0 || row.Revision != rev || row.Status != scriptread.Approved || row.DigestMismatch || row.SizeBytes <= 0 {
		return row, staleRecord()
	}
	if row.ExecuteUser == "" {
		row.ExecuteUser = fallback
	}
	if !contract.IACFileUserRegex.MatchString(row.ExecuteUser) {
		return row, ops.BasicInvalid("请选择脚本执行账号")
	}
	var account string
	err = tx.QueryRowContext(ctx, `SELECT id FROM ops_execution_accounts WHERE environment_id=$1 AND username=$2 AND deleted_at IS NULL ORDER BY id LIMIT 1 FOR SHARE`, env, row.ExecuteUser).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return row, ops.BasicInvalid("请先在当前环境登记有效的执行账号")
	}
	return row, err
}

// 调用方在部署模型锁内保存两个普通模板版本以及方案，任何一步失败全部撤销。
func Prepare(ctx context.Context, tx *sql.Tx, env, actor string, in FoundationSetup, files *PresetFiles) (b Blueprint, err error) {
	if in.Preset == "" {
		if err = store.LockScripts(ctx, tx, env, true); err != nil {
			return
		}
	}
	b.Defaults, err = in.resolvePreset(ctx, tx, env, actor, files)
	if err != nil {
		return
	}
	if !validName(in.Name) || !contract.ValidVersion(in.Version) || !contract.ValidVersion(in.Version+".check") || utf8.RuneCountInString(in.Description) > 1000 {
		return b, ops.BasicInvalid("请填写有效的软件名称、版本与说明，版本上限 58 个字符")
	}
	if in.InstallScriptID == "" || in.CheckScriptID == "" || in.CheckScriptID == in.InstallScriptID || len(in.Outputs) == 0 || len(in.Outputs) > 64 {
		return b, ops.BasicInvalid("请选择独立的安装、检查脚本和可复用的检查参数")
	}
	b.InstallScript, err = registered(ctx, tx, env, in.InstallScriptID, in.InstallRevision, in.ExecuteUser)
	if err != nil {
		return
	}
	b.CheckScript, err = registered(ctx, tx, env, in.CheckScriptID, in.CheckRevision, in.ExecuteUser)
	if err != nil {
		return
	}
	if b.InstallScript.Digest == b.CheckScript.Digest {
		return b, ops.BasicInvalid("检查不能重复执行安装脚本")
	}
	for key, rule := range b.InstallScript.ParamRules {
		if check, ok := b.CheckScript.ParamRules[key]; ok && !scriptread.IsPlatformParam(key) && rule != check {
			return b, ops.BasicInvalid("安装与检查脚本对同名参数 " + key + " 的规则不一致")
		}
	}
	for _, script := range []ops.ScriptSummary{b.InstallScript, b.CheckScript} {
		for k, v := range script.ParamRules {
			rule, e := agentproto.CompileScriptParamRule(k, v)
			if e == nil && scriptread.IsPlatformParam(k) {
				value := ""
				if k == "HIOPS_ACTION" {
					value = Install
					if script.ID == in.CheckScriptID {
						value = "check"
					}
				}
				if k == "HIOPS_ARTIFACT_DIR" {
					if script.ID != in.InstallScriptID {
						return b, ops.BasicInvalid("就绪检查必须能独立运行，不能依赖安装介质")
					}
					continue
				}
				if k != "HIOPS_HOST" && !rule.MatchString(value) {
					return b, ops.BasicInvalid("脚本对平台参数 " + k + " 的规则不适用于此步骤")
				}
				continue
			}
			builtin := in.Preset != "" && script.ID == in.InstallScriptID && k == InstanceParam
			if e != nil || reserved(k) && !builtin {
				return b, ops.BasicInvalid("方案只能使用普通参数，不能接收凭据或保留字段")
			}
		}
	}
	slices.Sort(in.Outputs)
	for i, key := range in.Outputs {
		if i > 0 && in.Outputs[i-1] == key || reserved(key) || b.CheckScript.ParamRules[key] == "" {
			return b, ops.BasicInvalid("请选择检查脚本声明的普通参数，不能重复")
		}
	}
	var exists bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_foundations f JOIN deploy_template_versions v
 ON v.environment_id=f.environment_id AND v.template_id=f.template_id AND v.revision=f.install_revision
 WHERE f.environment_id=$1 AND f.archived_at IS NULL AND ((v.name=$2 AND v.version=$3) OR (f.preset<>'' AND f.preset=$4)))`,
		env, in.Name, in.Version, in.Preset).Scan(&exists)
	if err != nil {
		return
	}
	if exists {
		return b, ops.BasicInvalid("本环境已有该软件版本，可直接选择使用")
	}
	b.FoundationSetup = in
	return
}

func (b Blueprint) Params(install bool) []contract.TemplateParam {
	defs := map[string]bool{}
	scripts := []ops.ScriptSummary{b.CheckScript}
	if install {
		scripts = append(scripts, b.InstallScript)
	}
	for _, s := range scripts {
		for key := range s.ParamRules {
			if scriptread.IsPlatformParam(key) {
				continue
			}
			defs[key] = defs[key] || !slices.Contains(s.OptionalParams, key) || slices.Contains(b.Outputs, key)
		}
	}
	out := []contract.TemplateParam{{Key: HostParam, Label: "执行节点", Type: contract.ParamTypeHost, Required: true}}
	for _, key := range slices.Sorted(maps.Keys(defs)) {
		p := contract.TemplateParam{Key: key, Type: contract.ParamTypeString, DefaultValue: b.Defaults[key], Required: defs[key]}
		if b.Preset != "" {
			describePreset(&p)
		}
		out = append(out, p)
	}
	return out
}

func ScriptConfig(s ops.ScriptSummary) map[string]any {
	inputs := make(map[string]any, len(s.ParamRules))
	for k := range s.ParamRules {
		if scriptread.IsPlatformParam(k) {
			continue
		}
		inputs[k] = "${" + k + "}"
	}
	return map[string]any{"hosts": "${" + HostParam + "}", "scriptId": s.ID, "scriptDigest": s.Digest, "execUser": s.ExecuteUser, "params": inputs}
}

func (b Blueprint) Save(ctx context.Context, tx *sql.Tx, env, id, install, check string) error {
	return store.RequireOne(tx.ExecContext(ctx, `INSERT INTO deploy_foundations
 (environment_id,template_id,preset,install_revision,check_revision,install_binding,check_binding,output_keys,local_only,requires_media)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, env, id, b.Preset, install, check, b.InstallRevision, b.CheckRevision, pq.Array(b.Outputs), b.LocalOnly, b.InstallScript.ParamRules["HIOPS_ARTIFACT_DIR"] != ""))
}

func publicParams(raw []byte) ([]contract.TemplateParam, error) {
	var fields []contract.TemplateParam
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(fields, func(p contract.TemplateParam) bool {
		return p.Key == HostParam || p.Key == InstanceParam || p.Sensitive
	}), nil
}
