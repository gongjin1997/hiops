package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"liveops/internal/nodeinventory"
)

func (s *Server) readManagedNodeFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "admin"); !ok {
		return
	}
	project, node := r.PathValue("project"), r.PathValue("node")
	if !validReleaseText(node, 128) {
		fail(w, http.StatusBadRequest, "节点标识无效")
		return
	}
	files, err := s.managedNodeFiles(r.Context(), project, node)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "当前环境没有该节点的近期文件状态")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"nodeId": node, "managedFiles": files})
}

func (s *Server) managedNodeFiles(ctx context.Context, project, node string) ([]nodeinventory.ManagedFiles, error) {
	database, application := s.DB, s.legacyAppID()
	if project != s.legacyProject() {
		scope, err := s.legacyEnvironment(ctx, project)
		if err != nil {
			return nil, err
		}
		database, application = scope.db, project
	}
	var snapshot []byte
	err := database.QueryRowContext(ctx, `SELECT coalesce((SELECT jsonb_agg(entry ORDER BY entry->>'application',entry->>'environment')
 FROM jsonb_array_elements(coalesce(p.payload->'snapshot'->'managedFiles','[]'::jsonb)) files(entry)
 WHERE entry->>'application'=$3 AND entry->>'environment'=n.environment),'[]'::jsonb)
 FROM nodes n JOIN legacy_cmdb_documents p ON p.id=n.id AND p.kind='liveops_node_asset_inventory'
 WHERE n.id=$1 AND n.project_id=$2 AND n.disabled_at IS NULL AND p.payload->>'appid'=$3
 AND p.payload->>'registeredName'=n.name AND coalesce(p.payload->>'registeredAddress','')=coalesce(n.address,'')
 AND (p.payload->>'observedAt')::timestamptz >= now()-interval '5 minutes'`, node, project, application).Scan(&snapshot)
	if err != nil {
		return nil, err
	}
	var files []nodeinventory.ManagedFiles
	err = json.Unmarshal(snapshot, &files)
	return files, err
}
