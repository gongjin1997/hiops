# 独立 CSB 组合订单应用部署逐方法追溯

## 原服务的交接

原部署监听器收到的是父单 ID。它按 `taskType=deployApp` 找到部署步骤，从该步骤的 `macList` 生成有序的 VM 参数，把配置标签及主机发给原配置替换接口。原调用使用安装应用身份以及父单创建人，业务成功还要求配置结果非空、模板输入逐项匹配。原节点检查使用 initAgent 步骤自己的机器列表。发布类中未找到将它可靠复制到 deployApp 的写入路径；Go 将本笔订单的节点确认集合直接交给部署。作业名为 `OpenService_system`，`amId` 来自父单 `deployAppId`，`regions` 来自 `deployConfId`。原提交体未同时传入订单号、环境号或组号，归档核对需要其他佐证。

执行原类时，持久化返回 `{"data":"{\"code\":\"200\",\"jobId\":\"…\"}"}`。随后重新实例化的检查监听器读取顶层 `jobId`，其作业查询次数为零，部署步骤被判失败。同一运行中的申请消息投递两次会创建两项原作业。原检查收到可识别的顶层作业号时，create/running 会等待，success 会触发报告；部分其他终态会重复投递报告。本批 Go 实现以同一事务中的订单、步骤和根作业关联消除这两种重复，保留独立的订购回执。

## 原方法与 Go 落点

下表列出本业务核对范围内的 43 条原方法签名，包括两个同名重载。行为判读来自发布类指令及局部回放。实际执行的 26 个原场景依次编号为 P01 至 P26。回放经过 31 条签名，其余 12 条按发布类静态核对。

