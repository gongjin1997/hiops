# Hand Infra OPS（汉得基础架构运维平台，代号 `hiops`）

> 本文为当前重构阶段的运行与开发手册，详细架构约定、接口冻结与代码评审项以 [开发指南](docs/开发指南.md) 和 [配置说明](docs/配置说明.md) 为准。

Hand Infra OPS（界面简称“运维平台”）以 Go 提供服务端、后台调度器、独立 Linux 节点程序和平台升级器，使用 PostgreSQL 16 保存业务数据，前端资源已编译并内嵌到 Go 服务端，运行时无需 Node.js。

- 关键文档：[开发指南](docs/开发指南.md) · [配置说明](docs/配置说明.md) · [重构方案](重构方案.md) · [前端设计](DESIGN.md)
- 规范入口：登录 `/login`、账号中心 `/account`、控制台 `/console`、平台接口 `/api/v1/...`、节点协议 `/agent/v1/...`、健康探针 `/healthz` 与 `/readyz`。

旧链接 `/activate` 和 `/activate/` 只返回 HTTP 303，跳转到 `/login`，不会转发原查询参数。使用初始口令登录后，按提示修改密码。

## 0.9 过渡版

**1.0 只支持从 0.9 及以后的版本升级。** 上一代实例先升 0.9，已迁移的新架构实例只走常规升级。升级前先备份并验证可恢复性。详见 [0.9.0 发行说明](docs/releases/0.9.0.md) 和 [离线运行包使用说明](docs/发行包使用.md)。

## 三个可执行文件

```sh
go build -o bin/hiops ./cmd/hiops
go build -o bin/hiops-agent ./cmd/hiops-agent
go build -o bin/hiops-upgrader ./cmd/hiops-upgrader
```

- `hiops`：平台服务端，支持 `serve`（默认，同时运行 API 与后台调度）、`api`、`worker`、`admin config check`、`migrate`、`version`。
- `hiops-agent`：目标主机独立节点程序，仅主动出站连接平台 `/agent/v1/...`，负责制品安装、配置下发与受控运维执行。
- `hiops-upgrader`：平台受控升级器。

## 配置模型

所有配置通过一份 YAML 文件（`HIOPS_CONFIG_FILE`，或默认搜索 `./hiops.yaml`、`/etc/hiops/hiops.yaml`）与 `HIOPS_*` 环境变量加载，环境变量覆盖 YAML。

- 密码、密钥、令牌及含密码的数据库连接串只允许通过 `*_FILE` 文件路径传入，禁止通过环境变量或命令行参数明文传递。
- 启动前可执行配置检查与脱敏摘要输出：

```sh
./bin/hiops admin config check
```

完整配置键、环境变量映射及过渡配置节（`transition`）说明见 [docs/配置说明.md](docs/配置说明.md)。

## 本地运行（隔离实例）

预编译发行包运行需要 Linux amd64、Docker、curl、openssl 和 flock；源码构建需要 Go 1.26+，前端构建需要 Node.js 与 npm，恢复校验需要 Python 3。离线环境需预先导入 `postgres:16` 与 `registry:2.8.3` 镜像。

为避免影响已运行的本地实例，开发与验证时应使用独立的状态目录与端口：

```sh
HIOPS_STATE_DIR=/tmp/hiops-dev \
HIOPS_PORT=18880 \
HIOPS_DB_PORT=16452 \
./scripts/local start
```

- 首次启动会自动生成仅当前用户可读的凭据文件（`hiops.env`），并以只读 `/run/secrets/*` 方式挂载给容器，传递 `HIOPS_*` 配置变量。
- 常用操作：`./scripts/local status`、`./scripts/local logs`、`./scripts/local stop`、`./scripts/local lan <本机IPv4地址|off>`。
- 节点接入：在系统管理页面签发主机接入凭证后，在目标主机设置 `HIOPS_AGENT_SERVER`、`HIOPS_AGENT_NODE_ID`、`HIOPS_AGENT_TOKEN_FILE`（`0600` 权限文件）、`HIOPS_AGENT_ROOT` 并运行 `bin/hiops-agent`。

## 构建与验证

```sh
# 完整 CI 门禁（禁用词检查、前端 lint/build、go build/vet、隔离临时 PG16 全量测试）
./scripts/ci

# 快速本地预检（不含临时 PG 集成测试）
./scripts/ci --quick

# 端到端与脱敏样本恢复验证（可选 --no-browser）
./scripts/ci-e2e
./scripts/ci-e2e --no-browser
```

- 前端单独构建：

```sh
npm ci --prefix ui
npm run lint --prefix ui
npm run build --prefix ui
```

- 在干净的已提交源码树中安装前端依赖，执行 `./scripts/package /新输出目录 0.9.0`。输出归档 `hiops-0.9.0-linux-amd64.tar.gz`、归档的 `.sha256` 文件、`release.json` 和 `SHA256SUMS`。解包后核对 `hiops/REVISION` 和 `hiops/MANIFEST.sha256`。

## 备份与恢复

```sh
# 备份独立实例
HIOPS_STATE_DIR=/path/to/state ./scripts/backup /保护目录/备份名

# 恢复到新的独立实例目录与端口
HIOPS_PORT=18882 HIOPS_DB_PORT=16454 \
./scripts/restore /保护目录/备份名 /保护目录/hiops.env /新目录/hiops-state
```

恢复过程会先校验 `SHA256SUMS` 摘要、数据库转储与节点目录归档，在独立候选数据库中还原并清理旧会话、未领取一次性凭据与在途作业后原子切换数据库名称，支持中断重试并保留已切换后的写入。
