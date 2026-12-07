package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"liveops/internal/hostsoftware"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"
)

const releaseSchema = `
CREATE TABLE IF NOT EXISTS relay_releases (
    id text PRIMARY KEY,
    project_id text NOT NULL REFERENCES projects(id),
    name text NOT NULL,
    application text NOT NULL,
    environment text NOT NULL,
    artifact_id text NOT NULL REFERENCES artifacts(id),
    artifact_name text NOT NULL,
    artifact_version text NOT NULL,
    artifact_filename text NOT NULL,
    artifact_sha256 text NOT NULL,
    artifact_size bigint NOT NULL CHECK (artifact_size > 0),
    config_version_id text NOT NULL REFERENCES config_versions(id),
    config_content text NOT NULL,
    config_sha256 text NOT NULL,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','cancelled')),
    operation text NOT NULL DEFAULT 'deploy' CHECK (operation IN ('deploy','retry','rollback')),
    source_release_id text REFERENCES relay_releases(id),
    requested_by text NOT NULL,
    idempotency_key text,
    request_hash text NOT NULL DEFAULT '',
    cancel_requested boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS relay_releases_project_recent ON relay_releases (project_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS relay_releases_request_key ON relay_releases (project_id, requested_by, idempotency_key)
    WHERE idempotency_key IS NOT NULL;
CREATE TABLE IF NOT EXISTS relay_release_tasks (
    id text PRIMARY KEY,
    release_id text NOT NULL REFERENCES relay_releases(id),
    node_id text NOT NULL REFERENCES nodes(id),
    node_name text NOT NULL,
    queue_seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','cancelled')),
    attempt integer NOT NULL DEFAULT 0 CHECK (attempt >= 0),
    progress integer NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
    message text NOT NULL DEFAULT '',
    lease_hash text,
    lease_until timestamptz,
    attempt_deadline timestamptz,
    expires_at timestamptz NOT NULL DEFAULT clock_timestamp() + interval '45 minutes',
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    previous_release_id text REFERENCES relay_releases(id),
    expected_task_id text REFERENCES relay_release_tasks(id),
    result_uncertain boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (release_id, node_id)
);
CREATE INDEX IF NOT EXISTS relay_tasks_node_queue ON relay_release_tasks (node_id, queue_seq)
    WHERE status IN ('queued','running');
CREATE UNIQUE INDEX IF NOT EXISTS relay_tasks_one_active_node ON relay_release_tasks (node_id) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS relay_tasks_lease ON relay_release_tasks (lease_until) WHERE status = 'running';
CREATE INDEX IF NOT EXISTS relay_tasks_queue_expiry ON relay_release_tasks (expires_at) WHERE status = 'queued';
CREATE TABLE IF NOT EXISTS relay_release_events (
    seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    release_id text NOT NULL REFERENCES relay_releases(id),
    task_id text REFERENCES relay_release_tasks(id),
    node_id text,
    kind text NOT NULL,
    status text NOT NULL,
    progress integer NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
    message text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS relay_events_release ON relay_release_events (release_id, seq DESC);
CREATE TABLE IF NOT EXISTS relay_release_receipts (
    task_id text NOT NULL REFERENCES relay_release_tasks(id),
    attempt integer NOT NULL,
    receipt_hash text NOT NULL,
    PRIMARY KEY (task_id, attempt, receipt_hash)
);
CREATE TABLE IF NOT EXISTS relay_release_installations (
    node_id text NOT NULL REFERENCES nodes(id),
    application text NOT NULL,
    environment text NOT NULL,
    release_id text NOT NULL REFERENCES relay_releases(id),
    task_id text NOT NULL REFERENCES relay_release_tasks(id),
    queue_seq bigint NOT NULL,
    PRIMARY KEY (node_id, application, environment)
);
`

const (
	maxReleaseNodes    = 100
	maxReleasePayload  = 128 << 20
	maxReleaseConfig   = 1 << 20
	maxReleaseAttempts = 3
)

var applicationSlug = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type releaseInput struct {
	PackageFormat   string   `json:"packageFormat,omitempty"`
	Name            string   `json:"name"`
	Application     string   `json:"application"`
	Environment     string   `json:"environment"`
	ArtifactID      string   `json:"artifactId"`
	ConfigVersionID string   `json:"configVersionId"`
	NodeIDs         []string `json:"nodeIds"`
}

