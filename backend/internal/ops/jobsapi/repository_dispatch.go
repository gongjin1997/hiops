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
	"hiops/internal/deploy/contract"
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
			Description:     "只返回本环境软件仓库里的文本制品，不返回内容，需同时具备作业记录读取和分发权限。",
			QueryParameters: openapi.CandidateParameters("按文件名、软件名称、版本或编号检索，按字面匹配", httpx.DefaultPageSize),
		},
		"POST " + dispatchBase: {SuccessStatus: "202", ResponseSchema: "ExecutionRun", QueryParameters: jobKeyHeader(), Description: "提交文本 content，或同时提交仓库文件编号和 SHA-256 摘要。两种来源只能选择一种。"},
	}})
}

func (s *Service) repositoryRoutes(reg func(httpx.RouteSpec, http.HandlerFunc)) {
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: repositoryFilesPath, Scope: httpx.ScopeEnvironment, Permission: perm.PermOpsDispatchExecute, Tag: "ops", OperationID: "listOpsRepositoryFiles", Summary: "检索可分发的仓库文本文件",
		Response: software.SoftwareFileCandidates{}}, s.listRepositoryFiles)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: dispatchBase, Scope: httpx.ScopeEnvironment, Permission: perm.PermOpsDispatchExecute, Tag: "ops", AsyncAccepted: true, OperationID: "dispatchOpsFile",
		Summary: "核对文本或仓库文件并受理分发", Request: FileDispatchRequest{}}, s.sourceJob(perm.PermOpsDispatchExecute, s.admitFile))
}

func (s *Service) listRepositoryFiles(w http.ResponseWriter, r *http.Request) {
	src, ok := s.openJobSource(w, r, perm.PermOpsDispatchExecute)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := src.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if !src.allowed(w, r, tx) {
		return
	}
	software.WriteDistributionPage(w, r, tx, src.actor, contract.MaxArchive)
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
	if req.Mode < 0 || req.Mode > 0777 {
		fe.Add("mode", "文件权限模式须在 0 至 511 之间")
	}
	switch {
	case req.Content != nil:
		if req.RepositoryFileID != nil || req.RepositoryFileSHA256 != nil {
			fe.Add("content", "只能选择文本或仓库文件中的一种")
		} else if len(*req.Content) > 1<<20 || strings.ContainsRune(*req.Content, 0) {
			fe.Add("content", "请提供不含空字符、大小不超过 1 MiB 的文本")
		}
	case req.RepositoryFileID == nil && req.RepositoryFileSHA256 == nil:
		fe.Add("content", "请提供文件内容或选择仓库文件")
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
	if !src.allowed(w, r, tx) {
		return
	}
	if req.RepositoryFileID != nil {
		// Hold the selected revision through admission, then recheck its actual bytes.
		var present int
		if !fileAvailable(w, tx.QueryRowContext(ctx, `SELECT 1 FROM software_artifacts WHERE environment_id=$1 AND id=$2 FOR SHARE`, src.env, *req.RepositoryFileID).Scan(&present)) {
			return
		}
	}
	if !src.authorizeWrite(w, r, tx, req.ConfirmEnvironment) || !src.checkAccount(w, ctx, tx, req.ExecuteUser) {
		return
	}
	var content string
	if req.Content != nil {
		content = *req.Content
	} else {
		body, err := software.ResolveDistributionText(ctx, tx, src.env, *req.RepositoryFileID, *req.RepositoryFileSHA256, contract.MaxArchive)
		if !fileAvailable(w, err) {
			return
		}
		content = string(body)
	}
	input, err := json.Marshal(map[string]any{"hosts": req.Hosts, "path": req.Path, "content": content, "user": req.ExecuteUser, "group": req.Group, "mode": req.Mode, "backup": req.Backup})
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
