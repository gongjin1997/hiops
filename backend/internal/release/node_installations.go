package release

import (
	"context"
	"database/sql"
	"strings"

	"hiops/internal/cmdb/hostref"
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

// The installation row is authoritative. History can invalidate a stale
// pointer, but cannot establish a version. A later definite failure does
// not replace a confirmed installation. Each task joins at most one node.
var nodeInstallationQuery = `WITH history AS (
 SELECT t.node_id,r.environment,max(t.queue_seq) FILTER (
   WHERE t.status='succeeded' OR t.result_uncertain) AS last_evidence
 FROM release_records r JOIN release_tasks t ON t.release_id=r.id
 WHERE r.project_id=$1 AND r.application=$2 AND ($3='' OR r.environment=$3)
 GROUP BY t.node_id,r.environment
)
SELECT n.id,n.project_id,n.name,n.environment,n.address,n.last_seen,n.disabled_at,coalesce(n.reported_version,''),
 ` + hostref.AgentResponding("n") + `,` + hostref.NodeRetired("n") + `,n.token_hash='',
 i.node_id IS NOT NULL OR h.node_id IS NOT NULL,
 coalesce(r.id,''),coalesce(t.id,''),coalesce(r.operation,''),
 coalesce(r.artifact_id,''),coalesce(r.artifact_name,''),coalesce(r.artifact_version,''),
 coalesce(prev.artifact_id,''),coalesce(prev.artifact_version,'')
FROM node_agents n
LEFT JOIN history h ON h.node_id=n.id AND h.environment=n.environment
LEFT JOIN release_installations i ON i.node_id=n.id AND i.environment=n.environment AND i.application=$2
LEFT JOIN release_records r ON r.id=i.release_id AND r.project_id=n.project_id
 AND r.environment=n.environment AND r.application=i.application
LEFT JOIN release_tasks t ON t.id=i.task_id AND t.release_id=r.id AND t.node_id=n.id
 AND t.queue_seq=i.queue_seq AND t.status='succeeded' AND NOT t.result_uncertain
 AND h.last_evidence=i.queue_seq
LEFT JOIN release_records prev ON prev.id=t.previous_release_id AND prev.project_id=n.project_id
 AND prev.environment=n.environment AND prev.application=i.application
 AND EXISTS (SELECT 1 FROM release_tasks prior WHERE prior.release_id=prev.id AND prior.node_id=n.id
   AND prior.status='succeeded' AND NOT prior.result_uncertain AND prior.queue_seq<t.queue_seq)
WHERE n.project_id=$1 AND ($3='' OR n.environment=$3)
ORDER BY n.environment,n.name,n.id`

// The candidate list and installation history use the same snapshot and the
// same eligibility check. Maintenance is independent of online status.
func readCatalogNodes(ctx context.Context, tx *sql.Tx, project, application, target string) ([]CatalogNode, error) {
	var rows *sql.Rows
	var err error
	if application == "" {
		rows, err = tx.QueryContext(ctx, `SELECT `+catalogNodeColumns+`,`+hostref.NodeRetired("node_agents")+`,token_hash='' FROM node_agents
 WHERE project_id=$1 AND ($2='' OR environment=$2) ORDER BY environment,name,id`, project, target)
	} else {
		rows, err = tx.QueryContext(ctx, nodeInstallationQuery, project, application, target)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]CatalogNode, 0)
	var ids []string
	for rows.Next() {
		var st releaseNodeState
		var recorded bool
		var x nodeInstallation
		cols := []any{&st.retired, &st.pending}
		if application != "" {
			cols = append(cols, &recorded, &x.ReleaseID, &x.TaskID, &x.Operation, &x.ArtifactID, &x.ArtifactName, &x.ArtifactVersion, &x.PreviousArtifactID, &x.PreviousArtifactVersion)
		}
		n, err := scanCatalogNode(rows, cols...)
		if err != nil {
			return nil, err
		}
		st.disabled = n.DisabledAt != nil
		if st.retired {
			n.Status = "offline"
		}
		n.ReleaseBlockedReason = st.unavailable()
		if application != "" {
			n.Installation = x.evidence(application, n.ReleaseBlockedReason != "", recorded)
		}
		ids = append(ids, n.ID)
		items = append(items, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return items, nil
	}
	maintenance, err := hostref.MaintenanceNodes(ctx, tx, project, ids)
	if err != nil {
		return nil, err
	}
	if len(maintenance) > 0 {
		byID := make(map[string]bool, len(maintenance))
		for _, id := range maintenance {
			byID[id] = true
		}
		for i := range items {
			items[i].Maintenance = byID[items[i].ID]
		}
	}
	return items, nil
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
