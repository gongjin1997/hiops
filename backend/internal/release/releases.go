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
	"net/http"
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
	DB                   *sql.DB
	Routes               *httpx.RouteRegistry
	OpenEnvDB            func(context.Context, string) (*sql.DB, error)
	SoftwarePackageRoot  string
	CredentialKey        string
	ProjectAuth          httpx.ProjectAuth
	RecordAgentInventory func(http.ResponseWriter, *http.Request)
	NodeBusyCheck        func(context.Context, *sql.Tx, string) (bool, error)
	// RecordInventoryChangeTx records a finished release task against a host
	// tracked in the delivery inventory, through the delivery inventory's
	// single entry point.
	RecordInventoryChangeTx inventoryRecorder
	RequireHosts            func(ctx context.Context, tx *sql.Tx, envID string, hosts []string) error

	downloads downloadConcurrencyTracker
}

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
	ArtifactID             string   `json:"artifactId" label:"制品编号" required:"true" minLength:"1" maxLength:"128"`
	ConfigVersionID        string   `json:"configVersionId,omitempty" label:"配置版本编号" maxLength:"128" desc:"选填；留空时沿用该应用最近一次成功发布的配置，首次发布须选择"`
	NodeIDs                []string `json:"nodeIds" label:"目标节点编号列表" required:"true" desc:"选择 1 至 1000 个属于当前环境的执行节点"`
	MaxConcurrentDownloads int      `json:"maxConcurrentDownloads,omitempty" label:"最大并发下载数" minimum:"0" desc:"0 表示不限制并发下载数"`
	MaxConcurrentInstalls  int      `json:"maxConcurrentInstalls,omitempty" label:"最大并发安装数" minimum:"0" desc:"0 表示不限制并发安装数"`
	ConfirmEnvironment     string   `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"向生产环境发起发布时须填写当前环境名称进行二次确认"`
}

type ReleaseListItem struct {
	ID              string    `json:"id"`
	ProjectID       string    `json:"projectId"`
	Name            string    `json:"name"`
	Application     string    `json:"application"`
	ArtifactName    string    `json:"artifactName"`
	ArtifactVersion string    `json:"artifactVersion"`
	ConfigVersionID string    `json:"configVersionId"`
	Status          string    `json:"status"`
	Operation       string    `json:"operation"`
	NodeCount       int       `json:"nodeCount"`
	CreatedAt       time.Time `json:"createdAt"`
}

