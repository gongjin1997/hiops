# 应用部署

原版 1.9.13.296 的 `应用部署 → 我的模板` 从 `#/application/list` 进入。`p__template__MyList` 和 `p__template__NewTemplate` 通过同一套 `/liveops/opsAppDeploy/api/appModel` 接口读写基础模板和组合模板。运行组是独立类型。

| 操作 | 行为 |
| --- | --- |
| POST `/query` | 支持模板 ID、逗号分隔的 ID 列表、模板类型、名称和版本子串，以及 `hasStart=true`。同时传入两项分页参数时返回 `total`。模板以最近更新排序。 |
| POST `/save` | 保存一条模板，返回 32 位模板 ID。按应用校验名称与版本组合，校验步骤必填参数并提取部署参数。 |
| POST `/update` | 编辑同应用模板的名称、版本、分享状态和步骤等，保留模板 ID、类型与创建信息。同步引用该基础模板的同应用组合模板的参数并清除受影响运行组的包索引。 |
| POST `/delete` | 按 `amIds` 批量删除同应用模板并清除运行组包索引。组合模板列表会显示已删除的基础模板引用。 |

以已登录用户的当前环境选取 PostgreSQL 命名空间，服务端覆写请求中的应用与用户身份。环境查看员可查询，操作员和管理员可编辑同应用数据。历史共享模板可在同一命名空间被其他应用查看和引用。外应用的私有模板不会经组合模板展开，也不能从当前应用编辑删除。重复检查与写入在同一环境事务锁内执行，跨应用混合批次整批拒绝。

Go 版对暂停步骤校验已存在且可读的依赖模板和起始步骤，对组合模板校验基础模板类型。模板步骤只存储定义。旧 `sendFile` 路径只作为历史引用保留，模板编辑、删除和运行组包索引失效均不按旧字符串路径访问磁盘。外部字典中的脚本风险规则仍需对接。旧版 Nginx 对这组接口透传原路径，`/api/template` 是独立的云主机模板控制器。

可用隔离 PostgreSQL 执行 `LIVEOPS_TEST_DATABASE_URL=… go test -race ./internal/legacyappmodel`。

## 运行组

`appModelGroup/{query,save,update,delete,jobStack}` 接受 POST，`appModelGroup/prepare/{id}` 接受 GET。保存运行组会检验当前应用可访问的成员模板，由成员记录获取模板真实名称，同名同版本检查在写事务内完成。准备接口按成员模板合并参数，模板删除后返回已缺失的成员提示。运行组详情只展开当前应用的成员作业。

## 模板文件

`file/downLoadAppModel` 下载 ZIP，含 `data.json` 和已经登记的本环境附件。`file/downLoadAppModel/json` 下载 JSON。本地附件通过 ZIP 携带，JSON 可保留变量与外部对象引用。`file/upLoadAppModel` 接受 multipart 的 `file` ZIP 字段。导入验证所有名称、引用和模板步骤后原子保存模板与附件。导入重新分配当前环境身份和操作人，使用私有分享状态。ZIP 压缩包和解压后的内容均限 32 MiB。

`file/chunkUpLoadFile/{uuid}/{index}/{last}` 和 `file/importAppModel/{uuid}/{index}/{last}` 接受按序上传的零起点分片，以环境、登录身份和上传标识保存续传状态。分片完成后返回文件引用或导入结果，最后一个分片可重试。`file/clearModelFiles` 只比较当前应用的模板引用与已登记附件。编辑和删除模板时，若登记附件已无其他引用，则在模板事务内清理该附件。

## 堆栈与订购配置

`stack` 维护当前应用的堆栈组、堆栈节点和历史日志查询。事务检查模板和分组引用、组名及主机端口冲突。堆栈迁组或删除时同步组成员，包含堆栈的分组需先删除成员。堆栈命令只持久保存。

`subscribe/config` 保存、筛选和删除配置，按当前应用检查服务、订购类型及包名冲突。`subscribe/list` 查询当前应用的订购记录，仅返回面向管理页面的字段，不返回提供方安全码和私有属性。外部订购接收和结果回传另需提供方连接与执行适配。

