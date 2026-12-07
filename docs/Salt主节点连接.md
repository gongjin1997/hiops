# Salt 3008.6 主控接入

适用于已有 Salt 基础设施的部署环境。LiveOps 单体用本地账号管理环境和授权，通过 HTTPS 联系这个环境登记的 salt-api。端点、外部身份认证方式和凭据保存在该环境的主控记录里。直接用 Go Agent 安装 Elasticsearch 或业务二进制的主机可以照常使用「主机软件」。[已有主机软件安装](已有主机软件安装.md)

## 版本和连接条件

本次验证 Linux x86_64 的 Salt 3008.6（Argon）。上游 onedir 包名为 `salt-3008.6-onedir-linux-x86_64.tar.xz`，SHA-256 为 `358fafbd598eee4854848068bd56dc718a1a955f8d6f56b983831bcaa3b82eda`。此值与 GitHub Release API 中该资产的摘要一致。换用其他平台或发行包时，须比对对应资产的摘要。[Salt v3008.6 发布页](https://github.com/saltstack/salt/releases/tag/v3008.6) · [官方发布资产元数据](https://api.github.com/repos/saltstack/salt/releases/tags/v3008.6)

环境需要可从 Go 服务访问的 salt-api HTTPS 地址、能通过 Salt eauth 的服务账号，以及 Go 服务信任的服务端证书。测试使用 rest_cherrypy 和 PAM。在已有主机核对 Minion 健康时，先在 Master 确认该 Minion 的预期身份，再授予服务账号对指定 Minion 的 `test.ping`、`test.version` 权限。这两个函数足够复验本页的节点观察。[上游 REST 端点说明](https://github.com/saltstack/salt/blob/v3008.6/doc/ref/netapi/all/salt.netapi.rest_cherrypy.rst)

## 系统管理的 Go 接口

以下路径以 `/liveops/system/api/saltMasterConfig` 为前缀。请求使用当前环境管理员的本地登录会话和 JSON 正文。

| 操作 | 请求 | 持久化及回读 |
|---|---|---|
| 登记主控 | `POST /saveSaltMaster`，提供 `masterApi`、`masterIp`、`username`、`password` 和 `authmodule` | `masterApi` 填 salt-api 的服务基址，Go 会追加 `/login`。`masterIp` 填本环境登记的主控 IP。新记录返回编号，口令显示为 `********`。 |
| 检查连接 | `POST /scanMaster`，按主控编号提交 `{"ids":[7]}` | 用当前修订的凭据请求该主控的 `/login`。两项状态 `status`、`runningStatus` 均按结果写为 `ok` 或 `fail`。 |
| 读取状态 | `POST /search`，例如 `{"ids":[7],"withoutScan":1,"pageNum":1,"pageSize":10}` | `withoutScan=1` 读取已保存的状态。省略该参数或设为 0 时，列表查询会对匹配记录再执行一次连接检查。 |
| 修改、轮换凭据 | `PUT /edit`，提交 `id` 和变更字段 | 登记编号在当前环境内解析。保持原地址及账号时可原样保留掩码。更换 IP、基址或登录名时必须提供对应的新口令。已登记身份的修改会递增修订号。 |
| 删除 | `DELETE` 基础路径，提供 `{"id":7}` | 删除当前环境的这条主控登记。 |

连接检查以 salt-api 登录请求的 HTTP 状态判定。HTTP 200 对应主控记录的 `ok`，收到认证拒绝或连接失败会得到 `fail`。管理员应在 `/search` 结果中核对单条状态。一次 `/scanMaster` 返回操作成功仅表示本次检查流程结束。主控可登录和 Minion 实际能应答是两项不同的观察。

## 已验证的 Salt 协议

在私有 Linux 容器的回环网络运行了真实 Master、Minion 和 salt-api，三者版本均为 3008.6。使用受信任的测试 CA，向 `POST /login` 提交 `username`、`password` 和 `eauth=pam` 获得 HTTP 200。从 `return[0].token` 取得临时令牌，随后以 `X-Auth-Token` 提交下面的固定请求到 `POST /`。未携带令牌的请求实际返回 401。

~~~json
[{"client":"local","tgt":"liveops-salt-proof-minion","fun":"test.version"}]
~~~

该 Minion 返回 `{"return":[{"liveops-salt-proof-minion":"3008.6"}]}`。同一目标的 `test.ping` 返回布尔值 `true`。验收使用测试主机身份，操作员可以将目标替换为本环境已经授权的 Minion ID，分别核对版本和在线状态。

## 用已发布 Go 程序核对连接

| 实际操作 | 在本环境查回的结果 |
|---|---|
| 新增、首次检查 | 新记录初始为 `fail`。检查成功后为 `ok`。Go 发出 `POST /login`，使用 JSON 和 `eauth=pam`，Salt 返回 HTTP 200 的 JSON。 |
| 中断和恢复同一个登记端点 | 中断后按 `withoutScan=1` 读取仍显示上次的 `ok`。执行检查后变为 `fail`，恢复连接并再次检查后变为 `ok`。 |
| 轮换 Salt 服务账号的真实 PAM 口令 | 旧口令登录返回 401，新口令返回 200。更改平台登记凭据后恢复成功，原样提交掩码可保留新凭据。数据库中的加密值随轮换改变。 |
| 从平台检查已登记的主控 | 在原 `POST /liveops/foundation/api/test/connection` 指定 `sourceIp=["platform"]` 和该登记的 IP、端口，`targetResult` 中的 `code` 在失败时为 1、恢复成功时为 0。 |
| 两个业务环境使用相同登记编号 | 两环境分别读取各自的记录，只读成员访问主控管理接口得到 HTTP 403。 |

上述登记和连接检查使用 Go 程序与 PostgreSQL 16，可从结构化回执核对。后续通过系统管理的 Minion 归属发起节点级查询。[主控接入回执](异步追溯/Salt3008.6接入回执.json)

## 在系统设置确认主机归属

1. 在系统管理选定环境，打开「Salt 主控」，登记该环境实际使用的 HTTPS 连接。到 Salt 主控核对 Minion 已接受的准确 ID。
2. 从该页的「Minion 归属」或系统管理侧栏的「Salt Minion 归属」进入。点击「登记 Minion」，用已有 CMDB 主机的**完整名称或 IP**查询。只读成员打开书签时会看到权限说明。
3. 核对资产名称和地址，选择 CMDB 字段 `pip` 中已登记的主控，再填写实际 Minion ID。环境中的主机名或地址重复、已有 Go 节点管理同一主机、此资产缺少 HTTPS 主控时，先在资产或主控登记处核对归属。单独一个主控编号不足以判断这台主机使用 Salt。
4. 保存后点击「检查应答」。平台对这条绑定取得短期本地票据，再向对应主控查询固定的 `test.ping`。「已应答」来自指定 Minion 的布尔回执；主控无应答、连接或认证失败会分别显示。切换环境后重新加载该环境的记录。
5. 编辑或解除前应核对主机和 Minion。其他管理员已更改绑定时，这次操作会提示刷新。「解除」只移除平台内的关联，主机及已安装的软件继续由原有流程管理。

## 绑定接口和票据

绑定接口为 `/liveops/system/api/saltMasterConfig/minionBindings`。携带当前本地会话，以及 `X-LiveOps-Environment` 环境编号。读写均校验该环境的管理员成员关系。系统接口成功回包为 `{"status":"0000","code":"200","data":...}`。业务拒绝可返回 HTTP 200、`status="1001"`、`code="201"` 和 `message`，调用方应检查业务码。缺少环境权限时返回 HTTP 403。

| 请求 | 用途与回包 |
|---|---|
| `GET` | `data.list` 中每行有 `assetId,hostName,hostIp,masterId,masterIp,minionId,bindingVersion`。 |
| `GET ?host=<精确主机名或地址>` | 回读当前资产、候选 `masters`、`canBind` 和已有的 `binding`。无法绑定时通过 `reason` 说明原因。 |
| `PUT` | 正文含 `assetId,masterId,minionId`。新建时传 `expectedVersion:""`，编辑时传所读版本；相同内容重复保存可沿用该版本。批量迁入使用 `{"bindings":[...]}`，每批 1–32 条，同一事务提交，任一行失败则整批回滚。 |
| `DELETE` | 传 `assetId` 及所读 `expectedVersion`。解除后旧票据不能跟随之后重新登记的同名节点。 |

例如，资产 `host-es-01` 对应 CMDB 主机 `es-01`，由登记编号 7 管理，真实 Minion ID 为 `es-01.internal`。绑定的正文为 `{"assetId":"host-es-01","masterId":7,"minionId":"es-01.internal","expectedVersion":""}`。具备环境操作权限的调用方可在同一会话、同一环境按以下顺序读取应答。

| 顺序 | 请求及判断 |
|---|---|
| 1 | `POST /liveops/opsSalt/api/salt/login`，正文 `{"type":"salt","hostList":["es-01"]}`。设置页另传当前行的 `expectedBindingVersion`。成功后从 `return[0].token` 读取 120 秒本地票据。 |
| 2 | `POST /liveops/opsSalt/api/salt`，以 `X-Auth-Token` 携带上一步的本地票据，正文 `{"type":"salt","client":"local","fun":"test.ping","tgt":["es-01"]}`。在成功回包的 `data[0]["es-01"]` 读取布尔值。上游 ID 由平台从已确认的绑定取得。 |
| 3 | 401 时在当前本地会话重新申请票据。绑定或主控修订已经改变时重新读取记录。502 表示本次外部查询有未确认项，多主机查询可在 `data[0]` 取得已经确认的部分。 |

v91 迁移在每个环境的业务库中建立 `liveops_salt_minion_bindings`。主键为应用与资产编号，同一应用内一个主控上的同一 Minion 只能归属一个资产。主控删除会级联解除其绑定。登记、登录与执行时都会核对环境、应用和资产；主控配置修订或归属版本变化会使旧授权失效。空或缺失的 `hostList` 保留本地 Go 节点兼容用法，外部仅纳入当时已确认的绑定，超过 32 项时须分批指定主机。后台不根据资产 `pip` 自动给现有主机发放外部权限。

## 上游认证与旧站点

Go 按环境保管主控凭据和缓存。Salt 使用主控登记的 eauth 模块，本次验收使用 PAM。Go 解析上游 `return[0].token` 和 `expire`，在过期前续期；同一主控修订的并发获取合并，收到 401 后仅对该主控重新登录并重试一次。返回给浏览器的本地票据只在当前会话、环境及授权范围有效。服务进程重启后重新申请。

使用原 Basement 直连接口的站点可通过服务配置 `LIVEOPS_AGENT_DIRECT_BASEMENT` 登记。键为本地环境编号，值含 `appId`、同源 HTTPS 的 `loginUrl` 和 `pingUrl`、`credentialFile`、`targets`。每项目标包含当前环境 CMDB 的 `assetId,hostName,hostIp` 以及实际 `minionId`。采用站点签发的凭据文件；服务进程须能读取该私有普通文件，轮换时原子替换。以下示例使用保留域名和文档地址。

~~~json
{"main":{"appId":"main","loginUrl":"https://basement.example.invalid/session","pingUrl":"https://basement.example.invalid/health","credentialFile":"/etc/liveops/basement-auth/main.auth","targets":[{"assetId":"host-es-01","hostName":"es-01","hostIp":"192.0.2.41","minionId":"es-01.internal"}]}}
~~~

使用发行包的 `scripts/local` 启动时，将示例所用私有文件放在 `${LIVEOPS_STATE_DIR:-.local}/basement-auth/main.auth`，由运行服务的账号持有，权限为 `0600`。启动器将该目录只读挂载到 `/etc/liveops/basement-auth`，同名文件原子替换后即可读取新值。站点使用私有 CA 时，将需要信任的公开 CA 证书（PEM）放在状态目录的 `site-ca/`。恢复到新机器时，由站点凭据管理方重新提供相应私有文件和 CA，再启动服务。

调用方选择 `type="basement"`。Go 直接向所登记登录路径提交 `auth`、`eauth="privetkey"`，从 `return[0].token` 取得站点票据。固定心跳向同源路径提交 `agents` 与预登记的 `requestURL`；仅采信上游状态为 0 且命中所选 Minion 的布尔值。验证覆盖原发布字节码、受信 HTTPS 协议端点、Go 和 PostgreSQL。专有站点的真实服务仍待现场回执。原启动预热以及其他旧作业函数各自记录在后台和操作清单中。

## 开发定位和兼容范围

`internal/legacysystem/master_config.go` 的 `masterOperation` 按动作分派，`saveMaster` 处理保存和修订，`probeMasters` 逐条取用本环境凭据，`masterOnline` 发出登录请求。存储表为环境自己的 `liveops_master_configs`。凭据的加密标识包含环境与记录编号。同一编号在另一环境下独立解析。平台源的原连接检查沿 `internal/platform/original_agent_api_compat.go` 查到已经登记的主控，再调用 `legacysystem.ProbeRegisteredMaster`。

原运维入口由 `internal/platform/original_agent_api.go` 和 `original_salt_external.go` 处理本地会话及授权范围；`internal/legacysystem/salt_bindings.go` 处理 CMDB、主控与 Minion 绑定；`salt_backend.go` 负责向登记的主控取票并查询。Basement 直连配置、作用域和 HTTPS 合同分别在 `internal/platform/direct_basement_config.go`、`direct_basement.go`、`direct_basement_wire.go`。归属页在 `ui/src/salt-minions.jsx`。[登录和心跳逐方法对照](异步追溯/Salt登录与心跳逐方法.tsv) · [旧节点运维入口](旧节点运维入口.md) · [主控登记逐方法](异步追溯/Salt主节点登记逐方法.tsv)

真实 Salt 3008.6 和 Go 的混合查询中，外部 Minion 应答为真，离线 Go 节点为假。用测试中继使一次请求携带已拒绝的上游票据后，真实 salt-api 依次返回心跳 401、重登录 200、再次心跳 200。第二环境使用相同主控编号和不同凭据时获得独立结果。浏览器分别以桌面和手机视口复验了登记、应答、编辑、失效版本拒绝、解除及只读成员限制。[分项回执](异步追溯/Salt登录与心跳回执.json)

## 登记文件的异步作业

在系统管理的 Minion 归属行打开“配置文件”，按主机登记主控文件、目标路径和 SHA-256。分发后可在同一页通过本地作业号查询逐主机回执。[文件分发与作业回查](Salt文件分发与作业回查.md)

## 登记文件操作所需的主控能力

固定当前环境的主控 HTTPS 连接与 Minion 归属后，管理员登记 `salt://file/` 源、`/liveops/files/` 目标及批准 SHA-256。面向该 Minion 和固定路径授权 `file.stats`、必要的 `file.readdir`、`cp.hash_file`、`cp.get_file`、`file.copy` 和相应的 `jobs.lookup_jid`。Go 向原工作流提供 `file.file_exists` 字符串布尔回执，证据不足返回 HTTP 502。

`file.copy` 只接受同一登记目标的时间戳版本。Salt 复制可覆盖已有普通文件，管理目录及文件由受信写入者维护，Go 序列化登记目标上的备份和分发。丢失备份回包时只按原版本和持久化旧 SHA-256 重验。运行依赖为 Go、PostgreSQL、已有 Salt 主控及 Minion。Java 8 用于独立原版契约回放。[开发及离线复验](Salt文件分发与作业回查.md) · [原发送与备份逐方法](异步追溯/Salt发送存在性与备份逐方法.tsv)
