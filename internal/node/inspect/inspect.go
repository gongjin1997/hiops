// Package inspect 是节点巡检：节点心跳汇总、按主机核对登记与应答，以及核对主机上的文件摘要。
// 只读：不改主机上的任何东西。文件由 hiops-agent 在本机核对，只回一致、不一致或不存在。
package inspect

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

// maxTargets 是一批最多几台主机，maxFileWait 给最后一次权限核对留出时间。
const (
	maxTargets  = 32
	timeLimit   = 20 * time.Second
	maxFileWait = 18 * time.Second
)

func init() {
	fields := map[string]any{}
	item := openapi.ReflectSchema(Finding{}, fields)
	integer := map[string]any{"type": "integer"}
	openapi.RegisterFragment(openapi.Fragment{
		Name: "node_inspection",
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{project}/nodes/inspect": {RequestBodyOptional: true, ResponseSchema: "NodeInspectionReport",
				Description: "空正文或空对象返回节点心跳的分页汇总。candidates 按资产编号续取可巡检的主机，check 按候选返回的编号和归属逐台检查。文件只在本次应答正常且归属没变的主机上核对。"},
		},
		Schemas: map[string]any{
			"NodeInspectionFinding": fields["Finding"],
			"NodeInspectionReport": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"envId":        map[string]any{"type": "string"},
					"inspectedAt":  map[string]any{"type": "string", "format": "date-time"},
					"nextCursor":   map[string]any{"type": "string"},
					"total":        integer,
					"items":        map[string]any{"type": "array", "items": item},
					"nodeTotal":    integer,
					"onlineTotal":  integer,
					"totalNodes":   integer,
					"onlineNodes":  integer,
					"nodeFindings": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				},
			},
		},
	})
}

// FileChecker 让这些节点各自核对同一个文件，返回节点编号到结论。时限内没应答的节点不在结果里。
type FileChecker func(ctx context.Context, db *sql.DB, env, app string, nodes []string, path, sha256 string) (map[string]agentproto.ServiceCheckResult, error)

type Options struct {
	ControlDB   *sql.DB
	Routes      *httpx.RouteRegistry
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB   func(context.Context, string) (*sql.DB, string, error)
	CheckFiles  FileChecker
}

type Service struct{ Options }

func NewService(opts Options) *Service { return &Service{opts} }

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	if s.Routes == nil {
		return
	}
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method: http.MethodPost, Pattern: "/environments/{project}/nodes/inspect", Permission: perm.PermNodeInspectExecute,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "node", OperationID: "inspectNodes",
		Summary: "只读巡检节点心跳、主机应答和文件摘要", Request: Request{},
	}, s.handle)
}

type Request struct {
	Mode    string      `json:"mode,omitempty" label:"巡检方式" enum:"candidates,check" desc:"省略时返回心跳汇总"`
	Cursor  string      `json:"cursor,omitempty" label:"续页游标"`
	Limit   *int        `json:"limit,omitempty" label:"候选条数" desc:"1 至 200，默认 200"`
	Targets []Selection `json:"targets,omitempty" label:"本批主机" desc:"每批 1 至 32 个不同的授权资产"`
	File    *File       `json:"file,omitempty" label:"文件一致性" desc:"在本次应答正常的主机上核对同一个文件"`
}

type Selection struct {
	AssetID string `json:"assetId" label:"资产编号" required:"true"`
	Binding string `json:"binding" label:"候选归属标记" required:"true"`
}

type File struct {
	Path   string `json:"path" label:"文件路径" required:"true" desc:"和文件分发填的路径一样"`
	Digest string `json:"sha256" label:"预期摘要" required:"true" desc:"sha256: 加 64 位十六进制"`
}

// Finding 是一台主机的巡检结果。Binding 是归属标记：主机、节点或权限变了，标记就对不上。
type Finding struct {
	Asset      string `json:"assetId" label:"资产编号" required:"true"`
	Name       string `json:"hostName" label:"主机名" required:"true"`
	IP         string `json:"hostIp" label:"主机地址" required:"true"`
	Node       string `json:"nodeId,omitempty" label:"节点编号"`
	Binding    string `json:"binding,omitempty" label:"归属标记"`
	Blocked    string `json:"blockedReason,omitempty" label:"不可用原因"`
	Status     string `json:"status,omitempty" label:"登记与应答" enum:"ok,timeout,disabled,unregistered"`
	FileStatus string `json:"fileStatus,omitempty" label:"文件核对" enum:"match,mismatch,missing,unchecked"`
	Reason     string `json:"reason,omitempty" label:"未核对原因"`
}

type inspection struct {
	*Service
	actor         httpx.Actor
	env, app, key string
	db            *sql.DB
	now           time.Time
	Request
}

var (
	denied    = &httpx.ReleaseError{Status: 403, Message: "无权巡检所选主机，请复核当前授权"}
	changed   = &httpx.ReleaseError{Status: 409, Message: "巡检归属已变化，请重新选择主机"}
	badCursor = &httpx.ReleaseError{Status: 400, Message: "巡检游标无效，请重新查询"}
)

