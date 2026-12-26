package release

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type releaseEventAuthKind int

const (
	releaseEventAuthSession releaseEventAuthKind = iota + 1
	releaseEventAuthPersonalToken
)

type releaseEventCredential struct {
	Kind    releaseEventAuthKind
	ActorID string
	Digest  string
}

func nonEmptyHeaderValues(values []string) []string {
	var out []string
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func resolveReleaseEventCredential(r *http.Request, actor httpx.Actor) (releaseEventCredential, *httpx.ReleaseError) {
	if actor.ID == "" {
		return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "请先登录"}
	}
	ctxSubject := store.SubjectTypeFromContext(r.Context())
	if actor.SubjectType == store.SubjectTypeServiceAccount || ctxSubject == store.SubjectTypeServiceAccount {
		return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "服务账号访问令牌已停用"}
	}
	if actor.SubjectType != "" && ctxSubject != "" && actor.SubjectType != ctxSubject {
		return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "访问凭据状态不一致"}
	}
	subjectType := actor.SubjectType
	if subjectType == "" {
		subjectType = ctxSubject
	}

	authHeaders := nonEmptyHeaderValues(r.Header.Values("Authorization"))
	if len(authHeaders) > 1 {
		return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "不允许同时提供多个认证请求头"}
	}

	switch subjectType {
	case store.SubjectTypePersonalToken:
		if len(authHeaders) != 1 {
			return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "访问令牌无效、已过期或已吊销"}
		}
		raw, ok := token.IsIAMBearerToken(authHeaders[0])
		if !ok || !strings.HasPrefix(raw, token.PATTokenPrefix) {
			return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "访问令牌无效、已过期或已吊销"}
		}
		return releaseEventCredential{
			Kind:    releaseEventAuthPersonalToken,
			ActorID: actor.ID,
			Digest:  store.TokenDigest(raw),
		}, nil
	case store.SubjectTypeUser, "":
		// Never silently downgrade an unrecognized/malformed Authorization header to a browser cookie.
		if len(authHeaders) > 0 {
			return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "访问令牌无效、已过期或已吊销"}
		}
		cookie, err := r.Cookie(httpx.SessionCookieName)
		if err != nil || strings.TrimSpace(cookie.Value) == "" {
			return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "请先登录"}
		}
		return releaseEventCredential{
			Kind:    releaseEventAuthSession,
			ActorID: actor.ID,
			Digest:  store.TokenDigest(cookie.Value),
		}, nil
	default:
		return releaseEventCredential{}, &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "不支持的认证主体类型"}
	}
}

func authorizeReleaseFeedTx(ctx context.Context, tx *sql.Tx, project string, cred releaseEventCredential) error {
	if project == "" || cred.Digest == "" {
		return &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "发布事件授权已失效"}
	}
	var userID string
	switch cred.Kind {
	case releaseEventAuthPersonalToken:
		if cred.ActorID == "" {
			return &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "发布事件授权已失效"}
		}
		err := tx.QueryRowContext(ctx, `SELECT u.id
 FROM iam_tokens t
 JOIN iam_users u ON u.id=t.owner_id
 WHERE t.token_hash=$1
   AND t.owner_type='user'
   AND t.owner_id=$2
   AND t.revoked_at IS NULL
   AND t.expires_at>clock_timestamp()
   AND `+iam.ActiveLocalAccount, cred.Digest, cred.ActorID).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "访问令牌无效、已过期或已吊销"}
		}
		if err != nil {
			return err
		}
	case releaseEventAuthSession:
		var mustChange, passwordExpired bool
		err := tx.QueryRowContext(ctx, `SELECT u.id,
 u.must_change_password,
 (u.password_hash<>'sso-managed'
   AND u.password_updated_at+(COALESCE((SELECT password_expiry_days FROM iam_auth_settings WHERE id='default'),90)*interval '1 day')<=clock_timestamp())
 FROM iam_sessions t
 JOIN iam_users u ON u.id=t.user_id
 WHERE t.token_hash=$1
   AND ($2='' OR t.user_id=$2)
   AND t.expires_at>clock_timestamp()
   AND t.last_seen_at>clock_timestamp()-(COALESCE((SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute')
   AND `+iam.ActiveLocalAccount, cred.Digest, cred.ActorID).Scan(&userID, &mustChange, &passwordExpired)
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "会话已结束，请重新登录"}
		}
		if err != nil {
			return err
		}
		if mustChange || passwordExpired {
			return &httpx.ReleaseError{Status: http.StatusForbidden, Message: "密码须修改后方可继续操作，请先完成改密"}
		}
	default:
		return &httpx.ReleaseError{Status: http.StatusUnauthorized, Message: "发布事件授权已失效"}
	}

	decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{
		SubjectType: perm.SubjectUser,
		SubjectID:   userID,
		Permission:  perm.PermReleaseRead,
		ScopeType:   perm.ScopeEnvironment,
		EnvID:       project,
	})
	if err != nil {
		return err
	}
	if !decision.Allowed {
		if !decision.HasEnvBinding {
			return &httpx.ReleaseError{Status: http.StatusNotFound, Message: "环境不存在"}
		}
		return &httpx.ReleaseError{Status: http.StatusForbidden, Message: "发布事件授权已失效"}
	}
	return nil
}