type releaseRecord struct {
	PackageFormat   string         `json:"packageFormat,omitempty"`
	ID              string         `json:"id"`
	ProjectID       string         `json:"projectId"`
	Name            string         `json:"name"`
	Application     string         `json:"application"`
	Environment     string         `json:"environment"`
	ArtifactID      string         `json:"artifactId"`
	ArtifactName    string         `json:"artifactName"`
	ArtifactVersion string         `json:"artifactVersion"`
	ConfigVersionID string         `json:"configVersionId"`
	Status          string         `json:"status"`
	Operation       string         `json:"operation"`
	SourceReleaseID string         `json:"sourceReleaseId,omitempty"`
	CancelRequested bool           `json:"cancelRequested"`
	NodeCount       int            `json:"nodeCount"`
	Nodes           []releaseNode  `json:"nodes"`
	Events          []releaseEvent `json:"events"`
	CreatedAt       time.Time      `json:"createdAt"`
	UpdatedAt       time.Time      `json:"updatedAt"`
}

type releaseNode struct {
	ID              string    `json:"id"`
	NodeID          string    `json:"nodeId"`
	NodeName        string    `json:"nodeName"`
	Status          string    `json:"status"`
	Attempt         int       `json:"attempt"`
	Progress        int       `json:"progress"`
	Message         string    `json:"message"`
	ResultUncertain bool      `json:"resultUncertain"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type releaseEvent struct {
	Seq       int64     `json:"seq,string"`
	TaskID    string    `json:"taskId,omitempty"`
	NodeID    string    `json:"nodeId,omitempty"`
	Kind      string    `json:"kind"`
	Status    string    `json:"status"`
	Progress  int       `json:"progress"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"createdAt"`
}

type releasePayload struct {
	PackageFormat   string
	ArtifactID      string
	ArtifactName    string
	ArtifactVersion string
	Filename        string
	SHA256          string
	Size            int64
	ConfigVersionID string
	Config          string
	ConfigSHA256    string
}

type releaseTarget struct {
	ID           string
	Name         string
	ExpectedTask string
}

type releaseError struct {
	status  int
	message string
}

func (e *releaseError) Error() string { return e.message }

func releaseConflict(message string) error { return &releaseError{http.StatusConflict, message} }

func respondReleaseError(w http.ResponseWriter, err error) {
	var gate *pq.Error
	if errors.As(err, &gate) && gate.Constraint == "relay_production_change" {
		fail(w, 409, "生产环境需要先申请变更并由其他管理员批准")
		return
	}

	var decision *releaseError
	switch {
	case errors.As(err, &decision):
		fail(w, decision.status, decision.message)
	case errors.Is(err, sql.ErrNoRows):
		fail(w, http.StatusNotFound, "记录不存在")
	default:
		fail(w, http.StatusInternalServerError, "发布服务暂不可用")
	}
}

func (s *Server) registerReleases(mux *http.ServeMux) {
	mux.HandleFunc("PUT /liveops/api/v1/environments/{project}/software-packages/{sha512}", s.uploadHostSoftwareArchive)
	mux.HandleFunc("GET /liveops/api/v1/agent/tasks/{task}/software-package", s.downloadHostSoftwareArchive)
	s.registerBasicAgent(mux)
	s.registerNodeLifecycle(mux)
	s.registerPeerProbeAPI(mux)
	s.registerNodeProvision(mux)
	mux.HandleFunc("GET /liveops/api/v1/environments/{project}/releases", s.listReleases)
	mux.HandleFunc("POST /liveops/api/v1/environments/{project}/releases", s.createRelease)
	mux.HandleFunc("GET /liveops/api/v1/environments/{project}/releases/{release}", s.getRelease)
	mux.HandleFunc("POST /liveops/api/v1/environments/{project}/releases/{release}/cancel", s.cancelRelease)
	mux.HandleFunc("POST /liveops/api/v1/environments/{project}/releases/{release}/retry", s.retryRelease)
	mux.HandleFunc("POST /liveops/api/v1/environments/{project}/releases/{release}/rollback", s.rollbackRelease)
	mux.HandleFunc("POST /liveops/api/v1/agent/claim", s.claimReleaseTask)
	mux.HandleFunc("POST /liveops/api/v1/agent/inventory", s.recordReleaseAgentInventory)
	mux.HandleFunc("GET /liveops/api/v1/agent/tasks/{task}/artifact", s.downloadReleaseArtifact)
	mux.HandleFunc("POST /liveops/api/v1/agent/tasks/{task}/report", s.reportReleaseTask)
}

const releaseColumns = `id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
config_version_id,status,operation,COALESCE(source_release_id,''),cancel_requested,created_at,updated_at,package_format`

type releaseScanner interface{ Scan(...any) error }

func readRelease(row releaseScanner) (releaseRecord, error) {
	var x releaseRecord
	x.Nodes, x.Events = []releaseNode{}, []releaseEvent{}
	err := row.Scan(&x.ID, &x.ProjectID, &x.Name, &x.Application, &x.Environment, &x.ArtifactID, &x.ArtifactName,
		&x.ArtifactVersion, &x.ConfigVersionID, &x.Status, &x.Operation, &x.SourceReleaseID, &x.CancelRequested, &x.CreatedAt, &x.UpdatedAt, &x.PackageFormat)
	return x, err
}

func loadReleaseNodes(ctx context.Context, tx *sql.Tx, releases []releaseRecord) error {
	byID := make(map[string]*releaseRecord, len(releases))
	for i := range releases {
		byID[releases[i].ID] = &releases[i]
	}
	if len(releases) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.release_id,t.id,t.node_id,t.node_name,t.status,t.attempt,t.progress,t.message,t.result_uncertain,t.updated_at
FROM relay_release_tasks t JOIN relay_releases r ON r.id=t.release_id
WHERE r.project_id=$1 AND t.release_id=ANY($2) ORDER BY t.queue_seq`, releases[0].ProjectID, pq.Array(releaseIDs(releases)))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n releaseNode
		if err := rows.Scan(&id, &n.ID, &n.NodeID, &n.NodeName, &n.Status, &n.Attempt, &n.Progress, &n.Message, &n.ResultUncertain, &n.UpdatedAt); err != nil {
			return err
		}
		if r := byID[id]; r != nil {
			r.Nodes = append(r.Nodes, n)
			r.NodeCount++
		}
	}
	return rows.Err()
}