`deploy/deleteJobs` 原子删除同应用已完成的作业、子作业、任务及日志。`deploy/modifyJobStatus` 可更新同应用未结束的历史作业和可确认属于该作业的任务。续跑需要已配置的执行方。

`/{service}/subcribe` 现支持安装环境登录用户提交旧 V1 订购报文，由配置绑定私有参数规则和应用模板。只有提供方回执包含实际作业 ID 后才标记 `running`。手工状态回传仅在提供方确认接收后更新本地结果。提交和回传使用相同幂等键重试，不返回外部凭据或订购私有属性。为安装环境配置 `LIVEOPS_APPDEPLOY_DISPATCH_URL`、`LIVEOPS_APPDEPLOY_REPORT_URL` 与 `LIVEOPS_APPDEPLOY_PROVIDER_TOKEN`。回传地址追加 `/{subscriptionId}/result`，执行请求发往执行地址。提供方应按 `Idempotency-Key` 去重。运行组 V2 YAML 映射和无需平台会话的受信提供方回调仍待接入。

`template` 下的云主机模板读写保留资源所属的云应用字段 `appid`，以平台应用字段 `createdAppid` 限定访问。`ec2Task/query` 按任务状态、名称及实例主机名/IP 列表筛选当前应用的资源申请记录。

运行组 `export` 生成可分片下载的 ZIP，并返回 `fileName`、`size`。`dwnloadsFIleSlice` 按原版的左闭右开区间下载。`importPackage` 使用与模板相同的零起点 ZIP 分片协议，运行组、模板依赖和本地附件单事务导入。依赖模板跨应用复制时生成新标识，并重写组合和暂停步骤的引用。更新成员或下级依赖后使归档失效。JSON 下载已支持 `appMemberArray`，S3 附件和配置中心配置输出仍需对接。

JSON 导入路径使用现有 `LIVEOPS_OBS_ENDPOINT`、`LIVEOPS_OBS_BUCKET`、`LIVEOPS_OBS_ACCESS_KEY` 和 `LIVEOPS_OBS_SECRET_KEY`。对象必须位于当前应用目录，下载限制为 16 MiB。不同桶与其他应用对象会拒绝。导入模板或运行组与其成员在单事务保存，内嵌的非密码配置随模板同事务保存，并成为模板的默认标签。其他应用名下的标签不能覆盖。凭据在目标环境管理，齐套专用参数通过齐套入口导入。

`deploy/queryConfigs` 与 `stack/querAppConfig` 从当前应用的配置中心读取标签或标签下配置，`deploy/queryGroup` 查询该应用的配置分组。只返回当前应用的标签，密码项保留键和类型并掩蔽值。

S3 推送使用旧 `hcsVmRelease/{version}/{appId}/templates` 目录结构。附件发送后生成旧格式的大小、MD5、对象路径引用，源模板保留自己的本地附件标识。对象存储回执更新模板和运行组的推送状态，失败项按原标识分别列出。配置中心标签随模板一同推送的分支待接入。

`appModelSync/importFromS3` 对仓库按组或模板文件名筛选，也可导入仓库整个当前应用目录。下载缺失的依赖模板，校验文件名和文档 ID 一致，再同事务保存非密码标签、模板和运行组。其他应用的数据不会被覆盖。仓库配置若包含密码项，需要在目标环境单独配置。

本地部署支持由启动步骤和独立等待步骤组成的模板，也可执行它们组成的组合模板。事务保存作业、子作业、任务、日志和部署次数。遇到需要外部执行器的步骤时，部署请求返回该步骤需要配置执行器，作业与日志不会写入成功状态。

`tenantManagerData` 查询、创建、修改和删除当前应用的租户开通配置，验证企业、根账号及 E4X/E4P 区域对象和重复服务名。修改保留创建身份，跨应用读写按当前环境和应用权限处理。本地保存与实际子租户开通是独立操作。

`resStack/queryService` 已接入基础订单、订单任务与租户视图三类查询。按当前应用展开资源订单和同应用部署作业，只返回页面需要的执行信息，任务原请求体不对查看者公开。