type ReleaseRecord struct {
	ReleaseListItem
	PackageFormat          string         `json:"packageFormat,omitempty"`
	ArtifactID             string         `json:"artifactId"`
	SourceReleaseID        string         `json:"sourceReleaseId,omitempty"`
	CancelRequested        bool           `json:"cancelRequested"`
	MaxConcurrentDownloads int            `json:"maxConcurrentDownloads,omitempty"`
	MaxConcurrentInstalls  int            `json:"maxConcurrentInstalls,omitempty"`
	Nodes                  []ReleaseNode  `json:"nodes" present:"true"`
	Events                 []ReleaseEvent `json:"events" present:"true"`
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
	FlowRunID       string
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
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Request: []byte{}, RequestMediaType: "application/octet-stream", AdditionalMediaTypes: []string{"application/gzip"}, Method: "PUT", Pattern: "/environments/{environment}/software-packages/{sha512}", Permission: perm.PermOpsSoftwareWrite, Scope: httpx.ScopeEnvironment, Summary: "上传主机软件包归档文件"}, s.uploadHostSoftwareArchive)
	httpx.HandleAgentRoute(mux, "GET", agentproto.TaskPattern+agentproto.TaskSoftwarePackage, s.downloadHostSoftwareArchive)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleasePage{}, Method: "GET", Pattern: "/environments/{environment}/releases", Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, Summary: "查询软件发布列表"}, s.listReleases)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{environment}/releases", Permission: perm.PermReleaseExecute, Scope: httpx.ScopeEnvironment, Summary: "发起软件发布", Request: ReleaseInput{}}, s.createRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "GET", Pattern: "/environments/{environment}/releases/{release}", Permission: perm.PermReleaseRead, Scope: httpx.ScopeEnvironment, Summary: "获取软件发布详情"}, s.getRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, NoRequestBody: true, Method: "POST", Pattern: "/environments/{environment}/releases/{release}/cancel", DuringMaintenance: []string{"*"}, Permission: perm.PermReleaseExecute, Scope: httpx.ScopeEnvironment, Summary: "取消软件发布"}, s.cancelRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{environment}/releases/{release}/retry", Permission: perm.PermReleaseExecute, Scope: httpx.ScopeEnvironment, Summary: "重试软件发布失败或已取消节点", Request: ReleaseActionConfirmRequest{}}, s.retryRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{environment}/releases/{release}/rollback", Permission: perm.PermReleaseRollback, Scope: httpx.ScopeEnvironment, Summary: "回滚软件发布到上一安装版本", Request: ReleaseActionConfirmRequest{}}, s.rollbackRelease)
	httpx.HandleAgentRoute(mux, "POST", agentproto.ReleaseClaimPath, s.claimReleaseTask)
	httpx.HandleAgentRoute(mux, "POST", agentproto.HeartbeatPath, s.heartbeatReleaseAgent)
	httpx.HandleAgentRoute(mux, "POST", agentproto.InventoryPath, s.RecordAgentInventory)
	httpx.HandleAgentRoute(mux, "GET", agentproto.TaskPattern+agentproto.TaskArtifact, s.downloadReleaseArtifact)
	httpx.HandleAgentRoute(mux, "POST", agentproto.TaskPattern+agentproto.TaskReport, s.reportReleaseTask)
}

func readRelease(ctx context.Context, tx *sql.Tx, project, id string) (ReleaseRecord, error) {
	var x ReleaseRecord
	err := tx.QueryRowContext(ctx, `SELECT id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
config_version_id,status,operation,COALESCE(source_release_id,''),cancel_requested,created_at,updated_at,package_format,max_concurrent_downloads,max_concurrent_installs
 FROM release_records WHERE environment_id=$1 AND id=$2`, project, id).Scan(&x.ID, &x.ProjectID, &x.Name, &x.Application, &x.ArtifactID, &x.ArtifactName,
		&x.ArtifactVersion, &x.ConfigVersionID, &x.Status, &x.Operation, &x.SourceReleaseID, &x.CancelRequested, &x.CreatedAt, &x.UpdatedAt, &x.PackageFormat, &x.MaxConcurrentDownloads, &x.MaxConcurrentInstalls)
	return x, err
}

func loadReleaseNodes(ctx context.Context, tx *sql.Tx, r *ReleaseRecord) error {
	var ids []string
	nodes, err := store.Rows(ctx, tx, func(row *sql.Rows, n *ReleaseNode) error {
		if err := row.Scan(&n.ID, &n.NodeID, &n.NodeName, &n.Status, &n.Attempt, &n.Progress, &n.Message, &n.ResultUncertain, &n.UpdatedAt); err != nil {
			return err
		}
		ids = append(ids, n.NodeID)
		return nil
	}, `SELECT id,node_id,node_name,status,attempt,progress,message,result_uncertain,updated_at
 FROM release_tasks WHERE release_id=$1 ORDER BY queue_seq`, r.ID)
	if err != nil {
		return err
	}
	// 每条发布在同一节点只有一个任务。重试和回滚用当前可用性，保留历史任务的名称和结果。
	states, err := releaseNodeStates(ctx, tx, r.ProjectID, ids)
	if err != nil {
		return err
	}
	for i := range nodes {
		n := &nodes[i]
		if st, ok := states[n.NodeID]; ok {
			n.Maintenance = st.maintenance
			n.ReleaseBlockedReason = st.unavailable()
		} else {
			n.ReleaseBlockedReason = "节点不存在"
		}
	}
	r.Nodes, r.NodeCount = nodes, len(nodes)
	return nil
}

