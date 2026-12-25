package release

import (
	"net/http"
	"strings"

	"hiops/internal/httpx"
)

// Only the opt-in catalog read includes installation evidence. The existing
// node detail, enrollment and credential responses do not carry this data.
type nodeWithInstallation struct {
	CatalogNode
	Installation nodeInstallation `json:"installation"`
}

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
const nodeInstallationQuery = `WITH history AS (
 SELECT t.node_id,r.environment,max(t.queue_seq) FILTER (
   WHERE t.status='succeeded' OR t.result_uncertain) AS last_evidence
 FROM release_records r JOIN release_tasks t ON t.release_id=r.id
 WHERE r.project_id=$1 AND r.application=$2 AND ($3='' OR r.environment=$3)
 GROUP BY t.node_id,r.environment
)
SELECT n.id,n.project_id,n.name,n.environment,n.address,n.last_seen,n.disabled_at,coalesce(n.reported_version,''),
 n.retired_at IS NOT NULL OR n.token_hash='' OR EXISTS (
   SELECT 1 FROM cmdb_inventory_assets a WHERE a.project_id=n.project_id AND a.node_id=n.id AND a.retired_at IS NOT NULL),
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

func (s *Service) listNodeInstallations(w http.ResponseWriter, r *http.Request, application, target string) {
	w.Header().Set("Cache-Control", "private, no-store")
	rows, err := s.DB.QueryContext(r.Context(), nodeInstallationQuery, r.PathValue("project"), application, target)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := []nodeWithInstallation{}
	for rows.Next() {
		var unavailable, recorded bool
		var x nodeInstallation
		n, err := scanCatalogNode(rows, &unavailable, &recorded, &x.ReleaseID, &x.TaskID, &x.Operation,
			&x.ArtifactID, &x.ArtifactName, &x.ArtifactVersion, &x.PreviousArtifactID, &x.PreviousArtifactVersion)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		state := "known"
		switch {
		case unavailable || n.DisabledAt != nil:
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
		items = append(items, nodeWithInstallation{CatalogNode: n, Installation: x})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CatalogItems[nodeWithInstallation]{Items: items})
}