`iamAccount/query` 查询当前应用的云连接账号，按企业、云项目、账号和 ID 筛选，返回固定掩码 `******`。平台本地账号由独立的账号管理模块维护。

`tenantData` 按应用查询、登记和修改旧租户资源资料。登记检查企业、项目、账号和区域规格，以及 E4X 配置与镜像卷字段。修改保留企业、项目和账号标识，修改后可从 PostgreSQL 查询。实际子租户开通仍需接入云提供方。

`metasource/queryMetaSrcByType` 按父节点、分类、名称或源值查部署元数据，支持逐层展开和递归读取，并使用当前应用及共享标志过滤。原版 1.9.13.296 订单页面额外请求 `metasource/queryOpSubs`，实现从旧订单文档只读查询，支持订单 ID、订购 ID 和分页，隐藏私有属性。该路径记录在 `browser-operations.tsv`。

原版开通服务页面额外使用 `openservice/queryOpenServer` 和 `openservice/queryServerName`。这两个查询从当前应用的服务模型目录读取，可按模型 ID、服务名称、服务编码或应用模板筛选。服务列表展示规格和账号标识，名称选择器只返回必要的标识和显示名称。

云连接账号的手工方式支持新增、编辑、密钥轮换和删除，并使用服务端 `LIVEOPS_CREDENTIAL_KEY` 加密账号密钥。列表和编辑响应只返回掩码，更换账号时必须提供新密钥。云主机模板和租户仍引用的账号需要先处理引用。历史受托账号和原版云提供方的批量授权、撤销、校验及委托角色查询仍需实际提供方接入。

本地运行组可用原 `appModelGroup/deploy` 运行仅含本地控制步骤的模板，按成员步骤顺序等待启动信号，保存可在 `jobStack` 查询的组作业、成员作业及日志。不存在或循环等待的信号会拒绝请求。运行组停止会同步同应用成员和未结束任务的数据库状态。调用外部执行器及其取消确认仍依赖现场集成。

V1 订购可直接执行仅含本地控制步骤的模板。未配置派发提供方时，订购记录和作业任务以单事务完成，重复提交返回已接收结果，失败校验不会留下部分记录。已派发给提供方的请求继续由原提供方确认。外部订购 V2 与平台会话之外的受信接收仍待联调。

原版开通服务模型编辑器的 `openservice/addOpenServer` 和 `openservice/delOpenServer` 可登记、修改和删除应用的服务模型。服务编码在应用内唯一。保存校验可访问的模板和配置标签，持久化云规格和账号引用。仍有执行中任务的服务模型无法删除。两条前端调用记入 `browser-operations.tsv`。

`file/upLoadFileTo` 支持原版按时间戳命名的 multipart 分片和末片 `originname` 协议。上传状态由应用和登录身份隔离。完成后返回可绑定到模板步骤的文件引用，导出的 ZIP 含合并后的原始文件字节。

`file/downLoadOpsManFiles` 可处理原版 `大小:MD5:S3File:对象路径` 文件引用，使用配置的签名对象存储下载。文件通过大小与校验和验证后，返回当前应用可用于模板步骤的附件引用。CloudDragon 来源仍需相应提供方。

资源订单树同时返回原版初始化节点、未执行模板标识和已执行作业标识。未执行步骤显示初始状态。已写入的子作业可逐层展开，等待节点按同应用、同运行组查找依赖作业。查询结果不公开任务执行请求体和模板输入。

V2 订购采用原 `private_attrs.configs` 的 YAML、`subscribe_type`、`package` 及 `subscribe_project_id`。匹配当前应用的订购配置后，按配置的组件映射构建运行组参数，在同一事务保存任务、运行组和订购记录，并按订购标识去重。支持本地控制步骤。外部部署与云协同授权仍需要已配置的执行和授权提供方。

资源模板页的 `template/flavorTypes` 和 `template/flavors` 读取当前应用已保存模板的真实规格，按云服务类型、区域、可用区和云账号过滤。区域尚未选全时返回空列表。新区域或未登记规格仍需实时云提供方。

