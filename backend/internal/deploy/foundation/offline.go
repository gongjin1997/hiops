package foundation

import (
	_ "embed"
	"maps"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/ops"
)

//go:embed binary/common.py
var binaryCommon string

//go:embed binary/install.py
var binaryInstall string

//go:embed postgresql/client.py
var pgClient string

//go:embed postgresql/install.py
var pgInstall string

//go:embed postgresql/check.py
var pgCheck string

// The two ordinary, signed scripts are independent snapshots. The check
// script has neither the unpacker nor any installation-only parameters.
func offlinePreset(plan FoundationPreset, key, client, install, check string, fields, defaults map[string]string) preset {
	fields["SERVICE_DIR"] = `(?:/[a-zA-Z0-9_./-]+)?`
	create := maps.Clone(fields)
	create[InstanceParam] = `[a-f0-9]{32}`
	create["HIOPS_ARTIFACT_DIR"] = `/.+`
	prefix := "hiops." + key + "."
	shared := binaryCommon + "\n" + client
	return preset{FoundationPreset: plan,
		install: ops.ScriptSettings{Name: prefix + "install", Description: "从已核对的离线包安装 " + plan.Name + " " + plan.Version, Type: "python", ParamRules: create},
		check:   ops.ScriptSettings{Name: prefix + "check", Description: "只读检查 " + plan.Name + " 的服务状态", Type: "python", ParamRules: fields},
		sources: map[string]string{prefix + "install": shared + "\n" + binaryInstall + "\n" + install, prefix + "check": shared + "\n" + check}, defaults: defaults}
}

func postgresPreset() preset {
	const version = "16.16"
	return offlinePreset(FoundationPreset{Code: "postgresql-local-16", Name: "PostgreSQL 单机", Version: version, LocalOnly: true,
		Description: "Linux、Python 3.8 及以上、独立的非 root 账号。本机回环访问。新装使用 PostgreSQL 16.16 离线包。接入已有 16 主库时准备 psql、pg_isready 和该账号的 .pgpass。检查连接 postgres 库，只读执行 SELECT 1。",
		Outputs:     []string{"PG_HOST", "PG_PORT"}}, "pg16", strings.ReplaceAll(pgClient, "@PG_VERSION@", version), pgInstall, pgCheck,
		map[string]string{"PG_HOST": `127\.0\.0\.1`, "PG_PORT": servicePort, "PG_USER": `[a-z_][a-z0-9_]{0,62}`},
		map[string]string{"PG_HOST": "127.0.0.1", "PG_PORT": "5432", "PG_USER": "postgres"})
}

func describePreset(p *contract.TemplateParam) {
	switch p.Key {
	case "SERVICE_DIR":
		p.Label = "实例目录"
		p.Description = "新装时填尚不存在的绝对路径，留空使用执行账号家目录下的独立目录。接入外部安装的服务请留空。"
	case "PG_USER":
		p.Label = "数据库账号"
		p.Description = "新装时创建管理员。接入时使用有权连接 postgres 库的账号，不在此处填写口令。"
	case "PG_HOST", "REDIS_HOST":
		p.Label = "本机地址"
		p.Description = "仅供同一主机上的产品使用。"
	case "PG_PORT", "REDIS_PORT":
		p.Label = "服务端口"
	}
}
