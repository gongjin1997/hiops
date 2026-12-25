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

// NodeManagedFileView is one application a node's local policy installs. The
// node reports sizes only: neither paths nor contents leave the host.
type NodeManagedFileView struct {
	Application        string `json:"application" label:"应用标识" desc:"节点本地策略里登记的应用标识" required:"true"`
	Environment        string `json:"environment" label:"部署目标" desc:"应用在这台节点上的部署目标" required:"true"`
	Status             string `json:"status" label:"文件状态" desc:"present 当前版本的文件齐全、absent 还没有安装过、unavailable 目录或文件不符合要求" required:"true" enum:"present,absent,unavailable"`
	ArtifactBytes      int64  `json:"artifactBytes,omitempty" label:"制品大小" desc:"当前版本制品文件的字节数"`
	ConfigurationBytes int64  `json:"configurationBytes,omitempty" label:"配置大小" desc:"当前版本配置文件的字节数"`
}

// NodeManagedFileList is the response of GET
// /environments/{project}/nodes/{node}/managed-files.
type NodeManagedFileList struct {
	NodeID string                `json:"nodeId" label:"节点编号" desc:"所查询的已登记节点编号" required:"true"`
	Files  []NodeManagedFileView `json:"managedFiles" label:"受管文件" desc:"节点最近 5 分钟内上报的各应用当前版本文件状态" required:"true"`
}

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
	out := NodeManagedFileList{NodeID: node, Files: make([]NodeManagedFileView, 0, len(files))}
	for _, file := range files {
		out.Files = append(out.Files, NodeManagedFileView(file))
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, out)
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
