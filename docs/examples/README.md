# 用 HiOps 交付 Choerodon 注册中心

这个例子把 [Open HAND 的注册中心 0.9.0](https://github.com/open-hand/choerodon-register/tree/4c902eaec992af4efe95b1c0b0d125b4dd4128bd) 当作一个主机产品交付。只需一台 Linux 执行节点，产品本身不依赖 Redis、数据库或 Kubernetes。HiOps 平台仍使用 PostgreSQL 16。

**仅供隔离开发环境演练。** 上游是 2018 年的版本，无认证。本例只监听 `127.0.0.1`，启动五分钟后自动退出并清理临时 JAR。请在此期间调测和验收。

## 准备交付目录

在构建机安装 JDK 8 和 Maven 3.9.9，确认 `mvn -version` 显示 Java 8。从 HiOps 仓库根目录执行下列命令。输出目录下的 `choerodon-register/0.9.0` 是要引入的版本。目录名取自 Git 标签，JAR 清单里继承的父项目版本为 `0.8.0.RELEASE`。

```sh
set -eu
work="$(mktemp -d)"
git clone --depth 1 --branch 0.9.0 https://github.com/open-hand/choerodon-register.git "$work/source"
test "$(git -C "$work/source" rev-parse HEAD)" = 4c902eaec992af4efe95b1c0b0d125b4dd4128bd
(cd "$work/source" && mvn -B -Dmaven.test.skip=true package)
mkdir "$work/kit"
cp -R docs/examples/choerodon-register "$work/kit/"
cp "$work/source/target/app.jar" "$work/kit/choerodon-register/0.9.0/register/"
printf '交付源根目录 %s\n' "$work/kit"
```

## 部署与验收

1. 将生成的 `choerodon-register/` 放入平台的[交付源根目录](../交付清单格式.md#放在哪)。先核对没有同名版本。用 `scripts/local` 启动的独立开发环境默认从状态目录下的 `delivery-source/` 读取。
2. 选择开发环境，接入一台有 Java 8、curl、GNU timeout 的 Linux 主机。确认节点程序可写环境设置里的制品暂存根目录，执行账号可写 `/tmp`。本机 HTTP 调测需符合开发环境的出站规则。
3. 在“交付管理 › 产品版本”引入 `choerodon-register/0.9.0`，点“部署此版本”。在现场规划中把 `register` 绑定到该主机，实例数填 1，选一个未占用的非特权端口。将服务参数 `JAVA_HOME` 填为该节点上的 Java 8 目录。
4. 生成计划并预检。确认只部署一个主机服务，再执行、调测、验收。节点访问 `/service-instances/hiops`。没有对应客户端时应返回 HTTP 200 和 `[]`。在交付工程查看验收报告和交付台账。历史验收记录会在进程结束后保留。

## 接入自己的产品

| 文件 | 需要按产品调整的内容 |
|---|---|
| [参数定义](choerodon-register/0.9.0/parameters.json) | 普通参数的名称、类型与所属服务。同机 Redis 可声明 `REDIS_HOST` 和 `REDIS_PORT`，绑定节点后从现场规划采用 |
| [安装脚本](choerodon-register/0.9.0/register/install.sh) | 从 `HIOPS_ARTIFACT_DIR` 取制品，使用 `HIOPS_PORT` 启动并等待就绪。长期运行的产品使用自己的进程管理方式 |
| [调测定义](choerodon-register/0.9.0/register/checks.json) | 节点要访问的路径、成功状态码和预期响应 |

同一服务同时提供 JAR 和容器部署时，参见[从标准目录直接引入](../交付清单格式.md#从标准目录直接引入)。内置缓存的安装、接入与复用见[基础软件](../用户手册.md#基础软件)。
