package enroll

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// assetApp is the CMDB application that owns the environment's host assets.
func (s *Service) assetApp(project string) string {
	if project == s.LegacyProject() {
		return s.LegacyAppID()
	}
	return project
}

// withAssetTables runs action with the environment's CMDB tables on the
// control transaction, so the enrollment and the asset commit together.
func withAssetTables(ctx context.Context, tx *sql.Tx, project string, action func() error) error {
	var namespace string
	if err := tx.QueryRowContext(ctx, "SELECT namespace FROM env_storages WHERE environment_id=$1", project).Scan(&namespace); err != nil {
		return err
	}
	return store.WithEnvironmentScope(ctx, tx, namespace, action)
}

// checkNodeHost refuses a ticket whose name or address the environment's host
// assets already record differently. Enrolling such a machine would leave it
// without an asset, and planning could never find it.
func (s *Service) checkNodeHost(ctx context.Context, tx *sql.Tx, project string, node host.NodeMachine) error {
	return withAssetTables(ctx, tx, project, func() error {
		_, err := host.NodeHost(ctx, tx, s.assetApp(project), node)
		var conflict *host.NodeHostConflict
		if errors.As(err, &conflict) {
			return &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Code: httpx.ErrCodeValidationFailed, Message: conflict.Message,
				Details: map[string]any{"fields": []httpx.FieldError{{Field: conflict.Field, Message: conflict.Message}}}}
		}
		return err
	})
}

// registerEnrolledHost gives a machine that came online its host asset (D77).
// A conflicting asset added after the ticket was issued does not undo the
// enrollment: later inventory reports register the machine once it is resolved.
func (s *Service) registerEnrolledHost(ctx context.Context, tx *sql.Tx, binding *enrollmentBinding, name, address string) error {
	app := s.assetApp(binding.project)
	return withAssetTables(ctx, tx, binding.project, func() error {
		if err := catalog.CatalogLock(ctx, tx, app); err != nil {
			return err
		}
		id, created, err := host.EnsureNodeHostTx(ctx, tx, binding.project, app, "", binding.actor,
			host.NodeMachine{ID: binding.nodeID, Name: name, Address: address, Environment: binding.nodeEnv})
		var conflict *host.NodeHostConflict
		if errors.As(err, &conflict) {
			return nil
		}
		if err != nil {
			return err
		}
		binding.asset = id
		if created {
			return nil
		}
		return collect.MarkHostEnrollmentObservedWithNode(ctx, tx, binding.project, app, id, binding.nodeID, binding.nodeEnv, binding.actor)
	})
}

func (s *Service) withEnrollmentAsset(ctx context.Context, tx *sql.Tx, binding *enrollmentBinding, name, address string, observe bool) error {
	if binding.app != s.assetApp(binding.project) {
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
	return withAssetTables(ctx, tx, binding.project, check)
}