func releaseIDs(releases []releaseRecord) []string {
	ids := make([]string, len(releases))
	for i := range releases {
		ids[i] = releases[i].ID
	}
	return ids
}

func loadReleaseEvents(ctx context.Context, tx *sql.Tx, release *releaseRecord) error {
	rows, err := tx.QueryContext(ctx, `SELECT seq,COALESCE(task_id,''),COALESCE(node_id,''),kind,status,progress,message,created_at
FROM (SELECT * FROM relay_release_events WHERE release_id=$1 ORDER BY seq DESC LIMIT 500) e ORDER BY seq`, release.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e releaseEvent
		if err := rows.Scan(&e.Seq, &e.TaskID, &e.NodeID, &e.Kind, &e.Status, &e.Progress, &e.Message, &e.CreatedAt); err != nil {
			return err
		}
		release.Events = append(release.Events, e)
	}
	return rows.Err()
}

func (s *Server) readReleaseDetail(ctx context.Context, project, id string) (releaseRecord, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return releaseRecord{}, err
	}
	defer tx.Rollback()
	release, err := readRelease(tx.QueryRowContext(ctx, `SELECT `+releaseColumns+` FROM relay_releases WHERE project_id=$1 AND id=$2`, project, id))
	if err != nil {
		return release, err
	}
	releases := []releaseRecord{release}
	if err := loadReleaseNodes(ctx, tx, releases); err != nil {
		return release, err
	}
	release = releases[0]
	if err := loadReleaseEvents(ctx, tx, &release); err != nil {
		return release, err
	}
	return release, tx.Commit()
}

func (s *Server) listReleases(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	q := r.URL.Query()
	limit, ok := readLimit(w, r, 200, 200)
	if !ok {
		return
	}
	var before releaseCursor
	var err error
	if raw := q.Get("before"); raw != "" {
		before, err = parseReleaseCursor(raw)
		if err != nil {
			changeHTTP(w, err)
			return
		}
	}
	status := q.Get("status")
	switch status {
	case "", "running", "queued", "cancelled", "failed", "succeeded":
	default:
		fail(w, 400, "发布状态无效")
		return
	}
	term := q.Get("q")
	if len(term) > 256 {
		fail(w, 400, "搜索文本过长")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	page, err := loadReleasePage(ctx, tx, r.PathValue("project"), limit, before, status, term)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if q.Has("paged") {
		writeJSON(w, 200, page)
	} else {
		writeJSON(w, 200, page.Items)
	}
}
func (s *Server) getRelease(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	s.writeReleaseDetail(w, r, r.PathValue("release"), http.StatusOK)
}

func (s *Server) writeReleaseDetail(w http.ResponseWriter, r *http.Request, id string, status int) {
	release, err := s.readReleaseDetail(r.Context(), r.PathValue("project"), id)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, status, release)
}

func validReleaseText(text string, size int) bool {
	return utf8.ValidString(text) && len(text) > 0 && len(text) <= size && strings.IndexFunc(text, unicode.IsControl) == -1
}

