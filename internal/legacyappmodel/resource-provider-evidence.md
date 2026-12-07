# 资源镜像查询与资源栈状态的协议证据

以下为仓库内原发布字节码及恢复源码的追溯入口。协议和测试命令不需要提供现场凭据。

| 原控制器路径 | 发布字节码证据 | 后端调用或副作用 |
| --- | --- | --- |
| POST `/liveops/opsAppDeploy/api/template/queryImages` | `exact/ops-appdeploy/com/huawei/it/roma/liveops/app/controller/TemplateController.jcod` 的 `queryImages` 及 `service/QueryImagesService.jcod` | Controller 初始化 CommonService，查询使用运行时网关和原发布的 appKey/身份。请求头和结果解包对应恢复源码同路径的 `QueryImagesService.java`。 |
| POST `/liveops/opsAppDeploy/api/resStack/modifyStatckStatus` | `exact/ops-appdeploy/com/huawei/it/roma/liveops/app/controller/ResourceStackController.jcod` 的 `modifyStatckStatus` 及 `service/stack/ModifyStatckStatus.jcod` | 使用 `stackId` 和 `newStatus`，其中 `running` 表示从 `fail`、`timeout` 或 `stop` 重试。`stop` 表示停止。读取资源栈及相关任务，按任务状态执行停止或重试，并通过发布配置的任务类型和 Kafka topic 进行原执行侧后续处理。 |

可执行证据为 `TestAppModelResourceImageCatalog` 和 `TestAppModelResourceStackLocalStop`。前者经模板保存入口登记镜像，查询验证镜像 ID、显示名称、磁盘配置、项目/区域筛选、去重以及应用隔离。后者验证同应用本地资源栈和任务原子停止、已完成任务保留、重复请求结果及外部执行拒绝。未运行旧运行时网关和 Kafka，两个接口仍登记为部分实现。


## 齐套与制品目录

原发布 `AppModelSyncController.jcod`、`service/appmodelsync/KittingService.jcod` 和 `service/appmodelsync/ImportKittingService.jcod` 定义齐套版本查询和选择性导入。恢复源码显示，目录为 `{version}/templates/appdeploy`，同版本附件位于 `templates/package`，原 OBS 桶由 `kittingBucket` 字典解析。Go 服务从部署配置读取齐套桶和只读 SFS 根目录。`TestAppModelKittingCatalogAndImport` 使用独立签名 OBS 测试服务验证目录、桶、选择、配置和附件。`TestAppModelSFSKittingAttachment` 验证 SFS 标准及第三方附件和事务回滚。齐套导入保留同标识的现有本应用记录，原版替换语义和现场第三方目录尚未验证。

原发布 `FileManagerController.jcod`、`service/OpsManFilesByQuery.jcod` 和 `service/OpsManFilesByDownLoad.jcod` 给出制品目录和下载入口。目录接受 `source/pageNum/pageSize`，上游成功时解包 `status=0000` 下的列表和分页。原下载引用携带文件大小、MD5、来源与对象键。`TestAppModelObjectAttachmentListing` 验证签名 S3 来源分页并将实际生成的引用提交给下载接口。原 Runtime 代理及 CloudDragon 来源仍按未验收记录。

`ResourceStackController.jcod` 和 `service/openservice3/ModifyTaskStatusByInitToEnv.jcod` 保留初始化任务状态修改契约。恢复源码明确读取 `taskId`、`newStatus`，接受 `running`、`create` 和 `stop`，并按 `createHedsEC2`、`initEnv`、`reportMaster`、`deployApp` 选择原 Kafka topic。当前 Go 测试验证 PostgreSQL 内本应用任务和订单的原子停止、重复停止以及外部或运行中的任务保护。

`IamAccountController.jcod` 的 `check`、`service/CheckIamAccountAvailableService.jcod` 和 `utils/TokenUtils.jcod` 定义云账号可用性检查。测试验证原令牌请求头 `appid`、`appKey`、`userid=createService`，以及 `data.type=JWT-Token` 和 `attributes.method=CREATE`。只有真实提供方响应包含令牌时返回成功，接口不返回令牌。测试服务提供隔离的 TLS 契约验证。

`IaasService.jcod` 和恢复源码中 `QueryFlavorTypesService.java`、`QueryFlavorsService.java` 明确区分 `biz-typ-code` 与 `biz-type-code`。TLS 测试调用真实 HTTP 服务，覆盖原 HIC 头、镜像选项头、云令牌和响应解包。现场云服务与委托账号仍待联调。

