package release

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/artifact"
	"hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// Service owns catalog (nodes, artifacts), releases, changes, SSE events, and host software packages.
type Service struct {
	DB            *sql.DB
	Routes        *httpx.RouteRegistry
	CredentialKey string
	ProjectAuth   httpx.ProjectAuth
	NodeBusyCheck func(context.Context, *sql.Tx, string) (bool, error)
	// RecordInventoryChangeTx records a finished release task against a host
	// tracked in the delivery inventory, through the delivery inventory's
	// single entry point.
	RecordInventoryChangeTx func(ctx context.Context, tx *sql.Tx, envID, targetKey, application, runID, summary, actor string) error

	downloads downloadConcurrencyTracker
}

const (
	MaxReleaseNodes    = 1000
	maxReleaseAttempts = 3
)

type ReleaseInput struct {
	PackageFormat          string   `json:"packageFormat,omitempty" label:"软件包格式" enum:"executable,elasticsearch-tar,generic-tar" desc:"留空按默认格式处理；支持 executable（Linux 可执行文件）、elasticsearch-tar 或 generic-tar"`
	Name                   string   `json:"name,omitempty" label:"发布名称" maxLength:"160" desc:"选填，最多 160 字节。留空时按“应用标识 制品版本”自动生成"`
	Application            string   `json:"application" label:"应用标识" required:"true" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	ArtifactID             string   `json:"artifactId" label:"制品编号" required:"true" minLength:"1" maxLength:"128"`
	ConfigVersionID        string   `json:"configVersionId,omitempty" label:"配置版本编号" maxLength:"128" desc:"选填；留空时沿用该应用最近一次成功发布的配置，首次发布须选择"`
	NodeIDs                []string `json:"nodeIds" label:"目标节点编号列表" required:"true" desc:"选择 1 至 1000 个属于当前环境的执行节点"`
	MaxConcurrentDownloads int      `json:"maxConcurrentDownloads,omitempty" label:"最大并发下载数" minimum:"0" desc:"0 表示不限制并发下载数"`
	MaxConcurrentInstalls  int      `json:"maxConcurrentInstalls,omitempty" label:"最大并发安装数" minimum:"0" desc:"0 表示不限制并发安装数"`
}

// ReleaseCreateRequest 的环境名只用于确认本次请求，不写入编排步骤或发布指纹。
type ReleaseCreateRequest struct {
	ReleaseInput
	ConfirmEnvironment string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"向生产环境发起发布时须填写当前环境名称进行二次确认"`
}

type ReleaseRecord struct {
	CanRetry               bool           `json:"canRetry" required:"true" label:"有可重试的节点"`
	CanRollback            bool           `json:"canRollback" required:"true" label:"有可回滚的节点"`
	ID                     string         `json:"id"`
	ProjectID              string         `json:"projectId"`
	Name                   string         `json:"name"`
	Application            string         `json:"application"`
	ArtifactName           string         `json:"artifactName"`
	ArtifactVersion        string         `json:"artifactVersion"`
	ConfigVersionID        string         `json:"configVersionId"`
	Status                 string         `json:"status"`
	Operation              string         `json:"operation"`
	NodeCount              int            `json:"nodeCount"`
	CreatedAt              time.Time      `json:"createdAt"`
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
	RollbackReleaseID      string `json:"rollbackReleaseId,omitempty" label:"可回滚的发布编号"`
	RollbackVersion        string `json:"rollbackVersion,omitempty" label:"可回滚的制品版本"`
	currentName, operation string
	Maintenance            bool      `json:"maintenance,omitempty" desc:"当前主机处于维护中，重试和回滚时提示"`
	ReleaseBlockedReason   string    `json:"releaseBlockedReason,omitempty" desc:"本次不能重试或回滚的原因，不改变历史任务结果"`
	ID                     string    `json:"id"`
	NodeID                 string    `json:"nodeId"`
	NodeName               string    `json:"nodeName"`
	Status                 string    `json:"status"`
	Attempt                int       `json:"attempt"`
	Progress               int       `json:"progress"`
	Message                string    `json:"message"`
	ResultUncertain        bool      `json:"resultUncertain"`
	UpdatedAt              time.Time `json:"updatedAt"`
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
	ConfigSHA256    string
}

