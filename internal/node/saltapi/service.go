// Package saltapi exposes canonical /api/v1/environments/{project}/salt/* endpoints
// for Salt masters, minion bindings, managed file rules, and read-only node inspection (P5-10).
package saltapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/audit"
	cmdbhost "hiops/internal/cmdb/host"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/node/salt"
	"hiops/internal/openapi"
	"hiops/internal/outbound"
)

func init() {
	fields := map[string]any{}
	item := openapi.ReflectSchema(SaltInspectionFinding{}, fields)
	openapi.RegisterFragment(openapi.Fragment{
		Name: "node_salt_v1",
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{project}/salt/masters":                {SuccessStatus: "201"},
			"POST /environments/{project}/salt/managed-files/dispatch": {QueryParameters: []map[string]any{{"name": httpx.IdempotencyKeyHeader, "in": "header", "required": true, "description": "同环境同一发起人按原键与同一组规则重取作业", "schema": map[string]any{"type": "string", "minLength": 1, "maxLength": 128}}}},
			"POST /environments/{project}/salt/inspect":                {RequestBodyOptional: true, ResponseSchema: "SaltInspectionReport", Description: "空正文或空对象为原节点、主控分页汇总。candidates 按授权资产编号续取，check 按候选原号和归属逐台检查。文件仅核对本次应答正常且归属未变的 Salt 主机，混入其他通道整批拒绝。"},
		},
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
			"SaltInspectionFinding": fields["SaltInspectionFinding"],
			"SaltInspectionReport": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"envId":          map[string]any{"type": "string"},
					"nodeTotal":      map[string]any{"type": "integer"},
					"onlineTotal":    map[string]any{"type": "integer"},
					"masterTotal":    map[string]any{"type": "integer"},
					"total":          map[string]any{"type": "integer"},
					"nextCursor":     map[string]any{"type": "string"},
					"items":          map[string]any{"type": "array", "items": item},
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
	ControlDB *sql.DB
	// InspectionBackend overrides only the registered read-only inspection transport.
	InspectionBackend func(environment, key string) *salt.SaltBackend
	CredentialKey     string
	Routes            *httpx.RouteRegistry

	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB   func(context.Context, string) (*sql.DB, string, error)
}

// Service implements /api/v1/environments/{project}/salt/*.
type Service struct {
	Options
}

// NewService constructs a Salt API service.
func NewService(opts Options) *Service { return &Service{Options: opts} }

// NodeSaltMasterCreateRequest is the request payload for POST
// /environments/{project}/salt/masters (P5-24 G01/G05).
type NodeSaltMasterCreateRequest struct {
	Endpoint string `json:"endpoint" label:"Salt 主控接口地址" desc:"Salt API 的 HTTP 或 HTTPS 接口地址" required:"true"`
	Address  string `json:"address" label:"Salt 主控 IP 地址" desc:"Salt 主控节点的 IPv4 或 IPv6 地址" required:"true"`
	Username string `json:"username" label:"主控认证用户名" desc:"Salt API 登录用户名，至少 3 个字符" required:"true" minLength:"3"`
	Password string `json:"password" label:"主控认证密码" desc:"Salt API 登录密码，加密存储且只写不读" required:"true" writeOnly:"true"`
}

// NodeSaltBindingUpsertRequest is the request payload for PUT
// /environments/{project}/salt/bindings (P5-24 G01/G05).
type NodeSaltBindingUpsertRequest struct {
	AssetID  string `json:"assetId" label:"主机资产编号" desc:"当前环境的主机资产编号" required:"true" minLength:"1"`
	HostName string `json:"hostName" label:"主机名" desc:"主机名称" required:"true" minLength:"1"`
	HostIP   string `json:"hostIp" label:"主机 IP 地址" desc:"主机内网或管理 IP 地址" required:"true" minLength:"1"`
	MasterID int64  `json:"masterId" label:"Salt 主控编号" desc:"已登记的 Salt 主控编号" required:"true" minimum:"1"`
	MinionID string `json:"minionId" label:"Salt Minion 标识" desc:"主机在 Salt 主控上的 Minion 标识" required:"true" minLength:"1"`
}

// NodeSaltManagedFileUpsertRequest is the request payload for PUT
// /environments/{project}/salt/managed-files (P5-24 G01/G05).
type NodeSaltManagedFileUpsertRequest struct {
	AssetID     string `json:"assetId" label:"主机资产编号" desc:"已配置 Salt 归属的主机资产编号" required:"true" minLength:"1"`
	Source      string `json:"source" label:"受管源文件路径" desc:"位于 salt://file/ 下的受管源文件路径" required:"true" minLength:"1" maxLength:"512"`
	Destination string `json:"destination" label:"受管目标文件路径" desc:"位于 /opt/hiops/files/ 下的受管目标文件路径" required:"true" minLength:"1" maxLength:"512"`
	SHA256      string `json:"sha256" label:"文件 SHA-256 摘要" desc:"64 位小写十六进制 SHA-256 文件摘要" required:"true" minLength:"64" maxLength:"64" pattern:"^[a-f0-9]{64}$"`
}

// RegisterRoutes mounts canonical Salt masters, bindings, managed-files, and inspection endpoints.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	if s.Routes == nil {
		return
	}
	s.registerManaged(m)
	p := "/environments/{project}/salt"
	reg := func(method, sub, permission, summary string, req any, h http.HandlerFunc) {
		spec := httpx.RouteSpec{
			Method:     method,
			Pattern:    p + sub,
			Permission: permission,
			Scope:      httpx.ScopeEnvironment,
			EnvParam:   "project",
			Tag:        "node",
			Summary:    summary,
			Request:    req,
		}
		httpx.RegisterAPI(m, s.Routes, spec, h)
	}
	reg(http.MethodGet, "/masters", perm.PermNodeAgentRead, "查询环境 Salt 主控列表（凭据脱敏）", nil, s.handleListMasters)
	reg(http.MethodPost, "/masters", perm.PermNodeSaltWrite, "登记 Salt 主控（凭据加密只写不读）", NodeSaltMasterCreateRequest{}, s.handleCreateMaster)
	reg(http.MethodDelete, "/masters/{id}", perm.PermNodeSaltWrite, "删除 Salt 主控登记", nil, s.handleDeleteMaster)
	reg(http.MethodGet, "/bindings", perm.PermNodeAgentRead, "查询主机与 Salt Minion 归属绑定列表", nil, s.handleListBindings)
	reg(http.MethodPut, "/bindings", perm.PermNodeSaltWrite, "保存主机与 Salt Minion 归属绑定", NodeSaltBindingUpsertRequest{}, s.handleUpsertBinding)
	reg(http.MethodDelete, "/bindings", perm.PermNodeSaltWrite, "解除主机 Salt Minion 归属绑定", nil, s.handleDeleteBinding)
	reg(http.MethodGet, "/managed-files", perm.PermNodeAgentRead, "查询 Salt 受管配置文件规则列表", nil, s.handleListManagedFiles)
	reg(http.MethodPut, "/managed-files", perm.PermNodeSaltWrite, "保存 Salt 受管配置文件规则（强制 /opt/hiops/files/ 根目录）", NodeSaltManagedFileUpsertRequest{}, s.handleUpsertManagedFile)
	reg(http.MethodDelete, "/managed-files", perm.PermNodeSaltWrite, "删除 Salt 受管配置文件规则", nil, s.handleDeleteManagedFile)
	reg(http.MethodPost, "/inspect", perm.PermNodeInspectExecute, "执行环境节点与 Salt 主控只读健康巡检", SaltInspectionRequest{}, s.handleInspect)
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
	var in NodeSaltMasterCreateRequest
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	in.Address = strings.TrimSpace(in.Address)
	in.Username = strings.TrimSpace(in.Username)
	var fe httpx.FieldErrors
	if in.Endpoint == "" {
		fe.Add("endpoint", "请填写 Salt 主控接口地址")
	} else if u, err := url.Parse(in.Endpoint); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		fe.Add("endpoint", "Salt 主控接口地址格式无效")
	}
	addr, addrErr := netip.ParseAddr(in.Address)
	if in.Address == "" {
		fe.Add("address", "请填写 Salt 主控 IP 地址")
	} else if addrErr != nil || addr.Zone() != "" {
		fe.Add("address", "Salt 主控 IP 地址无效")
	}
	if len(in.Username) < 3 {
		fe.Add("username", "Salt 主控认证用户名至少 3 个字符")
	}
	if in.Password == "" {
		fe.Add("password", "请填写 Salt 主控认证密码")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	if err := outbound.CheckPurposeURLForSave(r.Context(), nil, outbound.Purpose{Name: "salt-master"}, in.Endpoint); err != nil {
		if !errors.Is(err, outbound.ErrDenied) {
			logSafeError(w, r, "salt.master.outbound", http.StatusUnprocessableEntity, err)
		}
		httpx.FailField(w, "endpoint", "Salt 主控地址未通过出站安全校验")
		return
	}
	in.Address = addr.String()
	sealed, err := keyring.SealCredential(s.CredentialKey, keyring.SaltMasterOwner(envID, 0, in.Address, true), in.Password)
	if err != nil {
		logSafeError(w, r, "salt.master.seal", http.StatusUnprocessableEntity, err)
		httpx.Fail(w, http.StatusUnprocessableEntity, "加密 Salt 主控凭据失败")
		return
	}
	propsRaw, _ := json.Marshal(map[string]any{"source": "api_v1"})
	var id int64
	if err := envDB.QueryRowContext(r.Context(), `INSERT INTO node_salt_masters(endpoint, address, username, secret, properties, state, running, creator, updater)
VALUES($1, $2::inet, $3, $4, $5::jsonb, 'configured', 'unknown', $6, $6) RETURNING id`,
		in.Endpoint, in.Address, in.Username, sealed, string(propsRaw), actor.ID).Scan(&id); err != nil {
		writeSaltMasterCreateError(w, r, err)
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
	tx, err := envDB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = salt.DeleteMasterTx(r.Context(), tx, id, actor.ID); errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "Salt 主控不存在")
		return
	} else if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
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
	var in NodeSaltBindingUpsertRequest
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.AssetID = strings.TrimSpace(in.AssetID)
	in.HostName = strings.TrimSpace(in.HostName)
	in.HostIP = strings.TrimSpace(in.HostIP)
	in.MinionID = strings.TrimSpace(in.MinionID)
	var fe httpx.FieldErrors
	if in.AssetID == "" {
		fe.Add("assetId", "请填写主机资产编号")
	}
	if in.HostName == "" {
		fe.Add("hostName", "请填写主机名")
	}
	if in.HostIP == "" {
		fe.Add("hostIp", "请填写主机 IP 地址")
	}
	if in.MasterID <= 0 {
		fe.Add("masterId", "请选择有效的 Salt 主控编号")
	}
	if in.MinionID == "" {
		fe.Add("minionId", "请填写 Salt Minion 标识")
	} else if !salt.ValidMinionID(in.MinionID) {
		fe.Add("minionId", "请填写精确的 Minion 标识")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx := r.Context()
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	reason, err := salt.ValidateBindingTx(ctx, tx, envID, appID, in.AssetID, in.HostName, in.HostIP, in.MasterID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if reason != "" {
		httpx.Fail(w, http.StatusConflict, reason)
		return
	}
	var grantID string
	if err := tx.QueryRowContext(ctx, `INSERT INTO node_salt_minion_bindings(app_id, asset_id, host_name, host_ip, master_id, minion_id, actor, updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp())
ON CONFLICT(app_id, asset_id) DO UPDATE SET
 host_name=EXCLUDED.host_name, host_ip=EXCLUDED.host_ip, master_id=EXCLUDED.master_id, minion_id=EXCLUDED.minion_id,
 grant_id=gen_random_uuid(), actor=EXCLUDED.actor, updated_at=clock_timestamp()
RETURNING grant_id::text`, appID, in.AssetID, in.HostName, in.HostIP, in.MasterID, in.MinionID, actor.ID).Scan(&grantID); err != nil {
		writeSaltBindingUpsertError(w, r, err)
		return
	}
	if err = cmdbhost.SyncHostSaltChannelTx(ctx, tx, appID, in.AssetID, in.MasterID, in.MinionID, actor.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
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
		httpx.FailField(w, "assetId", "请指定 assetId")
		return
	}
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	ctx := r.Context()
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	err = salt.DeleteBindingTx(ctx, tx, appID, assetID, actor.ID, nil)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "Salt 归属绑定不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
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
	var in NodeSaltManagedFileUpsertRequest
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.AssetID = strings.TrimSpace(in.AssetID)
	const sampleDigest = "0000000000000000000000000000000000000000000000000000000000000000"
	var fe httpx.FieldErrors
	if in.AssetID == "" {
		fe.Add("assetId", "请填写主机资产编号")
	}
	if !salt.ValidSaltFileRule(in.Source, "/opt/hiops/files/placeholder", sampleDigest) {
		fe.Add("source", "受管源文件路径须位于 salt://file/ 下且路径段合法")
	}
	if !salt.ValidSaltFileRule("salt://file/placeholder", in.Destination, sampleDigest) {
		fe.Add("destination", "受管目标文件路径须位于 /opt/hiops/files/ 下且路径段合法")
	}
	if !salt.ValidSaltFileRule("salt://file/placeholder", "/opt/hiops/files/placeholder", in.SHA256) {
		fe.Add("sha256", "文件摘要须为 64 位小写十六进制 SHA-256")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	if !salt.ValidSaltFileRule(in.Source, in.Destination, in.SHA256) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "请填写有效资产编号、/opt/hiops/files/ 下的受管源/目标路径及 64 位 SHA-256 摘要")
		return
	}
	var grantID string
	var masterRev int64
	err = envDB.QueryRowContext(r.Context(), `SELECT b.grant_id::text, m.revision
FROM node_salt_minion_bindings b JOIN node_salt_masters m ON m.id=b.master_id
WHERE b.app_id=$1 AND b.asset_id=$2`, appID, in.AssetID).Scan(&grantID, &masterRev)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.FailField(w, "assetId", "请先为该主机配置 Salt Minion 归属绑定")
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
	var fe httpx.FieldErrors
	if assetID == "" {
		fe.Add("assetId", "删除规则需提供 assetId")
	}
	if ruleVer == "" {
		fe.Add("ruleVersion", "删除规则需提供 ruleVersion")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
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

func isStandardSQLState(code string) bool {
	if len(code) != 5 {
		return false
	}
	for i := 0; i < 5; i++ {
		c := code[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func logSafeError(w http.ResponseWriter, r *http.Request, op string, status int, err error) {
	src := w.Header()
	if src.Get(httpx.RequestIDHeader) == "" && r != nil {
		src = r.Header
	}
	reqID := httpx.SetRequestID(w.Header(), src)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && isStandardSQLState(string(pgErr.Code)) {
		log.Printf("request failed id=%s op=%s status=%d (type=%T sqlstate=%s)", reqID, op, status, err, pgErr.Code)
		return
	}
	log.Printf("request failed id=%s op=%s status=%d (type=%T)", reqID, op, status, err)
}

func writeSaltMasterCreateError(w http.ResponseWriter, r *http.Request, err error) {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			logSafeError(w, r, "salt.master.create", http.StatusConflict, err)
			httpx.Fail(w, http.StatusConflict, "登记 Salt 主控失败，该主控地址已存在")
			return
		case "23503", "23514", "22P02":
			logSafeError(w, r, "salt.master.create", http.StatusConflict, err)
			httpx.Fail(w, http.StatusConflict, "登记 Salt 主控失败，主控地址或参数不符合数据约束")
			return
		}
	}
	logSafeError(w, r, "salt.master.create", http.StatusConflict, err)
	httpx.Fail(w, http.StatusConflict, "登记 Salt 主控失败，请检查主控地址或稍后重试")
}

func writeSaltBindingUpsertError(w http.ResponseWriter, r *http.Request, err error) {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			logSafeError(w, r, "salt.binding.upsert", http.StatusConflict, err)
			httpx.Fail(w, http.StatusConflict, "保存 Salt Minion 归属绑定失败，该 Minion 标识已绑定当前环境的其他主机")
			return
		case "23503":
			logSafeError(w, r, "salt.binding.upsert", http.StatusConflict, err)
			httpx.Fail(w, http.StatusConflict, "保存 Salt Minion 归属绑定失败，指定的 Salt 主控不存在或已被删除")
			return
		case "23514", "22P02":
			logSafeError(w, r, "salt.binding.upsert", http.StatusConflict, err)
			httpx.Fail(w, http.StatusConflict, "保存 Salt Minion 归属绑定失败，绑定参数不符合数据约束")
			return
		}
	}
	logSafeError(w, r, "salt.binding.upsert", http.StatusConflict, err)
	httpx.Fail(w, http.StatusConflict, "保存 Salt Minion 归属绑定失败，请核对主控与绑定状态后重试")
}
