# IaC 应用部署包与临时主机

## 提交和读取

使用本地账号登录，选定环境后调用 `POST /liveops/opsAppDeploy/api/iac/job/execJob`。执行账号应具备该环境的管理员成员资格、对应应用的部署授权和接口权限。请求中的主机名、IP 必须匹配同一台已登记且启用的节点。业务成功响应为 `{"code":"200","jobId":"…"}`。受理后使用原作业号查询进度。相同正文再次作为新请求提交会创建另一笔作业，两个作业可以使用同一台主机。

| 字段 | 约定 |
|---|---|
| `type`、`name` | `applicationDeploy` 和本次作业名 |
| `bootstrap.type` | `http-upload` 从登记的共享文件目录读包，`http-direct` 从登记的 URL 读包 |
| `bootstrap.fromUrl` | 上传模式填写登记的 `reference`。直取填写与 `directURL` 完全相同的 HTTP 或 HTTPS 地址 |
| `bootstrap.toPath` | 必须等于包登记的目标路径 |
| `packages` | `name`、`type`、`executedBy` 和 `command` 逐项匹配该环境的登记。`hosts` 是主机名到 IP 的映射，最多 100 台。`environmentId` 可省略，传入时须等于当前环境 |
| `policies.hosts` | 可选。需要在作业结束后清理的主机子集，名称和地址均须来自 `packages.hosts`。省略或传空对象，会保留此作业登记的资产 |

示例中的目标地址、包、执行人和命令都要先在该环境登记。下例要求在开发环境的 `app-node-01` 上执行已审核命令，并在结束后释放该主机的本次租用。

```json
{
  "type": "applicationDeploy",
  "name": "应用包验收",
  "bootstrap": {
    "type": "http-direct",
    "fromUrl": "https://artifacts.example.test/releases/app.tar",
    "toPath": "/opt/liveops/app.tar"
  },
  "packages": {
    "name": "app.tar",
    "type": "tar",
    "executedBy": "release",
    "command": "printf 'release ready\\n'",
    "hosts": {
      "app-node-01": "192.0.2.31"
    }
  },
  "policies": {
    "hosts": {
      "app-node-01": "192.0.2.31"
    }
  }
}
```

`GET /liveops/opsAppDeploy/api/iac/job/logs/{jobId}` 返回 `data.status` 和各节点的日志。新作业的 `data.stages[节点名]` 分别记录 `phase`、`status`、已确认的 `fileJid` 与 `scriptJid`，`hostRegistrationState` 表示主机租用处于 active 或 released。`POST /liveops/opsAppDeploy/api/deploy/queryLogs` 使用 `{"jobId":"…"}`，可读回生成的应用作业、文件分发步骤、脚本执行步骤和逐节点回执。作业日志页面使用原书签 `/liveops/appdeploy/?viewEnvironment=<环境ID>#/application/stack/<jobId>/logs`。生成模型绑定当前应用、原执行人、私有共享状态及本次作业，记录包名、目标路径、内容摘要和主机参数声明。文件内容和脚本来自受理时登记，带查询参数的来源地址不会写入公开作业日志。

## 连接和部署包登记

管理员在服务的受保护启动配置中为单体登记 `LIVEOPS_APPDEPLOY_CLOUD_RUNTIME_URL`、`LIVEOPS_APPDEPLOY_CLOUD_SALT_API_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_SALT_LOGIN_KEY` 和 `LIVEOPS_APPDEPLOY_CLOUD_SALT_MASTER_APP_ID`。这里的登录和操作键属于节点执行网关。门户用户、部署授权和原执行账号由系统管理维护。文件主控可读取的目录配置为 `LIVEOPS_APPDEPLOY_CLOUD_SALT_FILE_ROOT`，脚本目录配置为 `LIVEOPS_APPDEPLOY_CLOUD_SALT_SCRIPT_ROOT`。两者均使用部署实例可访问的绝对路径。站点负责配置执行网关与这些目录之间的映射，以及 HTTPS 证书信任。

