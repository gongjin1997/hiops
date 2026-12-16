package saltapi

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/node/salt"
	"hiops/internal/store"
)

type SaltInspectionRequest struct {
	Mode     string                    `json:"mode,omitempty" label:"巡检方式" enum:"candidates,check" desc:"省略时查询原汇总"`
	Cursor   string                    `json:"cursor,omitempty" label:"续页游标"`
	Limit    *int                      `json:"limit,omitempty" label:"候选条数" desc:"1 至 200，默认 200"`
	Channel  string                    `json:"channel,omitempty" label:"执行通道" enum:"agent,salt"`
	MasterID *int64                    `json:"masterId,omitempty" label:"指定 Salt 主控编号"`
	Targets  []SaltInspectionSelection `json:"targets,omitempty" label:"本批主机" desc:"每批 1 至 32 个不同的授权资产"`
	File     *SaltInspectionFile       `json:"file,omitempty" label:"文件一致性" desc:"仅限 Salt，提交原规则号或受管路径及摘要"`
}
type SaltInspectionSelection struct {
	AssetID string `json:"assetId" label:"资产编号" required:"true"`
	Binding string `json:"binding" label:"候选归属标记" required:"true"`
}
type SaltInspectionFile struct {
	Rule   string `json:"ruleVersion,omitempty" label:"本资产受管规则版本"`
	Path   string `json:"path,omitempty" label:"受管文件路径"`
	Digest string `json:"sha256,omitempty" label:"预期摘要" desc:"sha256: 加 64 位十六进制"`
}

type inspection struct {
	*Service
	actor         httpx.Actor
	env, app, key string
	db            *sql.DB
	now           time.Time
	SaltInspectionRequest
}

var (
	denied    = &httpx.ReleaseError{Status: 403, Message: "无权巡检所选主机，请复核当前授权"}
	changed   = &httpx.ReleaseError{Status: 409, Message: "巡检归属已变化，请重新选择主机"}
	badCursor = &httpx.ReleaseError{Status: 400, Message: "巡检游标无效，请重新查询"}
)

func (in SaltInspectionRequest) invalid() string {
	if len(in.Cursor) > 32768 {
		return "cursor"
	}
	if in.Mode != "check" && (in.Targets != nil || in.File != nil) {
		return "mode"
	}
	if in.Mode != "candidates" && (in.Limit != nil || in.MasterID != nil || in.Channel != "") {
		return "mode"
	}
	switch in.Mode {
	case "":
	case "candidates":
		if in.Limit != nil && (*in.Limit < 1 || *in.Limit > 200) {
			return "limit"
		}
		if in.Channel != "" && in.Channel != "salt" && in.Channel != "agent" {
			return "channel"
		}
		if (in.Channel == "salt") != (in.MasterID != nil) || in.MasterID != nil && *in.MasterID <= 0 {
			return "masterId"
		}
	case "check":
		if in.Cursor != "" {
			return "cursor"
		}
		if len(in.Targets) < 1 || len(in.Targets) > salt.MaxSaltTargets {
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
			if f.Rule != "" {
				if f.Path != "" || f.Digest != "" || strings.ContainsRune(f.Rule, 0) {
					return "file.ruleVersion"
				}
			} else {
				if !salt.ValidSaltManagedPath(f.Path) {
					return "file.path"
				}
				value, ok := strings.CutPrefix(f.Digest, "sha256:")
				if !ok || len(value) != 64 {
					return "file.sha256"
				}
				if _, err := hex.DecodeString(value); err != nil {
					return "file.sha256"
				}
			}
		}
	default:
		return "mode"
	}
	return ""
}

// Recheck the original identity and grants between phases, without retaining
// locks, a database connection or the middleware's cached decision over I/O.
func (i inspection) authorize(r *http.Request) error {
	ctx := r.Context()
	if i.ControlDB == nil {
		return errors.New("inspection control database unavailable")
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

func (s *Service) handleInspect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	i := inspection{Service: s, actor: actor, env: r.PathValue("project"), now: time.Now().UTC()}
	if r.Body != nil && r.ContentLength != 0 && !httpx.DecodeLimit(w, r, &i.SaltInspectionRequest, 64<<10) {
		return
	}
	if field := i.invalid(); field != "" {
		if field == "cursor" {
			httpx.Fail(w, 400, badCursor.Message)
		} else {
			httpx.FailFields(w, []httpx.FieldError{{Field: field, Message: "请复核巡检范围、每批 1 至 32 台主机及文件参数"}})
		}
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
	audit := map[string]any{}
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
	for _, k := range []string{"totalNodes", "onlineNodes", "saltMasters", "total"} {
		if n, ok := out[k]; ok {
			audit[k] = n
		}
	}
	audit["mode"], audit["file"] = i.Mode, i.File != nil
	i.recordAudit(r.Context(), i.env, i.actor, "node.salt.inspect", i.env, audit)
	return out, nil
}