`TestAppModelEnvironmentInitLocalRetry` 验证原 `newStatus=running` 对已登记本地控制部署的重新执行。新作业与资源任务在同一事务写回，读取资源树时能更新至该作业。旧作业仍保留为历史。其他类型需由执行方确认。

`TestAppModelResourceStackLocalRetry` 验证原 `resStack/modifyStatckStatus` 的 `newStatus=running` 对本地资源栈的完整重试。失败、超时与已停止的本地部署任务按持久化顺序执行，新的作业与父资源栈状态同事务写回。中间任务执行失败时整批回滚。

### 云连接角色查询

原控制器 `IamAccountController#getRoleCommissions` 调用 `QueryRoleCommissionService#getIamAccountRoles`。手工账号先通过 `TokenUtils#getIamToken` 获取云访问令牌，再向同一 Runtime 提交空 JSON 对象，携带 `appid`、`project`、`appkey` 和 `authorization`。在 `data.data[].attributes` 中以账号名过滤，角色只展示 `Manager` 和 `Owner`。Go 使用环境所属且已加密登记的账号，连接目标和操作键由服务端配置。测试验证两个请求的线上合同、过滤、跨应用和错误响应，委托签发分支使用单独授权的云服务身份。

### IaC 模板发布与结果

原 `IacJobController#template` 读取 `TemplateComponent`，`TemplateDeployService` 按 `appMemberArray` 区分运行组和单模板，导入后触发 `DeployService` 或 `DeployAppService` 并返回 `data.jobId`、`data.isGroup`。`TemplateJobService` 从对应数据库作业、运行组成员和任务日志组装结构。测试用原 HTTP 路径部署 JSON 单模板及 YAML 运行组，验证重复发布创建新作业，失败替换回滚，历史日志使用真实结果，以及应用之间不泄露作业或日志。外部插件执行、远程齐套的下载及校验需另外接入。

### 开通服务资源订单

`MetaSourceController#createSubService` 使用 `CreateSubService#getOpenServerModel` 按当前应用服务项目、服务类型和第一个企业账号匹配模板。原 `setResouceAttr` 从 `machineInfo.value` 读取实例数量、区域和可用区，去掉 `properties`。`createSubAPI` 向 Runtime 发出 JSON:API 请求，使用版本 2 的 `Accept` 和已授权云令牌。Go 的 TLS 协议联合测试验证原字段、实际响应映射、订单跨应用隔离、同订单并发提交和回执缺失状态。写单前预约订单号，完整响应后写实际订购标识。旧客户端可省略订单号，Go 要求明确订单号以便跨重试核对，现场 Runtime 尚待联测。

云委托补充采用原 `TokenUtils#getCommissionToken` 的 `assumeRoleToken`，向同一 Runtime 发送 `principal` 与 `roleName`。签发者身份由服务端指定，短时令牌只在服务端使用。测试验证 Owner 授权、Manager 拒绝、项目与应用越权阻止，以及原已登记账号的校验。

`TestAppModelCloudCommission` 还验证委托连接登记、重复处理、跨应用、拒绝无权角色、角色校验、更新和移除。原 `SaveIamAccountService#addPermissions` 对云连接还向 Runtime 批量赋权。Go 保存已有云授权且验证成功的项目关系，批量赋权与撤销仍列在部分接口清单。

### 云主机资源申请

`EC2TaskController#createEc2` 和 `StartEC2TaskService` 接收模板 `id` 或 `nonEc2TempId` 的规格。Go 按 `CreateEC2InstanceService` 和 `TemplateUtils#ec2TaskToJsonObjectBody` 提交原 JSON:API `instance` 申请，写入提供方返回的实例与作业编号。`QueryEC2JobStatusService` 和 `QueryEC2MsgService` 的原协议分别使用 `jobid` 和 `instance-id`，保留运行、失败、确认实例阶段。TLS 测试验证模板、直接规格、作业失败、实例详情、应用作用域、回执缺失和重复提交。Master 匹配、密码查询、纳管、ACL 和上报仍待接。

### 租户资源申请