S3 推送现在同时读取当前应用的默认配置标签与参数，并写入原 `templates/configs/{confId}.json`。同一配置在一次运行组推送中只上传一次。分项回执区分配置、模板和运行组。配置上传失败时不发布依赖该批次的运行组清单。包含密码的默认配置需要在目标环境登记。

齐套制品目录和导入接口使用原 `{version}/templates/appdeploy/` 对象前缀。列表以当前应用归类，并只显示本应用模板。选择运行组会同时导入其成员和模板依赖，同事务保存非密码配置标签。已有同标识的本应用模板和运行组保留，其他应用记录受保护。可选 SFS 来源复用只读 `LIVEOPS_DELIVERY_SFS_ROOT` 的 `{version}/templates/appdeploy/`。导入时从同版本 `templates/package/` 读取声明的 `kittingFile`，校验文件边界并保留可导出的本地附件。本分支仅允许访问配置的版本目录。第三方制品以版本内 `third_party/` 为来源，同样复制为本地附件。OBS 目录与附件使用配置的 `LIVEOPS_DELIVERY_SOURCE_BUCKET`，缺省使用平台 OBS 桶。旧远端字典自动分配桶与历史第三方存储位置仍待现场核对。

`file/queryOpsManFiles` 从已配置的对象存储分页读取当前应用的制品目录。返回文件大小、MD5 和可提交给 `downLoadOpsManFiles` 的原式引用。制品列表按来源与文件名筛选，并设置目录及每页读取量上限。原 Runtime 代理和 CloudDragon 制品来源仍需相应提供方。

模板和运行组的 JSON 下载会导出当前应用关联的非密码配置，包括运行组成员的默认标签。其他应用的私有标签和密码类型不导出。

JSON 导入从已配置的 OBS 下载当前应用引用的附件，验证声明的长度与 MD5 后，将附件、模板和配置在同一数据库事务内保存。

手工云连接账号可通过 `iamAccount/check` 进行令牌可用性检查。配置 `LIVEOPS_APPDEPLOY_CLOUD_RUNTIME_URL` 和 `LIVEOPS_APPDEPLOY_CLOUD_TOKEN_KEY` 启用 HTTPS 原令牌协议，接口只返回检查结果。委托云凭据和角色仍需要对应提供方。

为镜像和规格启用原 Runtime 目录时，设置 `LIVEOPS_APPDEPLOY_CLOUD_IMAGE_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_FLAVOR_TYPES_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_FLAVORS_KEY`。规格接口也接收 `LIVEOPS_APPDEPLOY_CLOUD_HIC_ENV` 与 `LIVEOPS_APPDEPLOY_CLOUD_HIC_REGION`。每个操作只向已配置的 HTTPS 网关发出请求，使用当前应用唯一匹配的手工云账号。未配置该操作时继续使用已登记模板目录。

云账号详情的角色查询可由 `LIVEOPS_APPDEPLOY_CLOUD_ROLE_LIST_KEY` 启用。请求使用所属应用加密登记的云连接账号，并按原 Runtime 合同返回匹配账号的 `Manager` 与 `Owner`。委托角色签发与连接保存前的凭据预检也已接入。

IaC 模板部署沿用 `POST /api/iac/job/template/deploy`，请求包含 `kittingVersion`、`modelFormat`、字符串形式的 `model` 与字符串映射 `inputParams`。单模板和带 `appMemberArray` 的运行组支持内联 JSON、YAML 与 YML，模板写入、运行及日志在同一事务中完成。成功响应含 `data.jobId` 与 `data.isGroup`。用 `GET /api/iac/job/template/job?jobId=...&isGroup=...` 查询状态、成员作业、任务和实际日志。两条接口均使用环境所属应用，模板 ID 碰撞不会覆盖别的应用。远程齐套附件和外部执行器待联测。

