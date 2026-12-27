package notification

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"hiops/internal/notification/channelinput"
	"hiops/internal/notification/robot"
	"hiops/internal/scheduler"

	"github.com/lib/pq"
)

const KindWebhook = "notification.webhook"
const maxAttempts = 3

type delivery struct {
	ID, Project, Purpose, Source, Event, Version string
	snapshot                                     []byte
	revision                                     int64
	channel                                      storedChannel
}

func (s *Service) RegisterScheduledTasks(r *scheduler.Runner) error {
	return r.Register(scheduler.Registration{
		Kind:    scheduler.Kind{Name: KindWebhook, PollInterval: time.Second, Lease: 30 * time.Second, Workers: 2, PerEnv: 2},
		Produce: enqueue, Handle: s.deliver,
	})
}

// Outbox claims and their scheduler records commit together. A failed producer
// leaves the original events available for the next polling cycle.
func enqueue(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `UPDATE notification_deliveries SET enqueued=true WHERE seq IN (
 SELECT seq FROM notification_deliveries WHERE NOT enqueued AND status='pending'
 ORDER BY seq LIMIT 100 FOR UPDATE SKIP LOCKED) RETURNING id,environment_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var inputs []scheduler.EnqueueInput
	for rows.Next() {
		var item scheduler.EnqueueInput
		if err = rows.Scan(&item.DedupeKey, &item.Env); err != nil {
			return err
		}
		item.Kind = KindWebhook
		inputs = append(inputs, item)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, item := range inputs {
		if _, _, err = scheduler.Enqueue(ctx, tx, item); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) deliver(ctx context.Context, task *scheduler.Task) error {
	err := s.process(ctx, task)
	if err != nil && !errors.Is(err, scheduler.ErrLeaseLost) {
		// Errors crossing the scheduler boundary are persisted and logged.
		return errors.New("通知队列暂不可用，请稍后检查")
	}
	return err
}

func (s *Service) process(ctx context.Context, task *scheduler.Task) error {
	d := delivery{ID: task.DedupeKey}
	c := &d.channel
	var status string
	err := s.DB.QueryRowContext(ctx, `SELECT d.environment_id,d.purpose,d.source_id,d.event,d.event_version,d.status,d.channel_revision,d.snapshot,
 c.id,c.revision,c.kind,c.enabled,c.purposes,c.url_enc,c.signing_enc
 FROM notification_deliveries d JOIN notification_channels c ON c.id=d.channel_id
 WHERE d.id=$1 AND coalesce(nullif(d.environment_id,''),$2)=$3`, d.ID, scheduler.PlatformEnv, task.Env).
		Scan(&d.Project, &d.Purpose, &d.Source, &d.Event, &d.Version, &status, &d.revision, &d.snapshot,
			&c.ID, &c.Revision, &c.Kind, &c.Enabled, pq.Array(&c.Purposes), &c.urlEnc, &c.signingEnc)
	if errors.Is(err, sql.ErrNoRows) || err == nil && status != "pending" {
		return task.CompleteDB(ctx, s.DB)
	}
	if err != nil {
		return err
	}
	if task.ExternalRef != "" {
		return s.finish(ctx, task, d, uncertain)
	}
	c.HasURL = len(c.urlEnc) > 0
	available := channelinput.EvaluateTestable(c.state())
	if d.Purpose != "test" {
		available = channelinput.EvaluateAvailability(c.state(), d.Purpose)
	}
	if c.Revision != d.revision || !available.Available {
		return s.cancel(ctx, task, d)
	}
	var (
		client      *http.Client
		request     *http.Request
		smtpRequest *preparedSMTP
	)
	if c.Kind == channelinput.KindSMTP {
		smtpRequest, err = s.prepareSMTP(ctx, d)
		if err != nil {
			return s.finish(ctx, task, d, failed(err.Error()))
		}
	} else {
		client, request, err = s.prepare(ctx, d)
		if err != nil {
			return s.finish(ctx, task, d, failed(err.Error()))
		}
		if c.Kind != channelinput.KindWebhook {
			reserved, err := robot.Reserve(ctx, s.DB, c.Kind, request.URL)
			if err != nil {
				return err
			}
			if !reserved {
				return s.finish(ctx, task, d, outcome{status: "failed", limited: true, message: "机器人发送频率已达上限"})
			}
		}
	}
	// A crash from here to result commit is uncertain. Fence this attempt before
	// the network call and re-check versions after DNS/policy resolution.
	if err = task.StartExternal(ctx, s.DB, d.ID); err != nil {
		return err
	}
	var valid bool
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM notification_deliveries d
 JOIN notification_channels c ON (c.id,c.revision)=(d.channel_id,d.channel_revision)
 LEFT JOIN notification_bindings b ON (b.environment_id,b.purpose,b.source_id,b.revision)=(d.environment_id,d.purpose,d.source_id,d.binding_revision)
 WHERE d.id=$1 AND d.status='pending' AND c.enabled AND
 (d.purpose='test' OR (b.instance_id=d.binding_instance AND d.purpose=ANY(c.purposes) AND c.id=ANY(b.channel_ids) AND d.event=ANY(b.events))))`, d.ID).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return s.cancel(ctx, task, d)
	}
	if c.Kind == channelinput.KindSMTP {
		return s.finish(ctx, task, d, sendSMTP(ctx, smtpRequest))
	}
	return s.finish(ctx, task, d, send(client, request, c.Kind))
}

func (s *Service) cancel(ctx context.Context, task *scheduler.Task, d delivery) error {
	result := failed("渠道或绑定已变更，本次发送已取消")
	if d.Purpose != "test" {
		result.status = "cancelled"
	}
	return s.finish(ctx, task, d, result)
}

func (s *Service) finish(ctx context.Context, task *scheduler.Task, d delivery, result outcome) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The three robot rate-limit retries include tests. Other tests still
	// run once. An uncertain response never authorizes another attempt.
	switch {
	case result.limited && task.Attempt <= 3:
		result.status = "pending"
		result.message += "，一分钟后重试"
		err = task.RetryClearExternal(ctx, tx, time.Minute, errors.New(result.message))
	case result.limited:
		result.message += "，已达到重试上限"
		err = task.Fail(ctx, tx, errors.New(result.message))
	case result.retry && d.Purpose != "test" && task.Attempt < maxAttempts:
		result.status = "pending"
		err = task.RetryClearExternal(ctx, tx, time.Second<<uint(task.Attempt-1), errors.New(result.message))
	case result.status == "unknown":
		err = task.Reconcile(ctx, tx, result.message)
	case result.status == "failed":
		err = task.Fail(ctx, tx, errors.New(result.message))
	default:
		err = task.Complete(ctx, tx)
	}
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE notification_deliveries SET status=$2,message=$3,attempts=$4,
 finished_at=CASE WHEN $2='pending' THEN NULL ELSE clock_timestamp() END
 WHERE id=$1 AND status='pending'`, d.ID, result.status, result.message, task.Attempt)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return scheduler.ErrLeaseLost
	}
	return tx.Commit()
}
