# 已有主机的 Salt 文件分发与作业回查

环境管理员在“系统管理 → Salt Minion 归属”选中一台已有主机，打开“配置文件”。Go 单体把一个已登记的数据文件从该主机所属的 Salt 主控分发到 Minion。每次受理都有一个平台作业号（JID），可在原 HTTP 入口、同一页面或重启后的服务中查询。[主控登记和主机归属](Salt主节点连接.md)

## 准备源文件和目标目录

1. 在主控的 Salt 文件服务 `base` 环境准备文件，例如 `salt://file/service/worker.conf`。计算准备发布的完整字节的 SHA-256，使用 64 位小写十六进制值。
2. 在已绑定 Minion 上准备由站点管理员维护的 `/liveops/files/` 根目录。需要预建父目录时在根目录下创建，分发时也可勾选「创建缺少的父目录」。每项规则选择一个普通文件作为目标，例如 `/liveops/files/service/worker.conf`。路径按段校验，支持 ASCII 字母、数字、下划线、点和连字符，首字符须为字母、数字或下划线。提交前核对实际父目录、目标类型及写权限。父目录和已存在的目标文件均需限制组及其他用户写入。父目录须解析为登记的目录，已有目标须为登记位置的普通文件。
3. 在主控登记的服务账号上授予该 Minion 及这些固定路径需要的调用。存在性检查可能使用 `file.readdir`，版本备份使用 `file.copy`。文件分发使用 `cp.hash_file`、`file.stats`、`cp.get_file`，回查使用 `jobs.lookup_jid`。上游的 `local`、`local_async` 和 `runner` 需要与站点的认证授权配置匹配。主控的文件哈希算法应返回 SHA-256。先前只授予心跳的账号需要单独配置这些文件操作权限。[Salt 3008.6 发行](https://github.com/saltstack/salt/releases/tag/v3008.6) · [Salt 文件模块](https://docs.saltproject.io/en/latest/ref/modules/all/salt.modules.cp.html)

原两参数分发继续使用 v92 的精确主控权限。Go 检查登记目标的直接父目录是否为受控的真实目录，再检查叶路径。此次操作仅在该父目录内创建或替换登记文件，`makedirs` 为 `false`。已受理 JID 的完成回查要求同一叶路径确认为普通文件且实际 SHA-256 相符。目标在受理后消失时，回查保留未确认状态，直至取得回执或到达原作业时限。

「检查目标文件」、创建缺少的父目录及版本备份会逐段核对管理根和具体登记路径。确认某段缺失需要其直接父目录的 `file.readdir` 权限。版本备份另需授权该 Minion 在登记目标与其同目录时间戳版本之间执行 `file.copy`。这些权限可以按功能分别配置。

## 从系统设置操作

在当前环境和主机的“配置文件”弹窗中填写来源、目标、SHA-256，保存规则。规则同时记录当前 Minion 归属版本及主控修订。更换主控连接、Minion 或文件内容后，在页面重新核对并保存相应规则。

点击“分发文件”，核对主机和目标路径后确认。受理时页面显示本地作业号。点击“查询作业”读取最新结果。关闭页面或重启服务后，可从同一主机的“最近作业”选择 JID，也可输入此前保存的完整作业号。列表最多展示与当前归属及主控修订一致的 20 项作业，按目标最近更新时间排列。

| 页面结果 | 业务含义 |
|---|---|
| 等待回执 | 已受理、正在下发或正在等候 Salt 返回。保持原作业号继续查询。 |
| 分发成功 | Salt 已返回登记的目标路径，Go 再次确认目标为普通文件且其实际 SHA-256 与规则相同。 |
| 分发失败 | 有明确的未下发、拒绝、失败或摘要不符回执。检查来源、主机归属、目标权限及摘要。 |
| 结果待核对 | 主控可能已收到写请求，或在时限内无法核实其结果。先按原 JID、主控日志和目标实际字节核对。对同一请求键重试可取回原 JID。 |

## API 与权限

业务请求携带当前本地会话、`X-LiveOps-Environment` 和已选环境。系统配置接口为 `/liveops/system/api/saltMasterConfig/minionFiles`。该接口校验当前环境管理员资格；文件派发和作业回查还校验操作员或管理员资格、当前应用部署权限、路由策略和环境启用状态。

| 操作 | 输入与返回 |
|---|---|
| GET 规则和最近作业 | 以 `assetId` 查询。`data.list` 返回批准的源、目标、摘要、归属版本、主控修订和规则版本。`data.recentJobs` 返回可从本主机查回的本地 JID、目标路径和提交时间。 |
| PUT 规则 | 传 `assetId, source, destination, sha256, bindingVersion, expectedVersion`。新建时版本为空，修改使用此前读取的规则版本。保存相同的有效内容可以重复执行。 |
| DELETE 规则 | 传 `assetId, source, destination, expectedVersion`。版本过期需要刷新。删除规则后，调度器重新检查等待中的作业。历史作业继续保有受理时的记录。 |

向 `POST /liveops/opsSalt/api/salt/login` 提交 `{"type":"salt","hostList":["worker-a"]}`，得到本地短期票据。派发和查询均使用 `POST /liveops/opsSalt/api/salt` 并携带 `X-Auth-Token`。同一次派发的重试须复用原 `Idempotency-Key`，系统设置页面会为一次确认生成该键。

~~~json
{"type":"salt","client":"local_async","fun":"cp.get_file","tgt":["worker-a"],"arg":["salt://file/service/worker.conf","/liveops/files/service/worker.conf"]}
~~~

响应示例为 `{"return":[{"jid":"0123456789abcdef0123456789abcdef","minions":["worker-a"]}]}`。一次最多 32 个确切目标；所有主机及各自文件规则在一个数据库事务中受理。相同请求键、账号、应用和同一组规则版本返回首个 JID。已使用的键对应另一组登记时返回 HTTP 409。页面对单台主机同时提交 `expectedBindingVersion` 和 `expectedRuleVersion`。

~~~json
{"type":"salt","client":"runner","fun":"jobs.lookup_jid","jid":"0123456789abcdef0123456789abcdef"}
~~~

兼容原调用方以 `arg:[本地JID]` 查询。若同时提供非空 `jid`，优先按该字段查询。`return[0]` 只含有终态的主机，`jobs[主机].state` 对应 `pending`、`succeeded`、`failed` 或 `unknown`。运行中可返回 `{"return":[{}],"jobs":{"worker-a":{"state":"pending"}}}`；一个格式合法、没有可见记录的 JID 返回 `{"return":[{}],"jobs":{}}`。失败或结果待核对的目标在原返回字符串中携带已发布错误词表识别的 ASCII 标记 `error:`，防止原文件作业调用方把非空中文消息当作成功；`jobs[主机].reason` 保存可显示的原因。作业属主及当前环境管理员按各自当下的授权查询；无目标过滤的批次查询要求票据覆盖整批。系统设置另传当前主机的 `expectedBindingVersion`，只读取该归属的回执。

## 调度、恢复与开发位置

迁移 92 在环境业务库中创建 `liveops_salt_file_rules`、`liveops_salt_file_jobs`、`liveops_salt_file_targets`。原发起账号、应用、文件规则版本、资产、主控修订和 Minion 随作业固定。规则变化、成员撤权和主机改绑均在实际交付前重新检查。Go 的 `serve` 或 `worker` 模式运行调度器，`api` 模式负责受理和回读。

同一目标文件的等待作业按受理先后领取。Go 先持久化提交状态，再联系主控。读操作可在重启后重查。明确的认证拒绝允许重新登录并重试一次，实际下发前仍须核对源摘要、路径和授权。连接已用于提交但缺少可靠的上游受理回执时，单次意图进入 `unknown`。数据库领取凭证防止迟到的工作进程覆盖新结果。每单自受理起有 10 分钟时限；尚未下发的逾期目标记失败，已尝试交付而无法核实的目标记待核对。

| 业务 | Go 或页面源码 |
|---|---|
| 环境规则与历史 | `internal/legacysystem/salt_file_rules.go` |
| 原 HTTP 分派、会话、JID、幂等 | `internal/platform/original_agent_api.go`、`original_salt_files.go` |
| 队列、授权复核、持久回执 | `internal/platform/original_salt_file_schema.go`、`original_salt_file_worker.go`、`schedulers.go` |
| Salt 固定文件协议、回执签名、实际文件校验 | `internal/legacysystem/salt_file.go` |
| 系统设置页 | `ui/src/salt-minions.jsx` |

旧服务先临时上传并改写源路径，然后为每个主控保存子 JID。Go 采用主控已有的数据文件、显式批准的主机归属和数据库中的逐主机回执。原 Basement 异步作业、早期站点保存在磁盘的 JID 映射、其他类型的文件与脚本作业仍需各自的兼容验证。[原业务逐方法对照](异步追溯/Salt文件分发与回查逐方法.tsv)

## v93 登记数据文件的检查、发送和版本备份

原业务入口继续使用 `POST /liveops/opsSalt/api/salt` 及原入口别名。先用当前环境和主机调用同一业务的 `/login` 领取平台票据。每一步均核对当前会话与部署权限、环境应用、CMDB 主机、Minion 绑定与主控修订。单行可带 `expectedBindingVersion` 和 `expectedRuleVersion` 防止旧页面覆盖新登记。源、目的和批准摘要来自当前登记。

| 操作 | 入参与回执 |
| --- | --- |
| `file.file_exists` | `client=local`，`tgt_type=list`，精确登记主机，`arg=[登记目标]`。Go 用 `file.stats` 核对管理根及各级目录，必要时用 `file.readdir` 佐证缺失。可确认时返回 `return:[{主机:"true"/"false"}]`，证据不足时返回 HTTP 502。 |
| `cp.get_file` | `client=local_async`，`arg=[登记源,登记目标]` 或 `arg=[登记源,登记目标,"makedirs=True"]`。两参要求父目录已存在，固定第三项允许创建经核对缺失的目录。管理根须存在，拒绝符号链接、目录叶和不确定的路径。受理返回 `return[0].jid`、`minions`，按同一个平台 JID 回查。 |
| `file.copy` | `client=local`，`arg=[登记目标,登记目标.yyyyMMddHHmmss]`。仅接受日历有效的 14 位时间，版本末段由登记目标派生，追加 15 字节。备份使用当前已有文件的 SHA-256，可与待分发上传内容不同。已确定的逐主机结果沿用字符串布尔。部分未确认时返回 HTTP 502，响应保留已确定的主机结果。重试沿用原版本路径，纯回查传 `verifyOnly: true`。 |

原 `SendFileBusiness.getSourceFile` 去主控的 `masterFilePath` 后补 `salt://`，`SendFileUtil.getDestFile` 解析原任务目标。`replace=false` 直接发送。`replace=true` 先检查目标，`FileExistBusiness` 将原 `SaltApiByLocalService.buildOKInfo` 生成的 `"true"` 纳入备份子集，`"false"` 跳过。原 Foundation 在存在性 HTTP 502、`file.copy` 返回 `"false"` 或备份 HTTP 502 后均继续对原批主机提交。Go 分别回传检查、备份和分发的实际结果，调用侧决定是否继续。在「配置文件」中可以检查目标文件，或在分发确认时勾选「创建缺少的父目录」。「备份现有文件」显示将要写入的版本名，确认后保存该文件当前的字节。重新打开弹窗，展开「最近版本备份」，点击「核对该版本」并确认，即可按已保存的旧摘要只读核对。列表显示当前归属和规则内最近 20 次备份。

### 持久状态和重试

第 93 条迁移为分发作业增加 `make_dirs`，并增加每环境的 `liveops_salt_file_backups`。备份键为应用、资产和完整版本路径。`copying` 表示已保留复制权，45 秒内只有首次受理者可发起复制。随后保存 `succeeded`、`failed` 或 `unknown`。备份记录绑定当前应用、资产、主控及归属/文件规则版本，保存原登记目标、派生版本路径、发送前旧摘要和处理状态。Go 对同一登记目标的备份与分发做串行约束。复制前复核路径、旧摘要和当前授权。已存在的版本与旧摘要一致时直接确认，摘要不符、版本为符号链接或类型无法确认时不会覆盖。

复制回执不确定，或版本字节正确但源在复制后发生变化时，保存为 `unknown`。已过期且仍无法确认的 `copying` 也可转入 `unknown`。同一版本重试或接管只读核对原版本和已保存的旧 SHA-256，只有版本摘要一致才能确认成功。已记录的 `failed` 返回 `"false"`。纯回查未找到受理记录时返回 HTTP 404。版本路径属于其他归属或规则、已登记为分发目标，或相关分发正在执行时返回 HTTP 409。首次受理者在复制后发现明确的版本摘要差异时记录失败。Salt 自带 `file.copy` 可以覆盖普通文件。路径检查与复制是独立请求，管理目录及内容必须由受信写入者控制，以防平台以外的写入者在两次操作之间改变文件。

### Go 实现与离线复验

- [发送、存在性与备份逐方法表](异步追溯/Salt发送存在性与备份逐方法.tsv)覆盖五个类的 25 项 .297 原方法，含原行号、入参与回执、Go 位置和剩余边界。[原 30 项逐方法清单](异步追溯/Salt文件分发与回查逐方法.tsv)继续追溯异步发送、子 JID、批次回查和 Foundation 逐主机判定。
- 固定入口见 `internal/platform/original_agent_api.go`、`internal/platform/original_salt_backup.go`、`internal/platform/original_salt_files.go`。v93 DDL 见 `internal/platform/original_salt_file_schema.go`。备份适配器在 `internal/legacysystem/salt_file_backup.go`，只读接管走 `VerifyRegisteredFileBackup`。
- 运行依赖为 Go、PostgreSQL 和现场已有的受信 Salt 主控及 Minion。Java 8 仅用于归档验证。原发送和字符串布尔/备份流程可用验收目录的 `checks/original-sender/run` 和 `checks/original-sender/run-strings` 重跑。原 Foundation 回查读取 .301 发布配置 `basicom.api.salt.errors` 中的 `error:` 来判断终态失败，Go 的 `jobs.state` 区分 `failed` 与 `unknown`。
带数据库的回归使用隔离 PostgreSQL 16。设置 `LIVEOPS_TEST_DATABASE_URL` 后，可以运行 `go test -race -count=2 ./internal/platform -run 'TestSaltFile(PresenceHTTP|BackupClaimScopeAndWorker)Postgres'`。该命令验证范围校验、部分结果、归属变更、八个并发请求只产生一个可写回执，以及备份与既有分发互斥。

在 Linux x86-64 上复验真实 Salt 时，准备本地 Docker、已缓存的 `python:3.11-slim-bookworm` 镜像、Python 3、OpenSSL，以及官方 `salt-3008.6-onedir-linux-x86_64.tar.xz`。下面的路径示例假设归档已保存在当前目录。测试校验归档 SHA-256，启动独立容器，并在退出时清理测试现场。[官方归档及校验文件](https://github.com/saltstack/salt/releases/tag/v3008.6)

~~~sh
export LIVEOPS_TEST_SALT_3008_6_ARCHIVE="$PWD/salt-3008.6-onedir-linux-x86_64.tar.xz"
go test -race -tags=saltintegration -count=2 -run '^TestRegisteredSaltFileReal30086$' ./internal/legacysystem
~~~

真实文件备份验收还包括四种情况。逐字节比对旧文件及版本副本。用不同字节预占新版本路径，确认失败并核对原字节。让 Salt 完成后丢失响应，核对首次回包与持久状态，再重启并按原版本号验证复制次数。最后用新内容替换原文件，确认旧版本仍以首次登记的摘要判定。
