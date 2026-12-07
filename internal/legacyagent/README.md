# 原节点与主机组接口

发布版 `agent-platform` 的 63 个 POST 路径同时注册在 `/liveops/foundation/api/` 和浏览器使用的 `/liveops/agent-platform/api/`。平台把当前环境、应用标识和登录操作者注入请求。节点、主节点、路由、主机组、业务模型、插件及操作日志都按受信应用过滤。主机组与节点、业务与插件的批次关联同事务提交。

本轮已验收全部 58 个新增原操作（连同起点 5 项共 63 项），包括三个角色的启动、停止、安装、升级、卸载、状态扫描，以及 Agent、Router 目录同步。[已验收操作](operations.tsv) · [节点维护与发现](provider-operations.tsv) · [角色安装维护](partial-operations.tsv)

原发行节点工作簿用首个 OOXML 工作表，接受 `xlsx` 和采用相同封装的 `xls` 文件名，旧 BIFF 工作簿需转成 `xlsx`。部署版字段与 Go 实例时区、列表排序及单个参数分支仍可使用双跑补验。

## 节点生命周期提供方

通用提供方用于仍保留此接入方式的操作。角色启动及停止使用受管监督器或明确登记的旧站点，部署方法见[节点角色启停](../../docs/节点角色启停.md)。

配置服务进程的 `LIVEOPS_AGENT_LIFECYCLE_URL`、`LIVEOPS_AGENT_LIFECYCLE_TOKEN`。端点使用 HTTPS，本机验收允许显式回环地址的 HTTP。每个调用以 POST JSON 提交 `requestId`、`scope`、`kind`、`action`，作用于已登记单节点时附 `id`。提供方使用 Bearer 令牌授权，并按固定的节点类型及操作处理。HTTP 200 JSON 返回 `status`，支持 `completed`、`pending`、`rejected`。完成后可以返回 `observations: [{id,state,version}]`。平台验证记录归属，在 PostgreSQL 同一事务更新观测结果和操作状态。响应包含 `requestId`，调用端可用该值到部署方查询。扫描和同步使用下节登记的角色观察接口。

未配置提供方时返回 code `201` 和明确缺失提示。超时或回执无效时日志记 `unknown`。提供方返回 `pending` 时保留处理中记录，后续由部署方按请求引用核对。受管节点可直接安装、启停、升级与卸载，客户既有旧站点按登记的能力处理。原插件脚本文本按业务元数据保存。

```bash
go test ./internal/legacyagent
LIVEOPS_TEST_DATABASE_URL='postgres://隔离测试库连接' go test -v ./internal/legacyagent
```

勾选目录行后，「状态扫描」仅核对所选角色，未选行保留原值。Agent 使用同一台登记主机的心跳与进程回执，Master 和 Router 使用角色自己的启动、父子回执与凭据。整目录同步可同时处理受管角色和已登记的旧站点。新受管 Agent 可以直接用于软件部署。需要同步到原 Agent 目录时，在系统管理的主机软件页给它指定一个已核实的上级 Master。解除归属后，主机仍可在目录查询和详情页读取。[节点目录扫描与同步](../../docs/节点目录扫描与同步.md)

## 原心跳目录发现

`LIVEOPS_AGENT_HEARTBEAT_PROVIDERS` 登记以环境 ID 为键的 JSON 对象。每项声明 `appId`、HTTPS `url`、`agentKey` 或 `routerKey`，以及 `token` 或 `loginKey` 和 `loginAuth`。`appId` 须与当前旧门户所用应用一致。受信的原操作员入口在两个网关前缀分别注册 `agent/refresh` 和 `router/refresh`。刷新只访问该登记的管理服务和操作键。原 Java 客户端设定 GET 后将空 JSON 写入 `HttpURLConnection`，OpenJDK 8 回环实测发出 `POST {}`。节点目录以响应 `data` 下的主机名映射一次性返回，原包没有分页。配置登录操作后，HTTP 401 会以原 `auth` / `eauth` 参数换取令牌，再读一次。

路由按链长添加父子项，已有路由可按上一跳恢复父路由。Agent 链尾匹配本应用唯一的主节点，并同时回写 `masterId`、`routerId`。原包按全表主机名检查新增，本应用仅更新本应用目录行。只有经过验证的全量响应可将缺席的正常记录标记为离线。应用外关系、重名和不完整链路会保留原目录项并报告待核对。拒绝、无效响应和连接错误会保留旧数据，查询审计不保存管理响应或认证字段。已通过隔离旧站点的 HTTP 登录与 HTTPS 全量目录验证。可在同一环境的连接增加独立的 `reportKey`。首次新增的 Agent 同时登记一条 CMDB 上报，原操作日志可读到目标是否确认了具体主机。 [字段、权限和恢复](../../docs/原异步执行与回放.md#新增节点的-cmdb-上报)

原版方法  `RefreshAgentService.refreshAgentList` 字节码偏移 8–120 和 `RefreshRouterService.synchronizeRouterData` 偏移 8–371 显示各自的操作键、主机名集合及增量写入顺序。主节点解析见 `RefreshAgentService.formatAgent`、`getSingleMasterId` 和 `needUpdateDb`，顺序及父 IP 查询见 `RefreshRouterService.insertNewRouters` 和 `needUpdateDb`。状态规则见 `PlatformService.checkStateNormal` 和 `checkStateAbnormal`。隔离 PostgreSQL 和回环受信 HTTPS 验收见 [heartbeat_refresh_test.go](heartbeat_refresh_test.go)。

## 已登记节点的服务控制

原 Agent、Master 和 Router 的启动及停止由已登记的本地角色监督器执行。平台按目录、主机、版本及父子关系固定作业，成功后写回原状态和操作日志。已登记旧站点可使用原 Runtime 同步合同，环境管理员可查询和复核不确定结果。[节点角色启停](../../docs/节点角色启停.md)

Go Agent 的动作由既有本地服务策略绑定到服务单元。隔离验收覆盖领取、租约、回执和固定动作参数，系统服务调用使用隔离替身。未绑定原目录节点的请求可使用现场提供方。旧安装、升级、卸载和拓扑发现仍按原运行环境的协议验收。

## 受管文件状态

开启资产上报的 Go Agent 也会读取已配置应用在当前安装版本中的文件状态。环境管理员调用 `GET /liveops/api/v1/projects/{project}/nodes/{node}/managed-files`，可读取节点在当前环境及部署目标下的近五分钟状态和文件字节数。上报字段只有应用、部署目标、状态和字节数。原文件命令接口接受自定义远程命令，仍在待移植范围。

### 旧节点与文件协议

[逐项协议证据](infrastructure-boundaries.tsv)记录了四个原入口、本地验收范围与现场依赖。三条原 Salt 接口仍需现场核对。原登录使用 Salt 外部认证，Go 节点领取使用本环境独立节点令牌。原调度入口还接受未约束的作业内容。原主节点文件下载依赖已登记旧主节点及文件映射。原 `/liveops/opsFile/api/fileManager/execCommand` 接收远程命令，本机受管文件状态通过本页说明的原生入口提供。

`POST /liveops/cmdb/api/host/installAgent` 已验证当前应用中已登记节点的在线确认和近期资产回写。新主机先由环境管理员登记，再经获授权的安装流程启动。原版在新主机远程部署的行为仍待现场对接。