`CreateSubTenantService` 按资源、初始化校验、CMDB 和开通服务构造原任务顺序。`subtenant/CreateEC2` 使用 `StartEC2TaskByModelService` 申请 E4X 及 Master。Go 从当前应用租户资料读取两套规格，验证云账号，创建可查的父订单与各任务，并按实际云主机回执推进两步资源阶段。`TestAppModelTenantResourceProvisioning` 通过 TLS 与 PG16 核验原申请顺序、去重、跨应用隔离、接管 Agent、两个登记节点的启动结果与单独的 E4X 存活检查。随后按 `MasterStatusByCheck` 保存 Master 并用原查询确认。首次保存回执丢失时只用查询核对已有写入。匹配目标 Master 后按 `ReportCMDB` 发送原主机属性数组并等待 `status=200`，原 `OpenService#business` 是保留步骤，回标 `reserved-noop`。真实 Go Agent HTTP 回执由 `TestResourceAgentRegisteredNodeReceiptsPostgres` 验证。裸机旧 Salt 安装、旧 Salt `master_id` 反查及现场回传待联测。

### 企业环境初始化

原 `InitEnv#buildTasks` 与 `buildOtherTasks` 会生成 Master、E4X、环境初始化、Master 上报和应用部署。Go 按同一任务顺序处理所属租户的主区域与附加安全区，使用 `CreateEc2ByInitEnv` 关联的原云主机作业协议。`TestAppModelEnvironmentProvisioning` 验证三个申请的实际回执、放置覆盖、实例记录、跨环境与重复申请、单独节点存活检查及原 `ReportMasterInfo` 的主项目、企业、安全区和目标地址字段。原 Master 状态确认后，已登记、支持本地控制或依赖步骤的部署模板生成一次实际应用作业，写回同一环境资源任务。旧 Salt 初始化安装和外部部署执行器仍待联测。

### 华为云开通服务网络阶段

原 `ResourceStackController#createService1` 与 `CreateService` 读取服务模板、云规格和配置，然后创建资源、初始化 Agent、开通应用、上报订阅四个步骤。`CreateVpcAndSubNet` 与 `CreateECSByHWCHelp` 定义了 VPC 和子网请求头、CIDR、网关、DHCP 及 DNS 字段。Go 在受信 Runtime 上执行这两步，测试覆盖请求协议、项目归属、已确认网络的复用、无效网络的拒绝以及 VPC 已确认而子网回执未完成的状态。测试使用隔离 TLS 和 PostgreSQL。

### IaC 同步脚本

原 `IacExecScriptService` 使用 `test.ping`、`masterIds` 和 `cmd.run` 获取同步结果。Go 用配置的站点 Runtime HTTPS 入口发送同协议。隔离 TLS 测试验收原请求字段、离线、成员授权变化、实际返回内容和响应口径。平台将目标限制在当前环境已登记的节点，只有管理员可发起。服务端命令登记涉及环境、应用、用户和完整 SHA-256 校验，测试覆盖未登记内容、追加指令及同应用跨环境请求拒绝。原入口保持 JSON 路径与结果合同，旧客户端自由命令输入需事先登记；独立的 PostgreSQL 边界测试覆盖未登记、停用、重复主机和跨环境。

### IaC 异步脚本与作业读回

`IacDeployService` 创建父作业及主机子作业，`ScriptComponentService` 通过 `SaltApiAsyncHelp` 登录、执行文件和用 JID 查状态。Go 按原协议选定版本字段，使用登记脚本的完整字节准备共享文件、持久保存实际 JID 并收到结果后写回子作业与父状态。端到端测试覆盖回执缺失仍等待、真实主机日志、跨应用读回、自由输入拒绝和完成后文件清理。

### 堆栈脚本操作

`DeployStack` 按原 `exceType` 选择挂载的命令。Go 的脚本分支经登记节点、环境管理员、命令完整内容摘要和运行中互斥后，使用 `StackScriptService` 的原 Salt 异步接口。测试走原堆栈组、堆栈元数据、执行及日志全链路，从提供方实际接受状态推进至实际结果。原 `StackConfigService` 使用同一入口读取所属应用当前配置版本，按原 `cp.get_file` 和 JID 分发。测试覆盖请求回执、内容摘要漂移、跨应用及日志中的配置内容隔离。

### IaC 应用部署包

