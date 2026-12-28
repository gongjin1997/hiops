package jobsapi

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/software"
	"hiops/internal/store"
)

const (
	dispatchBase        = "/environments/{environment}/ops/file-dispatch"
	repositoryFilesPath = dispatchBase + "/repository-files"
)

type OpsRepositoryFilePage struct {
	Items      []software.DistributionFile `json:"items" label:"可分发文本文件" required:"true"`
	NextCursor string                      `json:"nextCursor,omitempty" label:"下一页游标"`
}

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(OpsRepositoryFilePage{}, schemas)
	// The template picker already publishes this same software projection.
	delete(schemas, "DistributionFile")
	openapi.RegisterFragment(openapi.Fragment{Name: "ops_repository_dispatch", Schemas: schemas, Operations: map[string]openapi.OperationOverride{
		"GET " + repositoryFilesPath: {ResponseSchema: "OpsRepositoryFilePage", Description: "只返回本环境软件仓库里的文本制品，不返回内容，需同时具备作业记录读取和分发权限。",
			QueryParameters: []map[string]any{
				{"name": "q", "in": "query", "description": "按文件名、软件名称、版本或编号检索，按字面匹配", "schema": map[string]any{"type": "string"}},
				{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "default": httpx.DefaultPageSize, "minimum": 1, "maximum": httpx.MaxPageSize}},
				{"name": "cursor", "in": "query", "description": "同主体、环境、应用和查询的上一页游标", "schema": map[string]any{"type": "string"}},
			}},
		"POST " + dispatchBase: {SuccessStatus: "202", ResponseSchema: "ExecutionRun", QueryParameters: jobKeyHeader(), Description: "提交文本 content，或同时提交仓库文件编号和 SHA-256 摘要。两种来源只能选择一种。"},
	}})
}

func (s *Service) repositoryRoutes(reg func(httpx.RouteSpec, http.HandlerFunc)) {
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: repositoryFilesPath, Scope: httpx.ScopeEnvironment, Permission: perm.PermOpsDispatchExecute, Tag: "ops", OperationID: "listOpsRepositoryFiles", Summary: "检索可分发的仓库文本文件",
		Response: OpsRepositoryFilePage{}}, s.listRepositoryFiles)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: dispatchBase, Scope: httpx.ScopeEnvironment, Permission: perm.PermOpsDispatchExecute, Tag: "ops", AsyncAccepted: true, OperationID: "dispatchOpsFile",
		Summary: "核对文本或仓库文件并受理分发", Request: FileDispatchRequest{}}, s.sourceJob(perm.PermOpsDispatchExecute, s.admitFile))
}

type repositoryCursor struct {
	ID    string `json:"id"`
	Check string `json:"check"`
}

func (src jobSource) fileCursor(q, id string) string {
	scope := strings.Join([]string{repositoryFilesPath, src.env, src.actor.SubjectType, src.actor.ID, q, id}, "\x00")
	return httpx.EncodeCursor(repositoryCursor{ID: id, Check: store.TokenDigest(scope)})
}

func (s *Service) listRepositoryFiles(w http.ResponseWriter, r *http.Request) {
	src, ok := s.openJobSource(w, r, perm.PermOpsDispatchExecute)
	if !ok {
		return
	}
	invalid := func(k string) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "仓库文件查询参数无效", map[string]any{"field": k})
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		invalid("q")
		return
	}
	for k, v := range values {
		if k != "q" && k != "limit" && k != "cursor" {
			invalid("query")
			return
		}
		if len(v) != 1 {
			invalid(k)
			return
		}
	}
	pg, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		invalid("q")
		return
	}
	var c repositoryCursor
	if raw := values.Get("cursor"); raw != "" {
		if len(raw) > 1024 || httpx.DecodeCursor(raw, &c) != nil || !software.ValidDistributionID(c.ID) || raw != src.fileCursor(pg.Query, c.ID) {
			invalid("cursor")
			return
		}
	}
	ctx := r.Context()
	tx, err := src.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if !src.allowed(w, r, tx) || !src.bound(w, ctx, tx) {
		return
	}
	items, err := software.ListDistributionFiles(ctx, tx, src.env, pg.Query, c.ID, pg.Limit+1, contract.MaxArchive)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	page := OpsRepositoryFilePage{Items: items}
	if len(items) > pg.Limit {
		page.Items = items[:pg.Limit]
		page.NextCursor = src.fileCursor(pg.Query, page.Items[pg.Limit-1].ID)
	}
	httpx.WriteJSON(w, 200, page)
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
	if !src.allowed(w, r, tx) || !src.bound(w, ctx, tx) {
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