`POST /api/metasource/createSubService` 通过 `LIVEOPS_APPDEPLOY_CLOUD_ORDER_CREATE_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_ORDER_ACCOUNT_ID` 启用原 Runtime V2 开通服务订单。省略请求 `cloudProvider` 时用 `LIVEOPS_APPDEPLOY_CLOUD_DEFAULT_PROVIDER`。当前应用需登记云连接账号、匹配企业的开通服务模板、区域与可用区。调用方需传稳定的 `orderId`。已有有效回执的相同请求返回已登记结果。正在派发、提交结果不明或失败的订单可在订单查询中查看，由服务侧核对实际处理情况后再续办。回执完整时写入订购编号、子订购编号及资源标识。

`GET /api/iac/job/logs/{id}` 按原 `iac_job_t` 与 `iac_sub_job_t` 记录返回状态、按主机分组的日志、输出和时间。兼容历史小写 `appid`，支持已授权应用的父子作业。数据库中需已有相应的 IaC 作业记录。

云委托分支可用 `LIVEOPS_APPDEPLOY_CLOUD_COMMISSION_SWITCH_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_COMMISSION_ISSUER_ID` 和逗号分隔的 `LIVEOPS_APPDEPLOY_CLOUD_COMMISSION_PROJECTS` 启用。签发账号须为当前应用中加密登记的手工云账号，项目要在部署配置里授权。查询返回 Runtime 实际签发的可用角色，已登记的委托账号使用配置的项目与角色访问云目录或校验连接。

`save` 与 `update` 可登记 Runtime 已确认授权的委托连接。委托连接只存放签发账号标识对应的公开名称、目标项目与角色。删除解除本地连接，受云主机模板、租户和环境提供方引用约束。原批量授权及撤销还需接入现场 Runtime。

云主机申请支持原 `POST /api/ec2Task/create` 的模板及直接规格。配置 `LIVEOPS_APPDEPLOY_CLOUD_EC2_CREATE_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_EC2_JOB_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_EC2_DETAIL_KEY` 后，向已配置的 Runtime 提交实例申请并落库返回的实例与作业标识。原 `query` 按 `id` 查询时可刷新供应商作业和实例详情。供应商确认资源可用后将阶段标记为 `provisioned`，整个作业状态继续显示运行，等待旧流程的纳管、ACL 和上报接入。

租户资源申请沿用 `POST /api/tenantData/createSubTenant`。从当前应用保存的企业、项目和账号三元组读取租户规格并实际提交 E4X 云主机请求。资源订单原详情接口通过提供方作业与实例回执推进到 Master 申请，保存各步骤状态及实例信息。待初始化、纳管确认、CMDB 和应用开通步骤保留待执行状态。

环境初始化原入口 `POST /api/resStack/initToenv` 按当前应用的企业、项目和账号定位租户管理配置。按 E4P 主及附加安全区、E4X 的任务顺序发起云主机申请，支持每个服务的可用区和安全区覆盖。订单详情确认实例后写回各资源步骤。安装环境、保存 Master 信息和关联应用部署暂保留待执行。

原 `POST /api/resStack/v2.0/createService` 接收直接参数或原订阅 `data[].attributes`。验证所属开通模板和应用配置后，通过原华为云 Runtime 操作创建 VPC 和子网，已有当前项目与网段的确认证据时复用。记录每步的真实回执，子网回执缺失时保存已确认的 VPC 并供订单查询。配置环境的云连接账号 `LIVEOPS_APPDEPLOY_CLOUD_ORDER_ACCOUNT_ID`、`LIVEOPS_APPDEPLOY_CLOUD_HWC_VPC_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_HWC_SUBNET_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_HWC_PROJECT` 和 `LIVEOPS_APPDEPLOY_CLOUD_HWC_REGION` 后启用。

IaC 同步脚本入口 `POST /api/iac/job/exec/script` 可用 `LIVEOPS_APPDEPLOY_CLOUD_SALT_API_KEY` 启用原 Runtime 健康检测和已确认主机的执行结果查询。执行调用需要当前环境管理员，且所有目标节点均已登记、未停用并可唯一识别。命令须在 `LIVEOPS_APPDEPLOY_CLOUD_SALT_COMMANDS` JSON 数组中登记，每条含 `project`、`appId`、`execUser`、`content`、`sha256`。服务端按环境、应用、执行用户和原始字节的完整 SHA-256 匹配，使用登记内容执行。同步入口使用原固定执行用户 `root`。日志审计记录节点及操作，结果只含请求中的已授权主机。

