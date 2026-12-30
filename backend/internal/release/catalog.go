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
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxArtifactBytes = 128 << 20
const MaxConfigurationBytes = 1 << 20

type CatalogNode struct {
	HostID     string     `json:"hostId,omitempty" desc:"按节点编号查询时返回已关联的主机编号"`
	HostName   string     `json:"hostName,omitempty" desc:"按节点编号查询时返回主机台账中的名称"`
	ID         string     `json:"id"`
	ProjectID  string     `json:"projectId"`
	Name       string     `json:"name"`
	Address    string     `json:"address"`
	Status     string     `json:"status"`
	LastSeen   *time.Time `json:"lastSeen"`
	DisabledAt *time.Time `json:"disabledAt,omitempty"`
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

type CatalogConfigRevision struct {
	Application string `json:"application,omitempty"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     int    `json:"version"`
	VersionID   string `json:"versionId"`
}

type CatalogConfig struct {
	CatalogConfigRevision
	Content string `json:"content"`
}

type CatalogArtifact struct {
	FromVersion   bool       `json:"fromVersion,omitempty" label:"来自产品版本"`
	CreatedBy     string     `json:"createdBy,omitempty"`
	CreatedAt     *time.Time `json:"createdAt,omitempty"`
	PackageFormat string     `json:"packageFormat,omitempty" enum:"executable,elasticsearch-tar"`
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

type CatalogNodeList struct {
	Items []CatalogNode `json:"items" required:"true"`
}
type CatalogConfigList struct {
	Items []CatalogConfigRevision `json:"items" present:"true"`
}

type CatalogConfigHistory struct {
	Items []CatalogConfig `json:"items" present:"true"`
}
type CatalogArtifactList struct {
	Items []CatalogArtifact `json:"items" required:"true"`
}

type CatalogScanner interface {
	Scan(dest ...any) error
}

// ReleaseNodeCreateRequest is the request payload for POST /environments/{environment}/nodes (G01).
type ReleaseNodeCreateRequest struct {
	Name    string `json:"name" label:"节点名称" required:"true" minLength:"1" maxLength:"128"`
	Address string `json:"address" label:"节点地址" required:"true" minLength:"1" maxLength:"512"`
}

// ReleaseConfigCreateRequest is the request payload for POST /environments/{environment}/configs (G01).
type ReleaseConfigCreateRequest struct {
	Name        string  `json:"name" label:"配置名称" required:"true" minLength:"1" maxLength:"128"`
	Application string  `json:"application,omitempty" label:"绑定应用标识" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Content     *string `json:"content" label:"配置内容" required:"true" maxLength:"1048576"`
}

// ReleaseConfigUpdateRequest is the request payload for PUT /environments/{environment}/configs/{config} (G01).
type ReleaseConfigUpdateRequest struct {
	ExpectedVersion int     `json:"expectedVersion" label:"当前期望修订号" required:"true" minimum:"1"`
	Content         *string `json:"content" label:"配置内容" required:"true" maxLength:"1048576"`
}

func (s *Service) RegisterCatalog(mux *http.ServeMux) {
	const base = "/environments/{environment}"
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/nodes/{node}/runtime", Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, Tag: "nodes", OperationID: "getNodeRuntimeReport", Summary: "查询节点最近轮询的构建标识，缺报或失效显示未知", Response: AgentRuntimeReport{}}, s.agentRuntimeReport)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/nodes", Response: CatalogNodeList{}, Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, Summary: "查询环境执行节点列表"}, s.catalogListNodes)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: base + "/nodes", Response: CatalogNodeCredential{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, Summary: "登记环境执行节点", Request: ReleaseNodeCreateRequest{}}, s.catalogCreateNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: base + "/nodes/{node}/offline", Response: CatalogNode{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, Summary: "停用环境执行节点"}, s.catalogOfflineNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: base + "/nodes/{node}/rotate", Response: CatalogNodeCredential{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, Summary: "轮换执行节点访问密钥"}, s.catalogRotateNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{
		Method: http.MethodGet, Pattern: base + "/config-files/fetch", Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, Tag: "config",
		Summary: "按应用获取当前配置文件内容",
		Response: struct {
			Environment string        `json:"environment"`
			Group       string        `json:"group"`
			Items       []fetchedFile `json:"items"`
		}{},
	}, s.fetchConfigFiles)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/configs", Response: CatalogConfigList{}, Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, Summary: "查询配置文件修订，列表不含正文"}, s.catalogListConfigs)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: base + "/configs", Response: CatalogConfig{}, Permission: perm.PermConfigFileWrite, Scope: httpx.ScopeEnvironment, Summary: "新建发布配置文件", Request: ReleaseConfigCreateRequest{}}, s.catalogCreateConfig)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "PUT", Pattern: base + "/configs/{config}", Response: CatalogConfig{}, Permission: perm.PermConfigFileWrite, Scope: httpx.ScopeEnvironment, Summary: "更新发布配置文件并生成新修订", Request: ReleaseConfigUpdateRequest{}}, s.catalogUpdateConfig)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/configs/{config}/versions", Response: CatalogConfigHistory{}, Permission: perm.PermConfigFileRead, Scope: httpx.ScopeEnvironment, Summary: "查询发布配置文件修订历史"}, s.catalogListConfigs)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/artifacts", Response: CatalogArtifactList{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Summary: "查询发布制品列表"}, s.catalogListArtifacts)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Request: ReleaseArtifactUpload{}, RequestMediaType: "multipart/form-data", Method: "POST", Pattern: base + "/artifacts", Response: CatalogArtifact{}, Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, Summary: "上传发布软件制品"}, s.catalogUploadArtifact)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Request: []byte{}, RequestMediaType: "application/octet-stream", AdditionalMediaTypes: []string{"application/gzip"}, Method: "PUT", Pattern: base + "/artifacts/{artifact}/archive", Response: SoftwareArchiveReceipt{}, Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, Summary: "按制品安装清单上传 Elasticsearch 归档"}, s.uploadHostSoftwareArchive)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/artifacts/{artifact}/download", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Summary: "下载发布软件制品"}, s.catalogDownloadArtifact)
}

