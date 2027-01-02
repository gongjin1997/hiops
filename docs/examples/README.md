# 用 HiOps 交付 Choerodon 注册中心

用 [Open HAND 注册中心 0.9.0](https://github.com/open-hand/choerodon-register/tree/4c902eaec992af4efe95b1c0b0d125b4dd4128bd) 验证一次产品交付。引入一个版本，在工程中为 `register` 选择部署方式。想先试主机交付，可以跳过整个镜像准备过程。这个产品本身不依赖数据库或缓存。HiOps 平台仍使用 PostgreSQL 16。

| 目标 | 现场需要 | 产品参数 | 验收依据 |
|---|---|---|---|
| Linux 主机 | 已接入的执行节点、Java 8、curl、GNU timeout、可用端口 | `JAVA_HOME` | 节点访问服务发现接口，返回 HTTP 200 和 `[]` |
| Kubernetes | 已配置的集群和命名空间、预置镜像 | `IMAGE_REF` | 容器内访问相同接口，Deployment 达到期望的就绪副本数 |

**仅供隔离开发环境演练。** 上游是 2018 年的版本，无认证。服务只监听本机或容器内的 `127.0.0.1`。主机脚本运行五分钟后退出并清理临时 JAR。容器持续运行，不创建 Service 或 Ingress，演练后请在专用命名空间移除本次工作负载。

## 准备交付目录

在能访问上游的构建机安装 JDK 8 和 Maven 3.9.9。确认 `mvn -version` 显示 Java 8。在 HiOps 仓库或解压后的发行包根目录执行。目录版本号取自 Git 标签，JAR 清单里继承的父项目版本为 `0.8.0.RELEASE`。

```sh
set -eu
work="$(mktemp -d)"
git clone --depth 1 --branch 0.9.0 https://github.com/open-hand/choerodon-register.git "$work/source"
test "$(git -C "$work/source" rev-parse HEAD)" = 4c902eaec992af4efe95b1c0b0d125b4dd4128bd
(cd "$work/source" && mvn -B -Dmaven.test.skip=true package)
kit="$work/kit/choerodon-register"
mkdir -p "$kit"
cp -R docs/examples/choerodon-register/0.9.0 "$kit/"
cp "$work/source/target/app.jar" "$kit/0.9.0/register/"
sha256sum "$kit/0.9.0/register/app.jar"
```

将生成的 `choerodon-register/` 放进平台的[交付源根目录](../交付清单格式.md#放在哪)。先核对没有同名版本。用 `scripts/local` 启动的独立开发环境默认从状态目录下的 `delivery-source/` 读取。在“交付管理 › 产品版本”引入 `choerodon-register/0.9.0`，确认只有一个服务 `register`，支持主机与容器。现场无需访问 GitHub 或 Maven 仓库。

## 交付到主机

1. 选择开发环境。确认节点程序可写环境设置中的制品暂存目录，执行账号可写 `/tmp`。本机 HTTP 调测需符合开发环境的出站规则。
2. 在产品版本中点“部署此版本”。选择主机，指定一台执行节点、一个实例和一个空闲的非特权端口。把 `JAVA_HOME` 填为该节点上的 Java 8 目录。核对并登记安装脚本和执行账号。
3. 生成计划并预检。核对只有一个主机安装操作，执行后在五分钟内调测、验收。节点检查 `/service-instances/hiops`。验收报告保留本次交付结果，演练进程结束后需要重新核对实际运行状态。

## 交付到 Kubernetes

### 构建与备包

在相同终端继续执行。以下命令面向 Linux amd64 节点，使用同一份 JAR 和[固定摘要的构建文件](choerodon-register/Containerfile)。构建机需提前准备好对应平台的基础镜像。导出工具须支持 OCI 布局，`index.json` 中只保留一个镜像清单。

```sh
tag=hiops.local/open-hand/choerodon-register:0.9.0
archive="$work/choerodon-register-0.9.0-linux-amd64.tar.gz"
mkdir "$work/context"
cp "$kit/0.9.0/register/app.jar" "$work/context/"
cp docs/examples/choerodon-register/Containerfile "$work/context/"
docker build --network=none --pull=false --platform=linux/amd64 \
  -t "$tag" -f "$work/context/Containerfile" "$work/context"
docker image save "$tag" | gzip -n -1 > "$archive"
gzip -t "$archive"
digest=$(tar -xOzf "$archive" index.json | python3 -c '
import json, sys
entry, = json.load(sys.stdin)["manifests"]
print(entry["digest"])')
printf 'IMAGE_REF=%s@%s\n' "$tag" "$digest"
sha256sum "$archive"
```

记录最后两行。`IMAGE_REF` 固定实际镜像内容，文件 SHA-256 用来核对备包和传输。换架构时需在该平台重新构建、核实基础镜像、导出并分别登记介质。单架构包只适用于匹配的节点。本例使用 `imagePullPolicy: Never`，每台可调度节点都要有匹配的镜像。

### 在节点上预置镜像

已有同摘要镜像可直接进入交付工程。下面以 HiOps 安装的单控制面和本地 MinIO 为例。其他集群请按现场的运行时导入，确认集成设置中的仓库地址不会改写为另一个镜像名。

1. 把归档带到 HiOps 所在机器。在发行包根目录使用 `scripts/artifacts put "$archive" --name choerodon-register --version 0.9.0 --platform debian:13/amd64 --verify`，把 `$archive` 和平台换为现场路径和节点实际平台。也可以从软件仓库上传。核对文件摘要。
2. 在“应用部署 › 模板管理 › 基础软件”启用“离线容器镜像”，选择已登记的 `root` 账号。导入和检查脚本随 HiOps 提供。
3. 选择目标节点并粘贴构建时记录的完整 `IMAGE_REF`，从软件仓库选择这一份归档。安装时核对目标主机上的标签、镜像摘要及文件摘要。若同平台已备多份镜像，选择对应的仓库和标签。
4. 每台运行该产品的节点都需预置。在“已登记实例”可以重新检查。首次接管本机已有的镜像使用“接入已有”，填写完整引用即可。相同标签已指向其他内容时请换新标签，并同步修改工程参数。

### 发布与验收

1. 在环境的 Kubernetes 集成里配置 API 地址、CA、访问身份和专用命名空间，确认连接可用。安装集群或登记已有实例不会自动赋予产品发布权限。
2. 从同一个产品版本创建工程，选择 Kubernetes，一个副本，`IMAGE_REF` 填完整镜像引用。点“核对清单”，确认预览只有预期命名空间内的 `Deployment/choerodon-register`。核对镜像摘要一致后采用该清单。镜像单独预置时，版本目录没有同名镜像制品，需要与本机检查结果核对。
3. 生成计划并预检，核对只安装一个容器服务。由主机切换到容器时，计划会列出并跳过原实例，保留原交付记录。执行后查看工作负载就绪状态，完成调测和验收。

## 接入自己的产品

| 文件 | 需要按产品调整的内容 |
|---|---|
| [参数定义](choerodon-register/0.9.0/parameters.json) | 用 `targetKind` 区分主机参数与容器参数。两种部署方式共用的参数省略该字段 |
| [安装脚本](choerodon-register/0.9.0/register/install.sh) | 从 `HIOPS_ARTIFACT_DIR` 取制品，使用 `HIOPS_PORT` 启动并等待就绪。长期运行的产品使用自己的进程管理方式 |
| [容器清单](choerodon-register/0.9.0/register/deployment.yaml) | 镜像引用、拉取策略、资源、就绪条件和持久化。按需要增加服务访问入口 |
| [调测定义](choerodon-register/0.9.0/register/checks.json) | 主机调测路径、成功状态码、预期响应和容器工作负载检查 |

同一服务同时提供 JAR 和容器部署时，参见[从标准目录直接引入](../交付清单格式.md#从标准目录直接引入)。
