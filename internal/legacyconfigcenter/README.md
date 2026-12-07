# ops-config 配置中心

重放基线是 `1.9.13.297` 的 `ops-config-1.0.0.jar`。服务上下文为 `/liveops/config`，Jackson 配置取自 `1.9.13.301` 装机包。业务成功响应使用字符串 `code: "200"`，业务失败使用 HTTP 200、`code: "201"` 和 `msg`。MVC 绑定失败使用 `message`。

| 方法和路径 | 对应行为 |
| --- | --- |
| `POST /api/config/addLabelConfig` | 按标签名查重，更新时校验所属应用，验证参数内容和参数键，按添加参数、修改参数、保存标签的顺序提交。 |
| `POST /api/config/deleteConfigs` | 检查标签归属，删除标签及其参数，或单独删除参数。两组 ID 按旧服务的顺序处理。 |
| `POST /api/config/queryConfigs` | 返回标签列表或附带参数，支持 `confId/confIds`、标签名、属性、应用 ID、参数名/键和旧分页对象。 |
| `POST /api/config/deleteGroup` | 按 `groupId` 删除分组。 |
| `POST /api/config/addNewGroup` | 创建或修改 `api`、`config` 类型的分组，校验名称及属性键，新增按应用、类型和名称查重。 |
| `POST /api/config/queryGroup` | 按应用和类型查分组，对名称做包含匹配，返回 `group`。 |
| `POST /api/config/replaceConfigsByHost` | 预览替换机器名/IP，在 `hostType_` 参数中构建机器数组。原 DAO 用 `lId` 查询，普通参数保存字段是 `confId`。 |
| `POST /api/config/updateConfByApp` | 按 `configs[].pid` 更新参数值和修改时间。 |
| `POST /api/monitorData/manMonitorView` | 使用顶层 `optType` 分派，接受 `add`、`query`、`update`、`delete`，动作大小写不敏感。旧删除 DAO 匹配 `id` 字段，新视图写入 `mvId`，导入视图可保留 `id`。 |
| `POST /api/metasource/query` | 按父级和可选类型、名称、值读取，`queryAllFlage` 控制递归字典或子级列表。 |
| `POST /api/metasource/query2` | 使用原复合筛选逻辑，构建父级和直接子级。 |
| `POST /api/metasource/save` | 校验父节点、名称、类型及数据，保留创建时父级和祖父级编码，同父级内查重，返回 `sourceId`。 |
| `POST /api/metasource/update` | 按 `sourceId` 局部更新可变字段。 |
| `POST /api/metasource/delete` | 按 `sourceId` 递归删除子节点。 |
| `POST /api/metasource/enterpriseList` | 调用配置好的 IAM 提供方，整理 `attributes.id/name` 和 `meta`。 |
| `GET /api/metasource/projectList` | 读取 `enterprise`、`condition`、`page`、`size`、`simplify`。默认第一页、每页 10 条、简化显示。发送给提供方的是从零开始的页号及 URL 编码的条件。 |
| `POST /api/metasource/syscIAMBaseData` | 读取配置好的 IAM 树，生成或刷新元数据并重新挂接手工节点。 |
| `POST /api/metasource/pushCmdb` | 组装 enterprise、region、security 数据后提交给 CMDB 提供方的持久队列。 |

迁移入口为 `Schema`。HTTP 入口为 `Register(mux,db,wrap[,Options])`，默认注册上述 18 个路由。平台包装在调用前注入可信的 `userid` 和 `appid` 或 `X-USER-APPID`。应用名由 URL 解码后的 `X-USER-APPNAME` 提供，默认 `--`。原应用筛选可使用 `ops-appid`，通用头校验仍要求 `appid` 或 `X-USER-APPID`。`IsRead` 供平台分配访问权限，会恢复监控 POST 的原始数据流。

新增 `confId`、`paramsId`、`groupId`、`mvId`、`sourceId` 使用无连字符的小写 UUIDv4。存储使用原索引名区分 PostgreSQL JSONB 文档。读输出按发布实体保留已知字段，导入文档的旧字段继续用于筛选和删除。DAO 窗口为 9999 条，时间相同时 Go 用记录插入次序排序。配置分页沿用只在页号、页长为正时启用的规则，页号越界时标签数据取末页，`pageInfo` 保留输入页号。

`Options.DefaultAppID` 对应监控视图旧固定应用，省略时使用受信任的请求应用。`Options.DefaultEnterprise` 为 IAM 同步缺少 enterprise 头时的默认值。`Options.WorkKey` 为解封后的旧 AES 工作密钥，支持原 `AESGCM` 值。加密和解密格式可与发布 JAR 互读。`LIVEOPS_CONFIG_WORK_KEY` 按原值字节数接受 16、24 或 32 字节，省略或置空时仍可启动和写入普通参数。非空且长度无效时，CLI 在监听前拒绝。通过 `addLabelConfig` 写入明文 `pwd` 时，加密失败返回业务码 `201`，整批标签及参数均保留原值。`Options.Audit` 接收原 Controller 上的审计动作与业务码。`Options.External` 注入 IAM/CMDB 提供方。缺少提供方的操作返回业务失败。

## 离线对照

```sh
internal/legacyconfigcenter/testdata/run-java-parity
```

脚本验证发布 JAR 哈希，使用原 Spring 控制器、服务、五个 DAO、Elasticsearch HTTP 客户端和加密库。Elasticsearch、IAM 与 CMDB 的远端为本机回环 HTTP 替身。Go 侧用独立 PostgreSQL 16 容器，核对 HTTP 状态、业务对象、加密存储和级联状态。ID 与时间按对应关系替换。可向脚本传入 `baseline` 目录。常规 Go 测试可用 `LIVEOPS_TEST_DATABASE_URL` 指向可创建临时 schema 的 PostgreSQL。

## 已知边界

- Elasticsearch 实际集群的映射推断、同分跨分片排序、刷新间隔和故障行为待真实集群核验。测试覆盖原 DAO 的请求构造和替身中的副作用。
- Java 将 IAM 旧树迁移交给后台执行器。Go 在新数据成功读取后使用一个本地写事务应用，避免外部查询失败时破坏正在使用的树。Go 在提交前已经完成本地替换。
- 并发写操作在 Go 保存事务内串行。Go 保留批量业务校验失败前的合法操作，数据库故障触发回滚。缺失或空删除标识永远不会产生无条件删除。
- 回放使用常规 JSON 和发布 JAR 响应格式。FastJSON 非标准字符串转对象、特殊 null 嵌套、乱码参数等组合仍需样例。

在 Go 平台内，未指定外部元数据网关时，推送经 PostgreSQL 队列投递至本机 CMDB。配置外部网关后，IAM 令牌、企业/项目列表及主数据请求由固定地址的原生 HTTP 客户端处理。队列分别持久化目标、状态和投递结果，原生接收及送达标记在同一事务提交。
