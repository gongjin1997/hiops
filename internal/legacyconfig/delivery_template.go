package legacyconfig

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"liveops/internal/iacprovider"
	"liveops/internal/legacymodel"
)

// ImportDeliveryTemplate records an IaC template in the same model and history tables as system configuration.
func ImportDeliveryTemplate(ctx context.Context, tx *sql.Tx, app, actor, name, description, detail string) (id, version, prior string, err error) {
	if !metadataName.MatchString(name) || javaStringLength(name) > 255 || javaStringLength(description) > 255 {
		return "", "", "", errors.New("模板名称或说明无效")
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(17461403)"); err != nil {
		return
	}
	const source = "iac"
	err = tx.QueryRowContext(ctx, "SELECT id,version FROM config_model WHERE app_id=$1 AND lower(name)=lower($2) AND source=$3 ORDER BY id LIMIT 1 FOR UPDATE", app, name, source).Scan(&id, &prior)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	version, err = iacprovider.NextTemplateVersion(prior)
	if err != nil {
		return
	}
	if id == "" {
		id, err = legacymodel.NewID()
		if err != nil {
			return
		}
		now := time.Now().UTC()
		record := modelObject{"id": id, "app_id": app, "name": name, "version": version, "source": source, "description": description, "created_by": actor, "created_time": now, "last_updated_by": actor, "last_updated_time": now}
		if err = modelSnapshot(ctx, tx, "config_model", record, ""); err != nil {
			return
		}
	}
	err = updateModelWithHistory(ctx, tx, app, id, name, version, source, &description, &detail, actor, true)
	return
}
