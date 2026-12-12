package release

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"net/http"
	"strconv"
	"time"
)

// An authorization check and its event batch share one snapshot; a stream revalidates its session on every batch.
func (s *Service) ReleaseFeed(ctx context.Context, project, release, session string, after int64) ([]releaseEvent, int64, error) {
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		return nil, 0, e
	}
	defer tx.Rollback()
	var view bool
	e = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM iam_sessions t
 JOIN iam_users u ON u.id=t.user_id AND u.account_status='active'
 LEFT JOIN iam_memberships m ON m.user_id=t.user_id AND m.project_id=$2
 WHERE t.token_hash=$1 AND t.expires_at>now() AND (u.is_admin OR m.project_id IS NOT NULL)
)`, session, project).Scan(&view)
	if e != nil {
		return nil, 0, e
	}
	if !view {
		return nil, 0, &httpx.ReleaseError{Status: 403, Message: "发布事件授权已失效"}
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
	out := []releaseEvent{}
	for rows.Next() {
		var v releaseEvent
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
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	token, e := r.Cookie(httpx.SessionCookieName)
	if e != nil {
		httpx.Fail(w, 401, "请先登录")
		return
	}
	after := int64(0)
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("after")
	}
	if raw != "" {
		after, e = strconv.ParseInt(raw, 10, 64)
		if e != nil || after < 0 {
			httpx.Fail(w, 400, "事件游标无效")
			return
		}
	}
	project, id, session := r.PathValue("project"), r.PathValue("release"), store.TokenDigest(token.Value)
	batch, latest, e := s.ReleaseFeed(r.Context(), project, id, session, after)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	if r.URL.Query().Get("stream") != "1" {
		next := after
		if len(batch) > 0 {
			next = batch[len(batch)-1].Seq
		}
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
		}
		batch, latest, e = s.ReleaseFeed(r.Context(), project, id, session, after)
		if e != nil {
			var rerr *httpx.ReleaseError
			if errors.As(e, &rerr) && rerr.Status == 403 {
				fmt.Fprint(w, "event: revoked\ndata: {}\n\n")
				_ = rc.Flush()
			}
			return
		}
	}
}
