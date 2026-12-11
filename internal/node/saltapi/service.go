// Package saltapi exposes canonical /api/v1/environments/{project}/salt/* endpoints
// for Salt masters, minion bindings, managed file rules, and read-only node inspection (P5-10).
package saltapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/node/salt"
	"hiops/internal/openapi"
	"hiops/internal/outbound"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "node_salt_v1",
		Schemas: map[string]any{
			"SaltMasterView": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          map[string]any{"type": "integer"},
					"endpoint":    map[string]any{"type": "string"},
					"address":     map[string]any{"type": "string"},
					"username":    map[string]any{"type": "string"},
					"password":    map[string]any{"type": "string", "writeOnly": true},
					"status":      map[string]any{"type": "string"},
					"running":     map[string]any{"type": "string"},
					"hasPassword": map[string]any{"type": "boolean"},
				},
			},
			"SaltInspectionReport": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"envId":          map[string]any{"type": "string"},
					"totalNodes":     map[string]any{"type": "integer"},
					"onlineNodes":    map[string]any{"type": "integer"},
					"saltMasters":    map[string]any{"type": "integer"},
					"saltBindings":   map[string]any{"type": "integer"},
					"managedFiles":   map[string]any{"type": "integer"},
					"inspectedAt":    map[string]any{"type": "string", "format": "date-time"},
					"nodeFindings":   map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
					"masterFindings": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				},
			},
		},
	})
}

// Options configures the canonical Salt /api/v1 service.
type Options struct {
	ControlDB         *sql.DB
	CredentialKey     string
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB         func(context.Context, string) (*sql.DB, string, error)
}

// Service implements /api/v1/environments/{project}/salt/*.
type Service struct {
	Options
}

// NewService constructs a Salt API service.
func NewService(opts Options) *Service { return &Service{Options: opts} }

// RegisterRoutes mounts canonical Salt masters, bindings, managed-files, and inspection endpoints.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	if s.Routes == nil {
		return
	}
	p := "/environments/{project}/salt"
	reg := func(method, sub, permission, summary string, h http.HandlerFunc) {
		httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
			Method:     method,
			Pattern:    p + sub,
			Permission: permission,
			Scope:      httpx.ScopeEnvironment,
			EnvParam:   "project",
			Tag:        "node",
			Summary:    summary,
		}, h)
	}
	reg(http.MethodGet, "/masters", perm.PermNodeAgentRead, "查询环境 Salt 主控列表（凭据脱敏）", s.handleListMasters)
	reg(http.MethodPost, "/masters", perm.PermNodeSaltWrite, "登记 Salt 主控（凭据加密只写不读）", s.handleCreateMaster)
	reg(http.MethodDelete, "/masters/{id}", perm.PermNodeSaltWrite, "删除 Salt 主控登记", s.handleDeleteMaster)
	reg(http.MethodGet, "/bindings", perm.PermNodeAgentRead, "查询主机与 Salt Minion 归属绑定列表", s.handleListBindings)
	reg(http.MethodPut, "/bindings", perm.PermNodeSaltWrite, "保存主机与 Salt Minion 归属绑定", s.handleUpsertBinding)
	reg(http.MethodDelete, "/bindings", perm.PermNodeSaltWrite, "解除主机 Salt Minion 归属绑定", s.handleDeleteBinding)
	reg(http.MethodGet, "/managed-files", perm.PermNodeAgentRead, "查询 Salt 受管配置文件规则列表", s.handleListManagedFiles)
	reg(http.MethodPut, "/managed-files", perm.PermNodeSaltWrite, "保存 Salt 受管配置文件规则（强制 /opt/hiops/files/ 根目录）", s.handleUpsertManagedFile)
	reg(http.MethodDelete, "/managed-files", perm.PermNodeSaltWrite, "删除 Salt 受管配置文件规则", s.handleDeleteManagedFile)
	reg(http.MethodPost, "/inspect", perm.PermNodeInspectExecute, "执行环境节点与 Salt 主控只读健康巡检", s.handleInspect)
}

func (s *Service) recordAudit(ctx context.Context, envID string, actor httpx.Actor, action, resourceID string, detail map[string]any) {
	if s.ControlDB == nil {
		return
	}
	tx, err := s.ControlDB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	_ = audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID:    envID,
		ActorType:    actor.SubjectType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       action,
		ResourceType: "salt",
		ResourceID:   resourceID,
		Outcome:      "success",
		Detail:       detail,
	})
	_ = tx.Commit()
}

