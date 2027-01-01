package jobsapi

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode"

	"hiops/internal/agentproto"
	"hiops/internal/artifact"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/software"
)

const (
	dispatchBase        = "/environments/{environment}/ops/file-dispatch"
	repositoryFilesPath = dispatchBase + "/repository-files"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "ops_repository_dispatch", Operations: map[string]openapi.OperationOverride{
		"GET " + repositoryFilesPath: {
			Description:     "只返回本环境软件仓库里的制品，不返回内容，需同时具备作业记录读取和分发权限。",
			QueryParameters: openapi.CandidateParameters("按文件名、软件名称、版本或编号检索，按字面匹配", httpx.DefaultPageSize),
		},
		"POST " + dispatchBase: {SuccessStatus: "202", QueryParameters: jobKeyHeader(), Description: "上传文件或手写文本后提交 uploadId，也可提供仓库文件编号和 SHA-256 摘要。两种来源只能选择一种。"},
	}})
}

func (src jobSource) dispatchOwner() artifact.Owner {
	return artifact.Owner{Env: src.env, Actor: src.actor.ID, Purpose: execution.StepOpsFile}
}

func (s *Service) repositoryRoutes(m *http.ServeMux, reg func(httpx.RouteSpec, http.HandlerFunc)) {
	files := artifact.Store{DB: s.DB, Key: s.CredentialKey}
	files.RegisterUploads(m, s.Routes, dispatchBase, perm.PermOpsDispatchExecute, func(w http.ResponseWriter, r *http.Request) (artifact.Owner, bool) {
		src, ok := s.openJobSource(w, r, perm.PermOpsDispatchExecute)
		return src.dispatchOwner(), ok && src.allowed(w, r, s.DB)
	})
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: repositoryFilesPath, Scope: httpx.ScopeEnvironment, Permission: perm.PermOpsDispatchExecute, Tag: "ops", OperationID: "listOpsRepositoryFiles", Summary: "检索可分发的仓库文件",
		Response: software.SoftwareFileCandidates{}}, s.listRepositoryFiles)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: dispatchBase, Scope: httpx.ScopeEnvironment, Permission: perm.PermOpsDispatchExecute, Tag: "ops", AsyncAccepted: true, OperationID: "dispatchOpsFile",
		Summary: "核对上传或仓库文件并受理分发", Request: FileDispatchRequest{}, Response: execution.Run{}}, s.sourceJob(perm.PermOpsDispatchExecute, s.admitFile))
}

func (s *Service) listRepositoryFiles(w http.ResponseWriter, r *http.Request) {
	src, ok := s.openJobSource(w, r, perm.PermOpsDispatchExecute)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if !src.allowed(w, r, tx) {
		return
	}
	software.WriteDistributionPage(w, r, tx, src.actor)
}

func (req FileDispatchRequest) valid(w http.ResponseWriter) bool {
	var fe httpx.FieldErrors
	checkJobFields(&fe, req.Name, req.Hosts, req.ExecuteUser, req.Policy)
	if !agentproto.ValidOperationPath(req.Path) || strings.IndexFunc(req.Path, unicode.IsControl) >= 0 {
		fe.Add("path", "请选择有效的目标绝对路径")
	}
	if strings.TrimSpace(req.Group) != req.Group || strings.ContainsAny(req.Group, "/\\") || strings.IndexFunc(req.Group, unicode.IsControl) >= 0 {
		fe.Add("group", "请填写有效的目标属组")
	}
	if _, err := execution.FileMode(req.Mode); err != nil {
		fe.Add("mode", err.Error())
	}
	switch {
	case req.UploadID != nil:
		if req.RepositoryFileID != nil || req.RepositoryFileSHA256 != nil {
			fe.Add("uploadId", "只能选择一个分发来源")
		} else if _, err := hex.DecodeString(*req.UploadID); err != nil || len(*req.UploadID) != 32 || strings.ToLower(*req.UploadID) != *req.UploadID {
			fe.Add("uploadId", "请提供有效的上传编号")
		}
	case req.RepositoryFileID == nil && req.RepositoryFileSHA256 == nil:
		fe.Add("uploadId", "请先上传文件或选择仓库文件")
	default:
		if req.RepositoryFileID == nil || !software.ValidDistributionID(*req.RepositoryFileID) {
			fe.Add("repositoryFileId", "请选择本环境可分发的仓库文件")
		}
		if req.RepositoryFileSHA256 == nil || !validFileDigest(*req.RepositoryFileSHA256) {
			fe.Add("repositoryFileSha256", "请使用所选文件的小写 SHA-256 摘要")
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return false
	}
	return true
}

func validFileDigest(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func fileAvailable(w http.ResponseWriter, err error) bool {
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 409, "仓库文件不可用或已变化，请重新选择")
		return false
	}
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	return true
}

func (s *Service) admitFile(w http.ResponseWriter, r *http.Request, tx *sql.Tx, src jobSource) {
	var req FileDispatchRequest
	if !decodeOpsJobRequest(w, r, &req) || !req.valid(w) {
		return
	}
	ctx := r.Context()
	step := execution.FileInput{Hosts: req.Hosts, Path: req.Path, User: req.ExecuteUser, Group: req.Group, Mode: req.Mode, Backup: req.Backup}
	if req.UploadID == nil {
		// Resolve the repository row before taking membership locks. If its
		// version is changing, recheck grants after waiting for that writer.
		if !src.allowed(w, r, tx) {
			return
		}
		ref, err := software.ResolveDistribution(ctx, tx, src.env, *req.RepositoryFileID, *req.RepositoryFileSHA256, true)
		if !fileAvailable(w, err) {
			return
		}
		step.RepositoryFileID, step.RepositoryFileSHA256 = ref.ID, ref.SHA256
	}
	if !src.authorizeWrite(w, r, tx, req.ConfirmEnvironment) || !src.checkAccount(w, ctx, tx, req.ExecuteUser) {
		return
	}
	if req.UploadID != nil {
		file, err := artifact.Publish(ctx, tx, src.dispatchOwner(), *req.UploadID)
		if errors.Is(err, artifact.ErrIncomplete) {
			httpx.FailCode(w, 409, "UPLOAD_UNAVAILABLE", "分发上传不可用，请重新提交", nil)
			return
		}
		if err != nil {
			artifact.RespondError(w, err)
			return
		}
		step.UploadID = file.ID
	}
	input, err := json.Marshal(step)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || strings.Contains(name, req.Path) {
		name = "文件分发"
	}
	s.acceptJob(w, ctx, tx, src, execution.StepSpec{Key: execution.StepOpsFile, Name: name, ExecutorType: "sendFile",
		Input: input, Policy: req.Policy}, "ops.file_dispatch.create", len(req.Hosts))
}
