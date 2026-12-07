package platform

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

const catalogSchema = `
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

const maxArtifactBytes = maxReleasePayload
const maxConfigurationBytes = 1 << 20

type catalogNode struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"projectId"`
	Name        string     `json:"name"`
	Environment string     `json:"environment"`
	Address     string     `json:"address"`
	Status      string     `json:"status"`
	LastSeen    *time.Time `json:"lastSeen"`
	DisabledAt  *time.Time `json:"disabledAt,omitempty"`
}

type catalogNodeCredential struct {
	catalogNode
	Token string `json:"token"`
}

type catalogConfig struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Version     int    `json:"version"`
	VersionID   string `json:"versionId"`
	Content     string `json:"content"`
}

type catalogArtifact struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
}

type catalogItems[T any] struct {
	Items []T `json:"items"`
}

type catalogScanner interface {
	Scan(dest ...any) error
}

func (s *Server) registerCatalog(mux *http.ServeMux) {
	const base = "/liveops/api/v1/environments/{project}"
	mux.HandleFunc("GET "+base+"/nodes", s.catalogListNodes)
	mux.HandleFunc("POST "+base+"/nodes", s.catalogCreateNode)
	mux.HandleFunc("POST "+base+"/nodes/{node}/offline", s.catalogOfflineNode)
	mux.HandleFunc("POST "+base+"/nodes/{node}/rotate", s.catalogRotateNode)
	mux.HandleFunc("GET "+base+"/configs", s.catalogListConfigs)
	mux.HandleFunc("POST "+base+"/configs", s.catalogCreateConfig)
	mux.HandleFunc("PUT "+base+"/configs/{config}", s.catalogUpdateConfig)
	mux.HandleFunc("GET "+base+"/configs/{config}/versions", s.catalogConfigHistory)
	mux.HandleFunc("GET "+base+"/artifacts", s.catalogListArtifacts)
	mux.HandleFunc("POST "+base+"/artifacts", s.catalogUploadArtifact)
	mux.HandleFunc("GET "+base+"/artifacts/{artifact}/download", s.catalogDownloadArtifact)
}

const catalogNodeColumns = "id, project_id, name, environment, address, last_seen, disabled_at"

