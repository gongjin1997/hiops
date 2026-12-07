package platform

import (
	"context"
	"database/sql"
	"fmt"

	"liveops/internal/legacyappmodel"
)

// An imported order that finished computing in an older release may never be
// polled again. Restore its number while the installation startup lock is held,
// before accepting any order in the root or an independently stored environment.
func (s *Server) reservePriorCSBOrders(ctx context.Context, tx *sql.Tx, installed string, sites map[string]*legacyappmodel.CSBOrderReader) error {
	var base string
	if err := tx.QueryRowContext(ctx, "SELECT current_schema()").Scan(&base); err != nil {
		return err
	}
	type scope struct{ environment, namespace string }
	scopes := []scope{{installed, base}}
	rows, err := tx.QueryContext(ctx, `SELECT environment_id,namespace FROM liveops_environment_storage
 WHERE to_regclass(format('%I.liveops_deployment_doc',namespace)) IS NOT NULL ORDER BY environment_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var next scope
		if err := rows.Scan(&next.environment, &next.namespace); err != nil {
			return err
		}
		if next.environment == installed && next.namespace == base {
			continue
		}
		if next.namespace != environmentNamespace(base, next.environment) {
			return fmt.Errorf("环境业务表登记不一致")
		}
		scopes = append(scopes, next)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, scope := range scopes {
		if err := legacyappmodel.RestoreCSBOrderOwners(ctx, tx, scope.environment, scope.namespace, sites); err != nil {
			return err
		}
	}
	return nil
}
