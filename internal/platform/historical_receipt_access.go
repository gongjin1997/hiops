package platform

import (
	"database/sql"
	"errors"
	"net/http"
)

func (s *Server) authorizeHistoricalReceipt(r *http.Request, tx *sql.Tx) (bool, error) {
	if r.Header.Get("LiveOps-Role") != "admin" {
		return false, nil
	}
	actor := r.Header.Get("userid")
	if _, _, err := lockLocalSession(r, tx, actor, false); err != nil {
		var access *releaseError
		if errors.As(err, &access) {
			return false, nil
		}
		return false, err
	}
	env, ctx := s.legacyProject(), r.Context()
	if err := lockReleaseProject(ctx, tx, env); err != nil {
		return false, err
	}
	role, err := deliveryMemberRole(ctx, tx, env, actor, " FOR SHARE OF m,u")
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || role != "admin" {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, env, role, actor, []businessRoute{{r.Method, r.URL.Path}}, true)
}