原 `IacExecJobByModelService` 与 `ApplicationDeployService` 使用 `bootstrap`、`packages.hosts` 和先分发文件再执行命令的任务。Go 支持登记完成的上传包，匹配完整文件与脚本 SHA-256，复用原 `cp.get_file`、`cmd.script` 和 JID 回执。测试证明外部应用、未登记引用、脚本内容变更和包摘要漂移都拒绝，已提交的文件回执确认后先复查创建者许可，再进入脚本阶段，实际结果落回原任务视图。旧 `http-direct` 与临时主机登记/清理仍列部分。

补充 `CreateHWECS` 与 `CreateECSByHWCHelp#createECS`、`checkStatusByJobId` 的原服务器、磁盘、VPC、子网与作业查询合同。测试按确认网络到 ECS、实际作业处理中及成功的次序验证。初始化凭据从环境读取，只在固定 HTTPS 请求中使用。

`TestResourceAgentRegisteredNodeReceiptsPostgres` 核验华为云已确认实例的登记映射、原生 Agent 的认证领取、失败回执、管理员重试、独立存活检查和实际落库的本地应用作业。每个启动与检查动作都有持久关联标识，只有认证 Agent 的 `active` 能推进该节点。未登记实例等待纳管。支持所引用模板的本地控制及依赖步骤。现场节点安装、Salt 环境初始化以及其他实际部署执行器仍需联测。

`ReportSubResult#replaceSubInfo`、`#buildHeader` 和 `#reportSub` 定义华为云资源开通结果回传。`TestAppModelHWCResourceReportRetry` 用独立 TLS 和 PostgreSQL 验证原订购信封、订购标识、创建用户、固定 Runtime、受信工作账号、对象 HRN 及时间和资源标识的补齐。回执拒绝后记录失败，原重试接口保留相同回传报文和幂等标识，提供方确认后才更新订单和订购终态。现场回传账号和路由仍需联测。

原 `SubscribeController#subcribe` 读取 `Authorization`，`ResourceStackController#createService1` 使用无需浏览器会话的请求模式。Go 可启用登记服务身份，保持原请求头和请求体合同，按受控运行环境、应用、服务以及独立操作范围验证。隔离 PostgreSQL 测试证明伪造报头和跨环境/服务请求无法运行，合法服务身份执行并记录实际订购作业。现场网关的凭据交换仍待联测。

### 订购结果直连

`TestLegacyAppDeployWorkerRestartsWithoutPortalPostgres` 以反复重建 Server 的方式验证统一调度复用数据库里的订单和原生 Agent 租约，通过实际 Agent HTTP 回执落库一个且仅一个本地部署作业。测试覆盖不同应用、已撤销环境成员和仍保留成员资格的已停用账号。`TestAppModelWorkerResumesExplicitSubscriptionReceipt` 验证服务身份撤销后暂停，恢复有效登记后以同一幂等标识推进原 HTTPS 回传且只落一次确认。

`SubcribeReportService#report` 从服务项目取得云令牌，并按 `{subscriptionId}/result` 发送原 `data[].attributes`。Go 使用已登记的云连接及部署固定的 HTTPS 端点。隔离测试证明业务码拒绝时保留原本地状态，已确认结果重复请求不重发，成功保留资源标识、失败移除资源标识，以及跨应用和非订购路径拒绝。

原 `QueryRoleCommissionService` 同时接受尚未保存的手工云连接。Go 以登记环境、应用、企业和项目约束此分支。独立 PG16 与 TLS 测试验证按原 JWT 及角色查询合同返回结果，跨环境与项目在发出请求前拒绝，数据库不增加候选凭据记录。

原 `UpdateIamAccountService#business` 更新账号并保留项目与企业，原 Runtime 批量赋权和撤销属于保存和删除接口。Go 已验证手工密钥更新、切换到经 Runtime 核验的委托及返回手工模式，使用加密的新密钥。

镜像、规格类型和具体规格三条原目录操作通过手工和委托两种 Runtime 授权的隔离 HTTPS 测试。《IaasService》及各目录子类的操作头、调用用户和 HIC 上下文均有断言。现场使用时由当前环境提供已登记账号、网关及对应操作配置。

`OpsManFilesByQuery` 与 `OpsManFilesByDownLoad` 的原 Runtime 路径已补测。隔离 TLS 提供方产生真实文件和回执，验证原分页头、CloudDragon 类型、下载对象路径及桶和两个应用的目录隔离。实际文件通过大小和摘要后写入附件，错误摘要和共享目录中的其他应用均不入库。

