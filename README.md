# Hand Infra OPS（汉得基础架构运维平台，代号 `hiops`）

Hand Infra OPS（界面简称“运维平台”）以 Go 提供服务端、后台调度器、独立 Linux 节点程序和平台升级器，使用 PostgreSQL 16 保存业务数据，前端资源已编译并内嵌到 Go 服务端，运行时无需 Node.js。

## 第一次交付产品

一个现场的所有环境共用一个 PostgreSQL schema。产品版本和制品可以跨环境复用。目标、参数、执行记录和验收结果按 `environment_id` 区分。

1. 在“系统管理 › 环境管理”创建环境，或切换到已有环境。要在主机执行脚本或部署 JAR，在“资产管理 › 主机资产”添加主机，点“接入主机”，按页面命令安装节点程序。
2. 进入“应用部署 › 模板管理 › [基础软件](docs/用户手册.md#基础软件)”。先查同环境的已登记实例。现场已有的服务可以只做接入检查。需要新装时，可启用内置数据库、缓存或消息队列单机方案，或用自己的安装和检查脚本新增方案。
3. 准备 Java、数据库、消息队列或 Kubernetes 等多步任务时，可在“模板管理”用现场脚本生成部署模板。组合模板可以安排多个模板的先后顺序。数据库连接和集群仍在相应环境登记。
4. 平台管理员在“交付管理 › 产品版本”引入[产品目录或清单](docs/交付清单格式.md)，点“部署此版本”。在现场规划选择目标，按需采用已检查的基础软件参数。主机 JAR、Kubernetes 工作负载和数据库脚本可以在同一工程里预检、执行和验收。

用 [Open HAND 注册中心示例](docs/examples/README.md) 演练产品交付。引入一次版本，就能在工程中选择主机 JAR 或 Kubernetes。示例附离线镜像导入脚本，仅供隔离开发环境使用。

[用户手册](docs/用户手册.md)的“典型场景　从准备环境到交付产品”以订单服务为例，介绍如何复用配置、切换部署方式和只更新部分服务。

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
| 用离线包安装 | [发行包使用说明](docs/发行包使用.md) |
| 学习菜单与操作 | [用户手册](docs/用户手册.md) · 登录后打开“帮助 → 使用手册” `/console/help`，按菜单和关键字检索 |
| 安装、换程序和故障恢复 | [运维手册](docs/运维手册.md) · [配置说明](docs/配置说明.md) |
| 调用平台接口 | [接口文档](docs/接口文档.md) · 认证后读取 `GET /api/v1/openapi.json` |
| 弄清系统怎么搭起来的 | [系统架构](docs/架构.md)，带五张图 |
| 构建、测试与贡献 | [开发指南](docs/开发指南.md) |
| 改界面 | [界面设计](DESIGN.md) · [页面设计](docs/design/页面设计.md) · [决策记录](docs/design/决策记录.md) |

在 `backend/` 里执行 `go run ./tools/genapitypes -openapi` 可将同一份 OpenAPI 3.1 规范输出到标准输出。离线发行包中可直接打开 `docs/openapi.json`。

- 规范入口包括登录 `/login`、账号中心 `/account`、控制台 `/console`、平台接口 `/api/v1/...`、节点协议 `/agent/v1/...`、健康探针 `/healthz` 与 `/readyz`。

## 三个可执行文件

```sh
cd backend
go build -o ../bin/hiops ./cmd/hiops
go build -o ../bin/hiops-agent ./cmd/hiops-agent
go build -o ../bin/hiops-upgrader ./cmd/hiops-upgrader
```

- `hiops`：平台服务端，支持 `serve`（默认，同时运行 API 与后台调度）、`api`、`worker`、`admin`、`version`。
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

随包的 `scripts/local` 在 Linux amd64 上使用 Docker、`postgres:16` 镜像、curl、openssl 和 flock。源码构建需要 Go 1.26+，前端构建需要 Node.js 与 npm，恢复校验需要 Python 3。

为避免影响已运行的本地实例，开发与验证时应使用独立的状态目录与端口：

```sh
STATE="$(mktemp -d)"
HIOPS_STATE_DIR="$STATE" HIOPS_PORT=18880 HIOPS_DB_PORT=16452 ./scripts/local start
HIOPS_STATE_DIR="$STATE" ./scripts/local status
curl --noproxy '*' -fsS http://127.0.0.1:18880/readyz
```

示例使用临时目录。需要长期保存时，请把 `STATE` 设成新的持久目录。首次启动后，访问 `http://127.0.0.1:18880/login`，使用 `$STATE/hiops.env` 里的初始管理员口令登录。该文件也包含数据库口令和密钥，请妥善保管。

把产品目录放入 `$STATE/delivery-source`，例如 `$STATE/delivery-source/orders/1.0.0`。在页面引入时填 `orders/1.0.0`。如果已有产品目录，启动时可用 `HIOPS_DELIVERY_KIT_ROOT` 指定其根目录。

需要本地制品桶时，准备本机的 MinIO 程序，再运行 `HIOPS_STATE_DIR="$STATE" HIOPS_MINIO_BIN=/opt/bin/minio ./scripts/local minio`。启动器会创建版本桶并验证读写。已有受管桶可直接在集成配置中选用。上传、续传和回读示例见[使用本地 MinIO](docs/运维手册.md#使用本地-minio)。

后续操作使用同一个状态目录，例如 `HIOPS_STATE_DIR="$STATE" ./scripts/local stop`。日志、局域网访问和备份见[运维手册](docs/运维手册.md)。

## 构建与验证

```sh
# 完整 CI 门禁（禁用词检查、前端 lint/build、go build/vet、隔离临时 PG16 全量测试）
./scripts/ci

# 快速本地预检（不含临时 PG 集成测试）
./scripts/ci --quick

# 空库安装、样例产品交付和端到端验收（可选 --no-browser）
./scripts/ci-e2e
./scripts/ci-e2e --no-browser
```

- 前端单独构建：

```sh
npm ci --prefix frontend
npm run lint --prefix frontend
npm run build --prefix frontend
```

## 打离线包与验收

平台处在开发阶段，现在这份就是初版：只有一份建库脚本，没有从旧版本升级的代码。程序启动时遇到不是自己建的库，会拒绝启动，不动里面的数据。

`admin init` 和 `admin reset-password` 的 `--password-file` 都指定一个尚不存在的新输出文件。命令会以 `0600` 创建文件并写入随机口令，拒绝覆盖已有文件和符号链接。重置会吊销该账号的活跃会话。

在 Linux amd64 的干净 Git 仓中使用当前提交和锁定依赖，准备仓外空目录。将 `VERSION` 设为三段或四段版本号，不要和已有的标签重复。打包不会创建标签或发布版本。构建会检查前端产物与已提交内容是否一致。程序以提交时间标记构建时间，包内 `REVISION` 和三个程序的 Go VCS 信息指向同一份源码。

```sh
npm ci --prefix frontend
OUT=$(mktemp -d)
./scripts/package "$OUT" "${VERSION:?请指定版本号}"
(cd "$OUT" && sha256sum -c SHA256SUMS && sha256sum -c "hiops-$VERSION-linux-amd64.tar.gz.sha256")
```

发布材料为归档 `hiops-<版本>-linux-amd64.tar.gz`、同名 `.sha256` 文件、`release.json` 和 `SHA256SUMS`。包内 `hiops/MANIFEST.sha256` 校验解包内容。服务端、节点和升级器均支持离线 `version` 和 `--version`。受控升级协议使用四段版本号，三段版本会在末尾补零。

下面的验收只用于自己刚打的包。`TRUSTED_SHA256` 是另行确认过的归档摘要。脚本从源码仓执行，用临时的 PostgreSQL 16 和本机回环端口，走一遍空库安装、认出候选包、拒绝损坏的包、换程序和核对运行版本。

```sh
./scripts/check-platform-upgrade "$OUT/hiops-$VERSION-linux-amd64.tar.gz" "$TRUSTED_SHA256"
```

## 备份与恢复

```sh
# 备份独立实例
HIOPS_STATE_DIR=/path/to/state ./scripts/backup /保护目录/备份名

# 恢复到新的独立实例目录与端口
HIOPS_PORT=18882 HIOPS_DB_PORT=16454 \
./scripts/restore /保护目录/备份名 /保护目录/hiops.env /新目录/hiops-state
```

恢复过程会先校验 `SHA256SUMS`、数据库转储、节点归档与 `artifacts.bin` 制品块，在独立候选数据库中还原并清理旧会话、未领取一次性凭据与在途作业后原子切换数据库名称，支持中断重试并保留已切换后的写入。
