package approval

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"hiops/internal/httpx"
)

type queryRowRunner interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// EnforceProtectedTargetChange checks whether the requested deployment target (or the
// environment's default target when targetEnv is empty and default_target_protected or
// change_approval_required is enabled) is protected. When protected, deployment on ALL
// paths (release, deploy stack, delivery engineering service deploy) requires an approved
// or executing change plan belonging to the same environment and target (方案 6.7 / ISS-11).
func EnforceProtectedTargetChange(ctx context.Context, db queryRowRunner, project, targetEnv, changePlanID string) (resolvedTarget string, verifiedChangeID string, err error) {
	project = strings.TrimSpace(project)
	targetEnv = strings.TrimSpace(targetEnv)
	changePlanID = strings.TrimSpace(changePlanID)
	if project == "" {
		return targetEnv, "", nil
	}

	var defaultTarget string
	var defaultProtected, changeRequired bool
	err = db.QueryRowContext(ctx, `SELECT coalesce(environment_default_target, ''), coalesce(default_target_protected, false), coalesce(change_approval_required, false)
 FROM projects WHERE id=$1`, project).Scan(&defaultTarget, &defaultProtected, &changeRequired)
	if errors.Is(err, sql.ErrNoRows) {
		return targetEnv, "", nil
	}
	if err != nil {
		return "", "", err
	}

	protected := false
	resolvedTarget = targetEnv
	if targetEnv != "" {
		err = db.QueryRowContext(ctx, `SELECT protected FROM project_environments WHERE project_id=$1 AND slug=$2`, project, targetEnv).Scan(&protected)
		if errors.Is(err, sql.ErrNoRows) {
			protected = false
		} else if err != nil {
			return "", "", err
		}
		if !protected && changeRequired {
			protected = true
		}
	} else if defaultProtected || changeRequired {
		protected = true
		resolvedTarget = defaultTarget
	}

	if !protected {
		return resolvedTarget, changePlanID, nil
	}

	if changePlanID == "" {
		return "", "", &httpx.ReleaseError{
			Status:  http.StatusForbidden,
			Message: "受保护部署目标上的部署必须先提交并获批变更单，请在请求中关联已批准的 changePlanId",
		}
	}

	var matchedID string
	err = db.QueryRowContext(ctx, `SELECT id FROM change_plans
 WHERE project_id=$1 AND id=$2 AND state IN ('approved','running','paused')
   AND ($3='' OR spec->>'environment'=$3)`, project, changePlanID, resolvedTarget).Scan(&matchedID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", &httpx.ReleaseError{
			Status:  http.StatusForbidden,
			Message: "所选变更单不存在、未批准或与当前受保护部署目标不匹配",
		}
	}
	if err != nil {
		return "", "", err
	}
	return resolvedTarget, matchedID, nil
}
