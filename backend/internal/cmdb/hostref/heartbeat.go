package hostref

import "hiops/internal/agentproto"

// AgentResponding 判断已完成接入、启用的节点是否在两分钟内应答。
// 节点可能在 BEGIN 与第一条查询之间上报，按查询时间判断，不能把新心跳当成未来时间。
// 需要显示退役状态的列表单独取 NodeRetired，其余调用方用 NodeOnline。
func AgentResponding(alias string) string {
	return "(" + alias + ".disabled_at IS NULL AND " + alias + ".token_hash<>'' AND " + LockedHeartbeat(alias) + ")"
}

// LockedHeartbeat 只比较上报时间；节点身份、接入和启用状态由调用方核对。
// 事务等待行锁期间也可能刚收到上报，因此按本条语句的时间比较。
func LockedHeartbeat(alias string) string {
	return "coalesce(" + alias + ".last_seen BETWEEN statement_timestamp()-" + agentproto.OnlineWindowSQL + " AND statement_timestamp(),false)"
}

// NodeOnline 排除已退役的节点。
func NodeOnline(alias string) string {
	return "(" + AgentResponding(alias) + " AND NOT " + NodeRetired(alias) + ")"
}

// NodeStale 只报曾上报且确已超时的在用节点。首次上报前不产生掉线事件。
func NodeStale(alias string) string {
	return "(" + alias + ".disabled_at IS NULL AND " + alias + ".token_hash<>'' AND " +
		alias + ".last_seen IS NOT NULL AND " + alias + ".last_seen<statement_timestamp()-" + agentproto.OnlineWindowSQL + " AND NOT " + NodeRetired(alias) + ")"
}