| 原方法 | JVM 描述符 | 输入、状态与业务职责 | 原程序证据 | Go 方法 |
|---|---|---|---|---|
| `ResourceStackConsumer.appDeploy` | `(Lorg/apache/kafka/clients/consumer/ConsumerRecord;Lorg/springframework/kafka/support/Acknowledgment;)V` | 消息值即父单 ID，先 ACK，再交安装服务。 | P01、P03–P14 | `reconcileEnvironmentItem` |
| `ResourceStackConsumer.appDeployCheck` | `(Lorg/apache/kafka/clients/consumer/ConsumerRecord;Lorg/springframework/kafka/support/Acknowledgment;)V` | 消息值即父单 ID，先 ACK，再交检查服务。 | P02、P15–P26 | `reconcileCSBDeployment` |
| `AppDeployByInstall.business` | `(Ljava/lang/String;)V` | 读父单与 deployApp 闸门，依次替换配置、匹配模型输入、提交部署并发核对。 | P01、P03–P14 | `startCSBDeployment` |
| `AppDeployByInstall.appDeploy` | `(Lcom/huawei/it/roma/liveops/app/entity/ResourceStack;Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;Lcom/alibaba/fastjson/JSONArray;)Z` | 以父单模板、配置标签、创建者及输入调用原部署服务，保存密封请求及结果，拒绝写步骤失败。 | P01、P03、P06、P14 | `csbDeploymentPlan` |
| `AppDeployByInstall.buildBodyParams` | `(Lcom/alibaba/fastjson/JSONObject;Lcom/huawei/it/roma/liveops/app/entity/ResourceStack;Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;)Lcom/alibaba/fastjson/JSONArray;` | 将配置按 key 建表，逐项匹配模型 name/type 并复制 value。缺键、空列表或类型不同写失败。 | P01、P03、P06、P10–P14 | `csbModelParams` |
| `AppDeployByInstall.getConfigsByConfigId` | `(Lcom/huawei/it/roma/liveops/app/entity/ResourceStack;Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;)Lcom/alibaba/fastjson/JSONObject;` | 取 deployApp 自身 macList，按 VM 序号组装 hostName/ip 发 Runtime。保存 HTTP 包装并判外内两级 200。 | P01、P03、P05–P14 | `csbDeploymentHosts` |
| `AppDeployByCheck.business` | `(Ljava/lang/String;)V` | 查节点步骤及原超时，取顶层 jobId 后检查作业，续查或发报告。 | P02、P15–P26 | `reconcileCSBDeployment` |
| `AppDeployByCheck.checkJobId` | `(Ljava/lang/String;Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;)Z` | 仅按 jobId 查作业。create/running 等待，其余按原状态写入。无行写 fail。 | P15–P24 | `csbDeploymentJob` |
| `CommonResStatckHelp.updateServiceTaskStatus`（按 ID） | `(Ljava/lang/String;Ljava/lang/String;Ljava/lang/String;)V` | 字符串重载按 taskId 持久写状态和有值的开始时间，终态写结束时间。 | P01–P25，部分案例只经过上游。 | `saveCSBOrder` |
| `CommonResStatckHelp.updateServiceTaskStatus`（按实体） | `(Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;Ljava/lang/String;Ljava/lang/String;)V` | 对象重载委托按 ID 保存，失败、超时、停止条件再以 opsId 发回报主题。 | P02、P07–P14、P17–P25 | `reconcileCSBDeployment` |
| `CommonResStatckHelp.updateServiceTaskMacs` | `(Ljava/lang/String;Lcom/alibaba/fastjson/JSONArray;)V` | 按 opsId 构造机器名单更新对象，DAO 使用 taskId，原方法没有填该键。 | 静态；另批 Java 探针核对过缺主键写入参数。 | `reconcileCSBNodes` |
| `CommonResStatckHelp.updateServiceTaskExecResult` | `(Ljava/lang/String;Ljava/lang/String;Ljava/lang/String;)V` | 对非空请求做 AES 密封，回执作为 JSON 字符串放 execResult.data，按任务主键保存。 | P01、P03、P06–P14 | `startCSBDeployment` |
| `CommonResStatckHelp.getStack` | `(Ljava/lang/String;)Lcom/huawei/it/roma/liveops/app/entity/ResourceStack;` | 以原 _id 查资源父单并取第一条。 | P01、P03–P14 | `boundCSBPair` |
| `CommonResStatckHelp.getStackTask` | `(Ljava/lang/String;Ljava/lang/String;)Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;` | 按 opsId 与 taskType 查原子步骤，取第一条或返回空。 | P01–P03、P05–P26 | `csbDeploymentTask` |
| `CommonResStatckHelp.checkTaskTimeOut` | `(Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;)Z` | 读取 startDate 和 timeOut×10 秒，超时改步骤并发报告。 | P02、P15–P25 | `reconcileCSBDeployment` |
| `CommonResStatckHelp.checkStatusByStak` | `(Lcom/huawei/it/roma/liveops/app/entity/ResourceStack;)Z` | 主单只允 create/running，create 改 running，暂停跳过。 | P01、P03–P14 | `csbControlAllowed` |
| `CommonResStatckHelp.checkStatusByTask` | `(Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;)Z` | 子步骤状态闸门，create 写开始时间，已成功走后继。 | P01–P03、P05–P26 | `reconcileCSBDeployment` |
| `CommonResStatckHelp.checkSuccessByTask` | `(Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;)Z` | 既有 success 按步骤类型发布后续，部署步骤成功重新核对仍发回报。 | P19 | `saveCSBOrder` |
| `CommonResStatckHelp.saveExecLogs` | `(Ljava/lang/String;Ljava/lang/String;Ljava/lang/String;Z)V` | 按父单读取和写入历史进度日志，日志文字不是作业身份。 | P01、P03、P05–P25 | `createRuntimeWork` |
| `CommonResStatckHelp.exec` | `(Ljava/lang/String;Ljava/lang/String;)V` | 校验父单 ID，执行子类业务，异常写日志和父单失败。 | P01–P26 | `reconcileEnvironmentItem` |
| `DeployAppService.initParament` | `()V` | 从原输入与规范化请求头初始化作业，生成 jobId，缺 pluginType 默认为 saltstack。 | P01、P03、P06、P14 | `buildDeploymentJobFrom` |
| `DeployAppService.checkParament` | `()V` | 校验模板、输入和子作业路径，生成当前任务，错误阻断正式作业写入。 | P01、P03、P06、P14 | `planLocalSteps` |
| `DeployAppService.beforBusiness` | `()V` | 读取模板已部署次数，加一并更新模型 DAO。 | P01、P03、P06、P14 | `saveDeploymentPlan` |
| `DeployAppService.business` | `()V` | 依次保存父作业、可选子作业和任务，发布 initCheck，再返回主 jobId。 | P01、P03、P06、P14；子作业和任务非空分支为静态。 | `saveDeploymentPlan` |
| `DeployAppServiceHelp.checkJobParams` | `(Ljava/util/List;Lcom/huawei/it/roma/liveops/app/entity/AppModelJob;Lcom/huawei/it/roma/liveops/app/dao/AppModelDao;)Ljava/lang/String;` | 检查作业名、标签、超时及 amId，加载模型的非空步骤和参数声明。 | P01、P03、P06、P14 | `buildDeploymentJobFrom` |
| `DeployAppServiceHelp.checkInputParams` | `(Lcom/huawei/it/roma/liveops/app/entity/AppModelJob;Lcom/huawei/it/roma/liveops/app/entity/AppModel;Lcom/alibaba/fastjson/JSONObject;)Ljava/lang/String;` | 合并并核对输入形状，参数声明满足才写作业 inputParams。 | P01、P03、P06、P14 | `applyInputDefaults` |
| `DeployAppServiceHelp.getInputParam` | `(Lcom/huawei/it/roma/liveops/app/entity/AppModelJob;Lcom/huawei/it/roma/liveops/app/entity/AppModel;Lcom/alibaba/fastjson/JSONObject;)Lcom/alibaba/fastjson/JSONArray;` | 默认值先进入按 key 的表，随后显式输入覆盖，返回组装数组。 | P01、P03、P06、P14 | `csbModelParams` |
| `DeployAppServiceHelp.findInputParams` | `(Lcom/huawei/it/roma/liveops/app/entity/AppModelJob;Lcom/huawei/it/roma/liveops/app/entity/AppModel;)Ljava/util/Set;` | 按默认标记选择空组、标签或者应用全局参数。 | P01、P03、P06、P14；探针走无默认组。 | `csbModelParams` |
| `DeployAppServiceHelp.checkParamType` | `(Lcom/alibaba/fastjson/JSONObject;Lcom/alibaba/fastjson/JSONObject;)Ljava/lang/String;` | 找同名参数并校验类型，hosts 需数组，其元素须有 hostName。 | P01、P03、P06、P14 | `inputs` |
| `DeployAppServiceHelp.hostTypeAdapt` | `(Lcom/alibaba/fastjson/JSONObject;)V` | 字符串值用逗号拆分，构造含 hostName 的 hosts 元素。 | 静态；本部署适配的精确类型匹配先行。 | `RenderHostConfigValues` |
| `DeployAppServiceHelp.getJobTasks` | `(Lcom/huawei/it/roma/liveops/app/entity/AppModelJob;)Ljava/util/List;` | 跳过禁用模型步骤，按启用步骤写任务列表，app/common 转由子作业准备。 | P01、P03、P06、P14；走停用步骤。 | `saveDeploymentPlan` |
| `DeployAppServiceHelp.checkChildJob` | `(Ljava/util/List;Ljava/util/List;Lcom/huawei/it/roma/liveops/app/entity/AppModelJob;Lcom/huawei/it/roma/liveops/app/dao/AppModelDao;)Ljava/lang/String;` | 对 app/common 构造作业，应用子模型可继续查 amId 并填 taskId。 | P01、P03、P06、P14；探针走空子作业迭代。 | `buildDeploymentJobFrom` |
| `CommonService.doBusiness` | `()V` | 校验后依次执行业务前置、业务、后置，异常写失败结果。 | P01、P03、P06、P14 | `attachCSBDeployment` |
| `CheckSaltStatus.business` | `(Ljava/lang/String;)V` | 取 initAgent 与名单，外呼 Salt testPing，全部通过发 appDeployTopic。 | 静态 | `reconcileCSBNodes` |
| `CheckSaltStatus.upddateMacStatus` | `(Lcom/huawei/it/roma/liveops/app/entity/ResourceStackTask;Lcom/alibaba/fastjson/JSONObject;)Z` | 按 hostname 和 Salt msg 逐条标记状态，更新名单并返回整体状态。 | 静态 | `observeResourceAgentNodes` |
| `ReportSubResult.business` | `(Ljava/lang/String;)V` | 读父单与 reportSubResult，汇总履约结果并触发订购方报告。 | 静态；报告 HTTP 另有 v1-report 探针。 | `prepareCSBReport` |
| `CreateHWECS.business` | `(Ljava/lang/String;)V` | 按 V2 父单和网络数据处理 HWC ECS，后继走原 HWC 检查。 | 静态 | `finishNativeCSBDetail` |
| `CreateService.checkAndBuilMacInfo` | `()V` | 读取 V2 服务字典配置，将 appModelID、configID、机器规格写入父单内存对象。 | 静态 | `attachCSBDeployment` |
| `CreateService.saveTasks` | `(Ljava/lang/String;Ljava/lang/String;)V` | 生成步骤 UUID、父 opsId、步骤名、初始状态及时间，保存任务。 | 静态 | `createCSBOrder` |
| `CreateService.afterBusiness` | `()V` | 按父单 ID 发 VPC/子网主题。 | 静态 | `claimEnvironmentBatch` |
| `ResourceStackController.createService1` | `(Lcom/huawei/it/roma/liveops/app/dto/CreateServiceDto;Ljavax/servlet/http/HttpServletRequest;)Ljava/util/Map;` | HTTP v2.0 入口绑定 DTO 和上下文，调用原服务。 | 静态 | `createCSBOrder` |
| `ResourceStackController.query` | `(Lcom/alibaba/fastjson/JSONObject;Ljavax/servlet/http/HttpServletRequest;)Ljava/util/Map;` | HTTP queryService 交由订单查询，按 operation 读取各类详情。 | 静态 | `queryResourceStack` |
| `ResourceStackController.modifyStatckStatus` | `(Lcom/alibaba/fastjson/JSONObject;Ljavax/servlet/http/HttpServletRequest;)Ljava/util/Map;` | HTTP modifyStatckStatus 校验订单和状态后委托原状态修改及路由。 | 静态 | `modifyNativeCSB` |

