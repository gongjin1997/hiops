package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"liveops/internal/legacyagent"
	"liveops/internal/legacycmdb"
)

func (s *Server) deliverAgentCMDBReport(ctx context.Context) (bool, error) {
	env, app := s.legacyProject(), s.legacyAppID()
	return legacyagent.DeliverAgentReport(ctx, s.DB, env, app, s.platformServer().options.HeartbeatProviders[env], s.authorizeAgentCMDBReport, legacycmdb.ReceiveAgentHostReport)
}

func (s *Server) authorizeAgentCMDBReport(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	var role string
	env := s.legacyProject()
	err := tx.QueryRowContext(ctx, `SELECT m.role FROM memberships m JOIN users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND m.role IN ('admin','operator') AND u.account_status='active' FOR SHARE OF m,u`, env, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The two directory prefixes are aliases. Independently check the asset
	// report operation before forwarding this principal's host to the owner.
	refreshAllowed, err := evaluateBusinessPolicy(ctx, tx, env, role, actor, []businessRoute{
		{http.MethodPost, legacyagent.Prefix + "/refresh"}, {http.MethodPost, legacyagent.BrowserPrefix + "/refresh"},
	}, false)
	if err != nil || !refreshAllowed {
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, env, role, actor, []businessRoute{{http.MethodPost, legacycmdb.Prefix + "/host/report"}}, true)
}
