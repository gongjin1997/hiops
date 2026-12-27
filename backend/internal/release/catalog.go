package release

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const CatalogSchema = `
CREATE TABLE IF NOT EXISTS nodes (
	id text PRIMARY KEY,
	project_id text NOT NULL REFERENCES projects(id),
	name text NOT NULL,
	environment text NOT NULL,
	address text NOT NULL,
	token_hash text NOT NULL,
	last_seen timestamptz
);
ALTER TABLE nodes ADD COLUMN IF NOT EXISTS disabled_at timestamptz;
CREATE UNIQUE INDEX IF NOT EXISTS catalog_nodes_project_environment_name
	ON nodes (project_id, environment, name);
CREATE INDEX IF NOT EXISTS catalog_nodes_project_id ON nodes (project_id, id);

CREATE TABLE IF NOT EXISTS artifacts (
	id text PRIMARY KEY,
	project_id text NOT NULL REFERENCES projects(id),
	name text NOT NULL,
	version text NOT NULL,
	filename text NOT NULL,
	sha256 text NOT NULL,
	body bytea NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS catalog_artifacts_project_name_version
	ON artifacts (project_id, name, version);

CREATE TABLE IF NOT EXISTS config_sets (
	id text PRIMARY KEY,
	project_id text NOT NULL REFERENCES projects(id),
	name text NOT NULL,
	environment text NOT NULL,
	current_version integer NOT NULL CHECK (current_version > 0),
	UNIQUE (project_id, environment, name)
);
CREATE TABLE IF NOT EXISTS config_versions (
	id text PRIMARY KEY,
	project_id text NOT NULL REFERENCES projects(id),
	config_id text NOT NULL,
	name text NOT NULL,
	version integer NOT NULL CHECK (version > 0),
	content text NOT NULL,
	environment text NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS catalog_config_versions_project_config_version
	ON config_versions (project_id, config_id, version DESC);
CREATE INDEX IF NOT EXISTS catalog_config_versions_project_environment_name
	ON config_versions (project_id, environment, name);
`

const maxArtifactBytes = 128 << 20
const MaxConfigurationBytes = 1 << 20

type CatalogNode struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"projectId"`
	Name        string     `json:"name"`
	Environment string     `json:"environment"`
	Address     string     `json:"address"`
	Status      string     `json:"status"`
	LastSeen    *time.Time `json:"lastSeen"`
	DisabledAt  *time.Time `json:"disabledAt,omitempty"`
	// AgentVersion is what the node said on its last poll, empty when it said nothing.
	AgentVersion         string            `json:"agentVersion,omitempty"`
	Maintenance          bool              `json:"maintenance,omitempty" desc:"主机当前处于维护中，提示后可以发布"`
	ReleaseBlockedReason string            `json:"releaseBlockedReason,omitempty" desc:"当前不能参与发布的原因，心跳状态单独显示"`
	Installation         *nodeInstallation `json:"installation,omitempty" desc:"仅在查询指定应用的节点列表时返回该应用的安装记录"`
}

type CatalogNodeCredential struct {
	CatalogNode
	Token string `json:"token" readOnly:"true"`
}

// ReleaseApplicationSchema binds only the native release file. Old files
// keep an empty binding and existing revisions are never rewritten.
const ReleaseApplicationSchema = `ALTER TABLE config_files
 ADD COLUMN IF NOT EXISTS release_application text NOT NULL DEFAULT '';`

type CatalogConfig struct {
	Application string `json:"application,omitempty"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Version     int    `json:"version"`
	VersionID   string `json:"versionId"`
	Content     string `json:"content"`
}

type catalogArtifact struct {
	CreatedBy     string     `json:"createdBy,omitempty"`
	CreatedAt     *time.Time `json:"createdAt,omitempty"`
	PackageFormat string     `json:"packageFormat,omitempty"`
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Version       string     `json:"version"`
	Filename      string     `json:"filename"`
	SHA256        string     `json:"sha256"`
	Size          int64      `json:"size"`
}

