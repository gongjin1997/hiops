package platform

import (
	"context"
	"database/sql"
	"errors"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
)

func (s *Server) authorizeBasementClaim(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, role, id string) (bool, bool, error) {
	app := s.iacInstallApp(agent.Project)
	root := s.platformServer()
	provider := root.options.AppDeploy
	if agent.Project != root.legacyProject() {
		provider = root.environmentOptions(agent.Project).AppDeploy
	}
	if role == "agent" {
		locked, err := legacycmdb.TryLockIACInstallCatalog(ctx, tx, app)
		if err != nil {
			return false, false, err
		}
		if !locked {
			return false, false, errIACInstallClaimBusy
		}
	}
	var order legacyappmodel.ModelBasementOrder
	var target legacyappmodel.ModelBasementTarget
	var allowed, busy bool
	err := s.roleEnvironmentSQL(ctx, tx, agent.Project, func() error {
		var err error
		order, target, allowed, busy, err = legacyappmodel.ModelBasementClaim(ctx, tx, agent.Project, app, id,
			root.options.Delivery.CredentialKey, provider)
		return err
	})
	if err != nil {
		return false, false, err
	}
	if !order.Deadline.IsZero() {
		var expired bool
		if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()>=$1", order.Deadline).Scan(&expired); err != nil || expired {
			return false, expired, err
		}
	}
	if busy {
		return false, false, errIACInstallClaimBusy
	}
	if !allowed || order.Project != agent.Project || order.App != app || order.Role != role ||
		target.ID != id || target.NodeID != agent.ID || target.Existing || target.InitiallyHealthy {
		return false, false, nil
	}
	permitted, err := s.authorizeBasementActor(ctx, tx, order, true)
	if err != nil || !permitted {
		return false, false, err
	}
	r, valid, err := s.matchBasementTarget(ctx, tx, order, target)
	if err != nil || !valid {
		return false, false, err
	}
	q, err := readBasementQueue(ctx, tx, order, id, r)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if q.expired {
		return false, true, nil
	}
	if q.state != "leased" || !matchBasementQueue(order, target, r, q) {
		return false, false, nil
	}
	candidate, err := basementCandidate(ctx, tx, order, r)
	if basementBusinessError(err) {
		return false, false, nil
	}
	if err != nil || candidate != q.basementRelease {
		return false, false, err
	}
	// Close a claim that crossed the deadline while evaluating the stored
	// model and current catalog. No lease has left this transaction yet.
	var expired bool
	err = tx.QueryRowContext(ctx, "SELECT clock_timestamp()>=$1", order.Deadline).Scan(&expired)
	return err == nil && !expired, expired, err
}
