package cmdb

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/host"
)

type BasementAgent struct {
	ID, Name, Address string
}

// ReportBasementAgents atomically applies the verified cohort. The caller
// holds the application's catalog lock and the deployment authorization.
func ReportBasementAgents(ctx context.Context, tx *sql.Tx, app, actor string, agents []BasementAgent) error {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT basement_cmdb_report"); err != nil {
		return err
	}
	err := writeBasementAgents(ctx, tx, app, actor, agents)
	if err != nil {
		if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT basement_cmdb_report"); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
	}
	_, releaseErr := tx.ExecContext(ctx, "RELEASE SAVEPOINT basement_cmdb_report")
	return errors.Join(err, releaseErr)
}

func writeBasementAgents(ctx context.Context, tx *sql.Tx, app, actor string, agents []BasementAgent) error {
	for _, agent := range agents {
		id, err := IACInstallAsset(ctx, tx, app, agent.Name, agent.Address)
		if err != nil {
			return err
		}
		if id != agent.ID {
			return catalog.Invalid("批量主机资产绑定变更")
		}
		input := catalog.Doc{"status": true, "agent": true, "agent_status": "true"}
		if id != "" {
			input["id"] = id
			_, err = host.UpdateManagedHost(ctx, tx, app, actor, input, false)
		} else {
			input["host_name"], input["host_innerip"] = agent.Name, agent.Address
			_, err = host.SaveManagedHost(ctx, tx, app, actor, input)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
