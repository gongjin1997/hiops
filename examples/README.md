# 代码样例

这里的每个目录对应 2026-12-09 审计（历史存档见 `be28d717`：[2026-12-09-整改复审与P4-08至P4-10.txt](https://github.com/gongjin1997/hiops/blob/be28d717a4010a598d34a6efaa8c16ce31dea6ad/docs/refactor/审计/2026-12-09-整改复审与P4-08至P4-10.txt)、[2026-12-09-P3平替与P4P5整体评审.txt](https://github.com/gongjin1997/hiops/blob/be28d717a4010a598d34a6efaa8c16ce31dea6ad/docs/refactor/审计/2026-12-09-P3平替与P4P5整体评审.txt)）里的一项整改，用最小的可运行代码说明“应该怎么写”。

- **能编译、有测试**：`go build ./...`、`go vet ./...`、`go test ./...` 和 `scripts/ci` 都会带上它们，gofmt 也在 CI 的强制范围里，所以样例不会和规则脱节。
- **按新目录规范组织**：一个样例一个目录，源文件不超过 30 个；测试放在同级的 `test/` 目录，包名是 `<包名>_test`，只用导出的接口（黑盒测试）；数据库测试用 `internal/testkit.Postgres`，每个测试一个独立 schema，没设 `HIOPS_TEST_DATABASE_URL` 时跳过。规则见《docs/开发指南.md》「目录规则」。
- **不要直接引用**：产品代码不能 import `hiops/examples/...`。整改时把做法搬进对应的领域包，放在按业务拆分的子目录里（例如 `internal/deploy/sqlstep/`；出站防护放新的基础包 `internal/outbound/`，见《重构方案.md》3.2 节），测试照样放 `test/`。
- **用完即删**：对应整改通过复审后，删除该样例目录和下表中的一行，避免和正式实现两套并存。

| 样例 | 对应整改 | 要点 | 方案章节 |
|---|---|---|---|
| `outbound` | 问题 9（P2-02、P3-09）、问题 24（P4-13、P4-15） | 读取策略失败时沿用上次读到的策略，从未读到时按严格模式；按用途建客户端，登记的基础设施地址仅认平台级并只对自己的用途放行，用户填写的目标一律严格；拨号时检查解析后的地址；不走代理、不跟随跳转 | 3.9 |
| `protectedtarget` | 问题 10（P4-09） | 按实际部署的主机判定是否需要变更；请求里的目标名只用来核对，不符即拒绝；没有目标的主机按环境默认目标；动态目标/无主机模板 fail-closed；所有部署入口调用同一个判定函数 | 6.7 |
| `scheduler` | 问题 20、25、27（P4-16） | 任务存库，按租约领取（`FOR UPDATE SKIP LOCKED`），同类任务的领取串行以保证每环境并发数；尝试号作为 fencing token，租约被接管后旧执行者写不进结果；结果和完成在同一事务；调用外部系统前先记下请求编号，接手时发现编号就查询或标“待核对”，不重发；panic 隔离与对象级重试上限 | 3.8 |
| `retention` | 问题 14、23（P4-17） | 审计保留下限 180 天；分区预建（当月加后两个月）是独立的维护任务；整月删除分区先 `DETACH CONCURRENTLY` 带 `lock_timeout` 再写清理审计并 `DROP`；不分区的大表分批删除，每批一个短事务、一条记录 | 3.6 |
| `migration` | 问题 13、P4-12、P4-14 | 台账记录迁移的校验值，已执行的迁移不能改；升级测试按真实旧结构建库、带数据升级；转分区表时保留数据、序列和防改触发器；合并迁移删旧表前把冲突和丢弃的数据写进 `upgrade_leftovers` | 10.1 |

> 已于 2026-12-10 通过复审并随“用完即删”规则清理的样例：`urlrule`（问题 8）、`scriptapproval`（问题 7、12）、`keyring`（问题 11、P4-18）、`manifestdigest`（问题 15）、`sqlstep`（问题 16）。

问题 6（统一执行通道收口）没有样例：服务检查改为经 `internal/exec` 的 `Router.Dispatch` / `TxRouter.DispatchTx` 下发，并作为 `scheduler` 样例那样的调度任务执行，不要再写一套检查下发路径。

## 运行

```bash
umask 077
go test ./examples/...                                        # 不连数据库的部分
HIOPS_TEST_DATABASE_URL='postgres://…' go test ./examples/... # 全部（与 scripts/ci 相同）
```