原 `POST /api/iac/job/create` 已支持登记脚本组件。脚本的完整字节、环境、应用及执行账号使用同步入口同一登记表。配置 `LIVEOPS_APPDEPLOY_CLOUD_SALT_LOGIN_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_SALT_MASTER_APP_ID` 与 `LIVEOPS_APPDEPLOY_CLOUD_SALT_SCRIPT_ROOT` 后，Go 在服务端配置的 Salt 共享目录准备脚本，并持久保存实际 JID。原 `/api/iac/job/logs/{id}` 读取主机作业结果、日志和父作业状态。当前组件支持固定脚本和已登记节点，原文件、Minion 安装和脚本输出变量另待接入。

`POST /api/stack/deployStack` 接收原 `stackId` 与 `exceType` 参数，按已保存堆栈选命令。脚本须匹配当前环境、应用和执行账号的完整登记内容。响应的 `jobId` 可用原 `queryStackLog` 的 `stackLogId` 查询实际 Salt JID、日志和终态。运行或回执待核时拒绝重复提交。配置分发按原 `confId 文件名` 选择当前加密版本，并要求登记条目的 `stackConfig` 指定 `configId`、远端 `target` 和文件原始内容的 `sha256`。终态来自原 Salt 回执。

原 `POST /api/iac/job/execJob` 已支持 `applicationDeploy` 的 `http-upload` 方式。命令登记可增加 `package` 对象，字段为 `reference`、`path`、`name`、`type`、`target` 和文件 `sha256`。文件路径相对于 `LIVEOPS_APPDEPLOY_CLOUD_SALT_FILE_ROOT`，请求中的文件引用、远端路径及脚本均匹配登记后才运行。原 `jobId` 可在 IaC 日志读取，实际文件回执之后复查创建者授权并提交脚本。原应用部署作业和任务日志同步写入。直接远程取包和临时主机登记仍待接。

华为云开通可进一步配置 `LIVEOPS_APPDEPLOY_CLOUD_HWC_ECS_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_HWC_JOB_KEY` 及环境保密设置 `LIVEOPS_APPDEPLOY_CLOUD_HWC_ECS_ADMIN_PASS`。网络确认为可用后才发送原 ECS 申请，记录实际作业编号，订单详情按原作业协议读取运行结果。到达 Agent 阶段后，可用 `LIVEOPS_APPDEPLOY_CLOUD_NODE_BINDINGS` 登记 JSON 数组，每项含 `environment`、`appId`、`instanceId` 和 `nodeId`，关联当前环境已纳管的原生 Go Agent。原订单详情依次读取 Agent 启动与独立状态命令的认证回执，两步明确确认 `active` 后才运行配置标签引用的本地应用模板。非订购订单在本地应用作业完成后结束。对订购单配置 `LIVEOPS_APPDEPLOY_CLOUD_HWC_REPORT_KEY`，用原 Runtime `ReportSubResult` 信封回传，订购结果待提供方确认。`modifyStatckStatus` 可重试已失败的 Agent 或订购回传。Agent 重试需要环境管理员，保留成功节点及历史回执。回传重试保留同一报文和幂等标识。未登记的实例继续等待接入，原 Salt 环境安装及需要外部模板执行器的分支仍列部分。

订购的原 `/{service}/subcribe` 和 `/api/resStack/v2.0/createService` 支持部署配置的服务身份。使用 `LIVEOPS_APPDEPLOY_CLOUD_SUBSCRIPTION_INGRESS` JSON 数组登记 `project`、`appId`、`actor`、`scope`、`service` 和令牌 `sha256`。操作范围为 `subscribe` 或 `resource-open`。通过原 `Authorization` 请求头提交匹配的凭据，可采用 Bearer 格式或原裸令牌。服务端用登记的应用与操作人记录订单，按配置环境和具体服务核验。现场网关认证设置需联测。