var catalogNodeColumns = "id, environment_id, name, address, last_seen, disabled_at, coalesce(reported_version,'')," + hostref.AgentResponding("node_agents")

func (n *CatalogNode) scan(row CatalogScanner, extra ...any) error {
	var responding bool
	cols := make([]any, 0, 8+len(extra))
	cols = append(cols, &n.ID, &n.ProjectID, &n.Name, &n.Address, &n.LastSeen, &n.DisabledAt, &n.AgentVersion, &responding)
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
	return err
}

// NewCatalogToken creates the issued value and its storage digest.
func NewCatalogToken() (string, string, error) {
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

// NodeFilter 不允许把无效节点编号降为全环境，只有节点目录能附带指定应用的安装信息。
func NodeFilter(w http.ResponseWriter, r *http.Request, fields ...string) (url.Values, bool) {
	q, ok := httpx.ReadSingleQuery(w, r, append([]string{"nodeId"}, fields...)...)
	if !ok {
		return nil, false
	}
	if id := q.Get("nodeId"); q.Has("nodeId") && (!ValidReleaseText(id, 128) || id != strings.TrimSpace(id)) {
		httpx.Fail(w, http.StatusBadRequest, "请提供有效的节点编号")
		return nil, false
	}
	return q, true
}

func (s *Service) catalogListNodes(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q, ok := NodeFilter(w, r, "application")
	if !ok {
		return
	}
	nodeID, application := q.Get("nodeId"), strings.TrimSpace(q.Get("application"))
	if q.Has("application") && (nodeID != "" || !ApplicationSlug.MatchString(application)) {
		httpx.Fail(w, http.StatusBadRequest, "应用筛选无效")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	ctx, env := r.Context(), r.PathValue("environment")
	var items []CatalogNode
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		return store.InEnvironment(ctx, tx, env, func() error {
			var err error
			items, err = readCatalogNodes(ctx, tx, env, application, nodeID)
			return err
		})
	})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CatalogNodeList{Items: items})
}

