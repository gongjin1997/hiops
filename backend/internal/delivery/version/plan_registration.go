package version

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
)

// PlanRegistration checks the actor before the workflow takes any row locks.
// It is single-use and never accepts a task-supplied account.
type PlanRegistration struct {
	target registrationTarget
	actor  registrationActor
	tx     *sql.Tx
}

func planRegistryError(err error) error {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errRegistrationDenied):
		status = http.StatusForbidden
	case errors.Is(err, sql.ErrNoRows):
		status = http.StatusNotFound
	case errors.Is(err, errRegistrationConflict):
		status = http.StatusConflict
	case errors.Is(err, errInvalidScript):
		status = http.StatusUnprocessableEntity
	}
	return &httpx.ReleaseError{Status: status, Message: "无法完成当前环境的版本脚本登记"}
}

func (s *Service) PreparePlanRegistration(ctx context.Context, env, actorID, actorName, actorType string) (*PlanRegistration, error) {
	actor := registrationActor{actorID, actorName, actorType}
	target, err := s.registrationTarget(ctx, env, actor, RegisterVersionScriptsRequest{})
	if err != nil {
		return nil, planRegistryError(err)
	}
	return &PlanRegistration{target: target, actor: actor}, nil
}

// LockTx serializes with native script writers and pins the live subject,
// membership and storage mapping until the caller's transaction ends.
func (p *PlanRegistration) LockTx(ctx context.Context, tx *sql.Tx, execute bool) error {
	if p.tx != nil || tx == nil {
		return planRegistryError(errRegistrationConflict)
	}
	if err := p.target.lock(ctx, tx, p.actor, false); err != nil {
		return planRegistryError(err)
	}
	permission := perm.PermDeliveryProjectWrite
	if execute {
		permission = perm.PermDeliveryProjectExecute
	}
	if err := p.actor.allow(ctx, tx, p.target.env, permission); err != nil {
		return planRegistryError(err)
	}
	p.tx = tx
	return nil
}

// Resolve uses the workflow transaction exclusively. The caller rolls back on
// any failure. Reusing an existing run only verifies its current registrations.
func (p *PlanRegistration) Resolve(ctx context.Context, product string, ids []string, verifyOnly bool) (map[string]ProductVersion, error) {
	if p.tx == nil {
		return nil, planRegistryError(errRegistrationConflict)
	}
	keys, err := versionKeys(ids, true)
	if err != nil {
		return nil, planRegistryError(err)
	}
	if len(keys) == 0 {
		return map[string]ProductVersion{}, nil
	}
	if err := checkReady(ctx, p.tx, keys, true); err != nil {
		return nil, planRegistryError(err)
	}
	versions, err := loadVersions(ctx, p.tx, keys)
	if err != nil {
		return nil, planRegistryError(err)
	}
	for _, id := range keys {
		if product == "" || versions[id].Product != product {
			return nil, planRegistryError(sql.ErrNoRows)
		}
	}
	identities := map[string]string{}
	if !verifyOnly {
		for _, id := range keys {
			if err := p.target.registerLocked(ctx, p.tx, versions[id], p.actor, identities); err != nil {
				return nil, planRegistryError(err)
			}
		}
	}
	// The last version can supersede a prior B01 revision for the same
	// digest. A successful per-version pass is not a usable final batch.
	for _, id := range keys {
		pv := versions[id]
		if len(pv.Scripts) == 0 {
			continue
		}
		links, rows, err := p.target.snapshot(ctx, p.tx, pv, true)
		if err != nil {
			return nil, planRegistryError(err)
		}
		for _, sc := range pv.Scripts {
			digest := strings.ToLower(sc.SHA256)
			row := rows[digest]
			if !verifyOnly && identities[digest] != row.user {
				return nil, planRegistryError(errRegistrationConflict)
			}
			if !links[sc.Name].matches(sc, row) || !row.matches(sc, ComputeScriptParamRules(sc, pv.Parameters)) {
				return nil, planRegistryError(errRegistrationConflict)
			}
		}
	}
	return versions, nil
}

// CheckSource locks a visible source without registering scripts for it.
func (p *PlanRegistration) CheckSource(ctx context.Context, product, id, label string) error {
	if p.tx == nil || id == "" || label == "" {
		return planRegistryError(errRegistrationConflict)
	}
	var exists int
	if err := p.tx.QueryRowContext(ctx, `SELECT 1 FROM delivery_product_versions WHERE `+readyVersion+`
 AND product=$1 AND version=$2 AND id=$3 FOR SHARE`, product, label, id).Scan(&exists); err != nil {
		return planRegistryError(err)
	}
	return nil
}