func (s *Service) ReadReleaseDetail(ctx context.Context, project, id string) (ReleaseRecord, error) {
	var r ReleaseRecord
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		r, err = readRelease(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if err = loadReleaseNodes(ctx, tx, &r); err != nil {
			return err
		}
		r.Events, err = store.Rows(ctx, tx, scanReleaseEvent, `SELECT `+releaseEventColumns+`
 FROM (SELECT * FROM release_events WHERE release_id=$1 ORDER BY seq DESC LIMIT 500) e ORDER BY seq`, r.ID)
		return err
	})
	return r, err
}

func (s *Service) listReleases(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	q := r.URL.Query()
	for _, key := range []string{"application", "status", "q", "before", "limit"} {
		if len(q[key]) > 1 {
			httpx.Fail(w, http.StatusBadRequest, "发布列表查询参数不能重复")
			return
		}
	}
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
	application := q.Get("application")
	if application != "" && !ApplicationSlug.MatchString(application) {
		httpx.Fail(w, 400, "发布应用筛选无效")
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
	page, err := loadReleasePage(r.Context(), s.DB, r.PathValue("environment"), limit, before, status, term, application)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (s *Service) getRelease(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	s.writeReleaseDetail(w, r, r.PathValue("release"), http.StatusOK)
}

func (s *Service) writeReleaseDetail(w http.ResponseWriter, r *http.Request, id string, status int) {
	release, err := s.ReadReleaseDetail(r.Context(), r.PathValue("environment"), id)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, status, release)
}

func ValidReleaseText(text string, size int) bool {
	return utf8.ValidString(text) && len(text) > 0 && len(text) <= size && strings.IndexFunc(text, unicode.IsControl) == -1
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

func appendReleaseErrorFields(dst *httpx.FieldErrors, err error) bool {
	var re *httpx.ReleaseError
	if !errors.As(err, &re) || re.Status != http.StatusUnprocessableEntity || re.Details == nil {
		return false
	}
	list, ok := re.Details["fields"].([]httpx.FieldError)
	if !ok || len(list) == 0 {
		return false
	}
	for _, f := range list {
		dst.Add(f.Field, f.Message)
	}
	return true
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
	input.ArtifactID = strings.TrimSpace(input.ArtifactID)
	input.ConfigVersionID = strings.TrimSpace(input.ConfigVersionID)
	if input.Name != "" && !ValidReleaseText(input.Name, 160) {
		fe.Add("name", "发布名称不超过 160 字节，也不能含控制字符")
	}
	if !ApplicationSlug.MatchString(input.Application) {
		fe.Add("application", "应用标识须以字母或数字开头，只含字母、数字、下划线和短横线，最长 64 个字符")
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
	err := tx.QueryRowContext(ctx, `SELECT id,request_hash FROM release_records WHERE environment_id=$1 AND requested_by=$2 AND idempotency_key=$3`, project, actor, key).Scan(&id, &existing)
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
	x := ReleasePayload{PackageFormat: input.PackageFormat, ArtifactID: input.ArtifactID, ConfigVersionID: input.ConfigVersionID}
	var header []byte
	var storageKind, storageLocation string
	needsHeader := input.PackageFormat != "" && input.PackageFormat != "generic-tar"
	err := store.InEnvironment(ctx, tx, project, func() error {
		if err := tx.QueryRowContext(ctx, `SELECT name,version,filename,digest,size_bytes,storage_kind,storage_location,
	 CASE WHEN $3 THEN substring(body from 1 for $4) END
	 FROM software_artifacts WHERE environment_id=$1 AND id=$2`, project, input.ArtifactID, needsHeader, artifactHeaderBytes).
			Scan(&x.ArtifactName, &x.ArtifactVersion, &x.Filename, &x.SHA256, &x.Size, &storageKind, &storageLocation, &header); err != nil {
			return err
		}
		if needsHeader && storageKind == "local" {
			var err error
			header, err = readArtifactHeader(storageLocation, x.Size)
			return err
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		fe.Add("artifactId", "当前环境中找不到指定的制品")
	} else if err != nil {
		return x, err
	} else {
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
	if input.ConfigVersionID == "" {
		// R-10: no config version chosen -> keep the config of the latest successful
		// release of this application.
		err = tx.QueryRowContext(ctx, `SELECT config_version_id,config_content,config_sha256 FROM release_records
 WHERE environment_id=$1 AND application=$2 AND status='succeeded'
 ORDER BY created_at DESC, id DESC LIMIT 1`, project, input.Application).Scan(&x.ConfigVersionID, &x.Config, &x.ConfigSHA256)
		if errors.Is(err, sql.ErrNoRows) {
			fe.Add("configVersionId", "这个应用还没有成功的发布，首次发布请选择配置版本")
		} else if err != nil {
			return x, err
		}
	} else {
		var fileID, encoding string
		var rawConfig []byte
		err = store.InEnvironment(ctx, tx, project, func() error {
			return tx.QueryRowContext(ctx, `SELECT f.id, r.contents, r.content_encoding
 FROM config_file_revisions r
 JOIN config_files f ON f.id = r.file_id
WHERE r.version_id=$1 AND (f.application='' OR f.application=$2)`, input.ConfigVersionID, input.Application).Scan(&fileID, &rawConfig, &encoding)
		})
		if errors.Is(err, sql.ErrNoRows) {
			fe.Add("configVersionId", "当前环境里没有这个配置版本")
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
	name                                    string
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
	rows, err := tx.QueryContext(ctx, `SELECT n.id,n.name,n.disabled_at IS NOT NULL,
 `+hostref.NodeRetired("n")+`,n.token_hash=''
 FROM node_agents n WHERE n.environment_id=$1 AND n.id=ANY($2)`, project, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st releaseNodeState
		if err := rows.Scan(&id, &st.name, &st.disabled, &st.retired, &st.pending); err != nil {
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
func ReadReleaseTargets(ctx context.Context, tx *sql.Tx, project string, ids []string) ([]ReleaseTarget, error) {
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
		if reason := st.unavailable(); reason != "" {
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
(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,operation,source_release_id,requested_by,idempotency_key,request_hash,package_format,max_concurrent_downloads,max_concurrent_installs,flow_run_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,NULLIF($15,''),$16,NULLIF($17,''),$18,$19,$20,$21,NULLIF($22,''))`, id, project, input.Name, input.Application, payload.ArtifactID, payload.ArtifactName, payload.ArtifactVersion, payload.Filename, payload.SHA256,
		payload.Size, payload.ConfigVersionID, payload.Config, payload.ConfigSHA256, operation, source, actor, key, fingerprint, payload.PackageFormat, input.MaxConcurrentDownloads, input.MaxConcurrentInstalls, payload.FlowRunID)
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
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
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
	ctx, project := r.Context(), r.PathValue("environment")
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
	if err := AuthorizeChange(ctx, tx, project, actor, perm.LevelOperate); err != nil {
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
	if err != nil && !appendReleaseErrorFields(&fe, err) {
		return "", false, err
	}
	var targets []ReleaseTarget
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
		targets, err = ReadReleaseTargets(ctx, tx, project, input.NodeIDs)
		if err != nil && !appendReleaseErrorFields(&fe, err) {
			return "", false, err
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

// F-20: this check reads release tables, so it lives with releases and not in
// the generic HTTP package.

// bindApplication ensures an application slug exists under project p and is not archived.
func bindApplication(ctx context.Context, tx *sql.Tx, p, app string) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO env_apps(environment_id,slug,name) VALUES($1,$2,$2) ON CONFLICT DO NOTHING", p, app); err != nil {
		return err
	}
	var archived bool
	err := tx.QueryRowContext(ctx, "SELECT archived FROM env_apps WHERE environment_id=$1 AND slug=$2 FOR SHARE", p, app).Scan(&archived)
	if err == nil && archived {
		return httpx.ReleaseConflict("该应用已归档")
	}
	return err
}
