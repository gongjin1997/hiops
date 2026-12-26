package jobsapi

import (
	"context"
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
	dispatchBase           = "/environments/{project}/ops/file-dispatch"
	repositoryFilesPath    = dispatchBase + "/repository-files"
	repositoryDispatchPath = dispatchBase + "/from-repository"
)

type OpsRepositoryFilePage struct {
	Items      []software.DistributionFile `json:"items" label:"可分发文本文件" required:"true"`
	NextCursor string                      `json:"nextCursor,omitempty" label:"下一页游标"`
}

type OpsRepositoryDispatchRequest struct {
	Name                 string        `json:"name,omitempty" label:"作业名称"`
	Hosts                []string      `json:"hosts" label:"目标主机" required:"true"`
	Path                 string        `json:"path" label:"目标绝对路径" required:"true" writeOnly:"true"`
	RepositoryFileID     string        `json:"repositoryFileId" label:"仓库文件编号" required:"true"`
	RepositoryFileSHA256 string        `json:"repositoryFileSha256" label:"选取时的实际摘要" required:"true" pattern:"^[0-9a-f]{64}$"`
	ExecuteUser          string        `json:"executeUser,omitempty" label:"目标文件属主"`
	Group                string        `json:"group,omitempty" label:"目标属组"`
	Mode                 int           `json:"mode,omitempty" label:"文件权限模式" minimum:"0" maximum:"511"`
	Backup               bool          `json:"backup,omitempty" label:"覆盖前备份原文件" desc:"备份和目标文件在同一目录，文件名加 .backup- 和作业目标编号"`
	Policy               OpsStepPolicy `json:"policy,omitempty" label:"执行策略"`
	ConfirmEnvironment   string        `json:"confirmEnvironment,omitempty" label:"生产环境确认名称"`
}

func init() {
	schemas := jobSchemas(OpsRepositoryDispatchRequest{})
	openapi.ReflectSchema(OpsRepositoryFilePage{}, schemas)
	// The template picker already publishes this same software projection.
	delete(schemas, "DistributionFile")
	openapi.RegisterFragment(openapi.Fragment{Name: "ops_repository_dispatch", Schemas: schemas, Operations: map[string]openapi.OperationOverride{
		"GET " + repositoryFilesPath: {ResponseSchema: "OpsRepositoryFilePage", Description: "仅返回本环境同应用可分发文本的元数据，需同时具备作业记录读取和分发权限。",
			QueryParameters: []map[string]any{
				{"name": "q", "in": "query", "description": "按名称或编号字面检索", "schema": map[string]any{"type": "string"}},
				{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "default": httpx.DefaultPageSize, "minimum": 1, "maximum": httpx.MaxPageSize}},
				{"name": "cursor", "in": "query", "description": "同主体、环境、应用和查询的上一页游标", "schema": map[string]any{"type": "string"}},
			}},
		"POST " + repositoryDispatchPath: {RequestSchema: "OpsRepositoryDispatchRequest", SuccessStatus: "202", ResponseSchema: "ExecutionRun",
			QueryParameters: jobKeyHeader(), Description: "按仓库文件编号和 SHA-256 复核文本后受理，不接收内联内容。"},
	}})
}

func (s *Service) repositoryRoutes(reg func(httpx.RouteSpec, http.HandlerFunc)) {
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: repositoryFilesPath, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Permission: perm.PermOpsDispatchExecute, Tag: "ops", OperationID: "listOpsRepositoryFiles", Summary: "检索可分发的仓库文本文件",
		Response: OpsRepositoryFilePage{}}, s.listRepositoryFiles)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: repositoryDispatchPath, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Permission: perm.PermOpsDispatchExecute, Tag: "ops", AsyncAccepted: true, OperationID: "dispatchOpsRepositoryFile",
		Summary: "核对仓库文本文件并受理分发", Request: OpsRepositoryDispatchRequest{}},
		s.sourceJob(perm.PermOpsDispatchExecute, s.admitRepositoryFile))
}

type repositoryCursor struct {
	ID    string `json:"id"`
	Check string `json:"check"`
}

