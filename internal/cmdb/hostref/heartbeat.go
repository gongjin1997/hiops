package hostref

import "hiops/internal/agentproto"

// AgentResponding 判断已完成接入、启用的节点是否在两分钟内应答。
// 节点可能在 BEGIN 与第一条查询之间上报，按查询时间判断，不能把新心跳当成未来时间。
// 需要显示退役状态的列表单独取 NodeRetired，其余调用方用 NodeOnline。
func AgentResponding(alias string) string {
	return AgentRespondingAt(alias, "statement_timestamp()")
}

// AgentRespondingAt 让同一快照中的后续明细查询沿用统计查询的时点。
// at 只能是固定 SQL 表达式或绑定参数占位符。
func AgentRespondingAt(alias, at string) string {
	return "(" + alias + ".disabled_at IS NULL AND " + alias + ".token_hash<>'' AND " + heartbeat(alias, at) + ")"
}

// LockedHeartbeat 只给已经核对接入状态并锁住节点的派发事务用。
// 锁等待期间节点可能刚上报过心跳，所以要按本条查询的时间核对。
func LockedHeartbeat(alias string) string {
	return heartbeat(alias, "statement_timestamp()")
}

func heartbeat(alias, at string) string {
	return "coalesce(" + alias + ".last_seen BETWEEN " + at + "-" + agentproto.OnlineWindowSQL + " AND " + at + ",false)"
}

// NodeOnline 排除新旧台账已退役的节点。
func NodeOnline(alias string) string {
	return "(" + AgentResponding(alias) + " AND NOT " + NodeRetired(alias) + ")"
}

// NodeStale 只报曾上报且确已超时的在用节点。首次上报前不产生掉线事件。
func NodeStale(alias string) string {
	return "(" + alias + ".disabled_at IS NULL AND " + alias + ".token_hash<>'' AND " +
		alias + ".last_seen IS NOT NULL AND " + alias + ".last_seen<statement_timestamp()-" + agentproto.OnlineWindowSQL + " AND NOT " + NodeRetired(alias) + ")"
}