## 原程序回放

在隔离实例运行发布类的两条监听入口和部署服务，用隔离数据访问端口和回环配置接口记录原消息确认、配置请求、作业保存、作业查询及报告投递。表中任务状态为原程序回放观测，末两列是本场景发生的次数。父单状态可能仍为 running，报告监听器随后独立处理。

| 原场景 | 步骤状态 | 主单状态 | 作业写入 | 作业查询 | 报告消息 |
|---|---|---|---:|---:|---:|
| `original-run-persists-job-and-wrapped-result` | running | running | 1 | 0 | 0 |
| `fresh-listener-observe-cannot-find-wrapped-job-id` | fail | running | 1 | 0 | 1 |
| `duplicate-running-install-creates-two-jobs` | running | running | 2 | 0 | 0 |
| `paused-parent-skips-install` | create | stop | 0 | 0 | 0 |
| `missing-deploy-mac-list` | running | fail | 0 | 0 | 0 |
| `explicit-empty-deploy-mac-list` | running | running | 1 | 0 | 0 |
| `replacement-business-rejected` | fail | running | 0 | 0 | 1 |
| `replacement-http-rejected` | fail | running | 0 | 0 | 1 |
| `replacement-response-lost` | fail | running | 0 | 0 | 1 |
| `replacement-missing-declared-key` | fail | running | 0 | 0 | 1 |
| `replacement-type-case-mismatch` | fail | running | 0 | 0 | 1 |
| `replacement-empty-result` | fail | running | 0 | 0 | 1 |
| `missing-owned-model-fixture` | fail | running | 0 | 0 | 1 |
| `job-persist-rejected` | fail | running | 0 | 0 | 1 |
| `top-level-job-create` | running | running | 0 | 1 | 0 |
| `top-level-job-running` | running | running | 0 | 1 | 0 |
| `top-level-job-success` | success | running | 0 | 1 | 1 |
| `fresh-listener-reobserve-success-republishes-report` | success | running | 0 | 1 | 2 |
| `top-level-job-fail` | fail | running | 0 | 1 | 2 |
| `top-level-job-timeout` | timeout | running | 0 | 1 | 2 |
| `top-level-job-stop` | stop | running | 0 | 1 | 2 |
| `top-level-job-pending` | pending | running | 0 | 1 | 1 |
| `top-level-job-missing-double-report-topic` | fail | running | 0 | 1 | 2 |
| `paused-parent-still-observes-job` | success | stop | 0 | 1 | 1 |
| `expired-step-never-queries-job` | timeout | running | 0 | 0 | 1 |
| `missing-deployment-step-observe` | 缺失 | running | 0 | 0 | 0 |

## 开发验收

`TestCSBDeploymentAdmissionRequiresMatchingOwnedConfig` 覆盖单边或错类型选择、越权及越界主机。 `TestCSBDeploymentFrozenGraphInputsAndAtomicReceipt` 先改写已受理的模板和配置，再核对嵌套模型、应用输入、回滚、重复处理及公开数据。 `TestCSBDeploymentNodeReceiptsAndTerminalStates` 区分本单真实回执、跨账号主机、暂停、待核对和明确终态。用户操作、请求字段、状态和原作业日志入口见实施文档。 [CSB 组合订单的应用部署](../环境资源部署.md#csb-组合订单的应用部署)
