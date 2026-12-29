package release

import (
	"context"
	"database/sql"
	"strings"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/store"
)

type nodeInstallation struct {
	Application             string `json:"application"`
	State                   string `json:"state"`
	ReleaseID               string `json:"releaseId,omitempty"`
	TaskID                  string `json:"taskId,omitempty"`
	Operation               string `json:"operation,omitempty"`
	ArtifactID              string `json:"artifactId,omitempty"`
	ArtifactName            string `json:"artifactName,omitempty"`
	ArtifactVersion         string `json:"artifactVersion,omitempty"`
	PreviousArtifactID      string `json:"previousArtifactId,omitempty"`
	PreviousArtifactVersion string `json:"previousArtifactVersion,omitempty"`
}

var nodeAvailability = hostref.NodeRetired("n") + `,n.token_hash='',
 coalesce(n.retired_at IS NULL AND h.lifecycle='maintenance',false)`

var nodeListColumns = `SELECT n.id,n.environment_id,n.name,n.address,n.last_seen,n.disabled_at,coalesce(n.reported_version,''),
 ` + hostref.AgentResponding("n") + `,` + nodeAvailability

const nodeListFrom = ` FROM node_agents n LEFT JOIN cmdb_hosts h ON h.id=n.host_asset_id AND h.deleted_at IS NULL`

// 批量查询只需要维护中的关联，让数据库在连接前先筛掉其他主机。
const nodeMaintenanceFrom = nodeListFrom + ` AND h.lifecycle='maintenance'`

// 只有节点详情才需要主机链接，环境列表和发布候选都不展开主机资料。
var nodeDetailQuery = nodeListColumns + `,coalesce(link.id,''),coalesce(link.name,'')` + nodeListFrom + `
 LEFT JOIN LATERAL (
  SELECT h.id,h.name WHERE n.id=(SELECT id FROM (` + hostref.NodeForHost + `) picked)
 ) link ON true
 WHERE n.environment_id=$1 AND n.id=$2`

// The installation row is authoritative. History can invalidate a stale
// pointer, but cannot establish a version. A later definite failure does
// not replace a confirmed installation. Each task joins at most one node.
var nodeInstallationQuery = `WITH history AS (
 SELECT t.node_id,max(t.queue_seq) FILTER (
   WHERE t.status='succeeded' OR t.result_uncertain) AS last_evidence
 FROM release_records r JOIN release_tasks t ON t.release_id=r.id
 WHERE r.environment_id=$1 AND r.application=$2
 GROUP BY t.node_id
)
` + nodeListColumns + `,
 i.node_id IS NOT NULL OR hist.node_id IS NOT NULL,
 coalesce(r.id,''),coalesce(t.id,''),coalesce(r.operation,''),
 coalesce(r.artifact_id,''),coalesce(r.artifact_name,''),coalesce(r.artifact_version,''),
 coalesce(prev.artifact_id,''),coalesce(prev.artifact_version,'')` + nodeMaintenanceFrom + `
LEFT JOIN history hist ON hist.node_id=n.id
LEFT JOIN release_installations i ON i.node_id=n.id AND i.application=$2
LEFT JOIN release_records r ON r.id=i.release_id AND r.environment_id=n.environment_id AND r.application=i.application
LEFT JOIN release_tasks t ON t.id=i.task_id AND t.release_id=r.id AND t.node_id=n.id
 AND t.queue_seq=i.queue_seq AND t.status='succeeded' AND NOT t.result_uncertain
 AND hist.last_evidence=i.queue_seq
LEFT JOIN release_records prev ON prev.id=t.previous_release_id AND prev.environment_id=n.environment_id
 AND prev.application=i.application
 AND EXISTS (SELECT 1 FROM release_tasks prior WHERE prior.release_id=prev.id AND prior.node_id=n.id
   AND prior.status='succeeded' AND NOT prior.result_uncertain AND prior.queue_seq<t.queue_seq)
WHERE n.environment_id=$1
ORDER BY n.name,n.id`

func readCatalogNodes(ctx context.Context, tx *sql.Tx, env, application, nodeID string) ([]CatalogNode, error) {
	query, args := nodeListColumns+nodeMaintenanceFrom+` WHERE n.environment_id=$1 ORDER BY n.name,n.id`, []any{env}
	if application != "" {
		query, args = nodeInstallationQuery, append(args, application)
	} else if nodeID != "" {
		query, args = nodeDetailQuery, append(args, nodeID)
	}
	return store.Rows(ctx, tx, func(row *sql.Rows, n *CatalogNode) error {
		var st releaseNodeState
		var x *nodeInstallation
		var recorded bool
		cols := []any{&st.retired, &st.pending, &n.Maintenance}
		if application != "" {
			x = &nodeInstallation{}
			cols = append(cols, &recorded, &x.ReleaseID, &x.TaskID, &x.Operation, &x.ArtifactID, &x.ArtifactName, &x.ArtifactVersion, &x.PreviousArtifactID, &x.PreviousArtifactVersion)
		} else if nodeID != "" {
			cols = append(cols, &n.HostID, &n.HostName)
		}
		if err := n.scan(row, cols...); err != nil {
			return err
		}
		st.disabled = n.DisabledAt != nil
		if st.retired {
			n.Status = "offline"
		}
		n.ReleaseBlockedReason = st.unavailable()
		if x != nil {
			n.Installation = x.evidence(application, n.ReleaseBlockedReason != "", recorded)
		}
		return nil
	}, query, args...)
}

func (x nodeInstallation) evidence(application string, unavailable, recorded bool) *nodeInstallation {
	state := "known"
	switch {
	case unavailable:
		state = "unavailable"
	case !recorded:
		state = "unregistered"
	case x.TaskID == "" || x.ReleaseID == "" || strings.TrimSpace(x.ArtifactID) == "" || strings.TrimSpace(x.ArtifactVersion) == "":
		state = "unknown"
	}
	if state != "known" {
		x = nodeInstallation{}
	}
	if strings.TrimSpace(x.PreviousArtifactID) == "" || strings.TrimSpace(x.PreviousArtifactVersion) == "" {
		x.PreviousArtifactID, x.PreviousArtifactVersion = "", ""
	}
	x.Application, x.State = application, state
	return &x
}
