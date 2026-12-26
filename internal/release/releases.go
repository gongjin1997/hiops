package release

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"

	"hiops/internal/store"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/iam/perm"

	"github.com/lib/pq"
)

// Service owns catalog (nodes, configs, artifacts), releases, changes, SSE events, and host software packages.
type Service struct {
	DB     *sql.DB
	Routes *httpx.RouteRegistry

	SoftwarePackageRoot  string
	CredentialKey        string
	WithEnvTables        func(ctx context.Context, tx *sql.Tx, project string, createIfMissing bool, fn func() error) error
	ProjectAuth          func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	RecordAgentInventory func(http.ResponseWriter, *http.Request)
	NodeBusyCheck        func(context.Context, *sql.Tx, string) (bool, error)
	// RecordInventoryChangeTx records a finished release task against a host
	// tracked in the delivery inventory, through the delivery inventory's
	// single entry point.
	RecordInventoryChangeTx inventoryRecorder
	RequireHosts            func(ctx context.Context, tx *sql.Tx, envID string, hosts []string) error
	OpenObjectStoreArtifact func(ctx context.Context, envID, location string) (io.ReadCloser, error)
	downloads               downloadConcurrencyTracker
}

func (s *Service) withEnvTables(ctx context.Context, tx *sql.Tx, project string, createIfMissing bool, fn func() error) error {
	if s.WithEnvTables != nil {
		return s.WithEnvTables(ctx, tx, project, createIfMissing, fn)
	}
	return store.WithEnvironmentTablesIfScoped(ctx, tx, project, fn)
}

const ReleaseSchema = `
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
	MaxReleaseNodes    = 1000
	maxReleasePayload  = 10 << 30 // 10 GiB configurable ceiling for streamed unified artifacts (问题 28)
	maxReleaseConfig   = 1 << 20
	maxReleaseAttempts = 3
)

var ApplicationSlug = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type ReleaseInput struct {
	PackageFormat          string   `json:"packageFormat,omitempty" label:"软件包格式" enum:"executable,elasticsearch-tar,generic-tar" desc:"留空按默认格式处理；支持 executable（Linux 可执行文件）、elasticsearch-tar 或 generic-tar"`
	Name                   string   `json:"name,omitempty" label:"发布名称" maxLength:"160" desc:"选填；留空时按“应用标识 制品版本”自动生成"`
	Application            string   `json:"application" label:"应用标识" required:"true" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Environment            string   `json:"environment" label:"目标部署环境" required:"true" minLength:"1" maxLength:"80"`
	ArtifactID             string   `json:"artifactId" label:"制品编号" required:"true" minLength:"1" maxLength:"128"`
	ConfigVersionID        string   `json:"configVersionId,omitempty" label:"配置版本编号" maxLength:"128" desc:"选填；留空时沿用该应用在该环境最近一次成功发布的配置，首次发布须选择"`
	NodeIDs                []string `json:"nodeIds" label:"目标节点编号列表" required:"true" desc:"选择 1 至 1000 个属于当前环境的执行节点"`
	MaxConcurrentDownloads int      `json:"maxConcurrentDownloads,omitempty" label:"最大并发下载数" minimum:"0" desc:"0 表示不限制并发下载数"`
	MaxConcurrentInstalls  int      `json:"maxConcurrentInstalls,omitempty" label:"最大并发安装数" minimum:"0" desc:"0 表示不限制并发安装数"`
	ConfirmEnvironment     string   `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"向生产环境发起发布时须填写当前环境名称进行二次确认"`
}

type ReleaseRecord struct {
	PackageFormat          string         `json:"packageFormat,omitempty"`
	ID                     string         `json:"id"`
	ProjectID              string         `json:"projectId"`
	Name                   string         `json:"name"`
	Application            string         `json:"application"`
	Environment            string         `json:"environment"`
	ArtifactID             string         `json:"artifactId"`
	ArtifactName           string         `json:"artifactName"`
	ArtifactVersion        string         `json:"artifactVersion"`
	ConfigVersionID        string         `json:"configVersionId"`
	Status                 string         `json:"status"`
	Operation              string         `json:"operation"`
	SourceReleaseID        string         `json:"sourceReleaseId,omitempty"`
	CancelRequested        bool           `json:"cancelRequested"`
	MaxConcurrentDownloads int            `json:"maxConcurrentDownloads,omitempty"`
	MaxConcurrentInstalls  int            `json:"maxConcurrentInstalls,omitempty"`
	NodeCount              int            `json:"nodeCount"`
	Nodes                  []ReleaseNode  `json:"nodes" present:"true"` // readRelease always fills them
	Events                 []ReleaseEvent `json:"events" present:"true"`
	CreatedAt              time.Time      `json:"createdAt"`
	UpdatedAt              time.Time      `json:"updatedAt"`
}

