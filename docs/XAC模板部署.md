# XAC 模板部署

XAC 是模型里的资源栈部署步骤。Go 单体负责本地会话、环境权限、模板校验、持久调度和输出。目标环境登记的 XAC 执行服务解释栈模板，返回第三方作业号与状态。模型保存在本地时可以先编写草稿，实际部署需要选中环境有可用的执行目标。

## 保存并提交

在系统设置中选择本地环境，给发起人授予该环境的应用部署及实际入口权限。用该环境的会话调用 API。下例与运行时登记示例的应用、栈、模板摘要和输入规则对应。[XAC 运行时登记](XAC运行时登记.md)

`POST /liveops/opsAppDeploy/api/appModel/save`

```json
{
  "amName":"环境资源栈",
  "amVersion":"1",
  "amType":"app",
  "share":"N",
  "steps":[
    {
      "stepType":"xacDeploy",
      "stepName":"创建资源栈",
      "appid":"owner",
      "env":"fixture-env",
      "stackName":"fixture-stack",
      "templateBody":"resource \"fixture\" { label = \"${var.label}\" }",
      "inputs":[{"key":"label","value":"${releaseLabel}"}],
      "outPuts":[{"key":"result","value":"fixture.value"}],
      "timeOut":180
    },
    {"stepType":"startStep","stepName":"部署完成"}
  ]
}
```

保存响应的 `data` 是模型编号。选中环境已有登记时，保存或更新会将未展开变量的模板发给登记站点做只读校验，服务返回 `is_legal=true` 才提交修改。内联部署也会校验所带的模板，历史归档在实际下发前重新验证。完全未登记 XAC 的环境可以保存模型，部署时会指出缺少登记。

`POST /liveops/opsAppDeploy/api/deploy/deployApp`

```json
{
  "amId":"<保存返回的模型编号>",
  "jobName":"部署环境资源栈",
  "regions":"default",
  "timeOut":300,
  "inputParams":[{"key":"releaseLabel","type":"string","value":"release-42"}]
}
```

本地受理响应的顶层 `jobId` 可查询整个模型。XAC 站点接受创建后，系统从嵌套的 `data.data.attributes.job_id` 取编号，并在原任务执行信息中保存 `thirdJobId`。两者分别对应本地模型和站点作业。

| 字段 | 使用方式 |
| --- | --- |
| `appid`、`env`、`stackName` | 作业参数可参与解析。解析后的应用、业务环境、栈必须与当前环境登记一致。栈名支持中文、字母、数字及原约定的标点，长度按原模型限制。 |
| `templateBody` | 按原 UTF-8 字节核对模板摘要，保留原换行。模板语言内的引用不生成为模型的必填输入。 |
| `inputs` | 依原顺序从当前作业、已确认的前序输出或已授权的同组来源解析值，再替换模板内相应的 `${var.键}`。参数受批准值类型或展开后摘要约束。 |
| `outPuts` | 每项含 `key` 和栈内表达式 `value`。Go 提交时追加原变量与输出声明，以 UTF-8 Base64 传输。成功只接纳最后一条 `outputs` 消息中同时登记且声明的键。 |
| `timeOut`、`disable` | 超时单位为秒。省略时从受理的模型作业继承，显式 0 取 6000，上限 604800。等待该栈期间开始计时，重启和暂停继续使用同一绝对截止。受理时禁用的步骤跳过。 |

## 运行、查询和暂停

同一物理应用、业务环境和栈的创建串行执行。提交确认前会稳定地重新检查原账号、本地环境、应用部署授权和来源动作。如果管理员在检查与创建之间撤销发起人的权限，后台不会下发创建。获得第三方编号后，服务和工作器重启都继续按原号查询。

