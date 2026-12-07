# IaC 组件作业

在系统设置中选择环境，由本地登录会话提交组件作业。创建入口为 `POST /liveops/opsAppDeploy/api/iac/job/create`，结果入口为 `GET /liveops/opsAppDeploy/api/iac/job/logs/{id}`。脚本、文件分发和节点安装均可使用单体服务、PostgreSQL 与环境中已登记的 Go Agent。

## 公共请求和结果

| 字段 | 用法 |
|---|---|
| `appid` | 必须等于当前环境关联的应用标识。服务端使用本地账号、当前环境和系统管理授予的部署权限。 |
| `type`、`agent` | `script`、`file`、`installMinion` 支持 `go`；兼容值 `saltstack` 依照下文的组件登记选择对应通道。 |
| `execUser` | 文件属主或脚本执行账号必须与登记值匹配。节点安装由受信任的本地监督器按固定策略执行。 |
| `hosts` | 每批 1～100 项。脚本和文件使用完整节点名称，安装使用名称与 IPv4 地址。重复、跨环境或身份不符会导致整批拒绝。 |
| `timeout` | 秒数，范围 1～604800，省略时为 1500。 |
| `X-LiveOps-Environment` | 请求的环境标识。登录用户须具备该环境权限。 |

原客户端读取 `data.jobId`。作业受理后保存该 ID，重连时可继续查询。业务返回 `{"code":"200","data":{"jobId":"…"}}` 表示已受理。输入或登记错误返回业务码 `201`，未登录或无路由权限由 HTTP 层返回相应错误。日志返回 `data.status`、按主机分组的 `data.logs`、`data.outputs`、创建时间和最近更新时间。终态取自节点、执行端或截止时间。文件作业同时提供 `data.stages[主机].fileJid` 和该节点的确认结果。

## 文件分发

部署配置 `LIVEOPS_IAC_FILE_REGISTRATIONS` 是 JSON 数组。每项绑定环境、应用、执行账号、文件来源、请求目标、八进制权限和实际文件的 SHA-256。以下示例内容为测试用文件的真实字节 `abc`，末尾没有换行。变更文件时同步修改登记摘要。容器部署可将已有的 `LIVEOPS_DELIVERY_SFS_ROOT` 只读挂载为 `/delivery-source`，让 `localFile` 指向容器内的普通文件。

```json
[
  {
    "environment":"main","appId":"main","execUser":"deploy",
    "sourceType":"local","filePath":"releases/app.cfg","localFile":"/delivery-source/releases/app.cfg",
    "targetPath":"/liveops/files/config/app.cfg","mode":"0750",
    "sha256":"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
  }
]
```

```json
{"appid":"main","type":"file","agent":"go","execUser":"deploy","hosts":["node-a","node-b"],"sourceType":"local","filePath":"releases/app.cfg","targetPath":"/liveops/files/config/app.cfg","timeout":300}
```

| 来源 | 登记与执行 |
|---|---|
| `local` | `filePath` 是客户端准确使用的引用，`localFile` 是服务端只读文件的绝对路径。目标指定到文件名。 |
| `url` | `filePath` 是完整登记的 HTTP(S) URL，含查询参数也须逐字匹配。下载不用代理和登录凭据，重定向及长度、摘要不符时拒绝。文件名来自 URL 路径。 |
| `s3` | `filePath` 是对象键，另填 `bucket`。它须等于当前环境通过齐套配置解析出的桶，使用当前环境的对象存储读取通道。 |

URL 和对象键分发时，源与目标文件名的扩展名相同，使用所给目标。扩展名不同或目标以斜线结尾，将源文件名追加到目标目录。节点逻辑路径必须属于本地文件收发前缀，默认是 `/liveops/files`。实际字节存入 Agent 的 `exchange-root/应用/节点环境/相对路径`，节点可配置其路径前缀和根目录。示例的 `deploy` 账号须存在于目标节点，Agent 的运行权限须允许设置文件的属主、主组和登记模式。

1. 服务先核对环境、应用、部署操作、唯一节点登记和近两分钟的节点心跳，再读取登记来源。最多接收 1 GiB 减 5 字节，按块计数和计算摘要。
2. 内容暂存在 PG 事务私有表。源读取完成后重新核对目标身份和权限，再把文件快照、父作业、各节点子作业和分发队列一并提交。快照按作业共享，多个节点读取相同的已验证字节。
3. 每台节点用注册身份领取一次租约。领取任务与下载字节时分别复核原申请人的授权和文件登记。能确认属主与模式的 Agent 在领取时声明版本；升级前的 Agent 将这类作业留在队列等待。节点把内容写入临时普通文件，校验长度、摘要，设置并读回属主、主组和模式，原子替换目标并同步目录后回执。
4. 任务按节点核对租约、完整摘要、目标路径、属主和模式。重复的相同回执可确认，冲突或过期回执拒绝。一台节点失败仍会记录其他节点的结果。所有节点终结后释放队列里的文件快照。

## 受管脚本和自定义输出