type ReleaseNode struct {
	Maintenance          bool      `json:"maintenance,omitempty" desc:"当前主机处于维护中，重试和回滚时提示"`
	ReleaseBlockedReason string    `json:"releaseBlockedReason,omitempty" desc:"当前不能参与发布的原因，不改变历史任务结果"`
	ID                   string    `json:"id"`
	NodeID               string    `json:"nodeId"`
	NodeName             string    `json:"nodeName"`
	Status               string    `json:"status"`
	Attempt              int       `json:"attempt"`
	Progress             int       `json:"progress"`
	Message              string    `json:"message"`
	ResultUncertain      bool      `json:"resultUncertain"`
	UpdatedAt            time.Time `json:"updatedAt"`
}

type ReleaseEvent struct {
	Seq       int64     `json:"seq,string"`
	TaskID    string    `json:"taskId,omitempty"`
	NodeID    string    `json:"nodeId,omitempty"`
	Kind      string    `json:"kind"`
	Status    string    `json:"status"`
	Progress  int       `json:"progress"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"createdAt"`
}

type ReleasePayload struct {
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

type ReleaseTarget struct {
	ID           string
	Name         string
	ExpectedTask string
	Maintenance  bool
}

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Request: []byte{}, RequestMediaType: "application/octet-stream", AdditionalMediaTypes: []string{"application/gzip"}, Method: "PUT", Pattern: "/environments/{project}/software-packages/{sha512}", Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "上传主机软件包归档文件"}, s.uploadHostSoftwareArchive)
	httpx.HandleAgentRoute(mux, "GET", agentproto.TaskPattern+agentproto.TaskSoftwarePackage, s.downloadHostSoftwareArchive)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/releases", Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询软件发布列表"}, s.listReleases)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{project}/releases", Permission: perm.PermReleaseExecute, Scope: httpx.ScopeApplication, EnvParam: "project", Summary: "发起软件发布", Request: ReleaseInput{}}, s.createRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "GET", Pattern: "/environments/{project}/releases/{release}", Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "获取软件发布详情"}, s.getRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, NoRequestBody: true, Method: "POST", Pattern: "/environments/{project}/releases/{release}/cancel", Permission: perm.PermReleaseExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "取消软件发布"}, s.cancelRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{project}/releases/{release}/retry", Permission: perm.PermReleaseExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "重试软件发布失败或已取消节点", Request: ReleaseActionConfirmRequest{}}, s.retryRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{project}/releases/{release}/rollback", Permission: perm.PermReleaseRollback, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "回滚软件发布到上一安装版本", Request: ReleaseActionConfirmRequest{}}, s.rollbackRelease)
	httpx.HandleAgentRoute(mux, "POST", agentproto.ReleaseClaimPath, s.claimReleaseTask)
	httpx.HandleAgentRoute(mux, "POST", agentproto.HeartbeatPath, s.heartbeatReleaseAgent)
	httpx.HandleAgentRoute(mux, "POST", agentproto.InventoryPath, s.RecordAgentInventory)
	httpx.HandleAgentRoute(mux, "GET", agentproto.TaskPattern+agentproto.TaskArtifact, s.downloadReleaseArtifact)
	httpx.HandleAgentRoute(mux, "POST", agentproto.TaskPattern+agentproto.TaskReport, s.reportReleaseTask)
}

const releaseColumns = `id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
config_version_id,status,operation,COALESCE(source_release_id,''),cancel_requested,created_at,updated_at,package_format,max_concurrent_downloads,max_concurrent_installs`

type ReleaseScanner interface{ Scan(...any) error }

func readRelease(row ReleaseScanner) (ReleaseRecord, error) {
	var x ReleaseRecord
	x.Nodes, x.Events = []ReleaseNode{}, []ReleaseEvent{}
	err := row.Scan(&x.ID, &x.ProjectID, &x.Name, &x.Application, &x.Environment, &x.ArtifactID, &x.ArtifactName,
		&x.ArtifactVersion, &x.ConfigVersionID, &x.Status, &x.Operation, &x.SourceReleaseID, &x.CancelRequested, &x.CreatedAt, &x.UpdatedAt, &x.PackageFormat, &x.MaxConcurrentDownloads, &x.MaxConcurrentInstalls)
	return x, err
}

