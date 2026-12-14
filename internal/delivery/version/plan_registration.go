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

// GetVersionForEnv applies the same ready/owner rules as the version HTTP
// reader to the workflow's internal lookups, including historical sources.
func (s *Service) GetVersionForEnv(ctx context.Context, env, id string) (ProductVersion, error) {
	versions, err := s.readVersions(ctx, versionReader{envID: env}, id)
	if err != nil {
		return ProductVersion{}, err
	}
	return versions[0], nil
}

// PlanRegistration resolves the environment pool before the workflow takes
// any row locks. It is single-use and never accepts a task-supplied account.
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
	identities := map[string]string{}
	versions := make(map[string]ProductVersion, len(ids))
	for _, id := range ids {
		if _, ok := versions[id]; ok {
			continue
		}
		pv, err := p.target.visibleVersion(ctx, p.tx, id)
		if err != nil {
			return nil, planRegistryError(err)
		}
		if product == "" || product != pv.Product {
			return nil, planRegistryError(sql.ErrNoRows)
		}
		versions[id] = pv
		if !verifyOnly {
			if err := p.target.registerLocked(ctx, p.tx, pv, p.actor, identities); err != nil {
				return nil, planRegistryError(err)
			}
		}
	}
	// The last version can supersede a prior B01 revision for the same
	// digest. A successful per-version pass is not a usable final batch.
	for _, pv := range versions {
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
// A legacy name alone is usable only when it identifies exactly one version.
func (p *PlanRegistration) CheckSource(ctx context.Context, product, id, label string) error {
	if p.tx == nil || label == "" {
		return planRegistryError(errRegistrationConflict)
	}
	rows, err := p.tx.QueryContext(ctx, `SELECT id FROM delivery_product_versions WHERE `+environmentVersionFilter+`
 AND product=$2 AND version=$3 AND ($4='' OR id=$4) LIMIT 2 FOR SHARE`, p.target.env, product, label, id)
	if err != nil {
		return planRegistryError(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		return planRegistryError(err)
	}
	if count != 1 {
		return planRegistryError(sql.ErrNoRows)
	}
	return nil
}
