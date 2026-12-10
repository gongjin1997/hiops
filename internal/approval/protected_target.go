package approval

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/approval/protectedtarget"
	"hiops/internal/httpx"
)

type dbQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// EnforceProtectedTargetHosts evaluates whether a deployment targeting hostRefs
// requires an approved change plan by inspecting the actual deployment target of
// every resolved host rather than trusting the caller-declared target name
// (方案 6.7 / ISS-11).
func EnforceProtectedTargetHosts(ctx context.Context, db dbQuerier, project, declaredTarget, changePlanID string, hostRefs []string, allowEmptyHosts bool, dynamicHosts ...bool) (resolvedTarget string, verifiedChangeID string, err error) {
	hasDynamicHosts := len(dynamicHosts) > 0 && dynamicHosts[0]
	project = strings.TrimSpace(project)
	declaredTarget = strings.TrimSpace(declaredTarget)
	changePlanID = strings.TrimSpace(changePlanID)
	if project == "" {
		return declaredTarget, changePlanID, nil
	}

	var defaultTarget string
	var defaultProtected, changeRequired bool
	err = db.QueryRowContext(ctx, `SELECT coalesce(environment_default_target, ''), coalesce(default_target_protected, false), coalesce(change_approval_required, false)
 FROM env_environments WHERE id=$1`, project).Scan(&defaultTarget, &defaultProtected, &changeRequired)
	if errors.Is(err, sql.ErrNoRows) {
		return declaredTarget, changePlanID, nil
	}
	if err != nil {
		return "", "", err
	}

	targets, err := loadEnvironmentTargets(ctx, db, project)
	if err != nil {
		return "", "", err
	}
	if defaultTarget == "" {
		defaultTarget = fallbackDefaultTarget(targets)
	}

	hosts, err := resolveHostTargets(ctx, db, project, hostRefs)
	if err != nil {
		return "", "", err
	}

	env := protectedtarget.Environment{
		Targets:                targets,
		DefaultTarget:          defaultTarget,
		DefaultProtected:       defaultProtected,
		ChangeApprovalRequired: changeRequired,
	}
	req := protectedtarget.Request{
		DeclaredTarget:  declaredTarget,
		Hosts:           hosts,
		ChangeID:        changePlanID,
		AllowEmptyHosts: allowEmptyHosts,
		HasDynamicHosts: hasDynamicHosts,
	}

	var dbErr error
	var matchedID string
	decision, decideErr := protectedtarget.Decide(env, req, func(cid string, requiredTargets []string) bool {
		if len(requiredTargets) > 1 && !hasDynamicHosts {
			return false
		}
		var found string
		var qErr error
		if len(requiredTargets) > 1 {
			qErr = db.QueryRowContext(ctx, `SELECT id FROM release_change_plans
 WHERE project_id=$1 AND id=$2 AND state IN ('approved','running','paused')
   AND spec->>'environment' = ANY($3)`, project, cid, pq.Array(requiredTargets)).Scan(&found)
		} else {
			targetFilter := ""
			if len(requiredTargets) == 1 {
				targetFilter = requiredTargets[0]
			}
			qErr = db.QueryRowContext(ctx, `SELECT id FROM release_change_plans
 WHERE project_id=$1 AND id=$2 AND state IN ('approved','running','paused')
   AND ($3='' OR spec->>'environment'=$3)`, project, cid, targetFilter).Scan(&found)
		}
		if errors.Is(qErr, sql.ErrNoRows) {
			return false
		}
		if qErr != nil {
			dbErr = qErr
			return false
		}
		matchedID = found
		return true
	})
	if dbErr != nil {
		return "", "", dbErr
	}
	if decideErr != nil {
		switch {
		case errors.Is(decideErr, protectedtarget.ErrUnknownTarget), errors.Is(decideErr, protectedtarget.ErrNoHosts):
			return "", "", &httpx.ReleaseError{Status: http.StatusUnprocessableEntity, Message: decideErr.Error()}
		case errors.Is(decideErr, protectedtarget.ErrTargetMismatch):
			return "", "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: decideErr.Error()}
		case errors.Is(decideErr, protectedtarget.ErrChangeRequired):
			msg := decideErr.Error()
			if changePlanID != "" {
				msg = "所选变更单不存在、未批准或与实际受保护部署目标不匹配：" + msg
			}
			return "", "", &httpx.ReleaseError{Status: http.StatusForbidden, Message: msg}
		default:
			return "", "", decideErr
		}
	}

	resolvedTarget = declaredTarget
	if resolvedTarget == "" {
		switch {
		case len(decision.ProtectedTargets) == 1:
			resolvedTarget = decision.ProtectedTargets[0]
		case len(decision.Targets) == 1:
			resolvedTarget = decision.Targets[0]
		case len(decision.Targets) > 1:
			resolvedTarget = strings.Join(decision.Targets, ",")
		default:
			resolvedTarget = defaultTarget
		}
	}
	if matchedID != "" {
		verifiedChangeID = matchedID
	} else {
		verifiedChangeID = changePlanID
	}
	return resolvedTarget, verifiedChangeID, nil
}