func loadReleaseNodes(ctx context.Context, tx *sql.Tx, releases []ReleaseRecord) error {
	byID := make(map[string]*ReleaseRecord, len(releases))
	for i := range releases {
		byID[releases[i].ID] = &releases[i]
	}
	if len(releases) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.release_id,t.id,t.node_id,t.node_name,t.status,t.attempt,t.progress,t.message,t.result_uncertain,t.updated_at
FROM release_tasks t JOIN release_records r ON r.id=t.release_id
WHERE r.project_id=$1 AND t.release_id=ANY($2) ORDER BY t.queue_seq`, releases[0].ProjectID, pq.Array(releaseIDs(releases)))
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var ids []string
	for rows.Next() {
		var id string
		var n ReleaseNode
		if err := rows.Scan(&id, &n.ID, &n.NodeID, &n.NodeName, &n.Status, &n.Attempt, &n.Progress, &n.Message, &n.ResultUncertain, &n.UpdatedAt); err != nil {
			return err
		}
		if r := byID[id]; r != nil {
			r.Nodes = append(r.Nodes, n)
			r.NodeCount++
			if !seen[n.NodeID] {
				ids = append(ids, n.NodeID)
				seen[n.NodeID] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Load current eligibility once per page. Historical task status, node names
	// and the maintenance events recorded at enqueue time stay unchanged.
	states, err := releaseNodeStates(ctx, tx, releases[0].ProjectID, ids)
	if err != nil {
		return err
	}
	for _, r := range releases {
		for j := range r.Nodes {
			node := &r.Nodes[j]
			st, ok := states[node.NodeID]
			node.Maintenance = st.maintenance
			switch {
			case !ok:
				node.ReleaseBlockedReason = "节点不存在"
			case st.environment != r.Environment:
				node.ReleaseBlockedReason = "节点环境已改变"
			default:
				node.ReleaseBlockedReason = st.unavailable()
			}
		}
	}
	return nil
}

func releaseIDs(releases []ReleaseRecord) []string {
	ids := make([]string, len(releases))
	for i := range releases {
		ids[i] = releases[i].ID
	}
	return ids
}

func loadReleaseEvents(ctx context.Context, tx *sql.Tx, release *ReleaseRecord) error {
	rows, err := tx.QueryContext(ctx, `SELECT seq,COALESCE(task_id,''),COALESCE(node_id,''),kind,status,progress,message,created_at
FROM (SELECT * FROM release_events WHERE release_id=$1 ORDER BY seq DESC LIMIT 500) e ORDER BY seq`, release.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e ReleaseEvent
		if err := rows.Scan(&e.Seq, &e.TaskID, &e.NodeID, &e.Kind, &e.Status, &e.Progress, &e.Message, &e.CreatedAt); err != nil {
			return err
		}
		release.Events = append(release.Events, e)
	}
	return rows.Err()
}

func (s *Service) ReadReleaseDetail(ctx context.Context, project, id string) (ReleaseRecord, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return ReleaseRecord{}, err
	}
	defer tx.Rollback()
	release, err := readRelease(tx.QueryRowContext(ctx, `SELECT `+releaseColumns+` FROM release_records WHERE project_id=$1 AND id=$2`, project, id))
	if err != nil {
		return release, err
	}
	releases := []ReleaseRecord{release}
	if err := loadReleaseNodes(ctx, tx, releases); err != nil {
		return release, err
	}
	release = releases[0]
	if err := loadReleaseEvents(ctx, tx, &release); err != nil {
		return release, err
	}
	return release, tx.Commit()
}

func (s *Service) listReleases(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	q := r.URL.Query()
	limit, ok := httpx.ReadLimit(w, r, 200, 200)
	if !ok {
		return
	}
	var before releaseCursor
	var err error
	if raw := q.Get("before"); raw != "" {
		before, err = parseReleaseCursor(raw)
		if err != nil {
			httpx.ChangeHTTP(w, err)
			return
		}
	}
	application, environment := q.Get("application"), q.Get("environment")
	if len(q["application"]) > 1 || application != "" && !ApplicationSlug.MatchString(application) {
		httpx.Fail(w, 400, "发布应用筛选无效")
		return
	}
	if len(q["environment"]) > 1 || environment != "" && !ValidReleaseEnvironment(environment) {
		httpx.Fail(w, 400, "发布部署目标筛选无效")
		return
	}
	status := q.Get("status")
	switch status {
	case "", "running", "queued", "cancelled", "failed", "succeeded":
	default:
		httpx.Fail(w, 400, "发布状态无效")
		return
	}
	term := q.Get("q")
	if len(term) > 256 {
		httpx.Fail(w, 400, "搜索文本过长")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	page, err := loadReleasePage(ctx, tx, r.PathValue("project"), limit, before, status, term, application, environment)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if q.Has("paged") {
		httpx.WriteJSON(w, 200, page)
	} else {
		httpx.WriteJSON(w, 200, page.Items)
	}
}
func (s *Service) getRelease(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	s.writeReleaseDetail(w, r, r.PathValue("release"), http.StatusOK)
}

func (s *Service) writeReleaseDetail(w http.ResponseWriter, r *http.Request, id string, status int) {
	release, err := s.ReadReleaseDetail(r.Context(), r.PathValue("project"), id)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, status, release)
}

func ValidReleaseText(text string, size int) bool {
	return utf8.ValidString(text) && len(text) > 0 && len(text) <= size && strings.IndexFunc(text, unicode.IsControl) == -1
}

func ValidReleaseEnvironment(environment string) bool {
	return ValidReleaseText(environment, 80) && environment != "." && environment != ".." && !strings.ContainsAny(environment, `/\`)
}

func releaseFieldsError(fe httpx.FieldErrors) error {
	fields := fe.List()
	if len(fields) == 0 {
		return &httpx.ReleaseError{
			Status:  http.StatusUnprocessableEntity,
			Code:    httpx.ErrCodeValidationFailed,
			Message: "请求参数校验未通过",
		}
	}
	summary := fields[0].Message
	if len(fields) > 1 {
		summary = fields[0].Message + "（共 " + strconv.Itoa(len(fields)) + " 项校验失败）"
	}
	return &httpx.ReleaseError{
		Status:  http.StatusUnprocessableEntity,
		Code:    httpx.ErrCodeValidationFailed,
		Message: summary,
		Details: map[string]any{"fields": fields},
	}
}

func releaseFieldError(field, message string) error {
	var fe httpx.FieldErrors
	fe.Add(field, message)
	return releaseFieldsError(fe)
}

func appendReleaseErrorFields(dst *httpx.FieldErrors, err error) (bool, bool) {
	var re *httpx.ReleaseError
	if !errors.As(err, &re) || re.Status != http.StatusUnprocessableEntity || re.Details == nil {
		return false, false
	}
	list, ok := re.Details["fields"].([]httpx.FieldError)
	if !ok || len(list) == 0 {
		return false, false
	}
	hasEnvErr := false
	for _, f := range list {
		if f.Field == "environment" {
			hasEnvErr = true
		}
		dst.Add(f.Field, f.Message)
	}
	return true, hasEnvErr
}

func NormalizeReleaseInput(input *ReleaseInput) error {
	var fe httpx.FieldErrors
	if input.PackageFormat != "" && input.PackageFormat != "executable" && input.PackageFormat != "elasticsearch-tar" && input.PackageFormat != "generic-tar" {
		fe.Add("packageFormat", "软件包格式须为 Linux 可执行文件、Elasticsearch 压缩包或通用服务包（generic-tar）")
	}
	if input.MaxConcurrentDownloads < 0 {
		fe.Add("maxConcurrentDownloads", "并发下载上限不能为负数")
	}
	if input.MaxConcurrentInstalls < 0 {
		fe.Add("maxConcurrentInstalls", "并发安装上限不能为负数")
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Application = strings.TrimSpace(input.Application)
	input.Environment = strings.TrimSpace(input.Environment)
	input.ArtifactID = strings.TrimSpace(input.ArtifactID)
	input.ConfigVersionID = strings.TrimSpace(input.ConfigVersionID)
	if input.Name != "" && !ValidReleaseText(input.Name, 160) {
		fe.Add("name", "发布名称不超过 160 字节，也不能含控制字符")
	}
	if !ApplicationSlug.MatchString(input.Application) {
		fe.Add("application", "应用标识须以字母或数字开头，只含字母、数字、下划线和短横线，最长 64 个字符")
	}
	if !ValidReleaseEnvironment(input.Environment) {
		fe.Add("environment", "请选择有效的部署目标环境")
	}
	if !ValidReleaseText(input.ArtifactID, 128) {
		fe.Add("artifactId", "请选择要发布的制品")
	}
	if input.ConfigVersionID != "" && !ValidReleaseText(input.ConfigVersionID, 128) {
		fe.Add("configVersionId", "配置版本编号无效")
	}
	// Blank entries and repeated nodes are dropped rather than rejected: selecting a node twice
	// means the same thing as selecting it once.
	nodes := make([]string, 0, len(input.NodeIDs))
	for _, id := range input.NodeIDs {
		if id = strings.TrimSpace(id); id != "" {
			nodes = append(nodes, id)
		}
	}
	sort.Strings(nodes)
	input.NodeIDs = slices.Compact(nodes)
	if len(input.NodeIDs) == 0 || len(input.NodeIDs) > MaxReleaseNodes {
		fe.Add("nodeIds", "请选择 1 至 "+strconv.Itoa(MaxReleaseNodes)+" 个节点")
	} else {
		for _, id := range input.NodeIDs {
			if !ValidReleaseText(id, 128) {
				fe.Add("nodeIds", "节点标识无效："+id)
				break
			}
		}
	}
	if fe.Any() {
		return releaseFieldsError(fe)
	}
	return nil
}

func ReleaseHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ReleaseRequestKey(r *http.Request) (string, error) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key != "" && !ValidReleaseText(key, 128) {
		return "", &httpx.ReleaseError{Status: http.StatusBadRequest, Message: "幂等键无效"}
	}
	return key, nil
}

func findReleaseRequest(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint string) (string, error) {
	if key == "" {
		return "", nil
	}
	var id, existing string
	err := tx.QueryRowContext(ctx, `SELECT id,request_hash FROM release_records WHERE project_id=$1 AND requested_by=$2 AND idempotency_key=$3`, project, actor, key).Scan(&id, &existing)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if existing != fingerprint {
		return "", httpx.ReleaseConflict("该幂等键已用于不同的发布请求")
	}
	return id, nil
}

// ReadReleasePayloadWithKey resolves artifact metadata and a unified config file revision
// (config_revision joined with config_file) for a release (方案 6.5).
func ReadReleasePayloadWithKey(ctx context.Context, tx *sql.Tx, project string, input ReleaseInput, credentialKey string) (ReleasePayload, error) {
	var fe httpx.FieldErrors
	envValid := true
	if err := requireTargetEnvironment(ctx, tx, project, input.Environment); err != nil {
		var re *httpx.ReleaseError
		if errors.As(err, &re) && re.Status == http.StatusBadRequest {
			fe.Add("environment", re.Message)
			envValid = false
		} else {
			return ReleasePayload{}, err
		}
	}
	x := ReleasePayload{PackageFormat: input.PackageFormat, ArtifactID: input.ArtifactID, ConfigVersionID: input.ConfigVersionID}
	var header []byte
	var storageKind, storageLocation string
	err := store.WithEnvironmentTablesIfScoped(ctx, tx, project, func() error {
		if err := tx.QueryRowContext(ctx, `SELECT name,version::text,filename,digest,
 CASE WHEN storage_kind='inline' AND body IS NOT NULL THEN octet_length(body) ELSE size_bytes END,
 coalesce(storage_kind,'inline'), coalesce(storage_location,'')
 FROM software_artifacts WHERE project_id=$1 AND id=$2 AND artifact_type IN ('release','kitting','repository','manual_upload')`, project, input.ArtifactID).
			Scan(&x.ArtifactName, &x.ArtifactVersion, &x.Filename, &x.SHA256, &x.Size, &storageKind, &storageLocation); err != nil {
			return err
		}
		if input.PackageFormat != "" && input.PackageFormat != "generic-tar" {
			if storageKind == "local" && storageLocation != "" {
				f, oerr := os.Open(strings.TrimPrefix(storageLocation, "file://"))
				if oerr != nil {
					return oerr
				}
				buf := make([]byte, 4097)
				n, rerr := f.Read(buf)
				_ = f.Close()
				if rerr != nil && !errors.Is(rerr, io.EOF) {
					return rerr
				}
				header = buf[:n]
			} else if storageKind == "inline" {
				if err := tx.QueryRowContext(ctx, `SELECT substring(body from 1 for 4097)
 FROM software_artifacts WHERE project_id=$1 AND id=$2 AND artifact_type IN ('release','kitting','repository','manual_upload')`, project, x.ArtifactID).Scan(&header); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		fe.Add("artifactId", "当前环境中找不到指定的制品")
	} else if err != nil {
		return x, err
	} else {
		x.SHA256 = strings.ToLower(x.SHA256)
		if hash, herr := hex.DecodeString(x.SHA256); herr != nil || len(hash) != sha256.Size || x.Size < 1 || x.Size > maxReleasePayload {
			fe.Add("artifactId", "制品大小或 SHA-256 无效")
		} else if input.PackageFormat != "" {
			if input.PackageFormat == "elasticsearch-tar" {
				if _, perr := agentproto.ParseSoftwareManifest(header); perr != nil {
					fe.Add("packageFormat", "请选择包含版本及 SHA-512 的 Elasticsearch 安装清单")
				}
			} else if input.PackageFormat == "executable" && !bytes.HasPrefix(header, []byte("\x7fELF")) {
				fe.Add("packageFormat", "请选择 Linux ELF 可执行制品")
			}
		}
	}
	if envValid && input.ConfigVersionID == "" {
		// R-10: no config version chosen -> keep the config of the latest successful
		// release of this application in this environment.
		err = tx.QueryRowContext(ctx, `SELECT config_version_id,config_content,config_sha256 FROM release_records
 WHERE project_id=$1 AND application=$2 AND environment=$3 AND status='succeeded'
 ORDER BY created_at DESC, id DESC LIMIT 1`, project, input.Application, input.Environment).Scan(&x.ConfigVersionID, &x.Config, &x.ConfigSHA256)
		if errors.Is(err, sql.ErrNoRows) {
			fe.Add("configVersionId", "这个应用在该环境还没有成功的发布，首次发布请选择配置版本")
		} else if err != nil {
			return x, err
		}
	} else if envValid {
		var fileID, encoding string
		var rawConfig []byte
		err = store.WithEnvironmentTablesIfScoped(ctx, tx, project, func() error {
			return tx.QueryRowContext(ctx, `SELECT f.id, r.contents, r.content_encoding
 FROM config_file_revisions r
 JOIN config_files f ON f.id = r.file_id
 WHERE r.version_id = $1
   AND (
     (f.file_kind = 'release' AND f.project_id = $2 AND f.environment = $3
      AND (f.release_application='' OR f.release_application=$4))
     OR (f.file_kind = 'appcfg' AND (f.project_id = $2 OR f.project_id = '' OR f.appid = $2))
   )`, input.ConfigVersionID, project, input.Environment, input.Application).Scan(&fileID, &rawConfig, &encoding)
		})
		if errors.Is(err, sql.ErrNoRows) {
			fe.Add("configVersionId", "找不到当前环境下该部署目标的配置版本")
		} else if err != nil {
			return x, err
		} else {
			x.Config, err = configcenter.DecodeConfigRevisionContent(fileID, encoding, rawConfig, credentialKey)
			if err != nil {
				fe.Add("configVersionId", "无法解密所选配置文件版本")
			} else if len(x.Config) > maxReleaseConfig {
				fe.Add("configVersionId", "配置版本超过 1 MiB")
			} else {
				x.ConfigSHA256 = ReleaseHash([]byte(x.Config))
			}
		}
	}
	if fe.Any() {
		return x, releaseFieldsError(fe)
	}
	return x, nil
}

type releaseNodeState struct {
	name, environment                       string
	disabled, retired, pending, maintenance bool
}

func (n releaseNodeState) unavailable() string {
	switch {
	case n.disabled:
		return "已停用"
	case n.retired:
		return "已退役"
	case n.pending:
		return "未接入"
	default:
		return ""
	}
}

// 新发布、重试和回滚都按当前节点和主机状态判断，不能沿用上一次发布时的状态。
func releaseNodeStates(ctx context.Context, tx *sql.Tx, project string, ids []string) (map[string]releaseNodeState, error) {
	found := make(map[string]releaseNodeState, len(ids))
	if len(ids) == 0 {
		return found, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT n.id,n.name,n.environment,n.disabled_at IS NOT NULL,
 `+hostref.NodeRetired("n")+`,n.token_hash=''
 FROM node_agents n WHERE n.project_id=$1 AND n.id=ANY($2)`, project, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st releaseNodeState
		if err := rows.Scan(&id, &st.name, &st.environment, &st.disabled, &st.retired, &st.pending); err != nil {
			return nil, err
		}
		found[id] = st
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	maintenance, err := hostref.MaintenanceNodes(ctx, tx, project, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range maintenance {
		if st, ok := found[id]; ok {
			st.maintenance = true
			found[id] = st
		}
	}
	return found, nil
}

// ReadReleaseTargets rejects the whole selection and names the unavailable nodes.
func ReadReleaseTargets(ctx context.Context, tx *sql.Tx, project, environment string, ids []string) ([]ReleaseTarget, error) {
	found, err := releaseNodeStates(ctx, tx, project, ids)
	if err != nil {
		return nil, err
	}
	targets := make([]ReleaseTarget, 0, len(ids))
	var problems []string
	for _, id := range ids {
		st, ok := found[id]
		if !ok {
			problems = append(problems, id+"（节点不存在）")
			continue
		}
		reason := st.unavailable()
		if st.environment != environment {
			reason = "属于 " + st.environment + " 环境"
		}
		if reason != "" {
			problems = append(problems, st.name+"（"+reason+"）")
			continue
		}
		targets = append(targets, ReleaseTarget{ID: id, Name: st.name, Maintenance: st.maintenance})
	}
	if len(problems) > 0 {
		const shown = 10
		if len(problems) > shown {
			problems = append(problems[:shown], "等 "+strconv.Itoa(len(problems))+" 个节点")
		}
		return nil, releaseFieldError("nodeIds", "以下节点不能参与本次发布："+strings.Join(problems, "、"))
	}
	return targets, nil
}

func (s *Service) InsertRelease(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint, operation, source string, input ReleaseInput, payload ReleasePayload, targets []ReleaseTarget) (string, error) {
	if input.Name == "" {
		// R-10: an unnamed release is called after what it installs.
		input.Name = strings.TrimSpace(input.Application + " " + payload.ArtifactVersion)
		for len(input.Name) > 160 {
			_, size := utf8.DecodeLastRuneInString(input.Name)
			input.Name = input.Name[:len(input.Name)-size]
		}
	}
	if err := bindApplication(ctx, tx, project, input.Application); err != nil {
		return "", err
	}
	id := store.UID()
	_, err := tx.ExecContext(ctx, `INSERT INTO release_records
(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,operation,source_release_id,requested_by,idempotency_key,request_hash,package_format,max_concurrent_downloads,max_concurrent_installs)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,NULLIF($16,''),$17,NULLIF($18,''),$19,$20,$21,$22)`, id, project, input.Name, input.Application, input.Environment, payload.ArtifactID, payload.ArtifactName, payload.ArtifactVersion, payload.Filename, payload.SHA256,
		payload.Size, payload.ConfigVersionID, payload.Config, payload.ConfigSHA256, operation, source, actor, key, fingerprint, payload.PackageFormat, input.MaxConcurrentDownloads, input.MaxConcurrentInstalls)
	if err != nil {
		return "", err
	}
	// queue_seq determines rollout order. Preserve it when inserting the entire batch.
	taskIDs := make([]string, len(targets))
	nodeIDs := make([]string, len(targets))
	names := make([]string, len(targets))
	expected := make([]string, len(targets))
	var maintenance []string
	for i, target := range targets {
		taskIDs[i], nodeIDs[i], names[i], expected[i] = store.UID(), target.ID, target.Name, target.ExpectedTask
		if target.Maintenance {
			maintenance = append(maintenance, target.Name)
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO release_tasks(id,release_id,node_id,node_name,expected_task_id)
 SELECT task_id,$1,node_id,node_name,NULLIF(expected,'') FROM unnest($2::text[],$3::text[],$4::text[],$5::text[])
 WITH ORDINALITY AS batch(task_id,node_id,node_name,expected,ord) ORDER BY ord`,
		id, pq.Array(taskIDs), pq.Array(nodeIDs), pq.Array(names), pq.Array(expected))
	if err != nil {
		return "", err
	}
	if err := addReleaseEvent(ctx, tx, id, "", "", operation, "queued", 0, "发布已进入节点队列"); err != nil {
		return "", err
	}
	if len(maintenance) > 0 {
		names := strings.Join(maintenance[:min(10, len(maintenance))], "、")
		if len(maintenance) > 10 {
			names += "等 " + strconv.Itoa(len(maintenance)) + " 个节点"
		}
		if err := addReleaseEvent(ctx, tx, id, "", "", "release.maintenance", "queued", 0, "以下节点的主机处于维护中，已按选择加入发布："+names); err != nil {
			return "", err
		}
	}
	if err := audit.Record(ctx, tx, project, actor, "release."+operation, id); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Service) createRelease(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var input ReleaseInput
	if !httpx.Decode(w, r, &input) {
		return
	}
	if err := NormalizeReleaseInput(&input); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	ctx, project := r.Context(), r.PathValue("project")
	if err := httpx.RequireProductionConfirm(ctx, s.DB, project, input.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	input.ConfirmEnvironment = ""
	key, err := ReleaseRequestKey(r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	canonical, err := json.Marshal(input)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	id, created, err := s.CreateReleaseTransaction(ctx, project, actor.ID, key, ReleaseHash(canonical), input)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.writeReleaseDetail(w, r, id, status)
}

func (s *Service) CreateReleaseTransaction(ctx context.Context, project, actor, key, fingerprint string, input ReleaseInput) (string, bool, error) {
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
func (s *Service) reserveRelease(ctx context.Context, tx *sql.Tx, project, actor, key, fingerprint string, input ReleaseInput) (string, bool, error) {
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return "", false, err
	}
	if err := AuthorizeChange(ctx, tx, project, actor, "operator"); err != nil {
		return "", false, err
	}
	if existing, err := findReleaseRequest(ctx, tx, project, actor, key, fingerprint); err != nil || existing != "" {
		return existing, false, err
	}
	if len(input.NodeIDs) == 0 {
		return "", false, releaseFieldError("nodeIds", "请选择至少一台属于当前环境的主机")
	}
	var fe httpx.FieldErrors
	payload, err := ReadReleasePayloadWithKey(ctx, tx, project, input, s.CredentialKey)
	hasEnvErr := false
	if err != nil {
		var ok bool
		if ok, hasEnvErr = appendReleaseErrorFields(&fe, err); !ok {
			return "", false, err
		}
	}
	var targets []ReleaseTarget
	if !hasEnvErr {
		hostErrRecorded := false
		if s.RequireHosts != nil {
			if err := s.RequireHosts(ctx, tx, project, input.NodeIDs); err != nil {
				var re *httpx.ReleaseError
				if errors.As(err, &re) && re.Status == http.StatusUnprocessableEntity {
					fe.Add("nodeIds", re.Message)
					hostErrRecorded = true
				} else {
					return "", false, err
				}
			}
		}
		if !hostErrRecorded {
			targets, err = ReadReleaseTargets(ctx, tx, project, input.Environment, input.NodeIDs)
			if err != nil {
				if ok, _ := appendReleaseErrorFields(&fe, err); !ok {
					return "", false, err
				}
			}
		}
	}
	if fe.Any() {
		return "", false, releaseFieldsError(fe)
	}
	id, err := s.InsertRelease(ctx, tx, project, actor, key, fingerprint, "deploy", "", input, payload, targets)
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

func addReleaseEvent(ctx context.Context, tx *sql.Tx, release, task, node, kind, status string, progress int, message string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO release_events(release_id,task_id,node_id,kind,status,progress,message)
VALUES ($1,NULLIF($2,''),NULLIF($3,''),$4,$5,$6,$7)`, release, task, node, kind, status, progress, message)
	return err
}

type inventoryRecorder func(ctx context.Context, tx *sql.Tx, envID, targetKey, sourceKind, runID, summary, actor string) error

// F-20: these two checks read release tables, so they live with releases and
// not in the generic HTTP package.

// requireTargetEnvironment verifies that env is registered as a target
// environment under project p.
func requireTargetEnvironment(ctx context.Context, tx *sql.Tx, p, env string) error {
	var ok bool
	err := tx.QueryRowContext(ctx, "SELECT true FROM env_targets WHERE project_id=$1 AND slug=$2", p, env).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.ChangeBad("请先在本环境登记目标环境")
	}
	return err
}

// bindApplication ensures an application slug exists under project p and is not archived.
func bindApplication(ctx context.Context, tx *sql.Tx, p, app string) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO env_apps(project_id,slug,name) VALUES($1,$2,$2) ON CONFLICT DO NOTHING", p, app); err != nil {
		return err
	}
	var archived bool
	err := tx.QueryRowContext(ctx, "SELECT archived FROM env_apps WHERE project_id=$1 AND slug=$2 FOR SHARE", p, app).Scan(&archived)
	if err == nil && archived {
		return httpx.ReleaseConflict("该应用已归档")
	}
	return err
}
