package hostref

import "hiops/internal/agentproto"

// AgentResponding 判断已完成接入、启用的节点是否在两分钟内应答。
// 以数据库事务时间为准，让同一快照中的总数与明细使用同一时点，排除未来时间。
// 需要显示退役状态的列表单独取 NodeRetired，其余调用方用 NodeOnline。
func AgentResponding(alias string) string {
	return "(" + alias + ".disabled_at IS NULL AND " + alias + ".token_hash<>'' AND coalesce(" +
		alias + ".last_seen BETWEEN now()-" + agentproto.OnlineWindowSQL + " AND now(),false))"
}

// NodeOnline 排除新旧台账已退役的节点。
func NodeOnline(alias string) string {
	return "(" + AgentResponding(alias) + " AND NOT " + NodeRetired(alias) + ")"
}

// NodeStale 只报曾上报且确已超时的在用节点。首次上报前不产生掉线事件。
func NodeStale(alias string) string {
	return "(" + alias + ".disabled_at IS NULL AND " + alias + ".token_hash<>'' AND " +
		alias + ".last_seen IS NOT NULL AND " + alias + ".last_seen<now()-" + agentproto.OnlineWindowSQL + " AND NOT " + NodeRetired(alias) + ")"
}