func (s *Service) catalogCreateNode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelManage)
	if !ok {
		return
	}
	var input ReleaseNodeCreateRequest
	if !httpx.Decode(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Address = strings.TrimSpace(input.Address)
	var fe httpx.FieldErrors
	if !catalogString(input.Name, 128) {
		fe.Add("name", "请填写有效的节点名称（不超过 128 字节）")
	}
	if !catalogString(input.Address, 512) {
		fe.Add("address", "请填写有效的节点地址")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	token, hash, err := NewCatalogToken()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "无法生成节点密钥")
		return
	}
	ctx, projectID := r.Context(), r.PathValue("environment")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点登记失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelManage); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	var node CatalogNode
	err = node.scan(tx.QueryRowContext(ctx, `INSERT INTO node_agents
		(id,environment_id,name,address,token_hash)
		VALUES ($1,$2,$3,$4,$5) RETURNING `+catalogNodeColumns, store.UID(), projectID, input.Name, input.Address, hash))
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
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	ctx, projectID, id := r.Context(), r.PathValue("environment"), r.PathValue("node")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点停用失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelOperate); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	// AuthorizeChange 已拿环境锁。运维作业也能单独持有节点共享锁入队，
	// 所以先等节点行锁，再用下一条语句读取已提交的任务。
	var locked string
	err = tx.QueryRowContext(ctx, `SELECT id FROM node_agents
 WHERE environment_id=$1 AND id=$2 FOR NO KEY UPDATE`, projectID, id).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "节点不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var kind string
	err = store.InEnvironment(ctx, tx, projectID, func() error {
		var err error
		kind, err = hostref.PendingWork(ctx, tx, projectID, locked)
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
	var node CatalogNode
	err = node.scan(tx.QueryRowContext(ctx, `UPDATE node_agents
		SET disabled_at=COALESCE(disabled_at,now())
		WHERE environment_id=$1 AND id=$2 RETURNING `+catalogNodeColumns, projectID, id))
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
	actor, ok := s.ProjectAuth(w, r, perm.LevelManage)
	if !ok {
		return
	}
	token, hash, err := NewCatalogToken()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "无法生成节点密钥")
		return
	}
	ctx, projectID, id := r.Context(), r.PathValue("environment"), r.PathValue("node")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "节点密钥轮换失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelManage); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	var node CatalogNode
	err = node.scan(tx.QueryRowContext(ctx, `UPDATE node_agents SET token_hash=$3,disabled_at=NULL,last_seen=NULL,
 reported_version=NULL,reported_revision=NULL,poll_observed_at=NULL
		WHERE environment_id=$1 AND id=$2 RETURNING `+catalogNodeColumns, projectID, id, hash))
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

type fetchedFile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version int    `json:"version"`
	Content string `json:"content"`
}

const configRevisions = ` FROM config_files f JOIN config_file_revisions r ON r.file_id=f.id `

// 配置目录和发布候选只读修订标识。仅在查看具体文件或按应用拉取时读取正文。
func (s *Service) catalogListConfigs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	ctx, id, q := r.Context(), r.PathValue("config"), r.URL.Query()
	app := strings.TrimSpace(q.Get("application"))
	revisions := q.Get("revisions")
	if len(q["application"]) > 1 || app != "" && !ApplicationSlug.MatchString(app) || len(q["revisions"]) > 1 || revisions != "" && (revisions != "all" || id != "") {
		httpx.Fail(w, http.StatusBadRequest, "配置筛选无效")
		return
	}
	db, err := s.OpenEnvDB(ctx, r.PathValue("environment"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	const fields = `SELECT f.id,f.file_name,f.application,r.revision,r.version_id`
	if id == "" {
		items, err := store.Rows(ctx, db, func(row *sql.Rows, v *CatalogConfigRevision) error {
			return row.Scan(&v.ID, &v.Name, &v.Application, &v.Version, &v.VersionID)
		}, fields+configRevisions+`WHERE ($1='' OR f.application=$1) AND ($2 OR r.revision=f.current_version)
 ORDER BY f.file_name,r.revision DESC`, app, revisions == "all")
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, CatalogConfigList{Items: items})
		return
	}
	items, err := store.Rows(ctx, db, func(row *sql.Rows, v *CatalogConfig) error {
		return s.scanConfig(row, &v.Content, &v.ID, &v.Name, &v.Application, &v.Version, &v.VersionID)
	}, fields+`,r.contents,r.content_encoding`+configRevisions+`WHERE f.id=$1 AND ($2='' OR f.application=$2) ORDER BY r.revision DESC`, id, app)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if len(items) == 0 {
		httpx.Fail(w, http.StatusNotFound, "配置不存在")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, CatalogConfigHistory{Items: items})
}