将 `type` 设为 `script`、`agent` 设为 `go`，即可使用本地节点执行通道。API 按请求中脚本的原始字节计算 SHA-256，核对环境、应用、执行账号和可公开的变量。Agent 独立核对本机清单、文件内容和当前系统账号。领取任务的报文只带摘要、身份、申请的变量名、任务号、租约和截止时刻。

下面的示例脚本只报告发行版本。该文件的实际内容为 `VERSION=2.4` 和一个 LF 换行。示例使用环境 `main` 的应用 `main`，目标节点登记的区域为 `staging`，Agent 以本地账号 `deploy` 运行。

**单体登记。** 将以下 JSON 数组设为单体的 `LIVEOPS_IAC_SCRIPT_REGISTRATIONS`。每个环境、应用、账号、摘要组合对应一个登记。API 启动时校验登记，错误会阻止加载无效配置。

```json
[{"environment":"main","appId":"main","execUser":"deploy","scriptType":"sh","sha256":"734581ef837b9762f4b188784551dc3146a1c019ca9670ad745ed9307be5b614","outputs":["VERSION"]}]
```

**节点登记。** 把相同字节部署到每台节点的 `/node/operations/release-version.sh`。以下数组保存为节点的 `/node/operations/iac.json`，启动 Agent 时设置 `LIVEOPS_AGENT_IAC_OPERATIONS_FILE=/node/operations/iac.json`。清单和脚本须为普通文件，由系统管理员或 Agent 的服务账号所有，组和其他用户没有写权限。使用自带 `scripts/local` 时，容器内 `/node` 对应实例状态目录的 `node/`。独立 Agent 使用本机实际绝对路径。发布前可用 `sha256sum` 核对脚本文件。

```json
[{"environmentId":"main","application":"main","environment":"staging","executeUser":"deploy","scriptType":"sh","sha256":"734581ef837b9762f4b188784551dc3146a1c019ca9670ad745ed9307be5b614","file":"/node/operations/release-version.sh","outputs":["VERSION"]}]
```

**受理和查询。** 请求结构沿用原客户端。两个节点可以返回各自的值。多个别名可以绑定同一个已登记变量。服务按最后一个点划分主机全名与变量名。

```json
{"appid":"main","type":"script","agent":"go","execUser":"deploy","script":"VERSION=2.4\n","hosts":["edge","edge.dc.example"],"outputs":{"releaseA":"edge.VERSION","releaseB":"edge.dc.example.VERSION"},"timeout":300}
```

保存响应的 `data.jobId` 后按原日志入口查询。重试创建时可发送同一个 `Idempotency-Key`（最长 256 字节）。键按环境、应用和登录账号区分。并发提交相同请求只产生一个作业。请求内容变化会返回业务码 `201`。可用同一键在重启后找回原作业，包括节点随后离线的情形。取得任务后查询日志的最小结果形状如下，例中省略了作业时间和 `logs`。

```json
{"code":"200","data":{"id":"<原作业号>","status":"success","outputs":{"releaseA":"2.4","releaseB":"2.4"},"stages":{"edge":{"phase":"end","status":"success","scriptJid":"<edge 分配号>","receipt":{"exitCode":0,"execUser":"deploy","sha256":"734581ef837b9762f4b188784551dc3146a1c019ca9670ad745ed9307be5b614"}},"edge.dc.example":{"phase":"end","status":"success","scriptJid":"<该节点分配号>","receipt":{"exitCode":0,"execUser":"deploy","sha256":"734581ef837b9762f4b188784551dc3146a1c019ca9670ad745ed9307be5b614"}}}}}
```

父单、逐节点子单和领取队列在同一个数据库事务中创建。Agent 领取时须声明 `X-LiveOps-Script-Receipt: iac-script-v1`。服务器复核原申请人的环境成员关系、应用部署授权、系统管理路由权限，以及受理时适用的脚本风险规则和审批设置。撤权、登记变更或风险规则变更会阻止尚未发出的任务。每个节点只领取自己的分配号，领取身份同时绑定区域、名称、地址及当前节点凭据。单体重启后仍可接受原租约的回执。Agent 将已经产生的回执原子写入节点私有目录，再向原服务提交。节点重启后按服务地址、节点身份、凭据指纹、安装根、分配号及租约重送同一份结果。服务确认、明确的租约冲突或到期后回收暂存。若进程在实际结果落盘前终止，该次执行保持待确认，最终按期限收敛。

本机支持 `sh`、`shell`，脚本最大 128 KiB。公开变量须为有效 shell 标识符，每批最多 100 个绑定，单名最多 128 字节。每个值最多 8192 字节，每台节点所有值合计最多 65536 字节。空字符串和多行 UTF-8 文本可返回。Agent 从独立的本地输出通道收集变量，日常日志单独限长。申请输出的脚本需运行到末尾。变量未定义、脚本提前退出、内容不符或输出超限均会产生失败结果。当进程已正常退出，会保留真实退出码，包括提前退出码 0 但未交齐变量的情况。远程未确认、缺少退出码或到期时，按实际状态记录。父作业汇总成功节点的别名，其他节点的失败可在各自日志中查看。