`LIVEOPS_APPDEPLOY_CLOUD_SALT_COMMANDS` 是登记数组。兼容字段 `project` 填本地环境 ID。下例展示一个元素。第一处摘要对应 UTF-8 命令原文的全部字节，第二处替换为实际包字节的 SHA-256。两处都使用小写十六进制。附加环境只有在同一条记录明确匹配其环境和应用且包含部署包时才获得此包执行连接。登记变更随服务重新加载生效。

```json
[
  {
    "project": "dev",
    "appId": "dev",
    "execUser": "release",
    "content": "printf 'release ready\\n'",
    "sha256": "7605a923cd9683a50b67f89180d3c78d73ff705f8446ddda1f34f9942dcbb223",
    "package": {
      "directURL": "https://artifacts.example.test/releases/app.tar",
      "name": "app.tar",
      "type": "tar",
      "target": "/opt/liveops/app.tar",
      "sha256": "<实际部署包的64位小写SHA-256>"
    }
  }
]
```

原上传模式可在包登记中添加 `"reference":"approved-app"`、`"path":"incoming/app.tar"`。文件位于本环境文件主控目录下。相同登记可以同时支持上传引用和直取 URL。

## 作业事务与恢复

1. 受理前校验节点归属、清理范围、提供方目标、已登记脚本和包。直取只向完全匹配的来源发 GET，请求不携带用户会话，不跟随重定向。上限 1 GiB，总时限五分钟。HTTP 200、实际字节数和内容 SHA-256 均通过后才发布作业暂存文件。下载中断或摘要错误不会新建模型、作业或 CMDB 主机。受理前，文件及脚本各由私有目录和进程锁保护。服务恢复后会在原暂存目录核对数据库提交结果、文件身份及内容，回收未提交的本次文件。活动传输、相同内容的既有文件和随后替换的文件均受保护。
2. Go 在一个 PostgreSQL 事务中保存生成的模型、根作业、每台节点的分发步骤、CMDB 资产及租用关系。记录绑定环境、应用、作业、创建者、主机名、标准化 IP 与节点注册指纹。门户的资产库中可以看到成功登记的主机。任一主机发生身份冲突，整笔受理回滚。
3. 每台节点分别取得文件传输的 JID。文件回执须对应本次指定的节点及目标路径，才会派发该节点的登记脚本。每次派发重新检查原账号、应用、节点身份和配置，网关换令牌完成后再次核对。后台重启使用原 JID 查询，收到脚本退出码 0 才把该节点记为成功。明确失败单独记录，结果未知保留 `unconfirmed` 及已有编号。
4. 作业的默认期限为 300 秒。暂停保留已经发出的工作，续跑沿用原 JID。后台按持久化期限处理尚无终态的工作，即使站点已撤下连接或创建账号已失去权限也能释放本地租用。此超时记录的是本地等待结果；它不会对外宣称远端进程已被取消。
5. 最后一个引用释放时，只删除本功能实际创建且仍属同一身份的、由各作业请求清理的主机。任何一个共享作业要求保留，或资产已经存在、后来经人工修改、产生业务依赖，都会保留。旧版受理的作业只跟踪原有回执，不能据此删除既有资产。作业私有暂存文件也按原目录、文件名和摘要清理。管理员替换了文件时保留新内容供核对。

## 验收边界

发布类在回环环境实际走过请求受理、直取下载、模型保存、原消息提交和原清理回调；原 DAO 与消息端使用隔离替身。Go 进程使用隔离 PostgreSQL、两个登记节点、可控 HTTP 制品来源及执行网关协议工装。它们分别验证原请求形状、实际传输字节、固定脚本退出码、节点租用、失败与后台恢复。具体站点的 Salt 主控部署、现场账号、证书和网络需由该站点登记后联验。
