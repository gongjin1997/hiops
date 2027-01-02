package foundation

import (
	"embed"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/ops"
)

//go:embed binary/*.py image/*.py kubernetes/*.py postgresql/*.py redis/*.py rabbitmq/*.py mysql/*.py clickhouse/*.py redis/LICENSE redis/redis.conf
var programs embed.FS

func script(path string) string {
	body, err := programs.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return string(body)
}

type localService struct {
	code, key, name, version, description string
	engine, prefix, port                  string
	client, install, check                string
	fields, defaults                      map[string]string
}

// The two signed scripts are independent snapshots. The check script
// contains no unpacker and requires no installation-only parameters.
func offlinePreset(s localService) preset {
	host, port := s.prefix+"_HOST", s.prefix+"_PORT"
	plan := FoundationPreset{Code: s.code, Name: s.name, Version: s.version, LocalOnly: true, Outputs: []string{host, port},
		Description: "Linux、Python 3.8 及以上、独立的非 root 账号。仅限本机访问。" + s.description}
	fields := map[string]string{"SERVICE_DIR": `(?:/[a-zA-Z0-9_./-]+)?`, host: `127\.0\.0\.1`, port: servicePort}
	defaults := map[string]string{host: "127.0.0.1", port: s.port}
	maps.Copy(fields, s.fields)
	maps.Copy(defaults, s.defaults)
	create := maps.Clone(fields)
	create[InstanceParam] = `[a-f0-9]{32}`
	create["HIOPS_ARTIFACT_DIR"] = `/.+`
	prefix := "hiops." + s.key + "."
	local := strings.NewReplacer("@ENGINE@", s.engine, "@PREFIX@", s.prefix, "@VERSION@", s.version).Replace(script("binary/local.py"))
	shared := strings.Join([]string{script("binary/common.py"), local, s.client}, "\n")
	return preset{FoundationPreset: plan,
		install: ops.ScriptSettings{Name: prefix + "install", Description: "从已核对的离线包安装 " + s.name + " " + s.version, Type: "python", ParamRules: create},
		check:   ops.ScriptSettings{Name: prefix + "check", Description: "只读检查 " + s.name + " 的服务状态", Type: "python", ParamRules: fields},
		sources: map[string]string{prefix + "install": shared + "\n" + script("binary/install.py") + "\n" + s.install, prefix + "check": shared + "\n" + s.check}, defaults: defaults}
}

func postgresPreset() preset {
	return offlinePreset(localService{code: "postgresql-local-16", key: "pg16", name: "PostgreSQL 单机", version: "16.16",
		description: "新装使用 PostgreSQL 16.16 离线包。接入已有 16 主库时准备 psql、pg_isready 和该账号的 .pgpass。检查连接 postgres 库，只读执行 SELECT 1。",
		engine:      "postgresql", prefix: "PG", port: "5432", client: script("postgresql/client.py"), install: script("postgresql/install.py"), check: script("postgresql/check.py"),
		fields: map[string]string{"PG_USER": `[a-z_][a-z0-9_]{0,62}`}, defaults: map[string]string{"PG_USER": "postgres"}})
}

func redisBinaryPreset() preset {
	return offlinePreset(localService{code: "redis-local-binary-7.4", key: "redis74bin", name: "Redis 二进制单机", version: "7.4.12",
		description: "离线安装 Redis 7.4.12，启用 AOF 并生成本机口令。已有 Redis 7.4 单机可按运维手册准备连接凭据。只读检查 PING、版本与主从角色。",
		engine:      "redis", prefix: "REDIS", port: "6379", client: script("redis/probe.py") + "\n" + script("redis/client.py"),
		install: script("redis/binary.py"), check: "verify_redis(managed_runtime(ROOT, ENGINE, PORT))\n"})
}