| 站点详情 | 业务结果 |
| --- | --- |
| 无有效响应、无状态、状态 `1` 或 `2` | 按原编号等待。可用的进度消息进入受保护的作业记录。 |
| 状态 `4` 或 `5` | 步骤失败，后继不执行。保留该次原编号及可用的失败原因。 |
| 其余合法非空状态 | 按原规则核对终态消息。空消息或坏消息会使原成功分支失败。最后一条为合法输出时，将其按 `type=string` 的原参数外形保存，值本身保留 JSON 类型、数组、对象、整数精度或 null。 |
| 权限或作用域不符 | 不接纳其他环境、其他请求的编号或输出。已发送请求的事实和待核对状态继续保留。 |

原 `deploy/queryLogs` 提供模型状态、步骤和日志。用 `GET /liveops/opsAppDeploy/api/iac/job/template/job?jobId=<本地作业号>&isGroup=false` 查询模板详情。可读取该部署的原发起人或环境管理员，可在步骤的 `providerProgress`、`providerMessage` 查看已收到的站点消息。站点凭据与输入值做脱敏，公开状态和日志不含原模板和敏感出参。输出供后继步骤使用，并替换同名的旧 `key` 或 `name`。

使用 `POST /liveops/opsAppDeploy/api/deploy/modifyJobStatus` 提交 `{"jobId":"<本地作业号>","newStatus":"stop"}` 或 `running`。暂停已受理的工作可以只读核对原回执，确认后的输出保存在私有记录中，恢复后才交给后继。已失败或超时的作业保持原结果。工程单次部署、运行组、内联和嵌套 common 步骤沿用各自的原发起动作。

## 回执丢失时核对原请求

每次创建带有由 Go 分配的 `X-LiveOps-Request-ID`。发送后连接中断，远端是否已创建暂时不明，工作器保留栈占用并继续等待。完整的受理回复缺少有效 `job_id` 时，步骤按原语义失败。两种情况下都可以用站点保存的第三方编号核对。

通过原申请人或当前环境管理员的已授权会话调用 `POST /liveops/opsAppDeploy/api/deploy/reconcileXACReceipt`。

```json
{"jobId":"<本地模型作业号>","taskId":"<XAC 步骤号>","thirdJobId":"<站点提供的作业号>"}
```

系统只读查询登记站点。详情的 `attributes` 需要明确返回原 `job_id`、`stack_name` 和创建时保存的 `request_id` 或 `liveops_request_id`。系统不向详情查询发送待核验的请求编号。匹配成功后，正常等待的作业可继续。已经失败或过期的作业只核对原请求和释放已终结的栈，不重复下单或补发成功输出。旧站点不会返回请求关联字段时，仍可正常查询已知编号，丢号的工作需要在站点核对。

## 开发和复验

`internal/legacyappmodel/xac_model.go` 和 `xac_validation.go` 处理作者输入与验证。`xac_wire.go` 复现原模板字节、嵌套回执和最后消息的解析。`xac_provider.go`、`xac_provider_http.go` 绑定环境并访问登记的 HTTPS 目标。`csb_stack_worker.go` 复用持久栈作业。`xac_receipt.go`、`xac_recovery.go` 和 `xac_timeout.go` 核对原尝试、截止和补回编号。

模型以 `liveops_appmodel_runtime_work` 保存私有输入、各种步骤的受理数据和输出。`liveops_appmodel_csb_stack_receipt` 保存已发尝试及第三方编号。安装级 `liveops_elb_resource_owner` 使用专属键保存 XAC 栈占用和第三方编号归属。整个流程使用现有第 84 版数据结构。

在隔离 PostgreSQL 16 中设置 `LIVEOPS_TEST_DATABASE_URL` 后可运行 `go test -race -count=2 -run '^TestXAC' ./internal/legacyappmodel ./internal/platform`。真实进程验收区分了旧版与当前版，检查同栈等待、API 和工作器重启、后继实际收到上游输出、失败和环境隔离。远端使用回环 TLS 站点，现场 XAC 服务仍须用本环境的登记另验。原发布类的 36 条服务方法和 23 条模型校验方法分开追溯。[XAC 部署逐方法](异步追溯/XAC部署逐方法.tsv) · [XAC 模型校验逐方法](异步追溯/XAC模型校验逐方法.tsv)