// EnforceProtectedTargetChange enforces protected target change policy for
// hostless control-plane paths. All host-targeting deployment paths must call
// EnforceProtectedTargetHosts with the actual resolved target hosts.
func EnforceProtectedTargetChange(ctx context.Context, db dbQuerier, project, targetEnv, changePlanID string) (resolvedTarget string, verifiedChangeID string, err error) {
	return EnforceProtectedTargetHosts(ctx, db, project, targetEnv, changePlanID, nil, true)
}

func loadEnvironmentTargets(ctx context.Context, db dbQuerier, project string) (map[string]protectedtarget.Target, error) {
	rows, err := db.QueryContext(ctx, `SELECT slug, protected FROM env_targets WHERE project_id=$1 ORDER BY slug`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := make(map[string]protectedtarget.Target)
	for rows.Next() {
		var slug string
		var prot bool
		if err := rows.Scan(&slug, &prot); err != nil {
			return nil, err
		}
		targets[slug] = protectedtarget.Target{Name: slug, Protected: prot}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return targets, nil
}

func fallbackDefaultTarget(targets map[string]protectedtarget.Target) string {
	if _, ok := targets["staging"]; ok {
		return "staging"
	}
	if _, ok := targets["development"]; ok {
		return "development"
	}
	slugs := make([]string, 0, len(targets))
	for slug := range targets {
		if slug != "production" {
			slugs = append(slugs, slug)
		}
	}
	sort.Strings(slugs)
	if len(slugs) > 0 {
		return slugs[0]
	}
	if _, ok := targets["production"]; ok {
		return "production"
	}
	return ""
}

func resolveHostTargets(ctx context.Context, db dbQuerier, project string, hostRefs []string) ([]protectedtarget.Host, error) {
	seen := make(map[string]bool, len(hostRefs))
	hosts := make([]protectedtarget.Host, 0, len(hostRefs))
	for _, raw := range hostRefs {
		ref := strings.TrimSpace(raw)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		var target string
		err := db.QueryRowContext(ctx, `SELECT environment FROM node_agents
 WHERE project_id=$1 AND retired_at IS NULL AND (id=$2 OR name=$2 OR address=$2)
 ORDER BY CASE WHEN id=$2 THEN 0 WHEN name=$2 THEN 1 ELSE 2 END, id LIMIT 1`, project, ref).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			err = db.QueryRowContext(ctx, `SELECT environment FROM cmdb_inventory_assets
 WHERE project_id=$1 AND retired_at IS NULL
   AND (id=$2 OR name=$2 OR external_key=$2 OR node_id=$2 OR coalesce(attrs->>'ip','')=$2 OR coalesce(attrs->>'address','')=$2)
 ORDER BY CASE WHEN id=$2 THEN 0 WHEN name=$2 THEN 1 ELSE 2 END, id LIMIT 1`, project, ref).Scan(&target)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		hosts = append(hosts, protectedtarget.Host{ID: ref, Target: strings.TrimSpace(target)})
	}
	return hosts, nil
}
