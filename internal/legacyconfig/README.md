# ops-model 配置与环境接口

Java 对照使用 `baseline/code/1.9.13.297/liveops-all/ops-model/ops-model-0.0.1-SNAPSHOT.jar`。JAR 的 Spring MVC 控制器、校验与异常处理、服务、FastJSON 转换器、MyBatis XML 和 PageHelper 在 openGauss 5.0.3 B 兼容库中运行。建表语句取自 `baseline/code/1.9.13.301/onekey_deploy/software/liveops/dataFile/gaussdb/1_liveops-hcs-gauss-ddl.sql`。Go 以 PostgreSQL 16 验证同一批请求。

| 方法和路径 | 映射自 Java | 已核对的行为 |
| --- | --- | --- |
| `GET /cfg` | `ConfigCfgController.getCfg` | 按创建时间倒序。应用头和查询 `appid` 不参与筛选。`version` 条件取 `config` 入参。记录包含 `all: null`。 |
| `POST /cfg` | `ConfigCfgController.createCfg` | 校验名称、编码、类型、配置、全局标志和描述长度。按类型与名称、编码查重。原样存配置字符串，计算应用 ID，默认版本为 `0.0.0.0`。先保存当前记录，再读取并保存快照。 |
| `PUT /cfg` | `ConfigCfgController.updateCfg` | 查询旧记录，检查类型和名称，保持原编码和创建信息，更新应用字段和配置。成功时保存同一事务内的新版快照。省略版本时快照约束触发回滚。 |
| `DELETE /cfg` | `ConfigCfgController.deleteCfgById` | 查验 ID 后删除当前记录。已保存的历史继续可读。 |
| `GET /cfg/history/list` | `ConfigCfgHistoryController.list` | 历史 VO 只有父类的审计字段可以绑定。`createdBy` 和 `lastUpdatedBy` 可筛选。按最后更新时间倒序。 |
| `GET /cfg/history/getLatestVersion` | `ConfigCfgHistoryController.getLatestVersionCfg` | 按 `cId` 选取每个版本最后一次更新时间对应的记录。并列的最大时间可以返回多条。 |
| `GET /env` | `ConfigEnvController.getEnv` | 校验页码、页长和应用头，再按最后更新时间分页。`reasonable` 将超过最后一页的页码收敛到最后一页。`pageNum` 始终为 `1`，`pageSize` 和 `total` 均为当前页条数，`totalPage` 始终为 `1`。 |
| `POST /env` | `ConfigEnvController.createEnv` | 全局查重名称和编码，读取应用头，写入版本 `1` 和推送标志 `0`，逗号连接配置 ID。 |
| `PUT /env` | `ConfigEnvController.updateEnv` | 先保存旧版快照，再用新数据更新。保留原应用 ID、编码和创建信息。递增版本，空版本从 `0` 开始，并重置推送标志。 |
| `DELETE /env` | `ConfigEnvController.deleteEnvById` | 在同一事务保存旧版快照并删除环境。 |

路径前缀为 `/liveops/model/api`。业务失败使用 HTTP 200 和字符串 `code`。原 `RestResult` 业务失败与错误保留 `data: []`，全局异常处理器的一般异常、DAO 异常和绑定错误返回 `code` 和 `message` 两个字段。

Go 用 `timestamptz(0)` 对应安装脚本在 openGauss B 中创建的整秒时间列。快照表保留原始 ID 和字段，允许在当前记录删除后查询，并可保留配置列表中的旧引用。写事务使用 PostgreSQL 事务级锁，避免多个实例并发查重和递增版本时互相覆盖。配置新增的当前行与历史行采用原 Java 的独立提交顺序。

## 复跑

```sh
internal/legacyconfig/testdata/run-java-parity
```

脚本采用本地预置的 `postgres:16`、`enmotech/opengauss:5.0.3` 和 JDK，在宿主回环端口运行临时容器与 Java 对照程序。可传入 `baseline` 目录的路径。脚本验证 JAR 的 SHA-256，执行 Go 测试、HTTP 响应对照和 Java 环境快照的 SQL 查询，随后回收临时资源。

直接运行 Go 测试时用 `LIVEOPS_TEST_DATABASE_URL` 指向可创建临时 schema 的 PostgreSQL。差分用例验证 HTTP 状态、媒体类型和解析后的 JSON，对生成的 ID 做关联替换，对时间做格式校验。常规 Go 构建依赖 Go 和 PostgreSQL 驱动。测试目录中的 JDK 入口用于复跑已发布的 Java 字节码。

## 待补对照

- 同时违反多个 Bean Validation 约束时，Java 的首条消息随校验集合遍历而变动。Go 按 DTO 字段顺序选择一条消息。
- 已对照的请求格式含标准 JSON、配置数组中的单引号、未加引号的键、注释和多余逗号。FastJSON 其他扩展语法、各语言区域的日期绑定和其他内容协商分支尚需独立逐例核验。
- 原 `1.9.13.301` 包装提供 MySQL DDL。上述持久层对照采用该版 openGauss B 安装路径。

## 环境文件

管理员可以预览、校验冲突、下载 JSON 参数数组，或从请求体、表单文件及配置的 OBS 存储桶导入。环境推送与三种导入共用 Go 全局参数表和版本记录。参数批次在同一个 PostgreSQL 事务提交。可用实例凭据密钥打开 Go 加密参数。无法解密的旧密文保留原值。OBS 使用现有对象存储客户端及实例配置的存储桶。

设置隔离库的 `LIVEOPS_TEST_DATABASE_URL` 后执行 `go test -count=1 ./internal/legacyconfig -run TestEnvironmentFilePostgres`。

## 模型部署回执

部署记录使用原 `config_model_deploy` 表，按当前应用分页读取。删除模型会清理该应用的部署记录、详情和历史。IaC 发起先查询模板，创建或更新版本，读取模板详情，再将请求参数写入 `spec.data` 并提交堆栈。数据库保存提供方回执。发起结果不确定时保留待核对的记录。刷新通过部署记录中的堆栈 ID 读取，旧更新时间仍显示处理中。已关联 Go 平台发行的部署记录可在当前环境读取发行状态。

IaC 提供方连接和凭据由实例按环境配置。默认使用发行版路径`/rest/v2/template/list`、`/rest/v2/template/create`、`/rest/v2/template/version/create`、`/rest/v2/template/detail`、`/rest/v1/stack/apply`、`/rest/v1/stack/eaas/info`。可用 `LIVEOPS_IAC_MODEL_TEMPLATE_LOOKUP_PATH`、`LIVEOPS_IAC_MODEL_TEMPLATE_CREATE_PATH`、`LIVEOPS_IAC_MODEL_TEMPLATE_UPDATE_PATH`、`LIVEOPS_IAC_MODEL_TEMPLATE_DETAIL_PATH`、`LIVEOPS_IAC_MODEL_START_PATH` 和 `LIVEOPS_IAC_MODEL_REFRESH_PATH` 覆盖对应路径。设置 `LIVEOPS_IAC_MODEL_CHECK_PREVIOUS_STACK=true` 可在发起前按模板名称读取上一次堆栈更新时间。拨测使用 `LIVEOPS_CONFIG_DIALING_REPORT_URL` 发送原 Gaia 作业请求。隔离 HTTP 协议测试和 PostgreSQL 16 验证了模板版本和参数、拨测业务码、成功和不确定回执、跨应用拒绝。现场 IaC 和 Gaia 实例待配置联调。