type ReleaseTarget struct {
	ID           string
	Name         string
	ExpectedTask string
	Maintenance  bool
}

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	httpx.HandleAgentRoute(mux, "GET", agentproto.TaskPattern+agentproto.TaskSoftwarePackage, s.downloadHostSoftwareArchive)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{environment}/releases", Permission: perm.PermReleaseExecute, Scope: httpx.ScopeEnvironment, Summary: "发起软件发布", Request: ReleaseCreateRequest{}}, s.createRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "GET", Pattern: "/environments/{environment}/releases/{release}", Permission: perm.PermDeployRecordRead, Scope: httpx.ScopeEnvironment, Summary: "获取软件发布详情"}, s.getRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, NoRequestBody: true, Method: "POST", Pattern: "/environments/{environment}/releases/{release}/cancel", DuringMaintenance: []string{"*"}, Permission: perm.PermReleaseExecute, Scope: httpx.ScopeEnvironment, Summary: "取消软件发布"}, s.cancelRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{environment}/releases/{release}/retry", Permission: perm.PermReleaseExecute, Scope: httpx.ScopeEnvironment, Summary: "重试软件发布失败或已取消节点", Request: ReleaseActionConfirmRequest{}}, s.retryRelease)
	httpx.RegisterAPI(mux, s.Routes, httpx.RouteSpec{Response: ReleaseRecord{}, Method: "POST", Pattern: "/environments/{environment}/releases/{release}/rollback", Permission: perm.PermReleaseRollback, Scope: httpx.ScopeEnvironment, Summary: "回滚软件发布到上一安装版本", Request: ReleaseActionConfirmRequest{}}, s.rollbackRelease)
	httpx.HandleAgentRoute(mux, "POST", agentproto.ReleaseClaimPath, s.claimReleaseTask)
	httpx.HandleAgentRoute(mux, "POST", agentproto.HeartbeatPath, s.heartbeatReleaseAgent)
	httpx.HandleAgentRoute(mux, "GET", agentproto.TaskPattern+agentproto.TaskArtifact, s.downloadReleaseFile(false))
	httpx.HandleAgentRoute(mux, "GET", agentproto.TaskPattern+agentproto.TaskConfig, s.downloadReleaseFile(true))
	httpx.HandleAgentRoute(mux, "POST", agentproto.TaskPattern+agentproto.TaskReport, s.reportReleaseTask)
}

func readRelease(ctx context.Context, tx *sql.Tx, project, id string) (ReleaseRecord, error) {
	var x ReleaseRecord
	err := tx.QueryRowContext(ctx, `SELECT id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
config_version_id,status,operation,COALESCE(source_release_id,''),cancel_requested,created_at,updated_at,package_format,max_concurrent_downloads,max_concurrent_installs
 FROM release_activity WHERE environment_id=$1 AND id=$2`, project, id).Scan(&x.ID, &x.ProjectID, &x.Name, &x.Application, &x.ArtifactID, &x.ArtifactName,
		&x.ArtifactVersion, &x.ConfigVersionID, &x.Status, &x.Operation, &x.SourceReleaseID, &x.CancelRequested, &x.CreatedAt, &x.UpdatedAt, &x.PackageFormat, &x.MaxConcurrentDownloads, &x.MaxConcurrentInstalls)
	return x, err
}