### 模板、运行组和齐套制品

原 `ExportByJsonTypeService#uploadFilesToS3` 读取 `disableHcsS3Upload` 和 `releaseVersion`。Go 使用环境本地业务字典，保留发布版本存在时的 `hcsVmRelease/<version>/<app>/files/` 对象前缀。`PushModelService` 和 `ImportFromS3Service` 的缺省版本使用同一字典值。`DictionaryUtils#getDictConfig` 的 `IAC_PARAM(...)` 引用在当前环境的 `ALL` 全局参数中读取，按所属密钥解密。隔离联测包含密文字典输入、禁止三方件上传、允许后上传的原始二进制内容、跨应用拒绝及脱敏 JSON。

原 `KittingService` 的 `kittingBucket`、`ImportKittingVo.prefixPath`、`ImportModelByJson.kittingVersion`、`templates/appdeploy`、`templates/package` 和 `third_party` 均有具体 Go 路径。对象键可推断齐套版本，已配置 SFS 内的口径允许原版本目录和受控第三方子目录。齐套以当前应用所有权验证制品，其 `S3File:` 目录支持发布版内及专用桶根级第三方目录。下载内容入本地附件后可用原 ZIP 导出校验实际字节。同应用齐套重复请求更新已登记对象，普通单文件导入保留原重复拒绝。配置项只移植非密码值，导出保留脱敏的密码声明，目标环境已有密码保持原值。原单模板和运行组 JSON 下载通过签名对象存储完成，省去 Runtime 挂载临时文件；授权范围由当前应用路径、齐套来源和受控 SFS 决定。

`TestAppModelReleaseDictionaryAndPortableGroup`、`TestAppModelOriginalKittingJSONScopesAndBytes`、`TestAppModelJSONBundleRoundTrip` 和 `TestAppModelObjectPull` 已用隔离 PostgreSQL、带签名 HTTP 测试端及实际 SFS 文件验证。生产 OBS 签名凭据、桶权限和客户 SFS 挂载仍须现场确认。

### 运行组调度停止与独立 EC2 纳管

原 `appmodelgroup/StopService` 只把运行组和活动成员标记为停止。隔离测试以原运行组入口停止一个已发出 Salt 文件分发的作业。接收实际文件分发结果时保留已停止的调度视图，禁止发出下一阶段脚本。原 `ModifyStatckStatus#stopOperation` 明确保留 `createEC2`。HWC 测试验证调度暂停后保留云端申请编号、接收既有申请回执，再从已确认的阶段恢复，ECS 创建请求保持一次。

原 `ReportEC2MsgService` 以部署配置的应用、企业及操作键发送原 `data` 主机数组。独立云主机申请通过登记 Go Agent 的启动和独立存活回执确认实例。隔离 TLS 服务验证主机名、地址、云项目、Master 引用和作业字段，以及 CMDB 状态确认只写一次。配置由 `LIVEOPS_APPDEPLOY_CLOUD_EC2_REPORT_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_EC2_REPORT_APP_ID` 和 `LIVEOPS_APPDEPLOY_CLOUD_EC2_REPORT_ENTERPRISE` 提供。已发出但未获得有效回执的上报留待核对。Master 目录使用原 Runtime 操作，按当前企业和安全区选择，拒绝其他企业的指定 Master。需要配置 `LIVEOPS_APPDEPLOY_CLOUD_EC2_MASTER_QUERY_KEY` 和 `LIVEOPS_APPDEPLOY_CLOUD_EC2_MASTER_APP_ID`。旧安装模式和云 ACL 仍列部分。

原 `CheckIamAccountAvailableService` 在当前应用按企业及项目查找云连接，并以 Runtime 是否取得令牌作为结果。Go 已覆盖原手工账号与委托账号两种令牌分支，作用域和真实提供方确认由 `TestAppModelCloudAccountProviderCheck` 和 `TestAppModelCloudCommission` 验证。该接口的业务不涉及保存、赋权或权限撤销，现场仍需配置各环境的 Runtime 操作和凭据。

原 `ModifyTaskStatusByInitToEnv` 的 `running` 和 `create` 可重新调度部署步骤。环境部署重试校验同应用原 Agent 与 Master 的确认状态，以及旧本地作业已结束，然后重新排队同一任务并保存旧作业编号。隔离 PostgreSQL 测试从原接口提交、拒绝跨应用和重复提交，读取任务详情推进到实际落库的新成功作业。云端尚无确认的部署继续等待核对。

