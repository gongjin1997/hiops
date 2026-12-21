package release

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
)

// No backfill: a prior heartbeat, enrollment binary or release installation
// cannot establish which Agent build actually sent a request.
const AgentReportSchema = `ALTER TABLE node_agents
 ADD COLUMN IF NOT EXISTS reported_version text,
 ADD COLUMN IF NOT EXISTS reported_revision text,
 ADD COLUMN IF NOT EXISTS poll_protocol text,
 ADD COLUMN IF NOT EXISTS poll_observed_at timestamptz,
 ADD COLUMN IF NOT EXISTS last_legacy_poll_at timestamptz;`

type AgentRuntimeReport struct {
	EnvID            string     `json:"envId" label:"环境编号"`
	NodeID           string     `json:"nodeId" label:"节点编号"`
	Status           string     `json:"status" label:"版本回报状态" enum:"reported,unknown,stale,disabled"`
	Version          string     `json:"version,omitempty" label:"节点自报版本"`
	Revision         string     `json:"revision,omitempty" label:"节点自报提交，含本地改动时带 dirty 后缀"`
	Protocol         string     `json:"protocol,omitempty" label:"最近一次领取或心跳实际使用的协议" enum:"agent-v1,legacy"`
	ObservedAt       *time.Time `json:"observedAt,omitempty" label:"服务端收到轮询的时间"`
	LastLegacyPollAt *time.Time `json:"lastLegacyPollAt,omitempty" label:"此节点最近使用旧领取或心跳路径的时间"`
}

// This replaces the existing last_seen update only on claim and heartbeat.
// Both paths have already authenticated the node. Older clients clear a stale
// build on their next poll. Do not retain arbitrary request header values.
func recordPoll(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, r *http.Request) (bool, error) {
	id, hash := AgentHeader(r)
	version, revision := r.Header.Get(agentproto.AgentVersionHeader), r.Header.Get(agentproto.AgentRevisionHeader)
	if len(r.Header.Values(agentproto.AgentVersionHeader)) != 1 || len(version) > 96 || !agentproto.ValidAgentVersion(version) {
		version = ""
	}
	if len(r.Header.Values(agentproto.AgentRevisionHeader)) != 1 || !agentproto.ValidAgentRevision(revision) {
		revision = ""
	}
	protocol := "agent-v1"
	if !strings.HasPrefix(r.URL.Path, agentproto.APIPrefix+"/") {
		protocol = "legacy"
	}
	result, err := db.ExecContext(ctx, `UPDATE node_agents SET last_seen=statement_timestamp(),
  reported_version=NULLIF($3,''),reported_revision=NULLIF($4,''),poll_protocol=$5,poll_observed_at=statement_timestamp(),
  last_legacy_poll_at=CASE WHEN $5='legacy' THEN statement_timestamp() ELSE last_legacy_poll_at END
 WHERE id=$1 AND token_hash=$2 AND disabled_at IS NULL`, id, hash, version, revision, protocol)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s *Service) agentRuntimeReport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	out := AgentRuntimeReport{EnvID: r.PathValue("project"), NodeID: r.PathValue("node")}
	var disabled, fresh bool
	err := s.DB.QueryRowContext(r.Context(), `SELECT coalesce(reported_version,''),coalesce(reported_revision,''),coalesce(poll_protocol,''),
 poll_observed_at,last_legacy_poll_at,disabled_at IS NOT NULL OR retired_at IS NOT NULL OR token_hash='',
 coalesce(poll_observed_at>statement_timestamp()-interval '2 minutes' AND last_seen>=poll_observed_at,false)
 FROM node_agents WHERE project_id=$1 AND id=$2`, out.EnvID, out.NodeID).Scan(&out.Version, &out.Revision, &out.Protocol, &out.ObservedAt, &out.LastLegacyPollAt, &disabled, &fresh)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "当前环境未登记此节点")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	switch {
	case disabled:
		out.Status = "disabled"
	case out.Version == "" && out.Revision == "":
		out.Status = "unknown"
	case !fresh:
		out.Status = "stale"
	default:
		out.Status = "reported"
	}
	if out.Status != "reported" {
		out.Version, out.Revision = "", ""
	}
	httpx.WriteJSON(w, 200, out)
}
