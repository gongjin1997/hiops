# 项目交付与服务目录

生产入口是 Go HTTP 服务，状态在 PostgreSQL 16。项目管理与进度的共同前缀为 `/liveops/model/api/deploy/project`，服务目录前缀为 `/liveops/model/api/deploy/service/list`。项目和服务目录均绑定实例配置的授权项目。控制台从「交付工程」进入。

## 工程操作

| 方法及相对路径 | Go 行为 |
|---|---|
| GET 根路径 | 要求正整数 pageNum、pageSize，支持 id、name、nameFuzzy 正则、type、status。按创建时间倒序，返回 total、pageNum、pageSize、totalPage、list |
| POST / PUT 根路径 | 名称和类型必填，更新带 id。按名称查重，创建同时写等 ID 的工程和进度。数据库要求 version。正常创建返回雪花 ID。更新跳过未设置或空文本 |
| DELETE 根路径 | 取查询参数 id。移除服务历史、服务日志、工程进度、工程与此工程的调度登记 |
| POST /update/stage/status | 保留独立的 stage 和 stageStatus。成功为 `{"code":"200","data":[],"message":"Success"}` |
| GET /export、POST /import、POST /import/obs | 导出 name/version/type/description/optionTrack，把 currentHistory 写入 importHistory。JSON 导入可以带历史。同名按匹配数量追加数字。对象存储使用固定端点、默认或指定桶、带签名的文件读取 |
| GET /year/statistic | 按服务日志创建时间取指定年的左闭右开区间；同一项目和服务名去重后计数。返回 serviceName、deployTime |
| GET /progress | 从工程和进度关联读取。返回 finish、操作轨迹、阶段属性、全局参数、操作历史和相应创建字段 |
| POST /progress/preparation | 按 stage 浅合并准备参数。传 optionTrackProperties 时再合并操作轨迹 |
| POST /progress/preparation/globalparam/from、/to | 分别替换来源或目标参数，保留另一端的文档 |
| POST /progress/deploy、/check | 替换该阶段对象，其余阶段保留。进入 deploy 或 check 总体状态 |
| POST /progress/history | 追加历史；从受信上下文取用户，操作时间为毫秒。操作员输入阶段、类型、结果和描述 |
| POST /progress/cancel、/success、/fail | 改总体状态和结束时间，清理工程调度并追加两条历史。取消按 status 判断，成功及失败按 stage 判断。兼容成功值为 `sucess` |

创建、推进、历史写入和清理使用事务。并发操作同一工程时串行合并进度，避免丢历史。旧服务删除关联表时多个调用可能已分步提交；Go 在数据库写失败时整笔回滚。项目进度 API 记录阶段和执行结果，实际启动节点、服务批次调度、回调各有独立的发布接口，见接口迁移清单。

创建表单通过 `POST /liveops/model/api/project/manage/getversion` 读取制品版本候选。设置 `LIVEOPS_DELIVERY_SFS_ROOT` 时读取已挂载的绝对目录下的直属实体目录。使用 OBS 时读取 `LIVEOPS_DELIVERY_SOURCE_BUCKET` 指定源桶的根级前缀，省略时使用 `LIVEOPS_OBS_BUCKET`，端点和签名凭据复用 `LIVEOPS_OBS_*`。版本由四段 `0` 至 `99` 的十进制数以点连接，多位数以非零开头。配置缺失返回 `5000`，源不可读返回 `201`，源可读且暂无版本返回 `200` 和空数组。工程版本仍可手工输入。

## 服务目录

GET 根路径按服务层级、服务名、模型匹配排序。支持 ID、服务名、应用、模型匹配值和关键字。POST 与 PUT 按服务名、应用及匹配值判重，支持 CCE/ECS、GAIA/SCRIPT、拨测脚本、启动与拨测的等待参数。修改时没有传入的脚本 ID 和定时参数可置空。DELETE 取查询参数 id。

GET `/export/all` 生成 `serviceList.xlsx`。首张表名是 `serviceList`，共 18 列。POST `/import/file` 接收名为 file 的表单文件；POST `/import/obs` 按 bucketName、filePath 读取同一格式。原服务最多取 1,000 条现有目录记录参与导出和全量比对。导入按小写组合键复用已有行、追加新行、删除此次文件缺少的旧行。缺少服务名、层级、所属应用时整笔回滚。文件是全量目录快照。

POST `/script/query` 按固定模板网关查模型。POST `/script/import` 取 bucketName 和 path，检查返回 type 为 model 且有 id。名为 appid、userid 和 appKey 的服务凭据头取自实例配置。接入参数见 [Go 部署与验收](../../docs/原版业务开发与验收.md)。

## 服务规格

原「规格配置」页面使用 `/liveops/model/api/deploy/service/specification`。GET 根路径返回 `list` 和 `sum`，支持 `id`、`serviceName`、`templateMatch`、`parameterName` 精确筛选及 `keyword` 正则筛选。汇总按服务名、应用和资源栈分组，将每条 CPU 和内存值乘以实例数，再分别换算为核和 Gi，保留两位小数。原发布包对汇总后达到四位数的分组返回 `201`，Go 保留这个查询结果的边界。

POST 和 PUT 根据服务名、应用、资源栈匹配现有服务目录，并用附加的 `parameterName` 判重。CPU 接受核数或 `m`，内存接受整数 `Mi` 或 `Gi`，申请值不得超过限制，实例数为正整数。DELETE 按 `id` 删除。POST `/view` 对每条匹配规格依次展开 `spec@<参数名>CPU`、`CPULimit`、`Memory`、`MemoryLimit`、`Replicas` 五个参数，部署准备也从同一张规格表取值。

GET `/export/all` 导出 `serviceSpecification.xlsx`，首表为 `serviceSpecification`，含十列业务字段。两个导入入口分别接收 `file` 表单字段和 `bucketName`、`filePath` JSON，OBS 复用现有签名配置。导入按四字段业务键创建或更新，一条失败整体回滚。原读入器的 CSV 分支也可导入，页面文件选择器仍使用 XLSX。`testdata/run-preparation-parity.sh` 对照原控制器、Mapper 与 openGauss B，并验证 Go 的 PostgreSQL 持久化、授权包装、同键并发和工作簿互导。对象库使用回环签名协议替身。

## 实证与数据恢复

`testdata/run-java-parity` 重放发布控制器、服务、校验和 SQL，原侧使用 openGauss B，Go 侧使用 PostgreSQL 16。工程 48 组、服务目录 26 组。两端互相读取对方导出的工作簿，对照重复、缺值、失败回滚、状态标志、年边界、成功后再操作等场景。对象存储和模板网关使用回环协议替身，对象请求校验签名。历史 ID 和日期按格式与关联归一，字符串化属性按解析后的 JSON 比较；工作簿按业务单元格比较。缓存时序和文件二进制外观仍需按实际部署验证。

`scripts/export-delivery` 从源库的一致性只读事务导出工程、进度、服务目录、服务日志、服务历史，产出同名 JSONL 文件。工具保留 NULL、空字符串、换行和原 ID。运行 `liveops import-delivery --check 目录` 校验目标结构和内容，运行 `liveops import-delivery 目录` 提交。重跑跳过内容完全相同的主键。任何同键异值和未知列都会明确指出源表与行号，回滚同批数据。服务端先启动一次以应用目标迁移。