原 `CreateSubService#checkParament` 未要求订单号。Go 保留旧请求省略 `orderId` 的行为，并允许调用方通过 `Idempotency-Key` 复用同一受理记录。原 Runtime 响应的对象型 `resource_hrns` 完整保留，提供方缺少父子订购标识时保持待核。隔离 TLS 与 PostgreSQL 测试覆盖原有编号请求、无编号重放、对象 HRN、并发及跨应用隔离。每次未附幂等标识的无编号请求按独立订单受理。

`ModifyJobStatus#updateTaskStatusBy` 把续跑步骤交回执行链。Go 可对当前环境的独立或运行组 Salt 包成员恢复原已登记 JID 的跟踪。隔离 TLS 和 PostgreSQL 测试覆盖停止后保留真实脚本编号、跨环境拒绝、重建服务后重新关联、无回执保持运行及单次实际脚本结果的聚合。外部执行器的未确认步骤仍待接入相应重派合同。

原云连接保存与删除可使用 Runtime 批量权限操作。配置 `LIVEOPS_APPDEPLOY_CLOUD_ACCOUNT_AUTH_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_ACCOUNT_AUTH_TOKEN`、`LIVEOPS_APPDEPLOY_CLOUD_ACCOUNT_AUTH_PROJECTS` 和 `LIVEOPS_APPDEPLOY_CLOUD_ACCOUNT_AUTH_OPERATIONS` 后，当前环境管理员可对已登记项目发送原 `appid`、`appKeys` 和 `isDelete` 请求。赋权确认后云连接才可使用，撤销确认后才删除本地连接。HTTP 失败且提供方结果未知时保留待核对记录，避免重复发出写请求。未启用该集成的环境仍可保存加密的本地连接。现场 Runtime 凭据及操作键尚未联测。

已关联的 Salt 成员回执在同一事务中写入应用部署作业和所属运行组。运行组按成员终态聚合，已停止的运行组保留调度停止状态。历史组通过成员作业编号或所属组内的唯一成员名称核对。历史关联无法唯一识别时保留单个作业结果，运行组维持原状态。Go 本地等待步骤按原 `SleepStepService#mappingDepends` 使用同组来源参数和 `dependList`，测试以映射值实际控制后继步骤。原外部运行组首次派发与外部步骤产物映射仍待逐项接入。

HWC 订单在本地暂停期间仍可收存已经发出的订购回传的真实结果。暂停视图保持停止，恢复时使用已保存的提供方确认，避免补发已确认的回传。该顺序由 PostgreSQL 的持久领取与迟到回执测试验证。

### 独立 EC2 申请与历史消费者恢复

| 原方法 | 验收判据 |
|---|---|
| `StartEC2TaskService.business` 与 `CreateEC2Consumer.createEc2` | 原 HTTP 入口先持久受理，返回同一任务 ID。后台消费者核对当前操作人和本应用已登记的企业、云项目及账号。重启后可领取未发送的任务。提交已开始但无法确认时保留待核对状态。 |
| `CreateEC2InstanceService.checkError/dealResult` | 明确拒绝写失败。断连、响应缺失及部分实例保持未知，保留实际返回的实例和作业编号。重放请求不重复创建。 |
| `QueryEC2JobStatusService.checkJobStatus` 与 `QueryEC2MsgService.updateEc2Message` | 已接受的实例按原 `jobid` 轮询。返回 4 时写失败，返回 3 后用原 `instance-id` 取得详情。记录 `first_query`，当前 Go 默认 30 分钟。旧记录只有在已有可信关联编号及同应用登记云账号时才恢复查询。只有默认占位编号的旧任务留待现场对账。历史密码从接口响应中剔除。 |
| `ReportEC2MsgService.sendHttpRequest/dealResult` | 等待同一已登记节点的启动和独立状态回执。上报前重新核对原状态回执的登记节点。按原 `data` 数组上报，明确 CMDB 接受后才完成。明确拒绝与没有有效回执分别留痕。 |

隔离 PostgreSQL、TLS Runtime 回放与真实 Go Agent 的受控本地子进程共同验证了顺序。测试中的服务控制由固定隔离进程实现。现场 Runtime、既有账号授权、原需密码的安装模式和云 ACL 待现场验收，原操作仍记部分接入。