func validReleaseEnvironment(environment string) bool {
	return validReleaseText(environment, 80) && environment != "." && environment != ".." && !strings.ContainsAny(environment, `/\`)
}

func normalizeReleaseInput(input *releaseInput) error {
	if input.PackageFormat != "" && input.PackageFormat != "executable" && input.PackageFormat != "elasticsearch-tar" {
		return &releaseError{http.StatusBadRequest, "软件包格式须为 Linux 可执行文件或 Elasticsearch 压缩包"}
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Application = strings.TrimSpace(input.Application)
	input.Environment = strings.TrimSpace(input.Environment)
	if !validReleaseText(input.Name, 160) || !applicationSlug.MatchString(input.Application) || !validReleaseEnvironment(input.Environment) {
		return &releaseError{http.StatusBadRequest, "请提供发布名称、有效的应用标识和环境"}
	}
	if !validReleaseText(input.ArtifactID, 128) || !validReleaseText(input.ConfigVersionID, 128) {
		return &releaseError{http.StatusBadRequest, "请指定制品和配置版本"}
	}
	if len(input.NodeIDs) == 0 || len(input.NodeIDs) > maxReleaseNodes {
		return &releaseError{http.StatusBadRequest, "请选择 1 至 100 个节点"}
	}
	sort.Strings(input.NodeIDs)
	for i, id := range input.NodeIDs {
		if !validReleaseText(id, 128) || i > 0 && id == input.NodeIDs[i-1] {
			return &releaseError{http.StatusBadRequest, "节点标识无效或重复"}
		}
	}
	return nil
}

func releaseHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func releaseRequestKey(r *http.Request) (string, error) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key != "" && !validReleaseText(key, 128) {
		return "", &releaseError{http.StatusBadRequest, "幂等键无效"}
	}
	return key, nil
}

func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "liveops:release:project:"+project)
	return err
}

func findReleaseRequest(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint string) (string, error) {
	if key == "" {
		return "", nil
	}
	var id, existing string
	err := tx.QueryRowContext(ctx, `SELECT id,request_hash FROM relay_releases WHERE project_id=$1 AND requested_by=$2 AND idempotency_key=$3`, project, actor, key).Scan(&id, &existing)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if existing != fingerprint {
		return "", releaseConflict("该幂等键已用于不同的发布请求")
	}
	return id, nil
}

func readReleasePayload(ctx context.Context, tx *sql.Tx, project string, input releaseInput) (releasePayload, error) {
	if _, err := requireEnvironment(ctx, tx, project, input.Environment); err != nil {
		return releasePayload{}, err
	}
	x := releasePayload{PackageFormat: input.PackageFormat, ArtifactID: input.ArtifactID, ConfigVersionID: input.ConfigVersionID}
	err := tx.QueryRowContext(ctx, `SELECT name,version::text,filename,sha256,octet_length(body) FROM artifacts WHERE project_id=$1 AND id=$2`, project, input.ArtifactID).
		Scan(&x.ArtifactName, &x.ArtifactVersion, &x.Filename, &x.SHA256, &x.Size)
	if errors.Is(err, sql.ErrNoRows) {
		return x, &releaseError{http.StatusBadRequest, "当前环境中找不到指定的制品"}
	}
	if err != nil {
		return x, err
	}
	x.SHA256 = strings.ToLower(x.SHA256)
	if hash, err := hex.DecodeString(x.SHA256); err != nil || len(hash) != sha256.Size || x.Size < 1 || x.Size > maxReleasePayload {
		return x, &releaseError{http.StatusBadRequest, "制品大小或 SHA-256 无效"}
	}
	if input.PackageFormat != "" {
		var header []byte
		if err := tx.QueryRowContext(ctx, "SELECT substring(body from 1 for 4097) FROM artifacts WHERE project_id=$1 AND id=$2", project, x.ArtifactID).Scan(&header); err != nil {
			return x, err
		}
		if input.PackageFormat == "elasticsearch-tar" {
			if _, err := hostsoftware.Parse(header); err != nil {
				return x, &releaseError{http.StatusBadRequest, "请选择包含版本及 SHA-512 的 Elasticsearch 安装清单"}
			}
		} else if !bytes.HasPrefix(header, []byte("\x7fELF")) {
			return x, &releaseError{http.StatusBadRequest, "请选择 Linux ELF 可执行制品"}
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT content FROM config_versions WHERE project_id=$1 AND id=$2 AND environment=$3`, project, input.ConfigVersionID, input.Environment).Scan(&x.Config)
	if errors.Is(err, sql.ErrNoRows) {
		return x, &releaseError{http.StatusBadRequest, "找不到当前环境下该部署目标的配置版本"}
	}
	if err != nil {
		return x, err
	}
	if len(x.Config) > maxReleaseConfig {
		return x, &releaseError{http.StatusBadRequest, "配置版本超过 1 MiB"}
	}
	x.ConfigSHA256 = releaseHash([]byte(x.Config))
	return x, nil
}

