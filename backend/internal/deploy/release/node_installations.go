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

const nodeAvailability = `n.blocked_reason,
 coalesce(n.retired_at IS NULL AND h.lifecycle='maintenance',false)`

var nodeListColumns = `SELECT n.id,n.environment_id,n.name,n.address,n.last_seen,n.disabled_at,coalesce(n.reported_version,''),
 (n.blocked_reason='' AND ` + hostref.LockedHeartbeat("n") + `),` + hostref.NodeRetired("n") + `,` + nodeAvailability

const nodeListFrom = ` FROM release_nodes n LEFT JOIN cmdb_hosts h ON h.environment_id=n.environment_id AND h.id=n.host_asset_id AND h.deleted_at IS NULL`

// 批量查询只需要维护中的关联，让数据库在连接前先筛掉其他主机。
const nodeMaintenanceFrom = nodeListFrom + ` AND h.lifecycle='maintenance'`

// 只有节点详情才需要主机链接，环境列表和发布候选都不展开主机资料。
var nodeDetailQuery = nodeListColumns + `,coalesce(link.id,''),coalesce(link.name,'')` + nodeListFrom + `
 LEFT JOIN LATERAL (
  SELECT h.id,h.name WHERE n.id=(SELECT id FROM (` + hostref.NodeForHost + `) picked)
 ) link ON true
 WHERE n.environment_id=$1 AND n.id=$2`

// 有历史但未能确认当前安装时显示“未知”，从未登记的节点单独标记。
var nodeInstallationQuery = `WITH recorded AS (
 SELECT DISTINCT t.node_id FROM release_records r JOIN release_tasks t ON t.release_id=r.id
 WHERE r.environment_id=$1 AND r.application=$2
)
` + nodeListColumns + `,
 hist.node_id IS NOT NULL OR EXISTS(SELECT FROM release_installations WHERE node_id=n.id AND application=$2),
 coalesce(i.release_id,''),coalesce(i.task_id,''),coalesce(i.operation,''),
 coalesce(i.artifact_id,''),coalesce(i.artifact_name,''),coalesce(i.artifact_version,''),
 coalesce(i.previous_artifact_id,''),coalesce(i.previous_artifact_version,'')` + nodeMaintenanceFrom + `
LEFT JOIN recorded hist ON hist.node_id=n.id
LEFT JOIN release_current_installations i ON i.node_id=n.id AND i.environment_id=n.environment_id AND i.application=$2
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
		var x *nodeInstallation
		var recorded, retired bool
		cols := []any{&retired, &n.ReleaseBlockedReason, &n.Maintenance}
		if application != "" {
			x = &nodeInstallation{}
			cols = append(cols, &recorded, &x.ReleaseID, &x.TaskID, &x.Operation, &x.ArtifactID, &x.ArtifactName, &x.ArtifactVersion, &x.PreviousArtifactID, &x.PreviousArtifactVersion)
		} else if nodeID != "" {
			cols = append(cols, &n.HostID, &n.HostName)
		}
		if err := n.scan(row, cols...); err != nil {
			return err
		}
		if retired {
			n.Status = "offline"
		}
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