原 `tenantData/createSubTenant` 与 `resStack/initToenv` 在云实例及详情确认后，使用同环境已登记 Go Agent 的启动与检查回执。未显式登记实例映射时，同时匹配真实云回执中的主机名和 IP。环境管理员可以通过原资源栈状态接口接管等待管理员的初始化节点，或重试已确认失败的尝试。企业环境也可以从 `modifyTaskStatusByInitToEnv` 恢复所属初始化任务。原 Master 保存、查询与租户 CMDB 回传分别由 `LIVEOPS_APPDEPLOY_CLOUD_MASTER_SAVE_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_MASTER_QUERY_KEY` 和 `LIVEOPS_APPDEPLOY_CLOUD_TENANT_CMDB_REPORT_KEY` 启用。`LIVEOPS_APPDEPLOY_CLOUD_MASTER_API_PATTERN` 使用主机部分为 `e4xip` 的部署地址模板，替换值取已认证并确认的 E4X IP。Master 查询确认后，企业环境执行已登记、支持本地执行的模板，租户流程等 CMDB 明确确认再结束。Java 的租户开通任务为保留步骤，页面标记 `reserved-noop`。Portal 原订单详情也可以发起同范围的对账。现场旧 Salt 安装与远程模板仍待联测。

统一环境调度在无 Portal 请求时继续处理已持久化的资源开通、EC2、Agent、Salt 作业日志及原订购回执。每批按环境和应用隔离，再校验发起人的活动账号和所属角色，服务身份按当前登记的环境、应用、服务和权限范围核验。持久化的 ECS、VPC 和子网提交状态区分待发送和已开始发送。进程重启可继续待发送步骤，并从确认编号读取下阶段，已经发出但缺少提供方确认的创建步骤留待对账。HWC 与原 HTTPS 订购回执使用持久幂等标识，旧提供方是否去重仍取决于现场协议支持。

`POST /api/subscribe/updateStatus/{id}/{status}` 支持原租户中心回传协议。部署配置 `LIVEOPS_APPDEPLOY_CLOUD_SUBSCRIPTION_REPORT_URL` 为受信 HTTPS 订购根路径。当前应用需有与订购服务项目匹配的已登记云连接，按原 `Authorization`、订购结果路径和 JSON:API 返回状态。成功回传保留资源标识，失败回传移除资源列表，得到有效回执后才变更本地结果。

启用原 HTTPS 回传配置时，V1 和 V2 本地作业完成后按原订购终态自动回传。测试已验证首次回执失败时保留实际完成的本地作业和待确认状态，重送原订购请求只补发回执，已确认后停止重复发送。

保存手工云连接前，可以用原 `POST /api/iamAccount/queryRoleCommissions` 做凭据预检。配置 `LIVEOPS_APPDEPLOY_CLOUD_ROLE_PREFLIGHT` JSON 数组的 `environment`、`appId`、`enterprise` 与 `project` 后，原请求凭据仅在部署固定 HTTPS Runtime 短时验证。已保存连接使用加密登记的凭据，预检内容不会落库。

`POST /api/deploy/modifyJobStatus` 的 `newStatus=running` 可续跑已停止的独立本地控制作业。继续原作业及所属子作业，保留已完成步骤和原编号，在同一事务写入余下的本地控制终态及实际日志。修改成员终态后，同一事务聚合所属运行组；兼容原组名关联及新组标识，仍运行的成员会保持组运行状态。外部作业需要提供方确认。

云连接更新可切换两种连接方式，切换为手工时重新提供账号和密钥，切换委托时先验证实际授权。企业和项目标识沿用原不可改约束。

