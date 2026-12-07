package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/lib/pq"

	"liveops/internal/legacyagent"
)

// A role status request starts on the central database. Keep the central
// registration visible while reading the selected environment's site tables.
func (s *Server) bindSiteRoleDirectory(ctx context.Context, tx *sql.Tx, project string) (string, error) {
	root := s.platformServer()
	if root.legacyProject() == project {
		return root.legacyAppID(), nil
	}
	var namespace, base string
	err := tx.QueryRowContext(ctx, "SELECT namespace,current_schema() FROM liveops_environment_storage WHERE environment_id=$1", project).
		Scan(&namespace, &base)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, "SELECT pg_catalog.set_config('search_path',$1,true)",
		pq.QuoteIdentifier(namespace)+","+pq.QuoteIdentifier(base))
	return project, err
}

func (s *Server) readSiteRoleLifecycle(w http.ResponseWriter, r *http.Request) {
	ctx, project, id := r.Context(), r.PathValue("project"), r.PathValue("id")
	tx, err := s.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	app, err := s.bindSiteRoleDirectory(ctx, tx, project)
	if err != nil {
		respondSiteRoleError(w, err)
		return
	}
	result, err := legacyagent.ReadSiteRoleLifecycle(ctx, tx, project, app, id)
	if err != nil {
		respondSiteRoleError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, result)
}

func (s *Server) reviewSiteRoleLifecycle(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	var in legacyagent.SiteRoleReviewInput
	if !decodeLimit(w, r, &in, 8<<10) {
		return
	}
	ctx, project, id := r.Context(), r.PathValue("project"), r.PathValue("id")
	tx, err := s.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	if err := lockReleaseProject(ctx, tx, project); err != nil {
		internalError(w, err)
		return
	}
	if _, err := riskProjectSession(r, tx, actor.ID, project, "admin"); err != nil {
		respondReleaseError(w, err)
		return
	}
	app, err := s.bindSiteRoleDirectory(ctx, tx, project)
	if err != nil {
		respondSiteRoleError(w, err)
		return
	}
	provider := s.platformServer().options.HeartbeatProviders[project]
	result, err := legacyagent.ReviewSiteRoleLifecycle(ctx, tx, provider, project, app, id, actor.ID, in)
	if err != nil {
		respondSiteRoleError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, result)
}

func respondSiteRoleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "当前环境不存在此角色作业")
	case errors.Is(err, legacyagent.ErrSiteRoleReviewInput):
		fail(w, 422, err.Error())
	case errors.Is(err, legacyagent.ErrSiteRoleReviewConflict):
		fail(w, 409, err.Error())
	default:
		internalError(w, err)
	}
}
