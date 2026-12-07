# ops-runtime 接口记录与监控

基线为 `1.9.13.297` 的 `ops-runtime-1.0.0.jar`，HTTP 前缀为 `/liveops/runtime/limitconfig`。GET 提供 `/list`、`/download`。POST 提供 `/listData`、`/delData`、`/queryOne`、`/queryData`、`/queryMonitor`。 `Register` 接受平台权限包装，返回存储适配器。 `Schema` 是 PostgreSQL 16 迁移。

路由预览持久化时调用 `SaveRequestData`，路由实际处理完成后调用 `Observe`。后者保存生产端提供的真实 API ID、状态、响应摘要和本地日期。按 Java 规则，重用请求记录 ID 会覆盖对应采样。删除预览只删请求记录。导入用 `SaveRequestMonitor` 保留历史空值。规则与默认路由文档可用 `SaveLimitConfig`、`SaveRouter` 导入。Java 的导出审计在成功返回后执行，Go 可以用 `AuditExport` 连接平台审计，默认写服务日志。网关执行、鉴权和规则发布由其他控制器负责。

测试入口 `internal/legacyruntime/testdata/run-java-parity` 使用本机原 JAR、JDK 和独立 PostgreSQL 16，启动原 Spring MVC 控制器、异常处理与服务。Java 的 Elasticsearch DAO 使用测试替身执行原服务生成的查询条件，替身复现按查询指定字段排序、条件匹配和结果窗口。真正的 Elasticsearch 索引映射、读取刷新时机和同排序值顺序需要另行核验。

## 规则和路由目录管理

`ManageSchema` 在原运行时表上增加路由名称和管理查询索引。现有 `Schema` 单独保留。`Register` 同时挂载原读取接口和以下管理入口。

| 方法 | 完整路径 | 持久化行为 |
| --- | --- | --- |
| POST | `/liveops/runtime/limitconfig` | 校验应用 ID、URL 和创建人，按全局 AppKey 查重，写入规则和审计字段。未提供 AppKey 时生成标准 UUID，未提供规则 ID 时生成无连字符 UUID。 |
| PUT | `/liveops/runtime/limitconfig` | 按规则 ID 合并字段，补充授权创建时间，刷新修改时间和用户。 |
| DELETE | `/liveops/runtime/limitconfig` | 以查询或表单的 `appid` 与 `appKey` 精确匹配后删除。 |
| POST | `/liveops/runtime/limitconfig/upload` | 读取 `file` multipart 字段，接受小写 `.json` 扩展名。按输入顺序写入。缺少必填字段时记录业务错误并继续，写入失败时保留已提交行并停止。 |
| PUT | `/liveops/runtime/limitconfig/batchauth` | 校验应用 ID 与规则 ID/AppKey。发布的 Elasticsearch 数组 term 经实际解析器变成闭括号 token，普通标识不命中，原响应仍为成功。 |
| POST | `/liveops/runtime/routerManage/save` | 校验名称、协议和地址，按名称和默认状态查重。 |
| POST | `/liveops/runtime/routerManage/list` | 按 ID 或名称通配查询目录，空条件读全量。该 POST 为只读。 |
| POST | `/liveops/runtime/routerManage/delData` | 删除前检查规则中的路由引用，存在引用时返回业务 400。 |
| POST | `/liveops/runtime/routerManage/update` | 修改目录项。设置默认时，原服务先清除之前的默认，再校验名称并保存，因此重名失败后原默认也已清除。 |

默认限额为每分钟 1000、每小时 6000、每天 10000。已启用限流时补齐缺失项，已有非空限额表中的缺失或非正值也补齐。`Options.AuditManage` 接收原 Controller 的操作名和业务状态。动态代理与执行纳入各自的原入口。

同一个离线脚本使用发布的两组管理 Controller 和服务。Java 的 Elasticsearch 持久化使用替身，批授权中的数组 term 额外通过发布包的原序列化和解析器验证。Go 侧以 PostgreSQL 核对写入合并、部分导入、错误后的默认路由、删前引用与最终状态。Go 对空删除条件返回业务 400，以免丢失查询约束。批授权场景针对正常业务标识。真实 Elasticsearch 映射、刷新时机、未指定排序的顺序与上传中未覆盖的 FastJSON 扩展语法仍需现场样例。

## 生产路由请求回执

原 `ApiLogServiceImpl.saveAsync` 在实际转发前保存 `requestinfo`，也保存限流拒绝。Go 迁移 73 按环境建立 `legacy_runtime_request_info`。已登记规则的普通转发与 `routerCheckOut` 都持久化本次请求回执，单独的 `checkOut` 仍只写预览。完成状态和原监控样本同一事务提交。可用 `X-LiveOps-Call-ID` 读取 `GET /liveops/runtime/limitconfig/request-info/{call}`，需要该环境的有效成员权限。回执保留应用、规则、方法、时间、真实 HTTP 结果及限流观测。保留的字段不含 AppKey、请求头、查询串和请求体。

发送前无法登记回执时返回 503。外发后遇到序列化冲突或死锁，服务以相同回执重试数据库收尾。收尾失败时返回 500，回执状态为 `unconfirmed`，可按回执查询并与上游核对。平台重启后不会自动重发。这条记录也可能表示发起前进程中断，此时回执没有 HTTP 状态。独立发起的新 HTTP 请求是一次新操作。
