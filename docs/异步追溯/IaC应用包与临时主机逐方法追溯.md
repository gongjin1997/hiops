# IaC 应用包与临时主机逐方法追溯

本次逐一核对 AppDeploy 与 CMDB 相关的 36 条原 JVM 签名。14 个原作业场景和 6 个原 CMDB 场景经过 32 条原方法，另外 4 条保留静态依据。下表的存储和消息效果按原探针边界标注，Go 一栏给出新单体实现位置。

| 序号 | 原模块 | 类型、方法与 JVM 描述符 | 原证据 | 场景 | 业务条件与副作用 | Go 方法 |
|---:|---|---|---|---|---|---|
| 01 | ops-appdeploy | `controller/IacJobController.iacExec`<br>`(Lcom/alibaba/fastjson/JSONObject;Ljavax/servlet/http/HttpServletRequest;)Ljava/util/Map;` | 执行 | A01–A14 | 绑定 JSON 和原请求上下文，创建 IacExecJobByModelService，返回其业务 Map。直接调用控制器，外层 MVC 和审计拦截未启动。 | `executeLegacyIACPackage` |
| 02 | ops-appdeploy | `service/iac/IacExecJobByModelService.initParament`<br>`()V` | 执行 | A01–A14 | 通用初始化调用空的覆盖方法。输入检查在后续方法。 | `executeLegacyIACPackage` |
| 03 | ops-appdeploy | `service/iac/IacExecJobByModelService.checkParament`<br>`()V` | 执行 | A01–A14 | 验证类型、两项身份和 packages.hosts 对象。缺 userid 时短路。 | `resolvePackageHosts` |
| 04 | ops-appdeploy | `service/iac/IacExecJobByModelService.business`<br>`()V` | 执行 | A01–A14 | 先报告主机，再选择模板类型和部署处理器。解析部署结果，将作业号和业务码回传，提交清理回调。 | `reserveIACPackage` |
| 05 | ops-appdeploy | `service/iac/IacExecJobByModelService.getCommonService`<br>`(Ljava/lang/String;)Lcom/huawei/it/roma/liveops/app/service/CommonService;` | 执行 | A01–A05、A07–A14 | 忽略大小写匹配 applicationDeploy 并新建服务，其他类型给空值。A05 实测登记在前。 | `executeLegacyIACPackage` |
| 06 | ops-appdeploy | `service/iac/IacExecJobByModelService.reportHost`<br>`()V` | 执行 | A01–A05、A07–A14 | 逐 packages.hosts 组登记请求。应用与操作人从请求头取得，外呼后不验证回执。 | `ReserveDeploymentHosts` |
| 07 | ops-appdeploy | `service/iac/IacExecJobByModelService.deleteHost`<br>`(Ljava/lang/String;)V` | 执行 | A01–A03、A08–A12、A14 | 按 jobId 初读，再循环以原状态及秒数判断。读取 policies.hosts 生成逐主机清理。无回执重试。 | `ReleaseDeploymentHosts` |
| 08 | ops-appdeploy | `service/iac/IacExecJobByModelService.lambda$business$0`<br>`(Ljava/util/Map;)V` | 执行 | A01–A03、A08–A12、A14 | 捕获原部署 Map 的编译器生成回调。从 Map 取 jobId 并调用 deleteHost。 | `completeIACPackageHosts` |
| 09 | ops-appdeploy | `service/iac/ApplicationDeployService.initParament`<br>`()V` | 执行 | A01–A04、A07–A14 | 初始化模型，提取 bootstrap/packages 对象。 | `executeLegacyIACPackage` |
| 10 | ops-appdeploy | `service/iac/ApplicationDeployService.checkParament`<br>`()V` | 执行 | A01–A04、A07–A14 | 核对原类型以及 bootstrap/packages，失败不进入该服务的业务体。 | `validateIACPackageCleanupHosts` |
| 11 | ops-appdeploy | `service/iac/ApplicationDeployService.business`<br>`()V` | 执行 | A01–A04、A07–A14 | http-direct 下载到安装目录，再建模型、参数和步骤，保存模型并调用本地部署。A04 下载失败。http-upload 静态。 | `stageRegisteredIACPackage` |
| 12 | ops-appdeploy | `service/iac/ApplicationDeployService.execJob`<br>`(Ljava/lang/String;)Ljava/util/Map;` | 执行 | A01–A03、A07–A14 | 按模型、名称、环境、固定 300 秒及 iacHost 构建作业输入，调 DeployAppService。 | `dispatchManagedPackageStage` |
| 13 | ops-appdeploy | `service/iac/ApplicationDeployService.buildHostParams`<br>`(Lcom/alibaba/fastjson/JSONObject;)Ljava/lang/String;` | 执行 | A01–A03、A07–A14 | 把主机映射转为 hosts 数组字符串，添加 desc=true 字符串。空对象产生无效输入。 | `resolvePackageHosts` |
| 14 | ops-appdeploy | `service/iac/ApplicationDeployService.buildAppModel`<br>`()Ljava/lang/String;` | 执行 | A01–A03、A07–A14 | 生成模型 ID、版本和名称，设应用、创建人与默认模型元数据。 | `reserveIACPackage` |
| 15 | ops-appdeploy | `service/iac/ApplicationDeployService.buildSteps`<br>`(Ljava/lang/String;)V` | 执行 | A01–A03、A07–A14 | 按制品路径、目标路径和执行人构造文件分发、脚本两步骤，并绑定模型参数。 | `saveIACPackageDeploymentView` |
| 16 | ops-appdeploy | `service/iac/ApplicationDeployService.buildStepParams`<br>`()V` | 执行 | A01–A03、A07–A14 | 在模型写入 host 的 hosts 参数声明。 | `reserveIACPackage` |
| 17 | ops-appdeploy | `service/iac/ApplicationDeployService.checkBootstrap`<br>`(Lcom/alibaba/fastjson/JSONObject;)V` | 执行 | A01–A04、A07–A14 | 要求 type/fromUrl/toPath 非空，支持两种类型。只实际运行 direct。 | `admitsSource` |
| 18 | ops-appdeploy | `service/iac/ApplicationDeployService.checkPackages`<br>`(Lcom/alibaba/fastjson/JSONObject;)V` | 执行 | A01–A04、A07–A14 | 要求 name/hosts/executedBy/type。模型保存后的主机空值后果见 A13。 | `iacPackageHosts` |
| 19 | ops-appdeploy | `utils/FileUtilsBy.downLoadFileByUrl`<br>`(Ljava/lang/String;Ljava/lang/String;Ljava/lang/String;)V` | 执行 | A01–A04、A07–A14 | URLConnection 输入流写临时路径；IO 异常转业务异常并关闭流。成功与 404 有实测。 | `fetchIACPackage` |
| 20 | ops-appdeploy | `utils/SendHttpRequstUtil.sendRuntime`<br>`(Ljava/lang/String;Ljava/lang/String;Ljava/lang/String;Lcom/alibaba/fastjson/JSONObject;Ljava/lang/Object;)Lcom/alibaba/fastjson/JSONObject;` | 执行 | A01–A05、A07–A12、A14 | 公共 Runtime 头含 appKey、userid 和 appid，可合并辅助头。令牌按操作白名单发送。 | `saltMasterOperationBefore` |
| 21 | ops-appdeploy | `utils/TimesUtils.getTimeDelta`<br>`(Ljava/util/Date;Ljava/util/Date;)I` | 执行 | A11 | 日期差转换为绝对整数秒，供清理截止比较。 | `iacPackageExpired` |
| 22 | ops-appdeploy | `utils/TimesUtils.getTimeDelta`<br>`(Ljava/lang/String;Ljava/lang/String;)I` | 执行 | A11 | 两个常规时间字符串解析后委托 Date 重载。 | `iacPackageExpired` |
| 23 | ops-appdeploy | `utils/TimesUtils.getTimeDelta`<br>`(Ljava/lang/String;Ljava/util/Date;)I` | 静态 | 无 | 字符串与 Date 形态用于公共时间计算。清理用双字符串重载。 | `iacPackageExpired` |
| 24 | ops-appdeploy | `utils/TimesUtils.standardCurTime`<br>`()Ljava/lang/String;` | 执行 | A01–A03、A08–A12 | 生成秒精度当前时间。回调计时起点为首次查到作业之后。 | `workerTimestamp` |
| 25 | ops-appdeploy | `service/deploy/DeployAppService.initParament`<br>`()V` | 执行 | A01–A03、A07–A14 | 用已归一请求装配模型、作业、超时、应用、创建人及环境。 | `reserveIACPackage` |
| 26 | ops-appdeploy | `service/deploy/DeployAppService.checkParament`<br>`()V` | 执行 | A01–A03、A07–A14 | 查模型，核对参数并生成任务。空主机 A13 不形成作业。 | `confirmPackageNodes` |
| 27 | ops-appdeploy | `service/deploy/DeployAppService.beforBusiness`<br>`()V` | 执行 | A01–A03、A07–A12、A14 | 更新模型部署计数后才正式写作业，A14 在作业 DAO 失败。 | `reserveIACPackage` |
| 28 | ops-appdeploy | `service/deploy/DeployAppService.business`<br>`()V` | 执行 | A01–A03、A07–A12、A14 | 写作业和任务，发 initCheck，暴露 jobId。任何具体 Salt/脚本执行未运行。 | `aggregateIACJob` |
| 29 | ops-cmdb | `controller/HostController.hostReport`<br>`(Ljava/util/List;)Lcom/huawei/it/roma/liveops/app/common/JsonResult;` | 执行 | C01–C04 | 收数组，为缺 appid 的行填入请求应用，统一更新操作者字段，调用原 hostReport。出错返回业务错误。 | `ReserveDeploymentHosts` |
| 30 | ops-cmdb | `controller/HostController.deleteByIpAndHostName`<br>`(Ljava/util/Map;)Lcom/huawei/it/roma/liveops/app/common/JsonResult;` | 执行 | C05–C06 | 校验三字段，转交原服务。缺字段拒绝。无匹配请求被实际运行。 | `ReleaseDeploymentHosts` |
| 31 | ops-cmdb | `service/impl/HostServiceImpl.save`<br>`(Ljava/util/Map;)Ljava/util/Map;` | 静态 | 无 | 真实 save 读取模型字段规则、写主机存储并提交额外扫描。测试以 DAO 边界替身替换，未声称实际执行。 | `saveManagedHost` |
| 32 | ops-cmdb | `service/impl/HostServiceImpl.check`<br>`(Ljava/util/Map;)V` | 执行 | C01–C04 | 要求 appid、IPv4 和不长于 32 字符的有效主机名。用无效地址对照。 | `reserveDeploymentHost` |
| 33 | ops-cmdb | `service/impl/HostServiceImpl.hostReport`<br>`(Ljava/util/Map;)Lcom/alibaba/fastjson/JSONObject;` | 执行 | C01–C04 | 查重后调用保存或直接返回已有。新登记后触发系统信息扫描，异常包装 201。 | `ReserveDeploymentHosts` |
| 34 | ops-cmdb | `service/impl/HostServiceImpl.deleteByIpAndHostname`<br>`(Ljava/util/Map;)V` | 执行 | C06 | 以正文应用做存在检查；条件命中时删除满足三键的记录。此次实际执行无匹配分支。 | `deleteUnchangedDeploymentHost` |
| 35 | ops-cmdb | `service/impl/HostServiceImpl.exists`<br>`(Ljava/lang/String;Ljava/lang/String;Ljava/lang/String;)Z` | 静态 | 无 | 同应用内按主机名或 IP 任一匹配构造 ES 查询。测试用存储替身，实际谓词由静态代码确认。 | `matchingDeploymentHost` |
| 36 | ops-cmdb | `service/impl/HostServiceImpl.exists`<br>`(Ljava/lang/String;Ljava/lang/String;)Z` | 静态 | 无 | 两个参数的重载仅按主机名查询，不用于原报告和三键删除路径。 | `DeploymentHostBinding` |

