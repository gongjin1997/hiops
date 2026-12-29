package observe

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/store"
)

// The scheduler can tick twice in one minute. The last sample is authoritative.
// Use the same denominator and heartbeat boundary as ProjectOverview.
func (s *Service) sampleOnlineNodes(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `WITH expired AS (
 DELETE FROM observe_node_minute_stats WHERE minute<now()-interval '8 days'
 )
 INSERT INTO observe_node_minute_stats(environment_id,minute,online,nodes)
 SELECT p.id,date_trunc('minute',now()),
 count(n.id) FILTER (WHERE `+hostref.AgentResponding("n")+`), count(n.id)
 FROM env_environments p JOIN node_agents n ON n.environment_id=p.id AND NOT `+hostref.NodeRetired("n")+`
 WHERE p.deleted_at IS NULL GROUP BY p.id
 ON CONFLICT(environment_id,minute) DO UPDATE SET online=EXCLUDED.online,nodes=EXCLUDED.nodes`)
	return err
}

type NodeOnlinePoint struct {
	Hour       time.Time `json:"hour"`
	OnlineRate float64   `json:"onlineRate"`
	Samples    int64     `json:"samples"`
}

// 以实际采样的节点数加权。缺少可采样节点的时段不能按全离线处理。
func nodeTimeline(ctx context.Context, tx *sql.Tx, project string, hours int) ([]NodeOnlinePoint, error) {
	return store.Rows(ctx, tx, func(r *sql.Rows, p *NodeOnlinePoint) error {
		return r.Scan(&p.Hour, &p.OnlineRate, &p.Samples)
	}, `SELECT date_trunc('hour',minute,'UTC'),round(100.0*sum(online)/sum(nodes),2),count(*)
 FROM observe_node_minute_stats `+metricWindow+` AND nodes>0 GROUP BY 1 ORDER BY 1`, project, hours)
}
