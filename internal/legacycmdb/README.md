# 资产建模

入口为 `/liveops/cmdb/api`。项目成员可读取模型，操作员及管理员可变更。模型分组、模型、字段、关联类型和模型关联分别保存为带稳定 ID 的文档。分组与模型的 `appid`、关联类型与模型关联的 `appId` 保留原字段名。以下每一行均提供 GET `/list` 与根路径 POST、PUT、DELETE。

| 相对路径 | 输入、查重和副作用 |
|---|---|
| `/modelgroup` | 接收 `uniqueId/groupName/appid`。应用内按标识或名称查重，保护内置分组。旧列表把 groupName 用在模型名称字段上 |
| `/model` | 接收 `uniqueId/modelName/appid/modelGroup/scope/type/icon`。返回共享模型和指定应用可见模型。更新同步拓扑节点的图标与类型，删除涉及业务拓扑的模型时调整相邻节点并重建主线关系 |
| `/modelcolumns` | 接收 `uniqueId/propertyId/propertyName/fieldType/source/order`。验证来源与字段标识，使用受信应用，按模型、应用和属性 ID 判重。POST `/modelcolumns/update/order` 接收有序字段对象数组 |
| `/association` | 接收 `asstId/asstName/srcDes/destDes/direction`，限制名称及方向并区分系统类型，返回页信息与总数 |
| `/modelassociation` | 接收 `srcModel/destModel/asstType/mapping`，按授权应用验证组合键和基数。普通新增禁止生成主线关系。模型缺坐标时写入生成值 |

Go 各类文档保存在 PostgreSQL 的 `legacy_cmdb_documents`；写操作锁定同一事务并同时提交关联副作用。JSON 响应保留 `status/ret/msg/data/total/pageInfo`。模型、关联及字段的原有校验与查询由 [service.go](service.go) 实现。拓扑邻接和主线重建在 [topology.go](topology.go)。

`testdata/run-java-parity` 在本机启动两个独立 HTTP 服务。原发布控制器和服务配内存搜索适配器，Go 配 PostgreSQL 16。已对照 21 个入口的 30 组场景，包括建模全流程、重复创建、引用查找、字段排序、更新后读回和删除，并检查库内各类行数、排序值与最终清理。真实搜索集群的刷新、分片、相同排序值，以及已有复杂拓扑数据上的重建，需要另行回放。

## 模型实例、主数据与角色

GET `/modelinstance/list` 按 model_id 查询，可按 inst_id、belong、keyword 和页号页长过滤。GET `/modelinstance/detail` 按主线的另一端模型查询以当前实例为父的记录。JSON 实体返回 `id` 和 `inst_id` 两个不同的标识。POST/PUT/DELETE `/modelinstance` 保留调用人、模型动态字段的类型转换、修改后的持久化以及删除父实例时的级联。GET 返回本页行数 total 与所有匹配行数 pageInfo.totalSize。

POST `/modelinstance/receiveMainData` 接收 enterprise、region、security，按所属父级和 account_id 检查已有实例。可从配置中心推送同一份元数据；再次投递相同层级保留已有实例。角色根路径为 `/authority/role`，包含查询、创建、更新、删除；PUT `/authority/role/updatePerm` 独立维护 modelConfig 和 systemConfig，修改前核对分组、模型及操作名。

安装基线默认打开实例写权限检查。Go 默认同样开启，写入需同时满足项目角色、已启用的 officialUser 授权、准确的账号及目标模型。项目管理员负责角色变更。新系统对授权目标做精确匹配，这是与旧实现的一处主动收紧。兼容部署若明确关闭实例权限开关，可配置 `LIVEOPS_CMDB_INSTANCE_PERMISSIONS=false`；平台仍校验项目角色。资产业务审计使用授权后的本地账号及环境、应用范围。

新增 36 个 HTTP 场景，原侧加载实例与角色控制器、动态字段转换、权限切面和角色服务；另有 Go 专项用例验证跨模型授权被拒绝。覆盖授权前后的操作、独立权限更新、整数转换失败、分页、主数据重复投递及企业下属区域和安全域删除。

## 主机列表与资源层级

POST `/host/list` 从 `legacy_cmdb_documents` 的 `cmdb_host_t` 读取主机，使用访问层绑定的应用。`pageNumber` 与 `pageSize` 接收 JSON 整数，非正数按原实现取 1 和 10。`total` 是当前页行数，`pageInfo.totalSize` 是匹配记录总数。筛选包含逗号分隔的精确主机名和 IP、普通主机文本的分析词、指定模式的子串、动态字段条件及企业和区域下的安全域。普通和条件模式按更新时间降序或请求指定排序，应用本身和系统的感知字段映射在读取后转换显示值。

