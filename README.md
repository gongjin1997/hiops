# Hand Infra OPS（汉得基础架构运维平台，代号 `hiops`）

Hand Infra OPS（界面简称“运维平台”）以 Go 提供服务端、后台调度器、独立 Linux 节点程序和平台升级器，使用 PostgreSQL 16 保存业务数据，前端资源已编译并内嵌到 Go 服务端，运行时无需 Node.js。

## 仓库结构

| 目录 | 内容 |
| --- | --- |
| `backend/` | Go 工程：服务端 `hiops`、节点程序 `hiops-agent`、升级器 `hiops-upgrader`，以及检查工具 |
| `frontend/` | 前端工程：React 单页应用，构建后内嵌进服务端 |
| `docs/` | 手册、架构、设计和发行说明 |
| `scripts/` | CI、打包、备份恢复、验收 |

## 使用文档

| 任务 | 从这里开始 |
| --- | --- |
| 正式发行与升级须知 | [1.0.0 发行说明](docs/releases/1.0.0.md)（标签 `v1.0.0`，Linux amd64，离线候选 `1.0.0.0`）· [发行包使用说明](docs/发行包使用.md) |
| 学习菜单与操作 | [用户手册](docs/用户手册.md) · 登录后打开“帮助 → 使用手册” `/console/help`，按菜单和关键字检索 |
| 新装、升级和故障恢复 | [运维手册](docs/运维手册.md) · [配置说明](docs/配置说明.md) |
| 调用平台接口 | [接口文档](docs/接口文档.md) · 认证后读取 `GET /api/v1/openapi.json` |
| 弄清系统怎么搭起来的 | [系统架构](docs/架构.md)，带五张图 |
| 构建、测试与贡献 | [开发指南](docs/开发指南.md) |
| 改界面 | [界面设计](DESIGN.md) · [页面设计](docs/design/页面设计.md) · [决策记录](docs/design/决策记录.md) |

在 `backend/` 里执行 `go run ./tools/genapitypes -openapi` 可将同一份 OpenAPI 3.1 规范输出到标准输出。离线发行包中可直接打开 `docs/openapi.json`。

- 规范入口包括登录 `/login`、账号中心 `/account`、控制台 `/console`、平台接口 `/api/v1/...`、节点协议 `/agent/v1/...`、健康探针 `/healthz` 与 `/readyz`。旧链接 `/activate` 和 `/activate/` 仅以 HTTP 303 跳转至 `/login`，不转发原查询参数。

## 三个可执行文件

```sh
cd backend
go build -o ../bin/hiops ./cmd/hiops
go build -o ../bin/hiops-agent ./cmd/hiops-agent
go build -o ../bin/hiops-upgrader ./cmd/hiops-upgrader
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

现行配置键与环境变量映射见 [docs/配置说明.md](docs/配置说明.md)。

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
npm ci --prefix frontend
npm run lint --prefix frontend
npm run build --prefix frontend
```

## 构建与升级验证

正式发行版为 `1.0.0`（GitHub 标签 `v1.0.0`，受控离线候选 `1.0.0.0`，Linux amd64），支持全新安装和从正式版 `0.9.0` 及以后版本常规升级，详见 [1.0.0 发行说明](docs/releases/1.0.0.md) 与 [发行包使用说明](docs/发行包使用.md)。上一代安装须先使用 [0.9.0 过渡发行说明](docs/releases/0.9.0.md) 对应的 `v0.9.0` 正式包完成一次性转换并核对遗留记录，再升级至 `1.0.0`；当前程序已移除一次性转换工具，仅提供常规迁移。

`admin init` 和 `admin reset-password` 的 `--password-file` 都指定一个尚不存在的新输出文件。命令会以 `0600` 创建文件并写入随机口令，拒绝覆盖已有文件和符号链接。重置会吊销该账号的活跃会话。

在 Linux amd64 的干净 Git 仓中使用当前提交和锁定依赖，准备仓外空目录。将 `VERSION` 设为高于已发布 `1.0.0` 的新三段或四段候选号（如 `1.0.1` 或 `1.0.0.1`，切勿重用已发布的 `0.9.0` 或 `1.0.0`）。打包不会创建标签或发布版本。构建会检查前端产物与已提交内容是否一致。程序以提交时间标记构建时间，包内 `REVISION` 和三个程序的 Go VCS 信息指向同一份源码。

```sh
npm ci --prefix frontend
OUT=$(mktemp -d)
./scripts/package "$OUT" "${VERSION:?请指定高于 1.0.0 的新候选号}"
(cd "$OUT" && sha256sum -c SHA256SUMS && sha256sum -c "hiops-$VERSION-linux-amd64.tar.gz.sha256")
```

发布材料为归档 `hiops-<版本>-linux-amd64.tar.gz`、同名 `.sha256` 文件、`release.json` 和 `SHA256SUMS`。包内 `hiops/MANIFEST.sha256` 校验解包内容。服务端、节点和升级器均支持离线 `version` 和 `--version`。受控升级协议使用四段版本号，三段版本会在末尾补零。

仅对已经确认来源的本地构建做以下隔离验收。将 `TRUSTED_SHA256` 设为经独立渠道确认的候选归档摘要，`BASE_ARCHIVE` 指向已下载的正式 `0.9.0` Linux amd64 原包。脚本从源码仓执行，使用临时 PostgreSQL 16、两个隔离数据库和本机回环端口，覆盖原版初始化、常规迁移、受信候选、损坏拒绝、恢复重试和运行版本核对。

```sh
./scripts/check-platform-upgrade "$OUT/hiops-$VERSION-linux-amd64.tar.gz" "$TRUSTED_SHA256" "${BASE_ARCHIVE:?请提供正式版归档路径}"
```

## 备份与恢复

```sh
# 备份独立实例
HIOPS_STATE_DIR=/path/to/state ./scripts/backup /保护目录/备份名

# 恢复到新的独立实例目录与端口
HIOPS_PORT=18882 HIOPS_DB_PORT=16454 \
./scripts/restore /保护目录/备份名 /保护目录/hiops.env /新目录/hiops-state
```

恢复过程会先校验 `SHA256SUMS` 摘要、数据库转储与节点目录归档，在独立候选数据库中还原并清理旧会话、未领取一次性凭据与在途作业后原子切换数据库名称，支持中断重试并保留已切换后的写入。