## 原场景

| 场景编号 | 实际执行的情形 |
|---|---|
| A01 | `direct-download-job-and-terminal-cleanup` |
| A02 | `missing-cleanup-policies` |
| A03 | `cleanup-reads-independent-policies-hosts` |
| A04 | `download-rejected-after-registration` |
| A05 | `unsupported-kind-after-registration` |
| A06 | `missing-actor-stops-before-registration` |
| A07 | `registration-http-rejection-did-not-gate-job` |
| A08 | `terminal-delete-http-rejection-not-retried` |
| A09 | `missing-initial-job-skips-cleanup` |
| A10 | `job-disappears-during-poll` |
| A11 | `running-job-cleanup-deadline` |
| A12 | `same-host-two-jobs-independent-producer-cleanup` |
| A13 | `empty-host-object` |
| A14 | `job-write-failure-after-model-save` |
| C01 | `cmdb-controller-adds-app-and-actor` |
| C02 | `cmdb-repeat-host-skips-save-and-scan` |
| C03 | `cmdb-body-app-retained-on-report` |
| C04 | `cmdb-invalid-ip-is-rejected` |
| C05 | `cmdb-delete-requires-name-address-app` |
| C06 | `cmdb-delete-no-match-uses-body-app` |

原发送端先登记主机、再检查下载结果，清理名单取自另一对象。原版重叠作业可在其他作业尚未完成时请求删除同一主机。Go 将登记移至包校验后的受理事务，通过每个作业的持久租用识别清理范围。原 CMDB 的数据格式与原部署发送端并不相同，Go 直接使用当前环境的资产存储并保持门户可见。
字段、示例、状态与恢复流程见实施手册。 [IaC 应用包部署](../IaC应用部署包直取.md)