`type=1` 按实际 `cmdb_system_user_t` 和 `cmdb_system_user_host_t` 中的系统账号、主机关系读取，保留原分支不分页和 `pageInfo.totalSize=0` 的行为。`type=3` 返回持久化主机，原版实时 `state_metrics` 和 `disk_metrics` 依赖独立指标接口，当前运行环境使用已存数据。`type=4` 仍受真实项目范围限制。原包默认 `groupType=1` 将查询嵌入自身，Go 使用该分支求出的服务组标识筛选 `service_group`。

GET `/sourcemanager` 从模型实例的 `belong` 和 `inst_id` 构建企业、区域、安全域三层 `child`，读取当前应用和 `cmdb_system` 的记录。主数据的现有写入口可填充该层级，主机列表读取已经迁入的主机和系统账号关系。

`testdata/run-java-parity` 对主机列表和资源层级使用 `.297` 发布 JAR 的控制器、服务、条件构造与 Lucene 分析器。原侧存储使用内存 Elasticsearch 适配器，指标调用使用空结果夹具。Go 侧使用隔离的 PostgreSQL 16，并验证项目范围、服务组筛选和主数据写入后的层级查询。

## 补充资产流程验收

[逐项操作证据](operations.tsv)记录了 63 个新增原路由。[部分接入证据](partial-operations.tsv)记录了主机上报、基础初始化、迁移推送、跨环境主机复制和区域同步。隔离 PostgreSQL 16 验收覆盖本地 HTTP 请求、主机与批量更新、主机关系级联、账号关联、业务树、拓扑坐标、动态菜单、分组、分页、日志和范围校验。原动态菜单的独立搜索索引对应独立的 PostgreSQL 文档类型。普通资产实例不出现在动态菜单结果中。管理员维护系统账号及主机关联、业务模型、拓扑布局、模型列表列配置和 CMDB 日志删除。操作者查询和写入使用服务注入的应用范围。CMDB 日志使用原 `/liveops/cmdb/api/log`。查询依照原分页和业务字段，按操作、状态、消息和 ID 精确匹配，按应用和账号字段支持原通配搜索。历史 Go 路径、数字状态和迁入 Elasticsearch 字段可继续检索，原页面成功、失败及创建、修改、删除筛选均可显示。同一服务器的环境分库和本地授权继续决定实际读写范围，筛选参数只能进一步缩小结果。删除要求环境管理员，并按应用与 ID 原子删除。

原控制器和权限控制器中有 62 个日志映射，分别对应 POST、PUT、DELETE 的业务回执。动态菜单三项变更及主机表头应用沿用 Go 的本地审计。进程查询、主机列表、动态分组预览和统计图表查询也属于这一范围。原 GET 切面不落库。新记录只保存固定业务元数据、可信账号和应用以及安全结果文本，去除可能带输入值或上游报文的动态消息；读回的载荷与地址字段按原页面合同显示为 `****`。

系统模型的拓扑布局按应用覆盖，多个应用分别保存坐标。主机新增与批量上报的数据库写入已验证，原版随后调用的外部 OS 扫描仍待接入。批量上报记录为本地部分实现，完整接入台账保留待办。动态预览复用了原主机过滤规则，业务分组和宿主归属在 PostgreSQL 验证。新接入的请求和副作用通过 Go 客户端及真实 PostgreSQL 验收，原 Java 端同数据双跑尚未覆盖此批次。

```bash
LIVEOPS_TEST_DATABASE_URL=postgres://隔离测试库连接 go test -count=1 ./internal/legacycmdb
```

### 文件格式兼容

原发布 JAR 的 `ExcelUtils.class` 使用 Apache POI `HSSFWorkbook`。Go 主机导入识别 BIFF8 和 OOXML。正常导出使用 BIFF8 `.xls`，空主机列表输出 OOXML 空表。原包 POI 生成含中文列名、中文值和重复行的 BIFF 工作簿，Go 通过 HTTP 导入并存到 PostgreSQL，再导出给 POI 检查字段值与去重结果。正常导出使用 BIFF 写入器的默认工作表名。节点平台上传使用 `XSSFWorkbook`，接受 OOXML 内容。

`internal/legacycmdb/testdata/run-workbook-parity` 使用发布版 POI 执行独立验收。运行 LiveOps 使用 Go，离线构建的 vendor 包包含已固定版本的 xlsgo 和 MIT 许可证。

### 初始化与跨环境复制

