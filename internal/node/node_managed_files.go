package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/release"
)

func (s *Service) readManagedNodeFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	project, node := r.PathValue("project"), r.PathValue("node")
	if !release.ValidReleaseText(node, 128) {
		httpx.Fail(w, http.StatusBadRequest, "节点标识无效")
		return
	}
	files, err := s.managedNodeFiles(r.Context(), project, node)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "当前环境没有该节点的近期文件状态")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"nodeId": node, "managedFiles": files})
}

func (s *Service) managedNodeFiles(ctx context.Context, project, node string) ([]agentproto.ManagedFiles, error) {
	database, application := s.DB, project
	if project == s.LegacyProject() {
		application = s.LegacyAppID()
	}
	if s.OpenScopedDB != nil {
		scopedDB, err := s.OpenScopedDB(ctx, project)
		if err != nil {
			return nil, err
		}
		database = scopedDB
	}
	var snapshot []byte
	err := database.QueryRowContext(ctx, `SELECT coalesce((SELECT jsonb_agg(entry ORDER BY entry->>'application',entry->>'environment')
 FROM jsonb_array_elements(coalesce(p.payload->'snapshot'->'managedFiles','[]'::jsonb)) files(entry)
 WHERE entry->>'application'=$3 AND entry->>'environment'=n.environment),'[]'::jsonb)
 FROM node_agents n JOIN cmdb_instances p ON p.id=n.id AND p.kind='node_asset_inventory'
 WHERE n.id=$1 AND n.project_id=$2 AND n.disabled_at IS NULL AND p.payload->>'appid'=$3
 AND p.payload->>'registeredName'=n.name AND coalesce(p.payload->>'registeredAddress','')=coalesce(n.address,'')
 AND (p.payload->>'observedAt')::timestamptz >= now()-interval '5 minutes'`, node, project, application).Scan(&snapshot)
	if err != nil {
		return nil, err
	}
	var files []agentproto.ManagedFiles
	err = json.Unmarshal(snapshot, &files)
	return files, err
}