type CatalogItems[T any] struct {
	Items []T `json:"items"`
}

type CatalogNodeList CatalogItems[CatalogNode]
type CatalogConfigList CatalogItems[CatalogConfig]
type CatalogArtifactList CatalogItems[catalogArtifact]

type CatalogScanner interface {
	Scan(dest ...any) error
}

// ReleaseNodeCreateRequest is the request payload for POST /environments/{project}/nodes (G01).
type ReleaseNodeCreateRequest struct {
	Name        string `json:"name" label:"节点名称" required:"true" minLength:"1" maxLength:"128"`
	Environment string `json:"environment" label:"所属部署环境" required:"true" minLength:"1" maxLength:"64"`
	Address     string `json:"address" label:"节点地址" required:"true" minLength:"1" maxLength:"512"`
}

// ReleaseConfigCreateRequest is the request payload for POST /environments/{project}/configs (G01).
type ReleaseConfigCreateRequest struct {
	Name        string  `json:"name" label:"配置名称" required:"true" minLength:"1" maxLength:"128"`
	Environment string  `json:"environment" label:"所属部署环境" required:"true" minLength:"1" maxLength:"64"`
	Application string  `json:"application,omitempty" label:"绑定应用标识" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Content     *string `json:"content" label:"配置内容" required:"true" maxLength:"1048576"`
}

// ReleaseConfigUpdateRequest is the request payload for PUT /environments/{project}/configs/{config} (G01).
type ReleaseConfigUpdateRequest struct {
	ExpectedVersion int     `json:"expectedVersion" label:"当前期望修订号" required:"true" minimum:"1"`
	Content         *string `json:"content" label:"配置内容" required:"true" maxLength:"1048576"`
}

func (s *Service) RegisterCatalog(mux *http.ServeMux) {
	const base = "/environments/{project}"
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/nodes/{node}/runtime", Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "nodes", OperationID: "getNodeRuntimeReport", Summary: "查询节点最近轮询的构建标识，缺报或失效显示未知", Response: AgentRuntimeReport{}}, s.agentRuntimeReport)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/nodes", Response: CatalogNodeList{}, Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询环境执行节点列表"}, s.catalogListNodes)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: base + "/nodes", Response: CatalogNodeCredential{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "登记环境执行节点", Request: ReleaseNodeCreateRequest{}}, s.catalogCreateNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: base + "/nodes/{node}/offline", Response: CatalogNode{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "停用环境执行节点"}, s.catalogOfflineNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: base + "/nodes/{node}/rotate", Response: CatalogNodeCredential{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "轮换执行节点访问密钥"}, s.catalogRotateNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/configs", Response: CatalogConfigList{}, Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询发布配置文件列表"}, s.catalogListConfigs)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: base + "/configs", Response: CatalogConfig{}, Permission: perm.PermConfigFileWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "新建发布配置文件", Request: ReleaseConfigCreateRequest{}}, s.catalogCreateConfig)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: base + "/configs/{config}", Response: CatalogConfig{}, Permission: perm.PermConfigFileWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "更新发布配置文件并生成新修订", Request: ReleaseConfigUpdateRequest{}}, s.catalogUpdateConfig)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/configs/{config}/versions", Response: CatalogConfigList{}, Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询发布配置文件修订历史"}, s.catalogConfigHistory)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/artifacts", Response: CatalogArtifactList{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询发布制品列表"}, s.catalogListArtifacts)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Request: ReleaseArtifactUpload{}, RequestMediaType: "multipart/form-data", Method: "POST", Pattern: base + "/artifacts", Response: catalogArtifact{}, Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "上传发布软件制品"}, s.catalogUploadArtifact)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/artifacts/{artifact}/download", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "下载发布软件制品"}, s.catalogDownloadArtifact)
}

var catalogNodeColumns = "id, project_id, name, environment, address, last_seen, disabled_at, coalesce(reported_version,'')," + hostref.AgentResponding("node_agents")

func scanCatalogNode(row CatalogScanner, extra ...any) (CatalogNode, error) {
	var n CatalogNode
	var responding bool
	cols := []any{&n.ID, &n.ProjectID, &n.Name, &n.Environment, &n.Address, &n.LastSeen, &n.DisabledAt, &n.AgentVersion, &responding}
	err := row.Scan(append(cols, extra...)...)
	switch {
	case n.DisabledAt != nil:
		n.Status = "offline"
	case responding:
		n.Status = "online"
	case n.LastSeen != nil:
		n.Status = "offline"
	default:
		n.Status = "registered"
	}
	return n, err
}

func catalogToken() (string, string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", "", err
	}
	token := base64.RawURLEncoding.EncodeToString(random[:])
	sum := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(sum[:]), nil
}

func catalogString(value string, maxBytes int) bool {
	return value != "" && len(value) <= maxBytes && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "\x00\r\n")
}

func CatalogConflict(err error) bool {
	var state interface{ SQLState() string }
	return errors.As(err, &state) && state.SQLState() == "23505"
}

func catalogFinish(ctx context.Context, tx *sql.Tx, projectID, actorID, action, target string) error {
	if err := audit.Record(ctx, tx, projectID, actorID, action, target); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) catalogListNodes(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	q := r.URL.Query()
	application := strings.TrimSpace(q.Get("application"))
	target := strings.TrimSpace(q.Get("environment"))
	if q.Has("application") && (!ApplicationSlug.MatchString(application) || len(q["application"]) != 1 || len(q["environment"]) > 1 || target != "" && !ValidReleaseEnvironment(target)) {
		httpx.Fail(w, http.StatusBadRequest, "应用或部署目标筛选无效")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	items, err := readCatalogNodes(ctx, tx, r.PathValue("project"), application, target)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CatalogItems[CatalogNode]{Items: items})
}

func (s *Service) catalogCreateNode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	var input ReleaseNodeCreateRequest
	if !httpx.Decode(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Environment = strings.TrimSpace(input.Environment)
	input.Address = strings.TrimSpace(input.Address)
	var fe httpx.FieldErrors
	if !catalogString(input.Name, 128) {
		fe.Add("name", "请填写有效的节点名称（不超过 128 字节）")
	}
	if !catalogString(input.Environment, 64) {
		fe.Add("environment", "请选择有效的部署目标环境")
	}
	if !catalogString(input.Address, 512) {
		fe.Add("address", "请填写有效的节点地址")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	token, hash, err := catalogToken()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "无法生成节点密钥")
		return
	}
	ctx, projectID := r.Context(), r.PathValue("project")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点登记失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, "admin"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err = requireTargetEnvironment(ctx, tx, projectID, input.Environment); err != nil {
		var re *httpx.ReleaseError
		if errors.As(err, &re) && re.Status == http.StatusBadRequest {
			httpx.FailField(w, "environment", re.Message)
			return
		}
		httpx.ChangeHTTP(w, err)
		return
	}
	node, err := scanCatalogNode(tx.QueryRowContext(ctx, `INSERT INTO node_agents
		(id,project_id,name,environment,address,token_hash)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING `+catalogNodeColumns, store.UID(), projectID, input.Name, input.Environment, input.Address, hash))
	if CatalogConflict(err) {
		httpx.Fail(w, http.StatusConflict, "此环境已有同名节点")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "node.create", node.ID) != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点登记失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusCreated, CatalogNodeCredential{CatalogNode: node, Token: token})
}

func (s *Service) catalogOfflineNode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ctx, projectID, id := r.Context(), r.PathValue("project"), r.PathValue("node")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点停用失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, "operator"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	// AuthorizeChange 已拿环境锁。运维作业也能单独持有节点共享锁入队，
	// 所以先等节点行锁，再用下一条语句读取已提交的任务。
	var locked string
	err = tx.QueryRowContext(ctx, `SELECT id FROM node_agents
 WHERE project_id=$1 AND id=$2 FOR NO KEY UPDATE`, projectID, id).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "节点不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var kind string
	err = store.WithEnvironmentTablesIfScoped(ctx, tx, projectID, func() error {
		var err error
		kind, err = hostref.PendingWork(ctx, tx, projectID, []string{locked}, "", "")
		return err
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if kind != "" {
		httpx.Fail(w, http.StatusConflict, "节点仍有在途"+kind+"，请先处理任务再停用")
		return
	}
	node, err := scanCatalogNode(tx.QueryRowContext(ctx, `UPDATE node_agents
		SET disabled_at=COALESCE(disabled_at,now())
		WHERE project_id=$1 AND id=$2 RETURNING `+catalogNodeColumns, projectID, id))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "节点不存在")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "node.offline", id) != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点停用失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, node)
}

func (s *Service) catalogRotateNode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	token, hash, err := catalogToken()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "无法生成节点密钥")
		return
	}
	ctx, projectID, id := r.Context(), r.PathValue("project"), r.PathValue("node")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点密钥轮换失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, "admin"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	node, err := scanCatalogNode(tx.QueryRowContext(ctx, `UPDATE node_agents SET token_hash=$3,disabled_at=NULL,last_seen=NULL,
 reported_version=NULL,reported_revision=NULL,poll_observed_at=NULL
		WHERE project_id=$1 AND id=$2 RETURNING `+catalogNodeColumns, projectID, id, hash))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "节点不存在")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "node.rotate", id) != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点密钥轮换失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, CatalogNodeCredential{CatalogNode: node, Token: token})
}

func (s *Service) catalogListConfigs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, projectID := r.Context(), r.PathValue("project")
	q := r.URL.Query()
	envFilter := strings.TrimSpace(q.Get("environment"))
	appFilter := strings.TrimSpace(q.Get("application"))
	if len(q["application"]) > 1 || len(q["environment"]) > 1 || appFilter != "" && !ApplicationSlug.MatchString(appFilter) {
		httpx.Fail(w, 400, "配置筛选无效")
		return
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置列表暂不可用")
		return
	}
	defer tx.Rollback()
	items := make([]CatalogConfig, 0)
	err = s.withEnvTables(ctx, tx, projectID, false, func() error {
		rows, err := tx.QueryContext(ctx, `SELECT f.id, f.file_name, f.environment, f.release_application, r.revision, r.version_id, r.contents, r.content_encoding
 FROM config_files f
 JOIN config_file_revisions r ON r.file_id=f.id AND r.revision=f.current_version
 WHERE f.file_kind='release' AND f.project_id=$1 AND ($2='' OR f.environment=$2) AND ($3='' OR f.release_application=$3)
 ORDER BY f.environment, f.file_name, f.id`, projectID, envFilter, appFilter)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c CatalogConfig
			var raw []byte
			var enc string
			if err := rows.Scan(&c.ID, &c.Name, &c.Environment, &c.Application, &c.Version, &c.VersionID, &raw, &enc); err != nil {
				return err
			}
			c.Content, err = configcenter.DecodeConfigRevisionContent(c.ID, enc, raw, s.CredentialKey)
			if err != nil {
				return err
			}
			items = append(items, c)
		}
		return rows.Err()
	})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置列表暂不可用")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CatalogItems[CatalogConfig]{Items: items})
}

func (s *Service) catalogConfigHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, projectID, cfgID := r.Context(), r.PathValue("project"), r.PathValue("config")
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "无法读取配置历史")
		return
	}
	defer tx.Rollback()
	items := make([]CatalogConfig, 0)
	err = s.withEnvTables(ctx, tx, projectID, false, func() error {
		rows, err := tx.QueryContext(ctx, `SELECT f.id, f.file_name, f.environment, f.release_application, r.revision, r.version_id, r.contents, r.content_encoding
 FROM config_files f
 JOIN config_file_revisions r ON r.file_id=f.id
 WHERE f.file_kind='release' AND f.project_id=$1 AND f.id=$2
 ORDER BY r.revision DESC`, projectID, cfgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c CatalogConfig
			var raw []byte
			var enc string
			if err := rows.Scan(&c.ID, &c.Name, &c.Environment, &c.Application, &c.Version, &c.VersionID, &raw, &enc); err != nil {
				return err
			}
			c.Content, err = configcenter.DecodeConfigRevisionContent(c.ID, enc, raw, s.CredentialKey)
			if err != nil {
				return err
			}
			items = append(items, c)
		}
		return rows.Err()
	})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "无法读取配置历史")
		return
	}
	if len(items) == 0 {
		httpx.Fail(w, http.StatusNotFound, "配置不存在")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CatalogItems[CatalogConfig]{Items: items})
}

func catalogContentValid(content *string) bool {
	return content != nil && len(*content) <= MaxConfigurationBytes && utf8.ValidString(*content) &&
		!strings.ContainsRune(*content, '\x00')
}

func (s *Service) catalogCreateConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var input ReleaseConfigCreateRequest
	if !httpx.DecodeLimit(w, r, &input, 6*MaxConfigurationBytes+4096) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Environment = strings.TrimSpace(input.Environment)
	input.Application = strings.TrimSpace(input.Application)
	var fe httpx.FieldErrors
	if !catalogString(input.Name, 128) {
		fe.Add("name", "请填写有效的配置名称（不超过 128 字节）")
	}
	if !catalogString(input.Environment, 64) {
		fe.Add("environment", "请选择有效的部署目标环境")
	}
	if input.Application != "" && !ApplicationSlug.MatchString(input.Application) {
		fe.Add("application", "请选择本环境已登记且未归档的应用")
	}
	if !catalogContentValid(input.Content) {
		fe.Add("content", "请填写有效的配置内容（最多 1 MiB）")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx, projectID := r.Context(), r.PathValue("project")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置创建失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, "operator"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	var dbFe httpx.FieldErrors
	if err = requireTargetEnvironment(ctx, tx, projectID, input.Environment); err != nil {
		var re *httpx.ReleaseError
		if errors.As(err, &re) && re.Status == http.StatusBadRequest {
			dbFe.Add("environment", re.Message)
		} else {
			httpx.ChangeHTTP(w, err)
			return
		}
	}
	if input.Application != "" {
		var active bool
		err = tx.QueryRowContext(ctx, "SELECT NOT archived FROM env_apps WHERE project_id=$1 AND slug=$2 FOR SHARE", projectID, input.Application).Scan(&active)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			httpx.InternalError(w, err)
			return
		}
		if !active {
			dbFe.Add("application", "请选择本环境已登记且未归档的应用")
		}
	}
	if dbFe.Any() {
		httpx.FailFields(w, dbFe.List())
		return
	}
	config := CatalogConfig{ID: store.UID(), Application: input.Application, Name: input.Name, Environment: input.Environment, Version: 1,
		VersionID: store.UID(), Content: *input.Content}
	var conflict bool
	err = s.withEnvTables(ctx, tx, projectID, true, func() error {
		row, err := tx.ExecContext(ctx, `INSERT INTO config_files
			(id,appid,project_id,group_name,environment,file_name,file_kind,description,current_version,created_by,updated_by,release_application)
			SELECT $1,$2,$2,$3,$3,$4,'release','',1,$5,$5,$6 WHERE NOT EXISTS
			(SELECT 1 FROM config_files WHERE appid=$2 AND group_name=$3 AND file_name=$4)`, config.ID, projectID, config.Environment, config.Name, actor.ID, config.Application)
		if CatalogConflict(err) {
			conflict = true
			return nil
		}
		if err != nil {
			return err
		}
		changed, err := row.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			conflict = true
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO config_file_revisions
			(file_id,revision,version_id,contents,content_encoding,created_by)
			VALUES ($1,1,$2,$3,'utf8',$4)`, config.ID, config.VersionID, []byte(config.Content), actor.ID)
		return err
	})
	if conflict {
		httpx.Fail(w, http.StatusConflict, "此环境已有同名配置")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "config.create", config.ID) != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置创建失败")
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, config)
}

