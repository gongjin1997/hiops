package k8s

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

// PlanRevision contains only the adopted content and the number of
// pending proposals. A unique index permits one active row per service.
type PlanRevision struct {
	ID, Content string
	Pending     int
}

func PlanRevisionsTx(ctx context.Context, tx *sql.Tx, envID string, services []string) (map[string]PlanRevision, error) {
	rows, err := tx.QueryContext(ctx, `SELECT service_name,
 coalesce(max(id) FILTER (WHERE status='active'),''),
 coalesce(max(content) FILTER (WHERE status='active'),''),
 count(*) FILTER (WHERE status='pending')
 FROM delivery_k8s_manifest_revisions
 WHERE environment_id=$1 AND service_name=ANY($2) AND status IN ('active','pending')
 GROUP BY service_name`, envID, pq.Array(services))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]PlanRevision, len(services))
	for rows.Next() {
		var name string
		var rev PlanRevision
		if err := rows.Scan(&name, &rev.ID, &rev.Content, &rev.Pending); err != nil {
			return nil, err
		}
		result[name] = rev
	}
	return result, rows.Err()
}