func (s *Service) handleListMasters(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, endpoint, host(address), username, length(secret) > 0, state, running, revision, created, updated
FROM node_salt_masters ORDER BY id DESC LIMIT 100`)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, rev int64
		var ep, addr, user, st, run string
		var hasPass bool
		var created, updated time.Time
		if err := rows.Scan(&id, &ep, &addr, &user, &hasPass, &st, &run, &rev, &created, &updated); err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, map[string]any{
			"id":          id,
			"endpoint":    ep,
			"address":     addr,
			"username":    user,
			"hasPassword": hasPass,
			"status":      st,
			"running":     run,
			"revision":    rev,
			"createdAt":   created.UTC(),
			"updatedAt":   updated.UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Service) handleCreateMaster(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, _, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var in struct {
		Endpoint string `json:"endpoint"`
		Address  string `json:"address"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	in.Address = strings.TrimSpace(in.Address)
	in.Username = strings.TrimSpace(in.Username)
	if in.Endpoint == "" || in.Address == "" || len(in.Username) < 3 || in.Password == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "Salt 主控地址、IP、用户名和密码必填")
		return
	}
	u, err := url.Parse(in.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		httpx.Fail(w, http.StatusUnprocessableEntity, "Salt 主控接口地址格式无效")
		return
	}
	if _, err := netip.ParseAddr(in.Address); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "Salt 主控 IP 地址无效")
		return
	}
	if err := outbound.CheckPurposeURLForSave(r.Context(), nil, outbound.Purpose{Name: "salt-master"}, in.Endpoint); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "Salt 主控地址未通过出站安全校验："+err.Error())
		return
	}
	sealed, err := keyring.SealCredential(s.CredentialKey, "salt-master/"+envID+"/"+in.Address, in.Password)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "加密 Salt 主控凭据失败")
		return
	}
	propsRaw, _ := json.Marshal(map[string]any{"source": "api_v1"})
	var id int64
	if err := envDB.QueryRowContext(r.Context(), `INSERT INTO node_salt_masters(endpoint, address, username, secret, properties, state, running, creator, updater)
VALUES($1, $2::inet, $3, $4, $5::jsonb, 'configured', 'unknown', $6, $6) RETURNING id`,
		in.Endpoint, in.Address, in.Username, sealed, string(propsRaw), actor.ID).Scan(&id); err != nil {
		httpx.Fail(w, http.StatusConflict, "登记 Salt 主控失败（地址可能已存在）："+err.Error())
		return
	}
	s.recordAudit(r.Context(), envID, actor, "node.salt.master.create", strconv.FormatInt(id, 10), map[string]any{"address": in.Address, "endpoint": in.Endpoint})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"id":          id,
		"endpoint":    in.Endpoint,
		"address":     in.Address,
		"username":    in.Username,
		"hasPassword": true,
		"status":      "configured",
	})
}

func (s *Service) handleDeleteMaster(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.Fail(w, http.StatusNotFound, "Salt 主控不存在")
		return
	}
	envDB, _, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM node_salt_masters WHERE id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "Salt 主控不存在")
		return
	}
	s.recordAudit(r.Context(), envID, actor, "node.salt.master.delete", strconv.FormatInt(id, 10), nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Service) handleListBindings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, appID, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT b.asset_id, b.host_name, b.host_ip, b.master_id, host(m.address), b.minion_id, b.grant_id::text, b.updated_at
FROM node_salt_minion_bindings b
JOIN node_salt_masters m ON m.id=b.master_id
WHERE b.app_id=$1 ORDER BY b.updated_at DESC LIMIT 200`, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var assetID, hostName, hostIP, masterIP, minionID, grantID string
		var masterID int64
		var updatedAt time.Time
		if err := rows.Scan(&assetID, &hostName, &hostIP, &masterID, &masterIP, &minionID, &grantID, &updatedAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, map[string]any{
			"assetId":        assetID,
			"hostName":       hostName,
			"hostIp":         hostIP,
			"masterId":       masterID,
			"masterIp":       masterIP,
			"minionId":       minionID,
			"bindingVersion": grantID,
			"updatedAt":      updatedAt.UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Service) handleUpsertBinding(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var in struct {
		AssetID  string `json:"assetId"`
		HostName string `json:"hostName"`
		HostIP   string `json:"hostIp"`
		MasterID int64  `json:"masterId"`
		MinionID string `json:"minionId"`
	}
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.AssetID = strings.TrimSpace(in.AssetID)
	in.HostName = strings.TrimSpace(in.HostName)
	in.HostIP = strings.TrimSpace(in.HostIP)
	in.MinionID = strings.TrimSpace(in.MinionID)
	if in.AssetID == "" || in.HostName == "" || in.HostIP == "" || in.MasterID <= 0 || in.MinionID == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "资产编号、主机名、IP、主控编号和 Minion 标识必填")
		return
	}
	var grantID string
	if err := envDB.QueryRowContext(r.Context(), `INSERT INTO node_salt_minion_bindings(app_id, asset_id, host_name, host_ip, master_id, minion_id, actor, updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp())
