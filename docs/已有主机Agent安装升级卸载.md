# 已登记 Linux 主机的 Agent 安装、升级与卸载

这里维护的是部署平台自己的 Go Agent。操作系统已经存在。给这台主机部署 Elasticsearch 或业务二进制时，请进入「系统管理 → 主机软件」。应用软件和平台 Agent 各自记录发布版本与结果。[已有主机软件安装](已有主机软件安装.md)

## 原入口与 Go 分工

原 Agent 列表的安装、升级和卸载均使用 POST。基础网关前缀为 `/liveops/foundation/api`，原页面使用 `/liveops/agent-platform/api`。两个前缀使用同一业务处理函数。建立环境会话后，以本环境原目录的 `agentId` 选定主机。操作者、环境及实际执行节点由服务端核验。首次登记现有主机和签发凭证见[已有主机首次接入](已有主机首次接入.md)。

| 操作 | 在已有主机执行 | 如何核验结果 |
|---|---|---|
| `/agent/install` | 监督器安装并启动已登记的 Agent 候选程序。 | 确认本次启动回执后，目录写在线，原日志写成功。成功安装触发同环境 CMDB 收件。重复处理同一份回执时，资产和上报记录须保持唯一。 |
| `/agent/upgrade` | 监督器尝试切换到选定版本，失败时执行回退。 | 成功使用已确认的运行版本。失败且已证实回退时，原日志显示本次升级失败，目录显示实际恢复的版本。 |
| `/agent/uninstall` | 监督器停止 Agent 并移出活动程序。 | 核验卸载回执后，原目录写离线并保留最后确认的版本，日志写成功。 |

## 一次作业如何回到原目录

1. 原 HTTP 分派位于 `internal/legacyagent/lifecycle.go` 的 `Service.lifecycle`。地址、主机名及目录编号必须指向本环境有权维护的已登记主机。
2. `internal/platform/node_agent_maintenance.go` 的 `queueDirectoryAgentMaintenance` 将原目录和操作日志与监督器作业关联。`relay_node_agent_installs` 保存节点作业，`relay_legacy_agent_maintenance` 保存业务关联，`ap_operate_log_t` 保存原页面可查的操作结果。同一动作同时重复点击时复用在途作业。
3. 监督器领取后，原目录继续显示最后一次确认的状态和版本。收到回执时再次核对作业、主机凭据和目录关联。在同一数据库事务中写作业结案、原目录和原日志。写日志失败时整个事务回滚，允许同一回执重放。
4. 作业执行期间节点凭据轮换或原目录改绑时，已失效的回执无法覆盖新的目录关系。无法确认的结果保留为待核对。排查时先读同一作业的原日志，再读当前环境的 Agent 详情和实际资产。

## 从源码复验

在独立的 Linux 测试环境使用 PostgreSQL，将 `LIVEOPS_TEST_DATABASE_URL` 指向隔离测试库。以下命令分别覆盖原业务事务和实际监督器进程。测试输出需要列出两个用例的 PASS。

```sh
go test -race -count=1 -v ./internal/platform   -run '^(TestLegacyAgentMaintenanceDirectoryReceiptsPostgres|TestNodeSupervisorInstallsUpgradesRollsBackPostgres)$'
```

已使用标准备份和恢复入口在隔离 PostgreSQL 16 中核对两个环境的 38 条作业。尚未领取的安装、升级和卸载作业及其原日志标记为 expired。已领取且缺少最终回执的作业标记为 unknown，旧租约失效。已完成作业保留已确认结果，节点目录和 CMDB 资产保持原有事实。二次独立恢复后结果相同，v89 备份可恢复并启动 v90。

原三个 HTTP 控制器方法及 11 个服务方法的请求字段、分支、写入和源码行号见[Agent 安装升级卸载逐方法对照](异步追溯/Agent安装升级卸载逐方法.tsv)。