func (s *Service) scanConfig(row *sql.Rows, content, id *string, columns ...any) error {
	var data []byte
	var encoding string
	if err := row.Scan(append(append([]any{id}, columns...), &data, &encoding)...); err != nil {
		return err
	}
	text, err := configcenter.DecodeConfigRevisionContent(*id, encoding, data, s.CredentialKey)
	*content = text
	return err
}

func (s *Service) fetchConfigFiles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	env, q := r.PathValue("environment"), r.URL.Query()
	group := strings.TrimSpace(q.Get("group"))
	if len(q["group"]) != 1 || !ApplicationSlug.MatchString(group) || len(q["file"]) > 1 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "请提供一个有效的应用标识作为配置分组")
		return
	}
	db, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	items, err := store.Rows(r.Context(), db, func(row *sql.Rows, v *fetchedFile) error {
		return s.scanConfig(row, &v.Content, &v.ID, &v.Name, &v.Version)
	}, `SELECT f.id,f.file_name,r.revision,r.contents,r.content_encoding`+configRevisions+`WHERE r.revision=f.current_version AND f.application=$1 AND ($2='' OR f.file_name=$2) ORDER BY f.file_name`, group, strings.TrimSpace(q.Get("file")))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"environment": env, "group": group, "items": items})
}

func catalogContentValid(content *string) bool {
	return content != nil && len(*content) <= MaxConfigurationBytes && utf8.ValidString(*content) &&
		!strings.ContainsRune(*content, '\x00')
}

