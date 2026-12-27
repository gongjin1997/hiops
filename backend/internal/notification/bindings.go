package notification

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/notification/channelinput"

	"github.com/lib/pq"
)

type source struct {
	purpose, route, param, read, write, label, operation string
	events                                               []string
}

var sources = []source{
	{channelinput.PurposeAlert, checkBinding, "checkId", perm.PermObserveMetricRead, perm.PermObserveCheckWrite, "服务检查告警", "Check", []string{"triggered", "recovered"}},
	{channelinput.PurposeTask, taskBinding, "schedule", perm.PermFlowWorkflowRead, perm.PermFlowScheduleWrite, "定时任务", "Schedule", []string{"succeeded", "failed"}},
}

func (s *Service) listOptions(w http.ResponseWriter, r *http.Request) {
	purpose, err := channelinput.ParsePurpose(r.URL.Query().Get("purpose"))
	if err != nil {
		respondError(w, r, err)
		return
	}
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	read := perm.PermObserveMetricRead
	if purpose == channelinput.PurposeTask {
		read = perm.PermFlowWorkflowRead
	}
	decision, err := iam.Evaluate(ctx, s.DB, iam.AuthzRequest{SubjectID: actor.ID, EnvID: r.PathValue("environment"), ScopeType: perm.ScopeEnvironment, Permission: read})
	if err != nil {
		respondError(w, r, err)
		return
	}
	if !decision.Allowed {
		httpx.Fail(w, 403, "无权读取此用途的通知渠道")
		return
	}
	// No ciphertext, target or test details enter the business projection.
	rows, err := s.DB.QueryContext(ctx, `SELECT c.id,c.name,c.kind,c.enabled,c.purposes,c.url_enc IS NOT NULL,coalesce(t.status,'untested')
 FROM notification_channels c`+currentTest+` WHERE c.enabled AND $1=ANY(c.purposes) ORDER BY c.name_key,c.id`, purpose)
	if err != nil {
		respondError(w, r, err)
		return
	}
	defer rows.Close()
	out := NotificationOptions{Items: []NotificationOption{}}
	for rows.Next() {
		var c NotificationOption
		var state channelinput.State
		if err = rows.Scan(&c.ID, &c.Name, &c.Kind, &c.Enabled, pq.Array(&state.Purposes), &state.HasURL, &c.TestStatus); err != nil {
			respondError(w, r, err)
			return
		}
		state.Kind, state.Enabled = c.Kind, c.Enabled
		c.Available = channelinput.EvaluateAvailability(state, purpose).Available
		if c.Available {
			out.Items = append(out.Items, c)
		}
	}
	if err = rows.Err(); err != nil {
		respondError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func (s *Service) binding(ctx context.Context, tx *sql.Tx, src source, project, id, writer string) (NotificationBinding, error) {
	b := NotificationBinding{ChannelIDs: []string{}, Events: []string{}}
	var err error
	if src.purpose == channelinput.PurposeTask {
		err = s.ScheduleSource(ctx, tx, project, id, writer)
	} else {
		err = s.CheckSource(ctx, tx, project, id)
	}
	if err != nil {
		return b, err
	}
	err = tx.QueryRowContext(ctx, `SELECT revision,channel_ids,events FROM notification_bindings
 WHERE environment_id=$1 AND purpose=$2 AND source_id=$3`, project, src.purpose, id).Scan(&b.Revision, pq.Array(&b.ChannelIDs), pq.Array(&b.Events))
	if errors.Is(err, sql.ErrNoRows) {
		return b, nil
	}
	return b, err
}

func (s *Service) getBinding(src source) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tx, err := s.DB.BeginTx(r.Context(), nil)
		if err != nil {
			respondError(w, r, err)
			return
		}
		defer tx.Rollback()
		b, err := s.binding(r.Context(), tx, src, r.PathValue("environment"), r.PathValue(src.param), "")
		if err != nil {
			respondError(w, r, err)
			return
		}
		httpx.WriteJSON(w, 200, b)
	}
}

func (s *Service) putBinding(src source) mutation {
	return func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor string) error {
		var in BindingRequest
		if !httpx.Decode(w, r, &in) {
			return nil
		}
		if in.Revision == nil || *in.Revision < 0 {
			return invalid("revision", "请提供当前绑定版本")
		}
		if in.ChannelIDs == nil {
			return invalid("channelIds", "请提供渠道列表，解绑时提交空列表")
		}
		if in.Events == nil {
			return invalid("events", "请提供事件列表，解绑时提交空列表")
		}
		if len(in.ChannelIDs) > 0 && len(in.Events) == 0 {
			return invalid("events", "请选择要发送的事件")
		}
		if len(in.ChannelIDs) == 0 && len(in.Events) > 0 {
			return invalid("channelIds", "请选择通知渠道")
		}
		for _, event := range in.Events {
			if !slices.Contains(src.events, event) {
				return invalid("events", "请选择当前业务支持的事件")
			}
		}
		slices.Sort(in.Events)
		in.Events = slices.Compact(in.Events)
		slices.Sort(in.ChannelIDs)
		in.ChannelIDs = slices.Compact(in.ChannelIDs)
		ctx, project, id := r.Context(), r.PathValue("environment"), r.PathValue(src.param)
		old, err := s.binding(ctx, tx, src, project, id, actor)
		if err != nil {
			return err
		}
		if old.Revision != *in.Revision {
			return channelinput.ErrRevisionConflict
		}
		// Ordered locks prevent binding to a concurrently disabled or repurposed
		// channel. The source lock serializes first writes as well as later edits.
		if err = checkChannels(ctx, tx, src.purpose, in.ChannelIDs); err != nil {
			return err
		}
		b := NotificationBinding{Revision: old.Revision + 1, ChannelIDs: in.ChannelIDs, Events: in.Events}
		_, err = tx.ExecContext(ctx, `INSERT INTO notification_bindings(environment_id,purpose,source_id,revision,channel_ids,events)
 VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(environment_id,purpose,source_id) DO UPDATE SET revision=excluded.revision,channel_ids=excluded.channel_ids,events=excluded.events`, project, src.purpose, id, b.Revision, pq.Array(b.ChannelIDs), pq.Array(b.Events))
		if err != nil {
			return err
		}
		err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: project, ActorID: actor, Action: "notification.binding.update", ResourceType: src.purpose, ResourceID: id, Detail: map[string]any{"revision": b.Revision, "channelCount": len(b.ChannelIDs), "events": b.Events}})
		if err != nil {
			return err
		}
		httpx.WriteJSON(w, 200, b)
		return nil
	}
}

func checkChannels(ctx context.Context, tx *sql.Tx, purpose string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT kind,enabled,purposes,url_enc IS NOT NULL FROM notification_channels
 WHERE id=ANY($1) ORDER BY id FOR SHARE`, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var state channelinput.State
		if err = rows.Scan(&state.Kind, &state.Enabled, pq.Array(&state.Purposes), &state.HasURL); err != nil {
			return err
		}
		if !channelinput.EvaluateAvailability(state, purpose).Available {
			return channelinput.ErrChannelUnavailable
		}
		count++
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if count != len(ids) {
		return channelinput.ErrChannelUnavailable
	}
	return nil
}