原制品列表及下载支持 CloudDragon 和通过 Runtime 获取的 S3 文件。配置 `LIVEOPS_APPDEPLOY_CLOUD_ATTACHMENT_LIST_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_ATTACHMENT_DOWNLOAD_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_ATTACHMENT_BUCKET` 及 `LIVEOPS_APPDEPLOY_CLOUD_ATTACHMENT_ROOT` 后，按原分页、来源和制品路径合同调用固定 HTTPS Runtime。提供方回执的文件须位于共享目录中当前应用的子目录。Go 验证大小和 MD5 后生成当前应用的附件引用。未启用 Runtime 时，已有签名对象存储分支可继续直接列出和登记附件。

### 发布和齐套字典

`pushModels`、`pushModelGroup` 和 `importFromS3` 在未提交版本时读取环境业务字典 `releaseVersion`。运行组的 JSON 导出额外按 `disableHcsS3Upload` 校验三方附件能否上传。齐套优先使用部署指定的独立桶，其次读取 `kittingBucket` 字典，最后回落同环境默认对象存储。字典的 `IAC_PARAM(键名)` 对应此环境 `ALL` 全局参数，读取端支持当前平台加密值。

单 JSON 齐套按 `kittingVersion` 或 `<version>/templates/appdeploy/...` 识别，读取 `templates/package` 和所归属制品桶的 `third_party`。SFS `prefixPath` 只选择当前版本内的第三方目录。重复齐套更新同属当前应用的模板和运行组，附件引用按实际字节稳定去重。普通单模板或运行组 JSON 上传保留重复拒绝。密码导出保存标有 `redacted` 的声明，导入时目标密码由本地配置中心维护。现场提供方的实际桶和 SFS 挂载须按环境验收。

### 运行组控制信号与恢复

`appModelGroup/deploy` 本地控制运行组支持 `startStep`、`sleepStep` 和嵌套模板。等待步骤按同一运行组、模板和步骤名称校验来源，所有匹配的启动步骤推进后才应用 `dependList`。源参数按 `dependKey` 读取并写入目标 `mappingKey`，主机参数按主机名合并。后续控制步骤使用实际映射值。任务及日志保留来源、映射键和确认状态，部署视图仅保存输入的键、类型及是否经过映射。

等待条件可引用当前作业的参数，也可用 `${来源模板ID.参数名}` 读取已声明且属于同一运行组的来源作业值。表单仍按模板校验占位参数，执行时以已确认来源的同名值为准。首次求值后，任务只保存布尔判断。等待轮询、进程重启及历史续跑复用该判断。组合步骤继承所属模板的来源声明。多条 `dependList` 映射写同一目标时由最后一条决定；最后指定的来源缺失时保留接收方原值。

`deploy/modifyJobStatus` 的 `newStatus=running` 可用已停止组的根成员作业续跑历史本地控制组。Go 按应用和确切组标识或原组名、成员作业名核对归属，使用已登记任务、已完成控制信号及历史输入续跑。已完成的步骤记录保留。来源缺失、循环依赖、歧义或外部步骤缺少登记回执时，原状态保留。对于已登记的 Salt 运行组成员，可恢复跟踪其已有 JID。暂未收到结果的成员保持运行，实际收到回执后聚合组状态。

原外部执行插件的组首次派发和外部步骤输出仍需逐项接入。隔离测试使用 PostgreSQL 与 TLS Salt 协议端，现场部署主控待验证。

### 部署步骤同步全局配置

单模板、运行组、工程模板与内联部署共用 `deploy_runtime_plan.go` 生成作业和任务。`runtime_config_worker.go` 在当前环境逐项领取，复核源动作和配置写权后才发送。收到明确确认或读回匹配记录后推进游标。停止、重新领取、人工续跑及删除在途作业均沿用同一笔事务内的尝试记录。 [配置、回执和恢复约定](../../docs/原异步执行与回放.md#部署步骤同步全局配置) · [提供方字段与登记](resource-provider-evidence.md#iac-出参同步-runtime-全局配置)

独立 CSB 新单支持 `csb-order` 服务身份。入站凭据与环境、应用、真实本地账号、订购服务绑定。订购方和本地操作者经不同入口取得各自权限；订购原文和回报正文密封，计算和回报分别持久化。字段、配置与可复跑的行为见[订购方终态回报](../../docs/环境资源部署.md#订购方终态回报)。
