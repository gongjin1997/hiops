package platform

import (
	"database/sql"
	"errors"
	"net/http"

	"liveops/internal/legacyagent"
)

func (s *Server) registerAgentTopology(mux *http.ServeMux) {
	const path = "/nodes/{node}/agent-topology"
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		registerEnvironmentAlias(mux, method, path, s.agentTopology)
	}
}

func (s *Server) agentTopology(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	var in struct {
		MasterID int `json:"masterId"`
	}
	if r.Method == http.MethodPut {
		if !decodeLimit(w, r, &in, 4<<10) {
			return
		}
		if in.MasterID <= 0 || in.MasterID > 2147483647 {
			fail(w, 422, "主节点编号无效")
			return
		}
	}
	ctx, project, node := r.Context(), r.PathValue("project"), r.PathValue("node")
	if project != s.platformServer().legacyProject() {
		if _, err := s.platformServer().legacyEnvironment(ctx, project); err != nil {
			internalError(w, err)
			return
		}
	}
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
		internalError(w, err)
		return
	}
	result, err := legacyagent.AgentTopology(ctx, tx, project, app, node, actor.ID, in.MasterID, r.Method == http.MethodDelete)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "当前环境未登记此节点")
		return
	case errors.Is(err, legacyagent.ErrAgentTopologyParent):
		fail(w, 409, err.Error())
		return
	case err != nil:
		internalError(w, err)
		return
	}
	if r.Method != http.MethodGet {
		action := "node.agent-topology.bind"
		if r.Method == http.MethodDelete {
			action = "node.agent-topology.unbind"
		}
		if err := audit(ctx, tx, project, actor.ID, action, node); err != nil {
			internalError(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, result)
}