ON CONFLICT(app_id, asset_id) DO UPDATE SET
 host_name=EXCLUDED.host_name, host_ip=EXCLUDED.host_ip, master_id=EXCLUDED.master_id, minion_id=EXCLUDED.minion_id,
 grant_id=gen_random_uuid(), actor=EXCLUDED.actor, updated_at=clock_timestamp()
RETURNING grant_id::text`, appID, in.AssetID, in.HostName, in.HostIP, in.MasterID, in.MinionID, actor.ID).Scan(&grantID); err != nil {
		httpx.Fail(w, http.StatusConflict, "保存 Salt Minion 归属绑定失败："+err.Error())
		return
	}
	s.recordAudit(r.Context(), envID, actor, "node.salt.binding.save", in.AssetID, map[string]any{"masterId": in.MasterID, "minionId": in.MinionID})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"assetId":        in.AssetID,
		"hostName":       in.HostName,
		"hostIp":         in.HostIP,
		"masterId":       in.MasterID,
		"minionId":       in.MinionID,
		"bindingVersion": grantID,
	})
}

func (s *Service) handleDeleteBinding(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	assetID := strings.TrimSpace(r.URL.Query().Get("assetId"))
	if assetID == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "请指定 assetId")
		return
	}
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM node_salt_minion_bindings WHERE app_id=$1 AND asset_id=$2`, appID, assetID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "Salt 归属绑定不存在")
		return
	}
	s.recordAudit(r.Context(), envID, actor, "node.salt.binding.delete", assetID, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "assetId": assetID})
}

func (s *Service) handleListManagedFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, appID, err := s.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	assetID := strings.TrimSpace(r.URL.Query().Get("assetId"))
	rows, err := envDB.QueryContext(r.Context(), `SELECT asset_id, source, destination, sha256, grant_id::text, master_revision, rule_version::text
FROM node_salt_file_rules
WHERE app_id=$1 AND ($2='' OR asset_id=$2)
ORDER BY asset_id, source, destination LIMIT 200`, appID, assetID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var aid, src, dst, sha, grant, ruleVer string
		var mRev int64
		if err := rows.Scan(&aid, &src, &dst, &sha, &grant, &mRev, &ruleVer); err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, map[string]any{
			"assetId":        aid,
			"source":         src,
			"destination":    dst,
			"sha256":         sha,
			"bindingVersion": grant,
			"masterRevision": mRev,
			"ruleVersion":    ruleVer,
		})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Service) handleUpsertManagedFile(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var in struct {
		AssetID     string `json:"assetId"`
		Source      string `json:"source"`
		Destination string `json:"destination"`
		SHA256      string `json:"sha256"`
	}
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.AssetID = strings.TrimSpace(in.AssetID)
	if in.AssetID == "" || !salt.ValidSaltFileRule(in.Source, in.Destination, in.SHA256) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "请填写有效资产编号、/opt/hiops/files/ 下的受管源/目标路径及 64 位 SHA-256 摘要")
		return
	}
	var grantID string
	var masterRev int64
	err = envDB.QueryRowContext(r.Context(), `SELECT b.grant_id::text, m.revision
FROM node_salt_minion_bindings b JOIN node_salt_masters m ON m.id=b.master_id
WHERE b.app_id=$1 AND b.asset_id=$2`, appID, in.AssetID).Scan(&grantID, &masterRev)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "请先为该主机配置 Salt Minion 归属绑定")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var ruleVer string
	if err := envDB.QueryRowContext(r.Context(), `INSERT INTO node_salt_file_rules(app_id, asset_id, source, destination, sha256, grant_id, master_revision, actor, updated_at)
VALUES($1,$2,$3,$4,$5,$6::uuid,$7,$8,clock_timestamp())
ON CONFLICT(app_id, asset_id, source, destination) DO UPDATE SET
 sha256=EXCLUDED.sha256, grant_id=EXCLUDED.grant_id, master_revision=EXCLUDED.master_revision,
 rule_version=gen_random_uuid(), actor=EXCLUDED.actor, updated_at=clock_timestamp()
RETURNING rule_version::text`, appID, in.AssetID, in.Source, in.Destination, strings.ToLower(in.SHA256), grantID, masterRev, actor.ID).Scan(&ruleVer); err != nil {
		httpx.InternalError(w, err)
		return
	}
	s.recordAudit(r.Context(), envID, actor, "node.salt.managed_file.save", in.AssetID, map[string]any{"source": in.Source, "destination": in.Destination})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"assetId":        in.AssetID,
		"source":         in.Source,
		"destination":    in.Destination,
		"sha256":         strings.ToLower(in.SHA256),
		"bindingVersion": grantID,
		"masterRevision": masterRev,
		"ruleVersion":    ruleVer,
	})
}