func (s *Service) catalogUpdateConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var input ReleaseConfigUpdateRequest
	if !httpx.DecodeLimit(w, r, &input, 6*MaxConfigurationBytes+4096) {
		return
	}
	var fe httpx.FieldErrors
	if input.ExpectedVersion < 1 {
		fe.Add("expectedVersion", "请提供当前修订号")
	}
	if !catalogContentValid(input.Content) {
		fe.Add("content", "请填写有效的配置内容（最多 1 MiB）")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	ctx, projectID, id := r.Context(), r.PathValue("project"), r.PathValue("config")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置更新失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, "operator"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	config := CatalogConfig{ID: id, VersionID: store.UID(), Content: *input.Content}
	statusCode := 0
	statusMsg := ""
	unchanged := false
	err = s.withEnvTables(ctx, tx, projectID, true, func() error {
		var current int
		err := tx.QueryRowContext(ctx, `SELECT file_name, environment, current_version, release_application
			FROM config_files
			WHERE file_kind='release' AND project_id=$1 AND id=$2
			FOR UPDATE`, projectID, id).Scan(&config.Name, &config.Environment, &current, &config.Application)
		if errors.Is(err, sql.ErrNoRows) {
			statusCode = http.StatusNotFound
			statusMsg = "配置不存在"
			return nil
		}
		if err != nil {
			return err
		}
		if current != input.ExpectedVersion {
			statusCode = http.StatusConflict
			statusMsg = "配置已被其他人更新，请查看最新修订"
			return nil
		}
		var curVersionID, curEncoding string
		var curRaw []byte
		revErr := tx.QueryRowContext(ctx, `SELECT version_id, contents, content_encoding
			FROM config_file_revisions
			WHERE file_id=$1 AND revision=$2`, id, current).Scan(&curVersionID, &curRaw, &curEncoding)
		if revErr != nil && !errors.Is(revErr, sql.ErrNoRows) {
			return revErr
		}
		if revErr == nil {
			curContent, decErr := configcenter.DecodeConfigRevisionContent(id, curEncoding, curRaw, s.CredentialKey)
			if decErr != nil {
				return decErr
			}
			if curContent == *input.Content {
				unchanged = true
				config.Version = current
				config.VersionID = curVersionID
				config.Content = curContent
				return nil
			}
		}
		err = tx.QueryRowContext(ctx, `UPDATE config_files
			SET current_version=current_version+1, updated_by=$4, updated_at=now()
			WHERE file_kind='release' AND project_id=$1 AND id=$2 AND current_version=$3
			RETURNING current_version`, projectID, id, input.ExpectedVersion, actor.ID).Scan(&config.Version)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO config_file_revisions
			(file_id,revision,version_id,contents,content_encoding,created_by)
			VALUES ($1,$2,$3,$4,'utf8',$5)`, config.ID, config.Version, config.VersionID, []byte(config.Content), actor.ID)
		return err
	})
	if statusCode != 0 {
		httpx.Fail(w, statusCode, statusMsg)
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置更新失败")
		return
	}
	if unchanged {
		httpx.WriteJSON(w, http.StatusOK, config)
		return
	}
	if catalogFinish(ctx, tx, projectID, actor.ID, "config.update", config.ID) != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置更新失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, config)
}

// Use the same inline content checks as ReadReleasePayloadWithKey. A
// filename or a generic archive alone cannot establish the package format.
func (a *catalogArtifact) describe(header []byte, creator string, at time.Time) {
	// Legacy import wrote "migration" and the import time, not upload history.
	if creator != "" && creator != "migration" {
		a.CreatedBy = creator
		a.CreatedAt = &at
	}
	if bytes.HasPrefix(header, []byte("\x7fELF")) {
		a.PackageFormat = "executable"
	} else if _, err := agentproto.ParseSoftwareManifest(header); err == nil {
		a.PackageFormat = "elasticsearch-tar"
	}
}

func scanCatalogArtifact(row CatalogScanner) (catalogArtifact, error) {
	var a catalogArtifact
	var header []byte
	var creator string
	var at time.Time
	var kind, location string
	err := row.Scan(&a.ID, &a.Name, &a.Version, &a.Filename, &a.SHA256, &a.Size, &creator, &at, &kind, &location, &header)
	if err == nil {
		if kind == "local" && location != "" {
			header = readArtifactHeader(location)
		}
		a.describe(header, creator, at)
	}
	return a, err
}

func (s *Service) catalogListArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "制品列表暂不可用")
		return
	}
	defer tx.Rollback()
	items := make([]catalogArtifact, 0)
	err = s.withEnvTables(ctx, tx, project, false, func() error {
		rows, err := tx.QueryContext(ctx, `SELECT id,name,version,filename,digest,coalesce(octet_length(body),size_bytes),
 created_by,created_at,coalesce(storage_kind,'inline'),coalesce(storage_location,''),
 CASE WHEN storage_kind='inline' THEN substring(body from 1 for 4097) END
		FROM software_artifacts WHERE project_id=$1 AND artifact_type='release' ORDER BY name,version,id`, project)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanCatalogArtifact(rows)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "无法读取制品")
		return
	}
	_ = tx.Commit()
	httpx.WriteJSON(w, http.StatusOK, CatalogItems[catalogArtifact]{Items: items})
}

// ReleaseArtifactUpload documents the fields parsed by catalogStoreArtifact.
type ReleaseArtifactUpload struct {
	Name    string `json:"name" label:"软件名称" required:"true" desc:"最多 128 字节"`
	Version string `json:"version" label:"软件版本" required:"true" desc:"最多 64 字节"`
	File    string `json:"file" label:"软件文件" required:"true" format:"binary" desc:"单个文件，最大 128 MiB"`
}

func (s *Service) catalogUploadArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	httpx.AllowLongTransfer(w)
	dir, err := s.releaseArtifactDirectory(r.PathValue("project"))
	if err != nil {
		if !errors.Is(err, errNoPackageRoot) {
			log.Printf("release artifact directory unavailable, storing upload inline: %v", err)
		}
		dir = ""
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxArtifactBytes+(1<<20))
	upload, err := readReleaseUpload(r, dir, maxArtifactBytes)
	if err != nil {
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge) || errors.Is(err, errArtifactTooLarge):
			httpx.Fail(w, http.StatusRequestEntityTooLarge, "软件文件超过 128 MiB")
		case errors.Is(err, errArtifactStorage):
			log.Printf("release artifact upload not staged: %v", err)
			httpx.Fail(w, http.StatusInternalServerError, "制品未保存")
		default:
			httpx.Fail(w, http.StatusBadRequest, "请提交软件名称、版本和文件")
		}
		return
	}
	defer upload.cleanup()
	s.catalogStoreArtifact(w, r, actor, upload, dir)
}

func (s *Service) catalogStoreArtifact(w http.ResponseWriter, r *http.Request, actor httpx.Actor, u *releaseUpload, dir string) {
	if len(u.names) != 1 || len(u.versions) != 1 || u.files != 1 {
		httpx.Fail(w, http.StatusBadRequest, "每次上传须提交一个名称、一个版本和一个文件")
		return
	}
	name := strings.TrimSpace(u.names[0])
	version := strings.TrimSpace(u.versions[0])
	var fe httpx.FieldErrors
	if !catalogString(name, 128) {
		fe.Add("name", "请填写有效的软件名称（不超过 128 字节）")
	}
	if !catalogString(version, 64) {
		fe.Add("version", "请填写有效的软件版本（不超过 64 字节）")
	}
	filename := path.Base(strings.ReplaceAll(u.filename, "\\", "/"))
	if !catalogString(filename, 255) || filename == "." || filename == ".." || filename == "/" {
		fe.Add("file", "软件文件名无效")
	}
	if u.size == 0 {
		fe.Add("file", "软件文件不能为空")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	item := catalogArtifact{ID: store.UID(), Name: name, Version: version, Filename: filename,
		SHA256: u.sha256, Size: u.size}
	kind, location := "inline", "inline://"+item.ID
	var body any
	saved := false
	if dir != "" && u.size > inlineArtifactLimit {
		final, err := storeArtifactFile(u, dir, item.ID)
		if err != nil {
			log.Printf("release artifact file not stored: %v", err)
			httpx.Fail(w, http.StatusInternalServerError, "制品未保存")
			return
		}
		defer func() {
			if !saved {
				_ = os.Remove(final)
			}
		}()
		kind, location = "local", final
	} else {
		data, err := os.ReadFile(u.temp)
		if err != nil || int64(len(data)) != u.size {
			httpx.Fail(w, http.StatusInternalServerError, "制品未保存")
			return
		}
		body = data
	}
	s.insertCatalogArtifact(w, r, actor, &item, kind, location, body, u, &saved)
}

// insertCatalogArtifact records an uploaded artifact and reports whether the row was committed.
func (s *Service) insertCatalogArtifact(w http.ResponseWriter, r *http.Request, actor httpx.Actor, item *catalogArtifact, kind, location string, body any, upload *releaseUpload, saved *bool) {
	ctx, projectID := r.Context(), r.PathValue("project")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "制品未保存")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, "operator"); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	err = s.withEnvTables(ctx, tx, projectID, true, func() error {
		var created time.Time
		err := tx.QueryRowContext(ctx, `INSERT INTO software_artifacts (
			id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,
			storage_kind,storage_location,source,body,created_by,updated_by,metadata
		) VALUES ($1,$2,$2,'release',$3,$4,$5,$6,$7,$8,$9,'Release',$10,$11,$11,
			jsonb_build_object('distributionText',$12::boolean,'distributionMtime',$13::bigint)) RETURNING created_at`,
			item.ID, projectID, item.Name, item.Version, item.Filename, item.SHA256, item.Size, kind, location, body, actor.ID, upload.text, upload.modified).Scan(&created)
		if err == nil {
			item.describe(upload.header, actor.ID, created)
		}
		return err
	})
	if CatalogConflict(err) {
		httpx.Fail(w, http.StatusConflict, "同名软件的这个版本已存在")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "artifact.upload", item.ID) != nil {
		httpx.Fail(w, http.StatusInternalServerError, "制品未保存")
		return
	}
	*saved = true
	httpx.WriteJSON(w, http.StatusCreated, item)
}

func (s *Service) catalogDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, project, artifactID := r.Context(), r.PathValue("project"), r.PathValue("artifact")
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "下载制品失败")
		return
	}
	defer tx.Rollback()
	var filename, hash, kind, location string
	var size int64
	var body []byte
	err = s.withEnvTables(ctx, tx, project, false, func() error {
		return tx.QueryRowContext(ctx, `SELECT filename,digest,coalesce(storage_kind,'inline'),coalesce(storage_location,''),
 coalesce(octet_length(body),size_bytes,0),CASE WHEN coalesce(storage_kind,'inline')='inline' THEN body END
 FROM software_artifacts WHERE project_id=$1 AND id=$2 AND artifact_type='release'`, project, artifactID).
			Scan(&filename, &hash, &kind, &location, &size, &body)
	})
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "制品不存在")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "下载制品失败")
		return
	}
	_ = tx.Commit()
	content, err := s.openCatalogArtifact(ctx, project, kind, location, size, body)
	if err != nil {
		log.Printf("release artifact %s content unavailable (kind=%s): %v", artifactID, kind, err)
		httpx.Fail(w, http.StatusConflict, "制品文件缺失或与登记信息不一致")
		return
	}
	defer content.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.Header().Set("ETag", `"`+hash+`"`)
	httpx.AllowLongTransfer(w)
	if seeker, ok := content.(io.ReadSeeker); ok {
		http.ServeContent(w, r, filename, time.Time{}, seeker)
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.CopyBuffer(w, io.LimitReader(content, size), make([]byte, 256<<10))
}