func (src jobSource) fileCursor(q, id string) string {
	scope := strings.Join([]string{repositoryFilesPath, src.env, src.app, src.actor.SubjectType, src.actor.ID, q, id}, "\x00")
	return httpx.EncodeCursor(repositoryCursor{ID: id, Check: store.TokenDigest(scope)})
}

func (src jobSource) repositoryBound(w http.ResponseWriter, ctx context.Context, tx *sql.Tx) bool {
	return src.bound(w, ctx, tx, "software_artifacts") && src.bound(w, ctx, tx, "software_transfer_files")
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
	if !src.allowed(w, r, tx) || !src.repositoryBound(w, ctx, tx) {
		return
	}
	items, err := software.ListDistributionFiles(ctx, tx, src.app, pg.Query, c.ID, pg.Limit+1, contract.MaxArchive)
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

func (req OpsRepositoryDispatchRequest) valid(w http.ResponseWriter) bool {
	var fe httpx.FieldErrors
	checkJobFields(&fe, req.Name, req.Hosts, req.ExecuteUser, req.Policy)
	if !software.ValidDistributionID(req.RepositoryFileID) {
		fe.Add("repositoryFileId", "请选择本环境可分发的仓库文件")
	}
	sha := req.RepositoryFileSHA256
	if _, err := hex.DecodeString(sha); len(sha) != 64 || err != nil || strings.ToLower(sha) != sha {
		fe.Add("repositoryFileSha256", "请使用所选文件的小写 SHA-256 摘要")
	}
	if !agentproto.ValidOperationPath(req.Path) || strings.IndexFunc(req.Path, unicode.IsControl) >= 0 {
		fe.Add("path", "请选择有效的目标绝对路径")
	}
	if strings.TrimSpace(req.Group) != req.Group || strings.ContainsAny(req.Group, "/\\") || strings.IndexFunc(req.Group, unicode.IsControl) >= 0 {
		fe.Add("group", "请填写有效的目标属组")
	}
	if req.Mode < 0 || req.Mode > 0777 {
		fe.Add("mode", "文件权限模式须在 0 至 511 之间")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return false
	}
	return true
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

func (s *Service) admitRepositoryFile(w http.ResponseWriter, r *http.Request, tx *sql.Tx, src jobSource) {
	var req OpsRepositoryDispatchRequest
	if !decodeSourceJob(w, r, &req) || !req.valid(w) {
		return
	}
	ctx := r.Context()
	if !src.allowed(w, r, tx) || !src.repositoryBound(w, ctx, tx) {
		return
	}
	// Stabilize the exact catalog and transfer rows until the acceptance
	// commits. Never open a location. ResolveDistributionText remains the
	// authority for ownership, type, path, size, actual bytes and digest.
	var present int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM software_artifacts a JOIN software_transfer_files f
        ON f.appid=a.app_id AND f.pathname=CASE WHEN left(a.storage_location,1)='/' THEN a.storage_location ELSE '/'||a.storage_location END
        WHERE a.app_id=$1 AND a.project_id=$1 AND a.id=$2 FOR SHARE OF a,f`, src.app, req.RepositoryFileID).Scan(&present)
	if !fileAvailable(w, err) || !src.authorizeWrite(w, r, tx, req.ConfirmEnvironment) || !src.checkAccount(w, ctx, tx, req.ExecuteUser) {
		return
	}
	body, err := software.ResolveDistributionText(ctx, tx, src.app, req.RepositoryFileID, req.RepositoryFileSHA256, contract.MaxArchive)
	if !fileAvailable(w, err) {
		return
	}
	input, err := json.Marshal(map[string]any{"hosts": req.Hosts, "path": req.Path, "content": string(body), "user": req.ExecuteUser, "group": req.Group, "mode": req.Mode, "backup": req.Backup})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || strings.Contains(name, req.Path) {
		name = "仓库文件分发"
	}
	s.acceptJob(w, ctx, tx, src, execution.StepSpec{Key: execution.StepRepositoryFile, Name: name, ExecutorType: "sendFile",
		Input: input, Policy: req.Policy.toExecutionPolicy()}, "ops.file_dispatch.create", len(req.Hosts))
}