func isReleaseFeedRevokedError(err error) bool {
	var rerr *httpx.ReleaseError
	if !errors.As(err, &rerr) {
		return false
	}
	return rerr.Status == http.StatusUnauthorized || rerr.Status == http.StatusForbidden || rerr.Status == http.StatusNotFound
}

// An authorization check and its event batch share one snapshot; a stream revalidates its credential on every batch.
func (s *Service) ReleaseFeedForTest(ctx context.Context, project, release, session string, after int64) ([]ReleaseEvent, int64, error) {
	return s.releaseFeed(ctx, project, release, releaseEventCredential{
		Kind:   releaseEventAuthSession,
		Digest: session,
	}, after)
}

func (s *Service) releaseFeed(ctx context.Context, project, release string, cred releaseEventCredential, after int64) ([]ReleaseEvent, int64, error) {
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		return nil, 0, e
	}
	defer tx.Rollback()
	if e = authorizeReleaseFeedTx(ctx, tx, project, cred); e != nil {
		return nil, 0, e
	}
	var latest int64
	e = tx.QueryRowContext(ctx, "SELECT COALESCE((SELECT max(seq) FROM release_events WHERE release_id=r.id),0) FROM release_records r WHERE r.project_id=$1 AND r.id=$2", project, release).Scan(&latest)
	if e != nil {
		return nil, 0, e
	}
	if after > latest {
		return nil, latest, httpx.ReleaseConflict("事件游标超出当前发布范围")
	}
	if after != 0 {
		var belongs bool
		if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM release_events WHERE release_id=$1 AND seq=$2)", release, after).Scan(&belongs); e != nil {
			return nil, latest, e
		}
		if !belongs {
			return nil, latest, httpx.ReleaseConflict("事件游标不属于此发布")
		}
	}
	rows, e := tx.QueryContext(ctx, "SELECT seq,COALESCE(task_id,''),COALESCE(node_id,''),kind,status,progress,message,created_at FROM release_events WHERE release_id=$1 AND seq>$2 ORDER BY seq LIMIT 100", release, after)
	if e != nil {
		return nil, 0, e
	}
	out := []ReleaseEvent{}
	for rows.Next() {
		var v ReleaseEvent
		if e = rows.Scan(&v.Seq, &v.TaskID, &v.NodeID, &v.Kind, &v.Status, &v.Progress, &v.Message, &v.CreatedAt); e != nil {
			break
		}
		out = append(out, v)
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e == nil {
		e = tx.Commit()
	}
	return out, latest, e
}
func (s *Service) ReleaseEvents(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	cred, credErr := resolveReleaseEventCredential(r, actor)
	if credErr != nil {
		httpx.ChangeHTTP(w, credErr)
		return
	}
	after := int64(0)
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("after")
	}
	if raw != "" {
		var e error
		after, e = strconv.ParseInt(raw, 10, 64)
		if e != nil || after < 0 {
			httpx.Fail(w, 400, "事件游标无效")
			return
		}
	}
	project, id := r.PathValue("project"), r.PathValue("release")
	batch, latest, e := s.releaseFeed(r.Context(), project, id, cred, after)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	if r.URL.Query().Get("stream") != "1" {
		next := after
		if len(batch) > 0 {
			next = batch[len(batch)-1].Seq
		}
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, 200, map[string]any{"items": batch, "next": strconv.FormatInt(next, 10), "latest": strconv.FormatInt(latest, 10), "hasMore": next < latest})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	if _, e = fmt.Fprint(w, "retry: 2500\n\n"); e != nil {
		return
	}
	if e = rc.Flush(); e != nil {
		return
	}
	// Periodic reconnect bounds handler lifetime behind proxies; the browser resumes from Last-Event-ID.
	deadline := time.NewTimer(45 * time.Second)
	defer deadline.Stop()
	ping := time.NewTicker(1200 * time.Millisecond)
	defer ping.Stop()
	for {
		for _, evt := range batch {
			body, err := json.Marshal(evt)
			if err != nil {
				return
			}
			if _, err = fmt.Fprintf(w, "id: %d\nevent: progress\ndata: %s\n\n", evt.Seq, body); err != nil {
				return
			}
			after = evt.Seq
		}
		if e = rc.Flush(); e != nil {
			return
		}
		if after >= latest {
			select {
			case <-r.Context().Done():
				return
			case <-deadline.C:
				return
			case <-ping.C:
			}
		} else if r.Context().Err() != nil {
			return
		}
		batch, latest, e = s.releaseFeed(r.Context(), project, id, cred, after)
		if e != nil {
			if isReleaseFeedRevokedError(e) {
				_, _ = fmt.Fprint(w, "event: revoked\ndata: {}\n\n")
				_ = rc.Flush()
			}
			return
		}
	}
}
