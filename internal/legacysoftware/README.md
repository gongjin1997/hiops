# ops-foundation 软件版本

该包实现发布 `1.9.13.297` 的 `SoftwareVersionController`。路径前缀为 `/liveops/foundation/api/software-version`。

| 方法和路径 | 原 Java 行为 |
| --- | --- |
| GET 前缀路径 | 按最后更新时间倒序查询，支持 mapper 的 ID、应用、项目 ID、微服务、分类标签、版本和文件等筛选。 |
| GET `/detail` | 查询相同版本集合和分页数据，通常用 `id` 定位版本。 |
| POST 前缀路径 | 校验请求，生成含连字符的 UUID。写入版本，并为已登记文件添加 `foundation` 类型的关联。 |
| PUT 前缀路径 | 校验编辑 ID 和字段，按非空值更新。原 mapper 在缺少关系主键时不更新文件关联，此行为在 Go 保留。 |
| DELETE 前缀路径 | 通过查询参数 `id` 删除版本和关联。最后一个文件引用触发仓库对象删除。 |

`Schema` 提供版本、文件元数据、版本关联三个表。 `Register(mux,db,wrap[,Options])` 注册路由并返回存储适配器。`IsRead` 可用于平台权限分派。`Store.SaveFile` 供制品库成功上传后登记文件，支持原文件元数据导入。授权包装注入 `userid` 和可信应用头，创建优先读取 `ops-appid`，其次是 `X-USER-APPID` 与 `appid`。

`Options.DeleteObject(context.Context, appID, fileURL) error` 承担已配置制品库的对象删除。配置仓库前，最后引用删除返回明确业务错误。Go 将数据库删除放在一个事务中，仓库返回失败会保留版本与关联。Go 也将删除对象的查询定位绑定到删除的同一版本 ID。

分页默认 `pageNum=1` 与 `pageSize=15`。超出范围的页号按 PageHelper 取末页数据，响应的 `pageInfo.pageNum` 仍为输入值。枚举外的 SQL 参数及 `projectName` 查询键由原 mapper 忽略。响应中的创建和最后修改时间使用 `GMT+8`，发布/修改的响应保留请求中的 `releaseTime` 值。

## 离线对照

```sh
internal/legacysoftware/testdata/run-java-parity
```

脚本验证发布 JAR 哈希。Java 运行发布的 Spring 控制器、服务、MyBatis XML、PageHelper 和 openGauss 驱动，连接隔离的 openGauss 5.0.3 B 容器。Go 连接独立 PostgreSQL 16。脚本对照响应，检查文件引用计数、删除目标与最终 SQL 数据。Java 的 S3Service 依赖为可记录对象操作的测试替身。

`1.9.13.301` 的初装 Gauss SQL 中版本表还是早期 `platform/module/version` 格式。回放以初装 SQL 为底，补充 `1.9.13.297` 发布 mapper 所需列。默认 openGauss JDBC 将非空 `releaseTime` 作为 VARCHAR 绑定，实测会被时间戳列拒绝。回放对原 JDBC 使用 `stringtype=unspecified`。Go 使用显式时间戳类型转换。真实制品库连接、初装后各环境升级脚本和 JDBC 厂商异常长文本仍是对照边界。

## 发布操作记录

`SoftversionReleaseOperaRcordController` 的 GET、POST、PUT、DELETE 均挂载在 `/liveops/foundation/api/softVersionOperaRecord`。`Register` 同时注册这组路由。`RecordSchema` 负责独立迁移。GET、HEAD 和 OPTIONS 由 `IsRead` 判为只读。

| 方法 | 原 Java 行为 |
| --- | --- |
| GET | 默认第 1 页，每页 15 条。六个标准字段接受逗号分隔值并逐分支合并，只有首分支进入 SQL 分页。查询后按发布窗口筛选，按 ID 去重，再按状态更新时间倒序。响应 `total` 是返回的条数。 |
| POST | 校验变更内容、四号、变更平台、实施人和发布时间。生成 UUID，用当前时间作为 `statusUpdateTime`。应用字段来自记录请求。 |
| PUT | 校验相同字段，更新非空属性和状态更新时间。原 mapper 的 `appName` 参数绑定错误使携带非空应用名的更新失败。数值 `releaseStatus=0` 在更新时被 OGNL 跳过，响应仍回显该值。 |
| DELETE | 按查询参数 `id` 删除发布记录。缺失 ID 走原 MVC 异常响应。未知 ID 仍返回成功。 |

版本 ID 是独立字符串字段，和 `ops_soft_version_manager_t` 没有外键或级联关系。记录表字段取自发布 mapper。安装包中的同名建表语句缺失，离线对照采用针对发布 mapper 构建的独立建表 fixture。对照运行原 Controller、Bean Validation、MyBatis、PageHelper 和 openGauss，使用安装包的 Jackson `GMT+8` 日期设置。

查询 `releaseStatus` 仍报告原 SQL 列名错误。查询 `microService` 仍报告原标量参数与列表绑定错误。两类错误对照按原因和阶段核验，移除 JDBC 连接标识、SQL 诊断展开等随环境变化的文本。并发顺序、无效的古历日期格式和升级现场数据库映射待单独核验。