## 运行组默认配置标签

发布 JAR 中的 `DeployService.setInputParams` 先分流 `defaultFlageId`。普通 ID 调用 `ConfigService.getInputParamsFromConfig` 按 `confId` 读取配置，精确值 `global` 调用 Runtime 查询。请求参数先加入 Set，再加入配置默认值。`InputParamModel.equals` 仅比较键，因此请求已有同键时保留请求。可在原 `ops-appdeploy-1.0.0.jar` 对上述类使用 `javap -c -p` 复核。

Go 的 `createLocalGroupRun` 用当前环境应用读取已登记标签，复用配置标签导出时的归属、参数类型及受保护值处理。标签参数为运行组成员提供缺省值，显式请求值和已绑定的成员参数优先。不可访问或尚未登记的标签会在事务提交前返回业务错误。配置值参与执行计划，作业输出只留参数键和类型。`TestAppModelGroupOwnedConfigurationDefaults` 在隔离 PostgreSQL 上通过真实 HTTP 覆盖默认值、同键覆盖、跨环境标签和参数、受保护值、事务回滚及补登记后重试。

## IaC 出参同步 Runtime 全局配置

`Consumer.commonJobs → CommonJobResolver → SyncIacConfigService` 按 `configs` 顺序读取当前作业的 `inputParam`。缺少参数或首个写入未通过会结束步骤。原包中的 `getInputStrVal` 对 `type=string` 调用值的 `toString()`，空串保留，null 会失败。其他类型按主机数组读取，空数组得到 null，非空按原顺序用逗号连接 `hostName`，保留重复项。原包 Fastjson 网络序列化省略 null 字段，保留显式空串和 `false`。这些分支已通过原发行 JAR 反射和隔离 HTTP 回放。

站点在 `LIVEOPS_APPDEPLOY_RUNTIME_GLOBAL_PARAMETER_PROVIDERS` 按环境 ID 登记 `endpoint`、`method`、`localApp`、`targetApp`、`providerApp`、`setKey`。`endpoint` 为完整 HTTPS 网关地址，`method` 默认为 POST，也可登记 PUT。请求固定使用该地址、操作键和发起应用，发起头中的用户为原合同的 `admin`，业务体中的 `appid` 为登记的远端所属应用。模板只需留空或给出同一绑定的本地应用、远端目标别名。配置可提供原样发送的 `authorization`，或以 `iam.tokenKey`、`iam.enterprise`、`iam.account`、`iam.secret` 启用原 `JWT-Token` 获取流程。

原 `SendHttpRequstUtil.setAPIResult` 将网络 HTTP 状态包为内存 `code`，将正文包为内存 `data` 字符串。最终网络成功要求 HTTP 200 且 JSON 正文 `data` 为 `success`，忽略大小写。明确拒绝单列。断线、异步受理、服务端错误、缺失或矛盾回执列为结果待核对。连接器不跟随重定向，不以错误链输出请求凭据或服务方正文。隔离 TLS 测试验证了回执、固定地址与应用边界和 IAM 分支。真实站点仍需登记外部应用所有者、证实操作路由并核对实际回执。原材料没有确定该站点写入最终落在哪个库。

对账可选登记 `queryKey`、`queryMethod` 和 `queryAuthorization`。查询使用同一 HTTPS 网关，方法默认沿用已登记的写方法。原 `IacParamService.getIacConfig` 在 `sendRuntime` 的附加头里用目标 `appid` 和参数 `key` 覆盖默认头，`userid` 为 `admin`，请求无正文。查询键独立于写入和 IAM 登录操作。原 `sendRuntime` 的自动 IAM 令牌白名单不含该查询键，Go 仅在登记 `queryAuthorization` 时为对账附加独立授权。添加查询设置保留已有写入绑定。

原 `CsbGlobalParam` DTO 包含 `appid`、`key`、`value`、`description`、`encrypt`、`createTime` 和 `updateTime`。Go 只确认 HTTP 200 的 `data` 数组中唯一记录，且目标应用、键、明文值及本次指定的说明和加密标志都相符。省略值、掩码、字段缺失或重复、他环境记录与不可用响应均保持未确认。对账验证远端当前状态，写请求本身的受理时间仍取决于提供方回执。`TestRuntimeGlobalParameterConfirmationReadOnly` 使用实际隔离 TLS 传输验证读请求和上述边界。
