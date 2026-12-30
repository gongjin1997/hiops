package version

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"

	"github.com/lib/pq"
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
func (p *PlanRegistration) Resolve(ctx context.Context, product string, ids []string, hosts map[ServiceKey]bool, verifyOnly bool) (map[string]ProductVersion, error) {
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
	versions, err := loadVersions(ctx, p.tx, keys, readRequired)
	if err != nil {
		return nil, planRegistryError(err)
	}
	var scripted []ProductVersion
	for _, id := range keys {
		pv := versions[id]
		if product == "" || pv.Product != product {
			return nil, planRegistryError(sql.ErrNoRows)
		}
		// 计划只登记本次主机服务的脚本。双模式选择容器后，节点脚本不参与容器发布。
		if hosts != nil {
			pv.Scripts = slices.DeleteFunc(slices.Clone(pv.Scripts), func(sc ScriptEntry) bool { return !hosts[ServiceKey{VersionID: id, Name: sc.Service}] })
		}
		if len(pv.Scripts) > 0 {
			scripted = append(scripted, pv)
		}
	}
	if len(scripted) == 0 {
		return versions, nil
	}
	identities := map[string]string{}
	if !verifyOnly {
		if err := p.target.registerLocked(ctx, p.tx, scripted, p.actor, identities); err != nil {
			return nil, planRegistryError(err)
		}
	}
	// 后登记的版本可能改变同一摘要的脚本参数或执行账号。按最终状态复核整批。
	links, rows, err := p.target.snapshot(ctx, p.tx, scripted, true)
	if err != nil {
		return nil, planRegistryError(err)
	}
	for _, pv := range scripted {
		for _, sc := range pv.Scripts {
			digest := strings.ToLower(sc.SHA256)
			row := rows[digest]
			if !verifyOnly && identities[digest] != row.user {
				return nil, planRegistryError(errRegistrationConflict)
			}
			if !links[scriptKey{pv.ID, sc.Name}].matches(sc, row) || !row.matches(sc, ComputeScriptParamRules(sc, pv.Parameters)) {
				return nil, planRegistryError(errRegistrationConflict)
			}
		}
	}
	return versions, nil
}

// Labels 记录计划中每个目标编号声明的版本号。同一编号出现冲突时整组无效。
type Labels map[string]string

func (v Labels) Add(id, label string) {
	if prior, ok := v[id]; ok && prior != label {
		label = ""
	}
	v[id] = label
}

// Match 一次核对所有编号、产品和版本号。执行时按稳定顺序锁定版本，不展开脚本。
func (v Labels) Match(ctx context.Context, tx *sql.Tx, product string, lock bool) (map[string]bool, error) {
	var ids, labels pq.StringArray
	for id, label := range v {
		if id == "" || label == "" {
			// A precheck still reports valid targets. A locked plan cannot
			// proceed with an incomplete or contradictory source identity.
			if lock {
				return nil, errRegistrationConflict
			}
			continue
		}
		ids = append(ids, id)
		labels = append(labels, label)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	q := `SELECT id FROM delivery_product_versions WHERE ` + readyVersion + ` AND product=$1
 AND (id,version) IN (SELECT * FROM unnest($2::text[],$3::text[]))`
	if lock {
		q += " ORDER BY id FOR SHARE"
	}
	var matched pq.StringArray
	if err := tx.QueryRowContext(ctx, "SELECT ARRAY("+q+")", product, ids, labels).Scan(&matched); err != nil {
		return nil, err
	}
	ready := make(map[string]bool, len(matched))
	for _, id := range matched {
		ready[id] = true
	}
	return ready, nil
}

func (p *PlanRegistration) CheckSources(ctx context.Context, product string, refs Labels) error {
	if p.tx == nil {
		return planRegistryError(errRegistrationConflict)
	}
	ready, err := refs.Match(ctx, p.tx, product, true)
	if err != nil {
		return planRegistryError(err)
	}
	if len(ready) != len(refs) {
		return planRegistryError(sql.ErrNoRows)
	}
	return nil
}