**旧客户端与已安装 Salt。** 传 `agent:"saltstack"` 时，服务先按当前环境、应用、账号和原脚本摘要查找精确的 Salt 登记。若只登记了该原生脚本，则使用 Go Agent。已选择 Salt 的作业沿原通道派发和查询，回执丢失时复核已有 JID。显式 `go` 选择本地执行通道。兼容站点仍可用 `LIVEOPS_APPDEPLOY_CLOUD_RUNTIME_URL`、`LIVEOPS_APPDEPLOY_CLOUD_SALT_API_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_SALT_LOGIN_KEY`、`LIVEOPS_APPDEPLOY_CLOUD_SALT_MASTER_APP_ID`、`LIVEOPS_APPDEPLOY_CLOUD_SALT_SCRIPT_ROOT` 与 `LIVEOPS_APPDEPLOY_CLOUD_SALT_COMMANDS` 配置原执行端。旧登记的 `project` 字段填环境标识。

## 同步节点检查

`POST /liveops/opsAppDeploy/api/iac/job/exec/script` 适用于即时查看主机名、运行时间、操作系统名称或架构。普通 Go Agent 已支持 `hostname`、`uptime`、`uname -s`、`uname -m` 四项固定检查。它们复用既有 Agent 能力和本地部署授权，不需要额外的脚本文件。请求和成功响应示例如下。

```json
{"hosts":["edge","edge.dc.example"],"command":"hostname","agent":"go"}
```

```json
{"code":"200","data":{"edge":"edge-01","edge.dc.example":"edge-02"}}
```

原客户端可省略 `agent`。若该环境登记了相同命令的 Salt 实现，使用已登记的 Salt 通道。Go 固定检查按主机返回真实文本，最多等待 100 秒；节点尚未确认、执行失败或期间撤权，均返回业务失败。每次领取和读取完成结果时重核环境权限。请求中断后可使用原 `Idempotency-Key` 找回本次受理的所有主机结果。需要自定义部署脚本和命名输出时使用组件作业入口。

## 受管节点安装

```json
{"appid":"main","type":"installMinion","agent":"go","execUser":"deploy","masterIp":"192.0.2.10","hosts":[{"name":"node-a","ip":"192.0.2.21"}],"timeout":600}
```

系统管理中需要有效的环境管理员、应用部署权限、唯一主控地址和已登记的目标节点。目标监督器需要已登记的候选发行、固定版本及本地信任摘要。请求用的 `masterIp` 绑定本环境主控登记的身份及修订。Agent 连接监督器预设的单体控制面。兼容请求中的 `pwd` 由解析层丢弃。

原生固定安装与 IaC 父子作业在同一事务受理。领取前复核成员、应用、节点、资产占用、主控修订及截止时间。监督器在本地验证候选发行，启动新进程并上报绑定到租约的摘要与启动标识。随后收到新进程心跳，才在本环境写入 CMDB。已有资产更新在线状态并保留其原主控信息。首登记资产写入已登记的名称、地址和主控 IP。冲突、撤权或缺少心跳时均有可查询的中间状态或失败记录。

该流程覆盖已有受管监督器的环境。未登记裸机的首次接管、旧 Salt Minion 与外部 CMDB 的现场兼容继续列在原接口差异清单中。

## 实现与验收入口

| 业务 | Go 源码 | 关键验证 |
|---|---|---|
| 路由、父子作业、查询和后台恢复 | `internal/legacyappmodel/iac_job_create.go`、`iac_job_logs.go`、`environment_worker.go` | 保留原 JSON 响应，环境和应用隔离，升级前作业可查询。 |
| 文件来源与发放 | `internal/legacyappmodel/iac_component_file*.go`、`internal/platform/iac_component_file.go`、`basic_operations_agent.go`、`internal/nodeagent/basic_operations.go` | `TestIACFileComponentManagedSourcesPostgres`、`TestIACFileComponentLeaseAndRevocationPostgres`。 |
| 原生脚本与同步检查 | `internal/legacyappmodel/iac_agent_script.go`、`internal/platform/iac_agent_script.go`、`internal/nodeagent/iac_script_operations.go`、`internal/platform/iac_builtin.go` | `TestIACNativeScriptAdmissionLeaseAndReplayPostgres`、`TestIACBuiltinSynchronousAgentPostgres`、双节点进程重启回放。 |
| Salt 脚本回执 | `internal/legacyappmodel/iac_component_outputs.go`、`iac_script_work.go`、`iac_job_refresh.go` | `TestAppModelIACScriptOutputBindingsPostgres`、`iac_script_work_test.go`。 |
| 安装、心跳和资产确认 | `internal/platform/iac_component_install.go`、`internal/legacycmdb/iac_component_install.go`、`internal/nodeagent/provision_supervisor.go` | `TestIACInstallMinionManagedSupervisorPostgres`、原生监督器安装/升级/回滚用例。 |

组件作业和同步检查对照了 28 个原类的 213 条方法签名。表中区分独立回放与静态对照，并给出 Go 函数。[逐方法清单](异步追溯/IaC组件作业逐方法.tsv)