管理员可以初始化原枚举中的模型、分组、列、关联、业务拓扑和扫描作业目录，同时刷新已登记主节点并从当前环境中的原 SQL 表迁移账号及其主机关联。同步标记重置保留原标记记录及已有资产。跨环境主机复制验证源环境的主机名和内网 IP，并要求当前操作者具有目标环境管理员权限。目标环境使用独立数据作用域，源资产保留。主机上报、复制和迁移推送会使用当前目标环境已有的近期 Go 节点快照。区域同步可根据当前环境已有的企业、区域和安全域标识更新主机分组。Gaia 感知信息补齐和旧账号数据现场迁入仍待联调。

### 安装与采集边界

`POST /liveops/cmdb/api/host/installAgent` 对已纳管主机返回在线状态，保留已有监督器的安装队列。首次接入使用本地环境管理员签发的短期单机凭证。目标 Linux 机实际启动经批准的 Go Agent 后，平台才启用节点身份并原子更新对应 CMDB 资产。原页面按该环境的已确认节点显示状态。开发规格见[已有主机首次接入](../../docs/已有主机首次接入.md)。

### 尚待完整接入的原声明

| HTTP | 原路径 | 原控制器方法 |
|---|---|---|
| POST | `/liveops/cmdb/api/host/installAgent` | `HostController.agentInstall` |
| POST | `/liveops/cmdb/api/host/report` | `HostController.hostReport` |
| GET | `/liveops/cmdb/api/init` | `InitController.sync` |
| POST | `/liveops/cmdb/api/migrationhost/push` | `MigrationHostController.pushHost` |
| POST | `/liveops/cmdb/api/migrationhost/regionSync` | `MigrationHostController.regionSync` |
| POST | `/liveops/cmdb/api/transferhost` | `TransferHostController.transfer` |

在已登记的 Go Agent 上设置 `LIVEOPS_AGENT_REPORT_INVENTORY=1`，可每分钟上报本机 OS、架构、CPU、内存、进程名称和本地账号标识。复扫使用当前环境已启用且五分钟内上报的匹配节点。进程按本机观察到的进程名称匹配，账号同步本机账号名、UID、GID 和主目录。

## Gaia 主机感知

`POST /liveops/cmdb/api/migrationhost/regionSync` 支持原 Gaia 主机感知查询。服务端使用 `LIVEOPS_CMDB_GAIA_HOSTS_URL`、`LIVEOPS_CMDB_GAIA_APP_KEY`、`LIVEOPS_CMDB_GAIA_HW_ID` 和 `LIVEOPS_CMDB_GAIA_HW_APP_KEY` 配置原接口与认证。请求只包含本应用已登记主机，响应按感知模型字段和本环境地域层级写入。配置缺省时使用已保存的本地业务数据。

隔离 PostgreSQL 和原协议 HTTP 服务验收覆盖 CPU、内存、动态字段、重复主机和范围检查。真实 Gaia 的租户凭据和现场验收由环境运营方提供。

### 迁移、节点回执与资产初始化

| 原入口 | 验证范围 |
|---|---|
| `GET /init` | 原 `InitController.sync` 初始化数据、配置和同步标记。持久化内置模型、字段、关联、空闲分组、表头及 8 类扫描作业元数据，刷新主节点目录并迁移旧账号和主机关联。启动扫描属于其他入口。 |
| `POST /transferhost` | 原 `TransferHostServiceImpl.add` 复制资产身份到目标应用并触发后续感知。目标当前管理员及账号启用状态经过复核。Go Agent 的来报通过应用、登记主机名及地址共同匹配。相同节点的转移与资产来报由 PostgreSQL 行锁协调，转移后迟到的回执可以补写。配置了 Gaia 时，按新建目标资产的身份单独查询并写入目标环境。旧 Salt 与 Base Agent 的专属字段仍待现场核对。 |
| `POST /host/report` 和 `POST /migrationhost/push` | 已验证应用归属、注册查重和持久更新，以及原 Gaia HTTP 协议。如已收到符合登记身份的 Go Agent 快照则写入实际状态。旧 Salt 和现场 Gaia 待验收。 |
| `POST /migrationhost/regionSync` | 在已登记应用资产范围内查 Gaia。回执有主机名或地址时必须匹配，写入前再次比对本地记录标识和地址。可按本地可信主数据解析区域分组。现场 Gaia 待验收。 |
| `POST /host/installAgent` | 对已登记且在线的 Go Agent 返回纳管状态。对发布过可信候选的离线监督器受理持久安装作业，返回 `requestId` 及 `queued`，实际安装由监督器领取并回报。对已有 CMDB 资产可直接签发一次性凭证并核对本机启动回执。原有旧主控密码方式的无人值守远端下发仍单列为历史兼容边界。 |
