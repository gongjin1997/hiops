package platform

import (
	"context"
	"database/sql"
	"errors"

	"liveops/internal/legacycmdb"
)

func (s *Server) withEnrollmentAsset(ctx context.Context, tx *sql.Tx, binding *enrollmentBinding, name, address string, observe bool) error {
	expectedApp := binding.project
	if binding.project == s.legacyProject() {
		expectedApp = s.legacyAppID()
	}
	if binding.app != expectedApp {
		return &releaseError{409, "首次接入审批的环境应用已变更"}
	}
	check := func() error {
		id, err := legacycmdb.BindHostEnrollmentAsset(ctx, tx, binding.app, name, address)
		if errors.Is(err, legacycmdb.ErrHostEnrollmentAsset) || err == nil && binding.asset != "" && binding.asset != id {
			return &releaseError{409, "当前应用的主机资产不存在、身份不唯一或已经变更"}
		}
		if err != nil {
			return err
		}
		binding.asset = id
		if observe {
			return legacycmdb.MarkHostEnrollmentObserved(ctx, tx, binding.app, id, binding.actor)
		}
		return nil
	}
	if binding.project == s.legacyProject() {
		return check()
	}
	var namespace string
	if err := tx.QueryRowContext(ctx, "SELECT namespace FROM liveops_environment_storage WHERE environment_id=$1", binding.project).Scan(&namespace); err != nil {
		return err
	}
	return withEnvironmentTables(ctx, tx, namespace, check)
}