func loadReleaseNodes(ctx context.Context, tx *sql.Tx, r *ReleaseRecord) error {
	nodes, err := store.Rows(ctx, tx, func(row *sql.Rows, n *ReleaseNode) error {
		if err := row.Scan(&n.ID, &n.NodeID, &n.NodeName, &n.Status, &n.Attempt, &n.Progress, &n.Message, &n.ResultUncertain, &n.UpdatedAt,
			&n.currentName, &n.Maintenance, &n.operation, &n.ReleaseBlockedReason, &n.RollbackReleaseID, &n.RollbackVersion); err != nil {
			return err
		}
		if n.ReleaseBlockedReason == "" {
			r.CanRetry = r.CanRetry || n.operation == "retry"
			r.CanRollback = r.CanRollback || n.operation == "rollback"
		}
		if n.operation != "rollback" || n.ReleaseBlockedReason != "" {
			n.RollbackReleaseID, n.RollbackVersion = "", ""
		}
		return nil
	}, `SELECT t.id,t.node_id,t.node_name,t.status,t.attempt,t.progress,t.message,t.result_uncertain,t.updated_at,
       t.current_name,h.id IS NOT NULL,coalesce(t.operation,''),t.blocked_reason,coalesce(t.previous_release_id,''),coalesce(t.rollback_version,'')
 FROM release_task_options t LEFT JOIN cmdb_hosts h ON h.environment_id=t.environment_id AND h.id=t.host_asset_id AND h.deleted_at IS NULL AND h.lifecycle='maintenance'
 WHERE t.release_id=$1 AND t.environment_id=$2 ORDER BY t.queue_seq`, r.ID, r.ProjectID)
	r.Nodes, r.NodeCount = nodes, len(nodes)
	return err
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
 FROM (SELECT * FROM release_event_log WHERE release_id=$1 ORDER BY seq DESC LIMIT 500) e ORDER BY seq`, r.ID)
		return err
	})
	return r, err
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
	if input.Name != "" && !httpx.ValidText(input.Name, 160) {
		fe.Add("name", "发布名称不超过 160 字节，也不能含控制字符")
	}
	if !httpx.ValidSlug(input.Application) {
		fe.Add("application", "应用标识须以字母或数字开头，只含字母、数字、下划线和短横线，最长 64 个字符")
	}
	if !httpx.ValidText(input.ArtifactID, 128) {
		fe.Add("artifactId", "请选择要发布的制品")
	}
	if input.ConfigVersionID != "" && !httpx.ValidText(input.ConfigVersionID, 128) {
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
			if !httpx.ValidText(id, 128) {
				fe.Add("nodeIds", "节点标识无效："+id)
				break
			}
		}
	}
	return fe.ReleaseError()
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

// 发布只固定配置修订和摘要。每次真正需要正文时从配置中心读取，并核对原摘要。
func readReleaseConfig(ctx context.Context, tx *sql.Tx, project, application, version, expected, key string) (*artifact.Reader, error) {
	file, err := configcenter.ReadFileRevision(ctx, tx, project, application, version, key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.OneField("configVersionId", "当前环境里没有这个配置版本")
	}
	if err != nil {
		return nil, err
	}
	if expected != "" && expected != file.SHA256 {
		return nil, httpx.OneField("configVersionId", "配置修订与原发布的摘要不一致")
	}
	return file, nil
}

// ReadReleasePayload 校验制品，并绑定显式配置或该应用最近一次成功发布的修订。
func ReadReleasePayload(ctx context.Context, tx *sql.Tx, project string, input ReleaseInput, credentialKey string) (ReleasePayload, error) {
	var fe httpx.FieldErrors
	x := ReleasePayload{PackageFormat: input.PackageFormat, ArtifactID: input.ArtifactID, ConfigVersionID: input.ConfigVersionID}
	var format string
	err := tx.QueryRowContext(ctx, `SELECT a.name,a.version,a.filename,f.sha256,f.size_bytes,f.package_format
 FROM software_artifacts a JOIN artifact_files f ON f.id=a.file_id WHERE a.environment_id=$1 AND a.id=$2 AND f.published_at IS NOT NULL`, project, input.ArtifactID).
		Scan(&x.ArtifactName, &x.ArtifactVersion, &x.Filename, &x.SHA256, &x.Size, &format)
	if errors.Is(err, sql.ErrNoRows) {
		fe.Add("artifactId", "当前环境中找不到指定的制品")
	} else if err != nil {
		return x, err
	} else {
		if hash, herr := hex.DecodeString(x.SHA256); herr != nil || len(hash) != sha256.Size || x.Size < 1 {
			fe.Add("artifactId", "制品大小或 SHA-256 无效")
		} else if input.PackageFormat != "" {
			if input.PackageFormat == "elasticsearch-tar" {
				if format != "elasticsearch-tar" {
					fe.Add("packageFormat", "请选择包含版本及 SHA-512 的 Elasticsearch 安装清单")
				}
			} else if input.PackageFormat == "executable" && format != "executable" {
				fe.Add("packageFormat", "请选择 Linux ELF 可执行制品")
			}
		}
	}
	if input.ConfigVersionID == "" {
		// 不同节点可并行发布。成功终态的 updated_at 是最后一台节点完成的时间，不能按受理顺序选配置。
		err = tx.QueryRowContext(ctx, `SELECT config_version_id,config_sha256 FROM release_records
 WHERE environment_id=$1 AND application=$2 AND status='succeeded'
 ORDER BY updated_at DESC, id DESC LIMIT 1`, project, input.Application).Scan(&x.ConfigVersionID, &x.ConfigSHA256)
		if errors.Is(err, sql.ErrNoRows) {
			fe.Add("configVersionId", "这个应用还没有成功的发布，首次发布请选择配置版本")
		} else if err != nil {
			return x, err
		}
	}
	if x.ConfigVersionID != "" {
		file, err := readReleaseConfig(ctx, tx, project, input.Application, x.ConfigVersionID, x.ConfigSHA256, credentialKey)
		if err == nil {
			x.ConfigSHA256 = file.SHA256
		} else if fields, ok := httpx.AsFieldErrors(err); ok {
			for _, field := range fields.List() {
				fe.Add(field.Field, field.Message)
			}
		} else {
			return x, err
		}
	}
	return x, fe.ReleaseError()
}

type releaseNodeState struct {
	name, blocked string
	maintenance   bool
}

// 新发布、重试和回滚都按当前节点和主机状态判断，不能沿用上一次发布时的状态。
func releaseNodeStates(ctx context.Context, tx *sql.Tx, project string, ids []string) (map[string]releaseNodeState, error) {
	found := make(map[string]releaseNodeState, len(ids))
	if len(ids) == 0 {
		return found, nil
	}
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var st releaseNodeState
		if err := rows.Scan(&id, &st.name, &st.blocked, &st.maintenance); err != nil {
			return err
		}
		found[id] = st
		return nil
	}, `SELECT n.id,n.name,`+nodeAvailability+nodeMaintenanceFrom+`
   WHERE n.environment_id=$1 AND n.id=ANY($2)`, project, pq.Array(ids))
	return found, err
}

// ReadReleaseTargets rejects the whole selection and names the unavailable nodes.
func ReadReleaseTargets(ctx context.Context, tx *sql.Tx, project string, ids []string) ([]ReleaseTarget, error) {
	if len(ids) == 0 || len(ids) > MaxReleaseNodes {
		return nil, httpx.ReleaseField("nodeIds", "请选择 1 至 "+strconv.Itoa(MaxReleaseNodes)+" 个节点")
	}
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
		if reason := st.blocked; reason != "" {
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
		return nil, httpx.ReleaseField("nodeIds", "以下节点不能参与本次发布："+strings.Join(problems, "、"))
	}
	return targets, nil
}

// 平台专用包沿用基础软件对发行版、版本和架构的约束。
// 文件分发可以在备料机上暂存任意文件，开始执行前必须核对实际安装节点。
func checkArtifactTargets(ctx context.Context, tx *sql.Tx, env, id string, targets []ReleaseTarget) error {
	if len(targets) == 0 || id == "" {
		return nil
	}
	ids := make([]string, len(targets))
	for i, t := range targets {
		ids[i] = t.ID
	}
	var node string
	err := tx.QueryRowContext(ctx, `SELECT n.name FROM software_artifacts a
 JOIN node_agents n ON n.environment_id=a.environment_id AND n.id=ANY($3::text[])
 LEFT JOIN node_reports p ON p.node_id=n.id AND p.os='linux'
 WHERE a.environment_id=$1 AND a.id=$2 AND a.platform<>'{}'::jsonb
 AND NOT (jsonb_build_object('arch',p.arch,'distribution',p.distribution) @> a.platform)
 ORDER BY n.name,n.id LIMIT 1`, env, id, pq.Array(ids)).Scan(&node)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return httpx.ReleaseField("nodeIds", "节点 "+node+" 的发行版或架构与所选制品不符，请核对平台和主机采集信息")
}

// ResolveRelease 为直接发布和编排校验同一组输入。nodeIds 只按当前环境的节点编号核对。
func ResolveRelease(ctx context.Context, tx *sql.Tx, project string, input ReleaseInput, credentialKey string) (ReleasePayload, []ReleaseTarget, error) {
	var fields httpx.FieldErrors
	payload, err := ReadReleasePayload(ctx, tx, project, input, credentialKey)
	if err = fields.CollectRelease("", err); err != nil {
		return ReleasePayload{}, nil, err
	}
	targets, err := ReadReleaseTargets(ctx, tx, project, input.NodeIDs)
	if err = fields.CollectRelease("", err); err != nil {
		return ReleasePayload{}, nil, err
	}
	if err := fields.ReleaseError(); err != nil {
		return payload, targets, err
	}
	return payload, targets, checkArtifactTargets(ctx, tx, project, payload.ArtifactID, targets)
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
	if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO release_records
(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,operation,source_release_id,requested_by,idempotency_key,request_hash,package_format,max_concurrent_downloads,max_concurrent_installs,flow_run_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,NULLIF($14,''),$15,NULLIF($16,''),$17,$18,$19,$20,NULLIF($21,''))`, id, project, input.Name, input.Application, payload.ArtifactID, payload.ArtifactName, payload.ArtifactVersion, payload.Filename, payload.SHA256,
		payload.Size, payload.ConfigVersionID, payload.ConfigSHA256, operation, source, actor, key, fingerprint, payload.PackageFormat, input.MaxConcurrentDownloads, input.MaxConcurrentInstalls, payload.FlowRunID)); err != nil {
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
	result, err := tx.ExecContext(ctx, `INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,expected_task_id)
 SELECT $1,task_id,$2,node_id,node_name,NULLIF(expected,'') FROM unnest($3::text[],$4::text[],$5::text[],$6::text[])
 WITH ORDINALITY AS batch(task_id,node_id,node_name,expected,ord) ORDER BY ord`,
		project, id, pq.Array(taskIDs), pq.Array(nodeIDs), pq.Array(names), pq.Array(expected))
	if err := store.RequireRows(result, err, len(targets)); err != nil {
		return "", err
	}
	if err := addReleaseEvent(ctx, tx, id, "", operation, "queued", 0, "发布已进入节点队列"); err != nil {
		return "", err
	}
	if len(maintenance) > 0 {
		names := strings.Join(maintenance[:min(10, len(maintenance))], "、")
		if len(maintenance) > 10 {
			names += "等 " + strconv.Itoa(len(maintenance)) + " 个节点"
		}
		if err := addReleaseEvent(ctx, tx, id, "", "release.maintenance", "queued", 0, "以下节点的主机处于维护中，已按选择加入发布："+names); err != nil {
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
	var req ReleaseCreateRequest
	if !httpx.Decode(w, r, &req) {
		return
	}
	input := req.ReleaseInput
	if err := NormalizeReleaseInput(&input); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	ctx, project := r.Context(), r.PathValue("environment")
	if err := httpx.RequireProductionConfirm(ctx, s.DB, project, req.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	key, ok := httpx.ReadIdempotencyKey(w, r, false)
	if !ok {
		return
	}
	canonical, err := json.Marshal(input)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	id, created, err := s.CreateReleaseTransaction(ctx, project, actor.ID, key, store.SHA256Hex(canonical), input)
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
	if err := httpx.AuthorizeChange(ctx, tx, project, actor, perm.LevelOperate); err != nil {
		return "", false, err
	}
	if existing, err := findReleaseRequest(ctx, tx, project, actor, key, fingerprint); err != nil || existing != "" {
		return existing, false, err
	}
	payload, targets, err := ResolveRelease(ctx, tx, project, input, s.CredentialKey)
	if err != nil {
		return "", false, err
	}
	id, err := s.InsertRelease(ctx, tx, project, actor, key, fingerprint, "deploy", "", input, payload, targets)
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

func addReleaseEvent(ctx context.Context, tx *sql.Tx, release, node, kind, status string, progress int, message string) error {
	return store.RequireOne(tx.ExecContext(ctx, `INSERT INTO release_events(release_id,node_id,kind,status,progress,message)
VALUES ($1,NULLIF($2,''),$3,$4,$5,$6)`, release, node, kind, status, progress, message))
}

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