func readReleaseTargets(ctx context.Context, tx *sql.Tx, project, environment string, ids []string) ([]releaseTarget, error) {
	targets := make([]releaseTarget, 0, len(ids))
	for _, id := range ids {
		target := releaseTarget{ID: id}
		err := tx.QueryRowContext(ctx, `SELECT name FROM nodes WHERE project_id=$1 AND id=$2 AND environment=$3 AND disabled_at IS NULL AND NOT EXISTS(SELECT 1 FROM inventory_assets a WHERE a.project_id=$1 AND a.node_id=$2 AND a.retired_at IS NOT NULL)`, project, id, environment).Scan(&target.Name)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, &releaseError{http.StatusBadRequest, "所选节点必须属于当前环境和部署目标"}
		}
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func insertRelease(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint, operation, source string, input releaseInput, payload releasePayload, targets []releaseTarget) (string, error) {
	if err := allowDeploy(ctx, tx, project, input.Application, actor); err != nil {
		return "", err
	}
	if err := bindApplication(ctx, tx, project, input.Application); err != nil {
		return "", err
	}
	id := uid()
	_, err := tx.ExecContext(ctx, `INSERT INTO relay_releases
(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,operation,source_release_id,requested_by,idempotency_key,request_hash,package_format)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,NULLIF($16,''),$17,NULLIF($18,''),$19,$20)`,
		id, project, input.Name, input.Application, input.Environment, payload.ArtifactID, payload.ArtifactName, payload.ArtifactVersion, payload.Filename, payload.SHA256,
		payload.Size, payload.ConfigVersionID, payload.Config, payload.ConfigSHA256, operation, source, actor, key, fingerprint, payload.PackageFormat)
	if err != nil {
		return "", err
	}
	for _, target := range targets {
		_, err := tx.ExecContext(ctx, `INSERT INTO relay_release_tasks(id,release_id,node_id,node_name,expected_task_id) VALUES ($1,$2,$3,$4,NULLIF($5,''))`, uid(), id, target.ID, target.Name, target.ExpectedTask)
		if err != nil {
			return "", err
		}
	}
	if err := addReleaseEvent(ctx, tx, id, "", "", operation, "queued", 0, "发布已进入节点队列"); err != nil {
		return "", err
	}
	if err := audit(ctx, tx, project, actor, "release."+operation, id); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Server) createRelease(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	var input releaseInput
	if !decode(w, r, &input) {
		return
	}
	if err := normalizeReleaseInput(&input); err != nil {
		respondReleaseError(w, err)
		return
	}
	key, err := releaseRequestKey(r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	canonical, err := json.Marshal(input)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	id, created, err := s.createReleaseTransaction(ctx, project, actor.ID, key, releaseHash(canonical), input)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.writeReleaseDetail(w, r, id, status)
}

func (s *Server) createReleaseTransaction(ctx context.Context, project, actor, key, fingerprint string, input releaseInput) (string, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	id, fresh, err := s.reserveRelease(ctx, tx, project, actor, key, fingerprint, input)
	if err != nil {
		return "", false, err
	}
	return id, fresh, tx.Commit()
}

// Reserve the native release and its immutable inputs in the caller's transaction.
func (s *Server) reserveRelease(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint string, input releaseInput) (string, bool, error) {
	if err := lockReleaseProject(ctx, tx, project); err != nil {
		return "", false, err
	}
	if err := authorizeChange(ctx, tx, project, actor, "operator"); err != nil {
		return "", false, err
	}
	if existing, err := findReleaseRequest(ctx, tx, project, actor, key, fingerprint); err != nil || existing != "" {
		return existing, false, err
	}
	payload, err := readReleasePayload(ctx, tx, project, input)
	if err != nil {
		return "", false, err
	}
	targets, err := readReleaseTargets(ctx, tx, project, input.Environment, input.NodeIDs)
	if err != nil {
		return "", false, err
	}
	id, err := insertRelease(ctx, tx, project, actor, key, fingerprint, "deploy", "", input, payload, targets)
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

func addReleaseEvent(ctx context.Context, tx *sql.Tx, release, task, node, kind, status string, progress int, message string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO relay_release_events(release_id,task_id,node_id,kind,status,progress,message)
VALUES ($1,NULLIF($2,''),NULLIF($3,''),$4,$5,$6,$7)`, release, task, node, kind, status, progress, message)
	return err
}
