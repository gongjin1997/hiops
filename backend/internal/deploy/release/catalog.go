package release

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hiops/internal/artifact"
	"hiops/internal/audit"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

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

type CatalogArtifact struct {
	FromVersion   bool       `json:"fromVersion,omitempty" label:"来自产品版本"`
	CreatedBy     string     `json:"createdBy,omitempty" label:"上传人编号"`
	CreatedByName string     `json:"createdByName,omitempty" label:"上传人姓名"`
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

func (s *Service) RegisterCatalog(mux *http.ServeMux) {
	const base = "/environments/{environment}"
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/nodes/{node}/runtime", Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, Tag: "nodes", OperationID: "getNodeRuntimeReport", Summary: "查询节点最近轮询的构建标识，缺报或失效显示未知", Response: AgentRuntimeReport{}}, s.agentRuntimeReport)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/nodes", Response: CatalogNodeList{}, Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, Summary: "查询环境执行节点列表"}, s.catalogListNodes)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: base + "/nodes", Response: CatalogNodeCredential{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, Summary: "登记环境执行节点", Request: ReleaseNodeCreateRequest{}}, s.catalogCreateNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: base + "/nodes/{node}/offline", Response: CatalogNode{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, Summary: "停用环境执行节点"}, s.catalogOfflineNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: base + "/nodes/{node}/rotate", Response: CatalogNodeCredential{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, Summary: "轮换执行节点访问密钥"}, s.catalogRotateNode)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: base + "/artifacts", Response: CatalogArtifactList{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Summary: "查询发布制品列表"}, s.catalogListArtifacts)
	s.storage().RegisterUploads(mux, s.Routes, base+"/artifacts", perm.PermOpsSoftwareWrite, s.uploadOwner)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: base + "/artifacts/register", Request: ReleaseRegistration{}, Response: CatalogArtifact{}, Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, Summary: "登记已上传的软件制品"}, s.catalogRegisterArtifact)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "POST", Pattern: base + "/artifacts/{artifact}/archive", Request: artifact.UploadReference{}, Response: SoftwareArchiveReceipt{}, Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, Summary: "按安装清单登记已上传的归档"}, s.uploadHostSoftwareArchive)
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
	if id := q.Get("nodeId"); q.Has("nodeId") && (!httpx.ValidText(id, 128) || id != strings.TrimSpace(id)) {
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
	if q.Has("application") && (nodeID != "" || !httpx.ValidSlug(application)) {
		httpx.Fail(w, http.StatusBadRequest, "应用筛选无效")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	ctx, env := r.Context(), r.PathValue("environment")
	var items []CatalogNode
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		items, err = readCatalogNodes(ctx, tx, env, application, nodeID)
		return err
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
	if err = httpx.AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelManage); err != nil {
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
	if err = httpx.AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelOperate); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	// httpx.AuthorizeChange 已拿环境锁。运维作业也能单独持有节点共享锁入队，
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
	kind, err = hostref.PendingWork(ctx, tx, projectID, locked)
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
	if err = httpx.AuthorizeChange(ctx, tx, projectID, actor.ID, perm.LevelManage); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	var node CatalogNode
	err = node.scan(tx.QueryRowContext(ctx, `UPDATE node_agents SET token_hash=$3,disabled_at=NULL,last_seen=NULL,
 reported_version=NULL,reported_revision=NULL,reported_stage_access=NULL,poll_observed_at=NULL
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

func scanCatalogArtifact(row CatalogScanner) (CatalogArtifact, error) {
	var a CatalogArtifact
	var at time.Time
	err := row.Scan(&a.ID, &a.Name, &a.Version, &a.Filename, &a.SHA256, &a.Size, &a.CreatedBy, &a.CreatedByName, &at, &a.FromVersion, &a.PackageFormat)
	if a.CreatedBy != "" {
		a.CreatedAt = &at
	}
	return a, err
}

func (s *Service) catalogListArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	items, err := store.Rows(r.Context(), s.DB, func(row *sql.Rows, item *CatalogArtifact) error {
		var err error
		*item, err = scanCatalogArtifact(row)
		return err
	}, `SELECT a.id,a.name,a.version,a.filename,f.sha256,f.size_bytes,a.created_by,`+store.PersonName("a.created_by")+`,a.created_at,a.artifact_type='kitting',f.package_format
 FROM software_artifacts a JOIN artifact_files f ON f.id=a.file_id
 WHERE a.environment_id=$1 AND f.published_at IS NOT NULL ORDER BY a.name,a.version,a.id`, r.PathValue("environment"))
	if err != nil {
		httpx.Fail(w, 500, "无法读取制品")
		return
	}
	httpx.WriteJSON(w, 200, CatalogArtifactList{Items: items})
}

type ReleaseArtifactUpload struct {
	Name    string `json:"name" label:"软件名称" required:"true" desc:"最多 128 字节"`
	Version string `json:"version" label:"软件版本" required:"true" desc:"最多 64 字节"`
	File    string `json:"file" label:"软件文件" required:"true" format:"binary" desc:"单个非空文件"`
}
type ReleaseRegistration struct {
	UploadID string `json:"uploadId" label:"已校验的上传编号" required:"true"`
	Name     string `json:"name" label:"软件名称" required:"true" desc:"最多 128 字节"`
	Version  string `json:"version" label:"软件版本" required:"true" desc:"最多 64 字节"`
	Filename string `json:"filename" label:"软件文件名" required:"true" desc:"最多 255 字节"`
}

func (s *Service) storage() artifact.Store { return artifact.Store{DB: s.DB, Key: s.CredentialKey} }
func (s *Service) uploadOwner(w http.ResponseWriter, r *http.Request) (artifact.Owner, bool) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
	return artifact.Owner{Env: r.PathValue("environment"), Actor: actor.ID, Purpose: "software"}, ok
}

func (s *Service) catalogRegisterArtifact(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.uploadOwner(w, r)
	var in ReleaseRegistration
	if ok && httpx.DecodeLimit(w, r, &in, 4096) {
		s.registerPackage(w, r, owner, in)
	}
}

func (s *Service) catalogUploadArtifact(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.uploadOwner(w, r)
	var in ReleaseRegistration
	if !ok || !s.readPackage(w, r, owner, &in) {
		return
	}
	defer s.storage().Discard(r.Context(), owner, in.UploadID)
	s.registerPackage(w, r, owner, in)
}

// A command-line multipart request writes the file as it arrives. Only the
// two small metadata fields are decoded in memory, in either order.
func (s *Service) readPackage(w http.ResponseWriter, r *http.Request, owner artifact.Owner, in *ReleaseRegistration) bool {
	artifact.StreamBody(w, r)
	m, err := r.MultipartReader()
	if err != nil {
		httpx.Fail(w, 400, "请提交软件名称、版本和文件")
		return false
	}
	seen := map[string]bool{}
	for {
		part, err := m.NextPart()
		if errors.Is(err, io.EOF) && len(seen) == 3 {
			return true
		}
		if err != nil || seen[part.FormName()] {
			break
		}
		name := part.FormName()
		seen[name] = true
		if name == "file" && part.FileName() != "" {
			file, err := s.storage().Stage(r.Context(), owner, part)
			if err != nil {
				artifact.RespondError(w, err)
				return false
			}
			in.UploadID, in.Filename = file.ID, part.FileName()
		} else if name == "name" || name == "version" {
			value, err := io.ReadAll(io.LimitReader(part, 4097))
			if err != nil || len(value) > 4096 {
				break
			}
			if name == "name" {
				in.Name = string(value)
			} else {
				in.Version = string(value)
			}
		} else {
			break
		}
	}
	if in.UploadID != "" {
		_ = s.storage().Discard(r.Context(), owner, in.UploadID)
	}
	httpx.Fail(w, 400, "每次上传须提交一个名称、一个版本和一个文件")
	return false
}

func (s *Service) registerPackage(w http.ResponseWriter, r *http.Request, o artifact.Owner, in ReleaseRegistration) {
	var fe httpx.FieldErrors
	name, version := strings.TrimSpace(in.Name), strings.TrimSpace(in.Version)
	if !catalogString(name, 128) {
		fe.Add("name", "请填写有效的软件名称（不超过 128 字节）")
	}
	if !catalogString(version, 64) {
		fe.Add("version", "请填写有效的软件版本（不超过 64 字节）")
	}
	filename := path.Base(strings.ReplaceAll(in.Filename, "\\", "/"))
	if !catalogString(filename, 255) || filename == "." || filename == ".." || filename == "/" {
		fe.Add("file", "软件文件名无效")
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = httpx.AuthorizeChange(ctx, tx, o.Env, o.Actor, perm.LevelOperate); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	file, err := artifact.Publish(ctx, tx, o, in.UploadID)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	if file.Size == 0 {
		fe.Add("file", "软件文件不能为空")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	item := CatalogArtifact{ID: store.UID(), Name: name, Version: version, Filename: filename, SHA256: file.SHA256, Size: file.Size, PackageFormat: file.Format, CreatedBy: o.Actor}
	var created time.Time
	err = tx.QueryRowContext(ctx, `INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,file_id,created_by)
 VALUES($1,$2,'release',$3,$4,$5,$6,$7) RETURNING created_at`, item.ID, o.Env, name, version, filename, file.ID, o.Actor).Scan(&created)
	if CatalogConflict(err) {
		httpx.Fail(w, 409, "同名软件的这个版本已存在")
		return
	}
	if err != nil || catalogFinish(ctx, tx, o.Env, o.Actor, "artifact.upload", item.ID) != nil {
		httpx.Fail(w, 500, "制品未保存")
		return
	}
	item.CreatedAt = &created
	httpx.WriteJSON(w, 201, item)
}

func (s *Service) catalogDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	var filename, scope, id string
	err := s.DB.QueryRowContext(r.Context(), `SELECT filename,file_scope,file_id FROM software_artifacts WHERE environment_id=$1 AND id=$2`, r.PathValue("environment"), r.PathValue("artifact")).Scan(&filename, &scope, &id)
	if err != nil {
		httpx.ReadOneError(w, r, err, "制品不存在")
		return
	}
	file, err := artifact.Open(r.Context(), s.DB, s.CredentialKey, scope, id)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	if r.Method == http.MethodGet && r.Header.Get("Range") == "" && file.VerifyStart() != nil {
		httpx.Fail(w, 409, "制品文件缺失或与登记信息不一致")
		return
	}
	file.Serve(w, r, filename)
}