func scanCatalogNode(row catalogScanner) (catalogNode, error) {
	var n catalogNode
	err := row.Scan(&n.ID, &n.ProjectID, &n.Name, &n.Environment, &n.Address, &n.LastSeen, &n.DisabledAt)
	switch {
	case n.DisabledAt != nil:
		n.Status = "offline"
	case n.LastSeen != nil && time.Since(*n.LastSeen) < 2*time.Minute:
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

func catalogConflict(err error) bool {
	var state interface{ SQLState() string }
	return errors.As(err, &state) && state.SQLState() == "23505"
}

func catalogFinish(ctx context.Context, tx *sql.Tx, projectID, actorID, action, target string) error {
	if err := audit(ctx, tx, projectID, actorID, action, target); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) catalogListNodes(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT `+catalogNodeColumns+` FROM nodes
		WHERE project_id=$1 AND ($2='' OR environment=$2)
		ORDER BY environment, name, id`, r.PathValue("project"), strings.TrimSpace(r.URL.Query().Get("environment")))
	if err != nil {
		fail(w, http.StatusInternalServerError, "节点列表暂不可用")
		return
	}
	defer rows.Close()
	items := make([]catalogNode, 0)
	for rows.Next() {
		item, err := scanCatalogNode(rows)
		if err != nil {
			fail(w, http.StatusInternalServerError, "无法读取节点")
			return
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		fail(w, http.StatusInternalServerError, "无法读取节点")
		return
	}
	writeJSON(w, http.StatusOK, catalogItems[catalogNode]{Items: items})
}

func (s *Server) catalogCreateNode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	var input struct{ Name, Environment, Address string }
	if !decode(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Environment = strings.TrimSpace(input.Environment)
	input.Address = strings.TrimSpace(input.Address)
	if !catalogString(input.Name, 128) || !catalogString(input.Environment, 64) || !catalogString(input.Address, 512) {
		fail(w, http.StatusBadRequest, "请填写有效的节点名称、环境和地址")
		return
	}
	token, hash, err := catalogToken()
	if err != nil {
		fail(w, http.StatusInternalServerError, "无法生成节点密钥")
		return
	}
	ctx, projectID := r.Context(), r.PathValue("project")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "节点登记失败")
		return
	}
	defer tx.Rollback()
	if _, err = requireEnvironment(ctx, tx, projectID, input.Environment); err != nil {
		changeHTTP(w, err)
		return
	}
	if err = authorizeChange(ctx, tx, projectID, actor.ID, "admin"); err != nil {
		changeHTTP(w, err)
		return
	}
	node, err := scanCatalogNode(tx.QueryRowContext(ctx, `INSERT INTO nodes
		(id,project_id,name,environment,address,token_hash)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING `+catalogNodeColumns,
		uid(), projectID, input.Name, input.Environment, input.Address, hash))
	if catalogConflict(err) {
		fail(w, http.StatusConflict, "此环境已有同名节点")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "node.create", node.ID) != nil {
		fail(w, http.StatusInternalServerError, "节点登记失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, catalogNodeCredential{catalogNode: node, Token: token})
}

func (s *Server) catalogOfflineNode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	ctx, projectID, id := r.Context(), r.PathValue("project"), r.PathValue("node")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "节点停用失败")
		return
	}
	defer tx.Rollback()
	if err = authorizeChange(ctx, tx, projectID, actor.ID, "operator"); err != nil {
		changeHTTP(w, err)
		return
	}
	if err = lockReleaseProject(ctx, tx, projectID); err != nil {
		internalError(w, err)
		return
	}
	var active bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM relay_release_tasks t JOIN relay_releases r ON r.id=t.release_id WHERE r.project_id=$1 AND t.node_id=$2 AND t.status IN ('running','queued'))", projectID, id).Scan(&active); err != nil {
		internalError(w, err)
		return
	}
	if active {
		fail(w, 409, "节点仍有在途任务，请先处理任务再停用")
		return
	}
	node, err := scanCatalogNode(tx.QueryRowContext(ctx, `UPDATE nodes
		SET disabled_at=COALESCE(disabled_at,now())
		WHERE project_id=$1 AND id=$2 RETURNING `+catalogNodeColumns, projectID, id))
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "节点不存在")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "node.offline", id) != nil {
		fail(w, http.StatusInternalServerError, "节点停用失败")
		return
	}
	writeJSON(w, http.StatusOK, node)
}

func (s *Server) catalogRotateNode(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	token, hash, err := catalogToken()
	if err != nil {
		fail(w, http.StatusInternalServerError, "无法生成节点密钥")
		return
	}
	ctx, projectID, id := r.Context(), r.PathValue("project"), r.PathValue("node")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "节点密钥轮换失败")
		return
	}
	defer tx.Rollback()
	if err = authorizeChange(ctx, tx, projectID, actor.ID, "admin"); err != nil {
		changeHTTP(w, err)
		return
	}
	node, err := scanCatalogNode(tx.QueryRowContext(ctx, `UPDATE nodes SET token_hash=$3,disabled_at=NULL,last_seen=NULL
		WHERE project_id=$1 AND id=$2 RETURNING `+catalogNodeColumns, projectID, id, hash))
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "节点不存在")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "node.rotate", id) != nil {
		fail(w, http.StatusInternalServerError, "节点密钥轮换失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, catalogNodeCredential{catalogNode: node, Token: token})
}

const catalogConfigColumns = "config_id, name, environment, version, id, content"

func scanCatalogConfig(row catalogScanner) (catalogConfig, error) {
	var c catalogConfig
	err := row.Scan(&c.ID, &c.Name, &c.Environment, &c.Version, &c.VersionID, &c.Content)
	return c, err
}

func readCatalogConfigs(w http.ResponseWriter, rows *sql.Rows, requireExisting bool) {
	defer rows.Close()
	items := make([]catalogConfig, 0)
	for rows.Next() {
		item, err := scanCatalogConfig(rows)
		if err != nil {
			fail(w, http.StatusInternalServerError, "无法读取配置")
			return
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		fail(w, http.StatusInternalServerError, "无法读取配置")
		return
	}
	if requireExisting && len(items) == 0 {
		fail(w, http.StatusNotFound, "配置不存在")
		return
	}
	writeJSON(w, http.StatusOK, catalogItems[catalogConfig]{Items: items})
}

func (s *Server) catalogListConfigs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT `+catalogConfigColumns+` FROM (
		SELECT DISTINCT ON (config_id) `+catalogConfigColumns+` FROM config_versions
		WHERE project_id=$1 AND ($2='' OR environment=$2)
		ORDER BY config_id, version DESC
	) AS latest ORDER BY environment, name, config_id`, r.PathValue("project"), strings.TrimSpace(r.URL.Query().Get("environment")))
	if err != nil {
		fail(w, http.StatusInternalServerError, "配置列表暂不可用")
		return
	}
	readCatalogConfigs(w, rows, false)
}

func (s *Server) catalogConfigHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT `+catalogConfigColumns+` FROM config_versions
		WHERE project_id=$1 AND config_id=$2 ORDER BY version DESC`, r.PathValue("project"), r.PathValue("config"))
	if err != nil {
		fail(w, http.StatusInternalServerError, "无法读取配置历史")
		return
	}
	readCatalogConfigs(w, rows, true)
}

func catalogContentValid(content *string) bool {
	return content != nil && len(*content) <= maxConfigurationBytes && utf8.ValidString(*content) &&
		!strings.ContainsRune(*content, '\x00')
}

func insertCatalogConfig(ctx context.Context, tx *sql.Tx, projectID string, config catalogConfig) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO config_versions
		(id,project_id,config_id,name,version,content,environment)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		config.VersionID, projectID, config.ID, config.Name, config.Version, config.Content, config.Environment)
	return err
}

func (s *Server) catalogCreateConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	var input struct {
		Name, Environment string
		Content           *string
	}
	if !decodeLimit(w, r, &input, 6*maxConfigurationBytes+4096) {
		return
	}
	input.Name, input.Environment = strings.TrimSpace(input.Name), strings.TrimSpace(input.Environment)
	if !catalogString(input.Name, 128) || !catalogString(input.Environment, 64) || !catalogContentValid(input.Content) {
		fail(w, http.StatusBadRequest, "请填写名称和环境，配置内容最多 1 MiB")
		return
	}
	ctx, projectID := r.Context(), r.PathValue("project")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "配置创建失败")
		return
	}
	defer tx.Rollback()
	if _, err = requireEnvironment(ctx, tx, projectID, input.Environment); err != nil {
		changeHTTP(w, err)
		return
	}
	if err = authorizeChange(ctx, tx, projectID, actor.ID, "operator"); err != nil {
		changeHTTP(w, err)
		return
	}
	config := catalogConfig{ID: uid(), Name: input.Name, Environment: input.Environment, Version: 1,
		VersionID: uid(), Content: *input.Content}
	row, err := tx.ExecContext(ctx, `INSERT INTO config_sets (id,project_id,name,environment,current_version)
		SELECT $1,$2,$3,$4,1 WHERE NOT EXISTS
		(SELECT 1 FROM config_versions WHERE project_id=$2 AND name=$3 AND environment=$4)`,
		config.ID, projectID, config.Name, config.Environment)
	if catalogConflict(err) {
		fail(w, http.StatusConflict, "此环境已有同名配置")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "配置创建失败")
		return
	}
	changed, err := row.RowsAffected()
	if err != nil {
		fail(w, http.StatusInternalServerError, "配置创建失败")
		return
	}
	if changed == 0 {
		fail(w, http.StatusConflict, "此环境已有同名配置")
		return
	}
	if insertCatalogConfig(ctx, tx, projectID, config) != nil ||
		catalogFinish(ctx, tx, projectID, actor.ID, "config.create", config.ID) != nil {
		fail(w, http.StatusInternalServerError, "配置创建失败")
		return
	}
	writeJSON(w, http.StatusCreated, config)
}

func (s *Server) catalogUpdateConfig(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	var input struct {
		ExpectedVersion int     `json:"expectedVersion"`
		Content         *string `json:"content"`
	}
	if !decodeLimit(w, r, &input, 6*maxConfigurationBytes+4096) {
		return
	}
	if input.ExpectedVersion < 1 || !catalogContentValid(input.Content) {
		fail(w, http.StatusBadRequest, "请提供当前修订号，配置内容最多 1 MiB")
		return
	}
	ctx, projectID, id := r.Context(), r.PathValue("project"), r.PathValue("config")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "配置更新失败")
		return
	}
	defer tx.Rollback()
	if err = authorizeChange(ctx, tx, projectID, actor.ID, "operator"); err != nil {
		changeHTTP(w, err)
		return
	}
	config := catalogConfig{ID: id, VersionID: uid(), Content: *input.Content}
	// Existing fixtures may supply version rows before a configuration head exists.
	_, err = tx.ExecContext(ctx, `INSERT INTO config_sets (id,project_id,name,environment,current_version)
		SELECT config_id,project_id,name,environment,version FROM config_versions
		WHERE project_id=$1 AND config_id=$2 AND NOT EXISTS
			(SELECT 1 FROM config_sets WHERE project_id=$1 AND id=$2)
		ORDER BY version DESC LIMIT 1 ON CONFLICT (id) DO NOTHING`, projectID, id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "配置更新失败")
		return
	}
	err = tx.QueryRowContext(ctx, `UPDATE config_sets SET current_version=current_version+1
		WHERE project_id=$1 AND id=$2 AND current_version=$3
		RETURNING name,environment,current_version`,
		projectID, id, input.ExpectedVersion).Scan(&config.Name, &config.Environment, &config.Version)
	if errors.Is(err, sql.ErrNoRows) {
		var current int
		err = tx.QueryRowContext(ctx, "SELECT current_version FROM config_sets WHERE project_id=$1 AND id=$2",
			projectID, id).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, http.StatusNotFound, "配置不存在")
		} else if err != nil {
			fail(w, http.StatusInternalServerError, "配置更新失败")
		} else {
			fail(w, http.StatusConflict, "配置已被其他人更新，请查看最新修订")
		}
		return
	}
	if err != nil || insertCatalogConfig(ctx, tx, projectID, config) != nil ||
		catalogFinish(ctx, tx, projectID, actor.ID, "config.update", config.ID) != nil {
		fail(w, http.StatusInternalServerError, "配置更新失败")
		return
	}
	writeJSON(w, http.StatusOK, config)
}

func scanCatalogArtifact(row catalogScanner) (catalogArtifact, error) {
	var a catalogArtifact
	err := row.Scan(&a.ID, &a.Name, &a.Version, &a.Filename, &a.SHA256, &a.Size)
	return a, err
}

func (s *Server) catalogListArtifacts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT id,name,version,filename,sha256,octet_length(body)
		FROM artifacts WHERE project_id=$1 ORDER BY name,version,id`, r.PathValue("project"))
	if err != nil {
		fail(w, http.StatusInternalServerError, "制品列表暂不可用")
		return
	}
	defer rows.Close()
	items := make([]catalogArtifact, 0)
	for rows.Next() {
		item, err := scanCatalogArtifact(rows)
		if err != nil {
			fail(w, http.StatusInternalServerError, "无法读取制品")
			return
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		fail(w, http.StatusInternalServerError, "无法读取制品")
		return
	}
	writeJSON(w, http.StatusOK, catalogItems[catalogArtifact]{Items: items})
}