func (s *Service) catalogCreateConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var input ReleaseConfigCreateRequest
	if !httpx.DecodeLimit(w, r, &input, 6*MaxConfigurationBytes+4096) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Application = strings.TrimSpace(input.Application)
	var fe httpx.FieldErrors
	if !catalogString(input.Name, 128) {
		fe.Add("name", "请填写有效的配置名称（不超过 128 字节）")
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
	ctx, projectID := r.Context(), r.PathValue("environment")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置创建失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelOperate); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if input.Application != "" {
		var active bool
		err = tx.QueryRowContext(ctx, "SELECT NOT archived FROM env_apps WHERE environment_id=$1 AND slug=$2 FOR SHARE", projectID, input.Application).Scan(&active)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			httpx.InternalError(w, err)
			return
		}
		if !active {
			httpx.FailField(w, "application", "请选择本环境已登记且未归档的应用")
			return
		}
	}
	config := CatalogConfig{CatalogConfigRevision: CatalogConfigRevision{ID: store.UID(), Application: input.Application, Name: input.Name, Version: 1, VersionID: store.UID()}, Content: *input.Content}
	err = store.InEnvironment(ctx, tx, projectID, func() error {
		_, err := tx.ExecContext(ctx, `WITH file AS (
 INSERT INTO config_files (id,file_name,current_version,created_by,updated_by,application)
 VALUES ($1,$2,1,$3,$3,$4) RETURNING id,current_version
 )
 INSERT INTO config_file_revisions (file_id,revision,version_id,contents,content_encoding,created_by)
 SELECT id,current_version,$5,$6,'utf8',$3 FROM file`, config.ID, config.Name, actor.ID, config.Application, config.VersionID, []byte(config.Content))
		return err
	})
	if CatalogConflict(err) {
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
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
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
	ctx, projectID, id := r.Context(), r.PathValue("environment"), r.PathValue("config")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "配置更新失败")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelOperate); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	config := CatalogConfig{CatalogConfigRevision: CatalogConfigRevision{ID: id, VersionID: store.UID()}, Content: *input.Content}
	statusCode := 0
	statusMsg := ""
	unchanged := false
	err = store.InEnvironment(ctx, tx, projectID, func() error {
		var current int
		err := tx.QueryRowContext(ctx, `SELECT file_name, current_version, application
			FROM config_files
			WHERE id=$1
			FOR UPDATE`, id).Scan(&config.Name, &current, &config.Application)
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
		if revErr != nil {
			return revErr
		}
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
		return tx.QueryRowContext(ctx, `WITH file AS (
 UPDATE config_files SET current_version=current_version+1,updated_by=$3,updated_at=now()
 WHERE id=$1 AND current_version=$2 RETURNING id,current_version
 )
 INSERT INTO config_file_revisions (file_id,revision,version_id,contents,content_encoding,created_by)
 SELECT id,current_version,$4,$5,'utf8',$3 FROM file RETURNING revision`, id, input.ExpectedVersion, actor.ID, config.VersionID, []byte(config.Content)).Scan(&config.Version)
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
func (a *CatalogArtifact) describe(header []byte, creator string, at time.Time) {
	if creator != "" {
		a.CreatedBy = creator
		a.CreatedAt = &at
	}
	if bytes.HasPrefix(header, []byte("\x7fELF")) {
		a.PackageFormat = "executable"
	} else if _, err := agentproto.ParseSoftwareManifest(header); err == nil {
		a.PackageFormat = "elasticsearch-tar"
	}
}

func scanCatalogArtifact(row CatalogScanner) (CatalogArtifact, error) {
	var a CatalogArtifact
	var header []byte
	var creator string
	var at time.Time
	var kind, location string
	err := row.Scan(&a.ID, &a.Name, &a.Version, &a.Filename, &a.SHA256, &a.Size, &creator, &at, &a.FromVersion, &kind, &location, &header)
	if err == nil {
		if kind == "local" && location != "" {
			header, _ = readArtifactHeader(location, a.Size)
		}
		a.describe(header, creator, at)
	}
	return a, err
}

func (s *Service) catalogListArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	ctx, project := r.Context(), r.PathValue("environment")
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "制品列表暂不可用")
		return
	}
	defer tx.Rollback()
	items := make([]CatalogArtifact, 0)
	err = store.InEnvironment(ctx, tx, project, func() error {
		rows, err := tx.QueryContext(ctx, `SELECT id,name,version,filename,digest,size_bytes,
 created_by,created_at,artifact_type='kitting',storage_kind,storage_location,substring(body from 1 for $2)
		FROM software_artifacts WHERE environment_id=$1 ORDER BY name,version,id`, project, artifactHeaderBytes)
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
	httpx.WriteJSON(w, http.StatusOK, CatalogArtifactList{Items: items})
}

// ReleaseArtifactUpload documents the fields parsed by catalogStoreArtifact.
type ReleaseArtifactUpload struct {
	Name    string `json:"name" label:"软件名称" required:"true" desc:"最多 128 字节"`
	Version string `json:"version" label:"软件版本" required:"true" desc:"最多 64 字节"`
	File    string `json:"file" label:"软件文件" required:"true" format:"binary" desc:"单个文件，最大 128 MiB"`
}

func (s *Service) catalogUploadArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	httpx.AllowLongTransfer(w)
	dir, err := s.releaseArtifactDirectory(r.PathValue("environment"))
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
	item := CatalogArtifact{ID: store.UID(), Name: name, Version: version, Filename: filename,
		SHA256: u.sha256, Size: u.size}
	kind, location := "inline", ""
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
func (s *Service) insertCatalogArtifact(w http.ResponseWriter, r *http.Request, actor httpx.Actor, item *CatalogArtifact, kind, location string, body any, upload *releaseUpload, saved *bool) {
	ctx, projectID := r.Context(), r.PathValue("environment")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "制品未保存")
		return
	}
	defer tx.Rollback()
	if err = AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelOperate); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	err = store.InEnvironment(ctx, tx, projectID, func() error {
		var created time.Time
		err := tx.QueryRowContext(ctx, `INSERT INTO software_artifacts (
 id,environment_id,artifact_type,name,version,filename,digest,size_bytes,
 storage_kind,storage_location,body,created_by,text_mtime_ns
 ) VALUES ($1,$2,'release',$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) RETURNING created_at`,
			item.ID, projectID, item.Name, item.Version, item.Filename, item.SHA256, item.Size, kind, location, body, actor.ID, upload.textMtimeNS).Scan(&created)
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
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	ctx, project, artifactID := r.Context(), r.PathValue("environment"), r.PathValue("artifact")
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "下载制品失败")
		return
	}
	defer tx.Rollback()
	var filename, hash, kind, location string
	var size int64
	var body []byte
	err = store.InEnvironment(ctx, tx, project, func() error {
		return tx.QueryRowContext(ctx, `SELECT filename,digest,storage_kind,storage_location,size_bytes,body
 FROM software_artifacts WHERE environment_id=$1 AND id=$2`, project, artifactID).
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
	content, err := openArtifact(kind, location, size, hash, body)
	if err != nil {
		log.Printf("request failed id=%s: catalog artifact open (type=%T)", releaseRequestID(w, r), err)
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