func rabbitPreset() preset {
	return offlinePreset(localService{code: "rabbitmq-local-4.4", key: "rabbit44", name: "RabbitMQ 单机", version: "4.4.2",
		description: "同一套介质包含 RabbitMQ 4.4.2、Erlang OTP 27 和 Pika 1.3.2。接入已有 4.4 时准备 Pika 和本机凭据。检查登录 / 虚拟主机并打开 AMQP 通道。",
		engine:      "rabbitmq", prefix: "RABBITMQ", port: "5672", client: script("rabbitmq/client.py"),
		install: strings.ReplaceAll(script("rabbitmq/install.py"), "@LAUNCHER@", strconv.Quote(script("rabbitmq/run.py"))),
		check:   "amqp_ready(managed_runtime(ROOT, ENGINE, PORT))\n",
		fields:  map[string]string{"RABBITMQ_USER": `[a-zA-Z_][a-zA-Z0-9_.-]{0,63}`}, defaults: map[string]string{"RABBITMQ_USER": "hiops"}})
}

func sqlPreset(name, version, key string) preset {
	engine, prefix := strings.ToLower(name), strings.ToUpper(name)
	series := version[:strings.LastIndexByte(version, '.')]
	description := fmt.Sprintf("新装使用 %s %s 离线包。本机生成管理账号与口令。接入已有 %s %s 主实例时准备 %s 客户端和本地连接配置。只读检查版本和主库状态。", name, version, name, series, engine)
	return offlinePreset(localService{
		code: engine + "-local-" + series, key: key, name: name + " 单机", version: version, description: description,
		engine: engine, prefix: prefix, port: "3306",
		client: script("mysql/client.py"), install: script("mysql/install.py"), check: script("mysql/check.py"),
		fields: map[string]string{prefix + "_USER": `[a-zA-Z_][a-zA-Z0-9_.-]{0,31}`}, defaults: map[string]string{prefix + "_USER": "hiops"}})
}

func clickHousePreset() preset {
	return offlinePreset(localService{
		code: "clickhouse-local-26.8", key: "ch268", name: "ClickHouse 单机", version: "26.8.83.3",
		description: "新装只需官方 clickhouse-common-static 26.8.83.3 TGZ 文件。接入已有 26.8 实例时准备客户端与本机连接配置。用原生 TCP 端口登录并检查版本。",
		engine:      "clickhouse", prefix: "CLICKHOUSE", port: "9000",
		client: script("clickhouse/client.py"), install: script("clickhouse/install.py"), check: script("clickhouse/check.py"),
		fields: map[string]string{"CLICKHOUSE_USER": `[a-zA-Z_][a-zA-Z0-9_]{0,62}`}, defaults: map[string]string{"CLICKHOUSE_USER": "hiops"}})
}

func describePreset(p *contract.TemplateParam) {
	switch {
	case p.Key == imageKey:
		p.Label = "镜像引用"
		p.Description = "完整仓库地址、标签与镜像清单摘要，例如 registry.example.com/team/app:1.0@sha256:…"
	case p.Key == "KUBE_HOST":
		p.Label = "控制面地址"
		p.Description = "控制面节点的固定 IPv4 地址，集群内其他主机须能访问。"
	case p.Key == "KUBE_PORT":
		p.Label = "API 端口"
	case p.Key == "POD_CIDR":
		p.Label = "Pod 网段"
		p.Description = "为容器分配的 IPv4 网段，不得与主机或服务网段重叠。"
	case p.Key == "SERVICE_CIDR":
		p.Label = "服务网段"
		p.Description = "为集群内部服务分配的 IPv4 网段，不得与主机或 Pod 网段重叠。"
	case p.Key == "SERVICE_DIR":
		p.Label = "实例目录"
		p.Description = "新装时填尚不存在的绝对路径，留空使用执行账号家目录下的独立目录。接入外部安装的服务请留空。"
	case p.Key == "MYSQL_USER" || p.Key == "MARIADB_USER" || p.Key == "CLICKHOUSE_USER":
		p.Label = "数据库账号"
		p.Description = "新装时创建管理员。接入已有服务时填写检查账号，口令保留在节点。"
	case p.Key == "PG_USER":
		p.Label = "数据库账号"
		p.Description = "新装时创建管理员。接入时使用有权连接 postgres 库的账号，不在此处填写口令。"
	case p.Key == "RABBITMQ_USER":
		p.Label = "消息账号"
		p.Description = "新装时创建此账号并生成本地口令。接入时填写有权访问 / 虚拟主机的账号。"
	case strings.HasSuffix(p.Key, "_HOST"):
		p.Label = "本机地址"
		p.Description = "仅供同一主机上的产品使用。"
	case strings.HasSuffix(p.Key, "_PORT"):
		p.Label = "服务端口"
	}
}