func (s *Server) catalogUploadArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxArtifactBytes+(1<<20))
	err := r.ParseMultipartForm(4 << 20)
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			fail(w, http.StatusRequestEntityTooLarge, "软件文件超过 128 MiB")
		} else {
			fail(w, http.StatusBadRequest, "请提交软件名称、版本和文件")
		}
		return
	}
	s.catalogStoreArtifact(w, r, actor)
}

func (s *Server) catalogStoreArtifact(w http.ResponseWriter, r *http.Request, actor Actor) {
	values := r.MultipartForm.Value
	if len(values["name"]) != 1 || len(values["version"]) != 1 || len(r.MultipartForm.File["file"]) != 1 {
		fail(w, http.StatusBadRequest, "每次上传须提交一个名称、一个版本和一个文件")
		return
	}
	name := strings.TrimSpace(values["name"][0])
	version := strings.TrimSpace(values["version"][0])
	if !catalogString(name, 128) || !catalogString(version, 64) {
		fail(w, http.StatusBadRequest, "软件名称或版本格式无效")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		fail(w, http.StatusBadRequest, "无法读取上传文件")
		return
	}
	defer file.Close()
	filename := path.Base(strings.ReplaceAll(header.Filename, "\\", "/"))
	if !catalogString(filename, 255) || filename == "." || filename == ".." || filename == "/" {
		fail(w, http.StatusBadRequest, "软件文件名无效")
		return
	}
	if header.Size > maxArtifactBytes {
		fail(w, http.StatusRequestEntityTooLarge, "软件文件超过 128 MiB")
		return
	}
	body, err := io.ReadAll(io.LimitReader(file, maxArtifactBytes+1))
	if err != nil {
		fail(w, http.StatusBadRequest, "无法读取上传文件")
		return
	}
	if len(body) == 0 {
		fail(w, 422, "软件文件不能为空")
		return
	}
	if len(body) > maxArtifactBytes {
		fail(w, http.StatusRequestEntityTooLarge, "软件文件超过 128 MiB")
		return
	}
	digest := sha256.Sum256(body)
	item := catalogArtifact{ID: uid(), Name: name, Version: version, Filename: filename,
		SHA256: hex.EncodeToString(digest[:]), Size: int64(len(body))}
	ctx, projectID := r.Context(), r.PathValue("project")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "制品未保存")
		return
	}
	defer tx.Rollback()
	if err = authorizeChange(ctx, tx, projectID, actor.ID, "operator"); err != nil {
		changeHTTP(w, err)
		return
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO artifacts (id,project_id,name,version,filename,sha256,body)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, item.ID, projectID, item.Name, item.Version, item.Filename, item.SHA256, body)
	if catalogConflict(err) {
		fail(w, http.StatusConflict, "同名软件的这个版本已存在")
		return
	}
	if err != nil || catalogFinish(ctx, tx, projectID, actor.ID, "artifact.upload", item.ID) != nil {
		fail(w, http.StatusInternalServerError, "制品未保存")
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) catalogDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	var filename, hash string
	var body []byte
	err := s.DB.QueryRowContext(r.Context(), `SELECT filename,sha256,body FROM artifacts
		WHERE project_id=$1 AND id=$2`, r.PathValue("project"), r.PathValue("artifact")).Scan(&filename, &hash, &body)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "制品不存在")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "下载制品失败")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.Header().Set("ETag", `"`+hash+`"`)
	http.ServeContent(w, r, filename, time.Time{}, bytes.NewReader(body))
}
