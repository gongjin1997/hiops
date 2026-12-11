package enroll

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/cmdb/collect"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

func (s *Service) withEnrollmentAsset(ctx context.Context, tx *sql.Tx, binding *enrollmentBinding, name, address string, observe bool) error {
	expectedApp := binding.project
	if binding.project == s.LegacyProject() {
		expectedApp = s.LegacyAppID()
	}
	if binding.app != expectedApp {
		return &httpx.ReleaseError{Status: 409, Message: "首次接入审批的环境应用已变更"}
	}
	check := func() error {
		id, err := collect.BindHostEnrollmentAsset(ctx, tx, binding.app, name, address)
		if errors.Is(err, collect.ErrHostEnrollmentAsset) || err == nil && binding.asset != "" && binding.asset != id {
			return &httpx.ReleaseError{Status: 409, Message: "当前应用的主机资产不存在、身份不唯一或已经变更"}
		}
		if err != nil {
			return err
		}
		binding.asset = id
		if observe {
			return collect.MarkHostEnrollmentObservedWithNode(ctx, tx, binding.project, binding.app, id, binding.nodeID, binding.nodeEnv, binding.actor)
		}
		return nil
	}
	var namespace string
	if err := tx.QueryRowContext(ctx, "SELECT namespace FROM env_storages WHERE environment_id=$1", binding.project).Scan(&namespace); err != nil {
		return err
	}
	return store.WithEnvironmentScope(ctx, tx, namespace, check)
}