func (s *Service) handleDeleteManagedFile(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	assetID := strings.TrimSpace(r.URL.Query().Get("assetId"))
	ruleVer := strings.TrimSpace(r.URL.Query().Get("ruleVersion"))
	if assetID == "" || ruleVer == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "删除规则需提供 assetId 与 ruleVersion")
		return
	}
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM node_salt_file_rules WHERE app_id=$1 AND asset_id=$2 AND rule_version::text=$3`, appID, assetID, ruleVer)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "受管配置文件规则不存在或版本已变更")
		return
	}
	s.recordAudit(r.Context(), envID, actor, "node.salt.managed_file.delete", assetID, map[string]any{"ruleVersion": ruleVer})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "assetId": assetID})
}

func (s *Service) handleInspect(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	now := time.Now().UTC()
	var totalNodes, onlineNodes int
	nodeFindings := []map[string]any{}
	if s.ControlDB != nil {
		rows, err := s.ControlDB.QueryContext(r.Context(), `SELECT id, name, coalesce(address,''), coalesce(environment,''), last_seen, disabled_at, retired_at
FROM node_agents WHERE project_id=$1 ORDER BY name ASC LIMIT 200`, envID)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		for rows.Next() {
			var id, name, addr, targetEnv string
			var seenAt, disabledAt, retiredAt sql.NullTime
			if err := rows.Scan(&id, &name, &addr, &targetEnv, &seenAt, &disabledAt, &retiredAt); err != nil {
				rows.Close()
				httpx.InternalError(w, err)
				return
			}
			totalNodes++
			status := "offline"
			detail := "心跳超时或未上报"
			if retiredAt.Valid {
				status = "retired"
				detail = "节点已退服"
			} else if disabledAt.Valid {
				status = "disabled"
				detail = "节点已停用"
			} else if seenAt.Valid && now.Sub(seenAt.Time) <= 2*time.Minute {
				status = "online"
				onlineNodes++
				detail = fmt.Sprintf("Go Agent 心跳正常（%s）", seenAt.Time.UTC().Format(time.RFC3339))
			}
			nodeFindings = append(nodeFindings, map[string]any{
				"nodeId":            id,
				"name":              name,
				"address":           addr,
				"targetEnvironment": targetEnv,
				"status":            status,
				"detail":            detail,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			httpx.InternalError(w, err)
			return
		}
		rows.Close()
	}

	masterFindings := []map[string]any{}
	mRows, err := envDB.QueryContext(r.Context(), `SELECT id, endpoint, host(address), state, running FROM node_salt_masters ORDER BY id ASC LIMIT 100`)
	if err == nil {
		for mRows.Next() {
			var id int64
			var ep, addr, st, run string
			if mRows.Scan(&id, &ep, &addr, &st, &run) == nil {
				masterFindings = append(masterFindings, map[string]any{
					"id":       id,
					"endpoint": ep,
					"address":  addr,
					"status":   st,
					"running":  run,
				})
			}
		}
		_ = mRows.Err()
		mRows.Close()
	}
	var bindCnt, fileCnt int
	_ = envDB.QueryRowContext(r.Context(), `SELECT count(*) FROM node_salt_minion_bindings WHERE app_id=$1`, appID).Scan(&bindCnt)
	_ = envDB.QueryRowContext(r.Context(), `SELECT count(*) FROM node_salt_file_rules WHERE app_id=$1`, appID).Scan(&fileCnt)

	s.recordAudit(r.Context(), envID, actor, "node.salt.inspect", envID, map[string]any{
		"totalNodes":  totalNodes,
		"onlineNodes": onlineNodes,
		"saltMasters": len(masterFindings),
	})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"envId":          envID,
		"totalNodes":     totalNodes,
		"onlineNodes":    onlineNodes,
		"saltMasters":    len(masterFindings),
		"saltBindings":   bindCnt,
		"managedFiles":   fileCnt,
		"inspectedAt":    now,
		"nodeFindings":   nodeFindings,
		"masterFindings": masterFindings,
	})
}