func (in Request) invalid() string {
	if len(in.Cursor) > 32768 {
		return "cursor"
	}
	if in.Mode != "check" && (in.Targets != nil || in.File != nil) || in.Mode != "candidates" && in.Limit != nil {
		return "mode"
	}
	switch in.Mode {
	case "":
	case "candidates":
		if in.Limit != nil && (*in.Limit < 1 || *in.Limit > 200) {
			return "limit"
		}
	case "check":
		if in.Cursor != "" {
			return "cursor"
		}
		if len(in.Targets) < 1 || len(in.Targets) > maxTargets {
			return "targets"
		}
		seen := map[string]bool{}
		for _, t := range in.Targets {
			if t.AssetID == "" || strings.ContainsRune(t.AssetID, 0) || seen[t.AssetID] || len(t.Binding) != 64 {
				return "targets"
			}
			seen[t.AssetID] = true
		}
		if f := in.File; f != nil {
			if !agentproto.ValidOperationPath(f.Path) {
				return "file.path"
			}
			if value, ok := strings.CutPrefix(f.Digest, "sha256:"); !ok || len(value) != 64 {
				return "file.sha256"
			} else if _, err := hex.DecodeString(value); err != nil {
				return "file.sha256"
			}
		}
	default:
		return "mode"
	}
	return ""
}

// 每个阶段都重新核对原来的身份和权限，等待节点期间不占锁、不占连接，也不沿用中间件缓存的结论。
func (i inspection) authorize(r *http.Request) error {
	ctx := r.Context()
	if i.ControlDB == nil {
		return errors.New("巡检控制库不可用")
	}
	if i.actor.ID == "" || i.env == "" || i.actor.SubjectType == store.SubjectTypeServiceAccount || store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount {
		return denied
	}
	var valid bool
	var err error
	if raw, ok := token.IsIAMBearerToken(r.Header.Get("Authorization")); ok {
		err = i.ControlDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM iam_tokens WHERE token_hash=$1 AND owner_type='user' AND owner_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp())`, store.TokenDigest(raw), i.actor.ID).Scan(&valid)
	} else {
		c, e := r.Cookie(httpx.SessionCookieName)
		if e != nil || i.actor.SubjectType == store.SubjectTypePersonalToken {
			return denied
		}
		err = i.ControlDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM iam_sessions WHERE token_hash=$1 AND user_id=$2 AND expires_at>clock_timestamp()
 AND last_seen_at>clock_timestamp()-(COALESCE((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute'))`, store.TokenDigest(c.Value), i.actor.ID).Scan(&valid)
	}
	if err != nil {
		return err
	}
	if !valid {
		return denied
	}
	perms := []string{perm.PermNodeAgentRead, perm.PermNodeInspectExecute}
	if i.Mode != "" {
		perms = append(perms, perm.PermCMDBAssetRead)
	}
	for _, p := range perms {
		d, err := iam.Evaluate(ctx, i.ControlDB, iam.AuthzRequest{SubjectType: perm.SubjectUser, SubjectID: i.actor.ID, Permission: p, ScopeType: perm.ScopeEnvironment, EnvID: i.env})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return denied
		}
	}
	return nil
}

func (s *Service) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeLimit)
	defer cancel()
	r = r.WithContext(ctx)
	i := inspection{Service: s, actor: actor, env: r.PathValue("project"), now: time.Now().UTC()}
	if r.Body != nil && r.ContentLength != 0 && !httpx.DecodeLimit(w, r, &i.Request, 64<<10) {
		return
	}
	switch field := i.invalid(); field {
	case "":
	case "cursor":
		httpx.Fail(w, 400, badCursor.Message)
		return
	case "file.path":
		httpx.FailField(w, field, "请填写文件的绝对路径")
		return
	case "file.sha256":
		httpx.FailField(w, field, "请填写 sha256: 后接 64 位十六进制摘要")
		return
	default:
		httpx.FailField(w, field, "请复核巡检范围，每批 1 至 32 台主机")
		return
	}
	out, err := i.read(r)
	if err != nil {
		var domain *httpx.ReleaseError
		if errors.As(err, &domain) {
			httpx.Fail(w, domain.Status, domain.Message)
		} else if errors.Is(err, context.DeadlineExceeded) {
			httpx.Fail(w, 503, "巡检超时，请缩小批次重试")
		} else {
			httpx.InternalError(w, err)
		}
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func (i inspection) read(r *http.Request) (map[string]any, error) {
	if err := i.authorize(r); err != nil {
		return nil, err
	}
	db, app, err := i.OpenEnvDB(r.Context(), i.env)
	if err != nil {
		return nil, err
	}
	if app == "" || db == nil {
		return nil, denied
	}
	i.db, i.app = db, app
	i.key = store.TokenDigest(strings.Join([]string{"inspection", i.actor.SubjectType, i.actor.ID, i.env, app}, "\x00"))
	out := map[string]any{"envId": i.env, "inspectedAt": i.now}
	switch i.Mode {
	case "candidates":
		err = i.candidates(r.Context(), out)
	case "check":
		err = i.check(r, out)
	default:
		err = i.summary(r.Context(), out)
	}
	if err != nil {
		return nil, err
	}
	if err = i.authorize(r); err != nil {
		return nil, err
	}
	i.record(r.Context(), out)
	return out, nil
}

func (i inspection) record(ctx context.Context, out map[string]any) {
	detail := map[string]any{"mode": i.Mode}
	for _, k := range []string{"totalNodes", "onlineNodes", "total"} {
		if n, ok := out[k]; ok {
			detail[k] = n
		}
	}
	if i.File != nil {
		detail["file"] = i.File.Path
	}
	tx, err := i.ControlDB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	_ = audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID: i.env, ActorType: i.actor.SubjectType, ActorID: i.actor.ID, ActorName: i.actor.Username,
		Action: "node.inspect", ResourceType: "node", ResourceID: i.env, Outcome: "success", Detail: detail,
	})
	_ = tx.Commit()
}
