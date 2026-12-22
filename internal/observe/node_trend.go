package observe

import (
	"context"
	"database/sql"
	"encoding/json"

	"hiops/internal/agentproto"
	"hiops/internal/store"
)

// NodeTrendSchema stores aggregate observations, never individual heartbeats.
const NodeTrendSchema = `
CREATE TABLE IF NOT EXISTS observe_node_minute_stats (
 project_id text NOT NULL REFERENCES env_environments(id) ON DELETE CASCADE,
 minute timestamptz NOT NULL,
 online bigint NOT NULL,
 nodes bigint NOT NULL,
 PRIMARY KEY (project_id, minute)
);
CREATE INDEX IF NOT EXISTS observe_node_minute_retention ON observe_node_minute_stats(minute);
`

// The scheduler can tick twice in one minute. The last sample is authoritative.
// Use the same denominator and heartbeat boundary as ProjectOverview.
func (s *Service) sampleOnlineNodes(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `WITH expired AS (
 DELETE FROM observe_node_minute_stats WHERE minute<now()-interval '8 days'
 )
 INSERT INTO observe_node_minute_stats(project_id,minute,online,nodes)
 SELECT p.id,date_trunc('minute',now()),
 count(n.id) FILTER (WHERE n.disabled_at IS NULL AND n.last_seen>=now()-`+agentproto.OnlineWindowSQL+`), count(n.id)
 FROM env_environments p JOIN node_agents n ON n.project_id=p.id AND n.retired_at IS NULL
 WHERE p.deleted_at IS NULL GROUP BY p.id
 ON CONFLICT(project_id,minute) DO UPDATE SET online=EXCLUDED.online,nodes=EXCLUDED.nodes`)
	return err
}

// Rates are weighted by the number of observed nodes, never inferred from
// today's last_seen. Missing samples are not counted as downtime.
func nodeTimeline(ctx context.Context, tx *sql.Tx, project string, hours int) ([]json.RawMessage, error) {
	return store.ProjectRows(ctx, tx, `SELECT date_trunc('hour', minute, 'UTC') AS hour,
 round(100.0*sum(online)/NULLIF(sum(nodes),0),2) AS "onlineRate",count(*) AS samples
 FROM observe_node_minute_stats WHERE project_id=$1 AND minute>date_trunc('minute',now())-($2::integer*interval '1 hour')
 AND minute<=now() GROUP BY 1 ORDER BY 1`, project, hours)
}
