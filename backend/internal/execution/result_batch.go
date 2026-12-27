package execution

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
)

type dispatchOutcome struct {
	work dispatchWork
	res  DispatchResult
	err  error
}

type queryWork struct {
	step   *Step
	target *Target
	exec   StepExecutor
	envID  string
	actor  string
}

type queryOutcome struct {
	work queryWork
	res  QueryResult
	err  error
}

func canBatchDispatch(res DispatchResult) bool {
	if res.Done {
		return IsSuccessLikeStatus(res.Status)
	}
	return strings.TrimSpace(res.ExternalRef) != ""
}

// Only successful completions and accepted jobs can be written together.
// A late query must still match the exact external job. A stale dispatch,
// error or superseded attempt falls back to per-target reconciliation.
func writeBatchResultsTx(ctx context.Context, tx *sql.Tx, runID, envID string, dispatches []dispatchOutcome, queries []queryOutcome, now time.Time) ([]string, bool, error) {
	n := len(dispatches) + len(queries)
	if n < 2 {
		return nil, false, nil
	}
	for i := range dispatches {
		d := &dispatches[i]
		if d.err != nil || !canBatchDispatch(d.res) {
			return nil, false, nil
		}
	}
	for i := range queries {
		q := &queries[i]
		if q.err != nil || q.res.Done && !IsSuccessLikeStatus(q.res.Status) {
			return nil, false, nil
		}
		if !q.res.Done {
			n--
		}
	}
	if n < 2 {
		return nil, false, nil
	}

	ids, refs := make(pq.StringArray, n), make(pq.StringArray, n)
	states, messages := make(pq.StringArray, n), make(pq.StringArray, n)
	receipts, outputs := make(pq.StringArray, n), make(pq.StringArray, n)
	attempts := make(pq.Int64Array, n)
	var closed []string
	add := func(i int, tgt *Target, res DispatchResult) {
		ids[i], refs[i], attempts[i] = tgt.ID, res.ExternalRef, int64(tgt.AttemptCount)
		states[i], messages[i], receipts[i] = res.Status, res.Message, string(res.Receipt)
		if res.Done {
			if strings.TrimSpace(refs[i]) == "" {
				refs[i] = ""
			}
			outputs[i] = string(defaultJSON(res.Output, "{}"))
			closed = append(closed, tgt.ID)
		} else {
			states[i] = StatusRunning
			if receipts[i] == "" {
				receipts[i] = "{}"
			}
		}
	}
	for i := range dispatches {
		add(i, dispatches[i].work.target, dispatches[i].res)
	}
	next := len(dispatches)
	for i := range queries {
		q := &queries[i]
		if q.res.Done {
			add(next, q.work.target, q.res.observed(q.work.target.ExternalRef))
			next++
		}
	}

	// Lock and check the whole set before the first write. A query must
	// also match the job reference it observed. A changed set writes no
	// rows, so the ordinary path below can still apply valid late results.
	var matched, logged int
	err := tx.QueryRowContext(ctx, `WITH live AS (
 SELECT t.id,t.step_id,t.attempt_count,t.status='unconfirmed' AS late,q.ref,q.state,q.msg,q.receipt,q.output,q.ord
 FROM unnest($3::text[],$4::int[],$5::text[],$6::text[],$7::text[],$8::text[],$9::text[])
 WITH ORDINALITY AS q(id,attempt,ref,state,msg,receipt,output,ord)
 JOIN exec_targets t ON t.id=q.id AND t.attempt_count=q.attempt
 WHERE t.run_id=$1 AND (t.status='running' OR (q.ord>$11 AND t.status='unconfirmed'))
  AND (q.ord<=$11 OR t.external_ref=q.ref)
  AND EXISTS(SELECT 1 FROM exec_runs WHERE id=$1 AND status IN ('running','unconfirmed'))
 FOR UPDATE OF t
 ), recorded AS (
 UPDATE exec_attempts a SET status=q.state,message=q.msg,
  external_ref=COALESCE(NULLIF(q.ref,''),a.external_ref),
  output_json=COALESCE(NULLIF(q.output,'')::jsonb,a.output_json),
  finished_at=CASE WHEN q.state='running' THEN NULL ELSE $10::timestamptz END
 FROM live q WHERE (SELECT count(*) FROM live)=$12
  AND a.target_id=q.id AND a.attempt_no=q.attempt_count AND a.finished_at IS NULL
 RETURNING q.id,q.late,q.ref,q.state,q.msg,q.receipt,q.ord,a.output_json,a.finished_at
 ), written AS (
 UPDATE exec_targets t SET status=r.state,error_message='',next_retry_at=NULL,updated_at=$10,
  external_ref=COALESCE(NULLIF(r.ref,''),t.external_ref),
  receipt_json=COALESCE(NULLIF(r.receipt,'')::jsonb,t.receipt_json),
  output_json=CASE WHEN r.state='running' THEN t.output_json ELSE r.output_json END,
  finished_at=r.finished_at
 FROM recorded r WHERE t.id=r.id AND t.run_id=$1
 RETURNING t.id,t.step_id,t.external_ref,t.status,r.late,r.msg,r.ord
 ), logged AS (
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT $1,$2,step_id,id,
  CASE WHEN late THEN 'target.late_writeback' WHEN status='running' THEN 'target.dispatched' ELSE 'target.'||status END,
  status,msg,CASE WHEN status='running' THEN jsonb_build_object('externalRef',external_ref) ELSE '{}'::jsonb END
 FROM written ORDER BY ord RETURNING 1
 ) SELECT (SELECT count(*) FROM live),(SELECT count(*) FROM logged)`,
		runID, envID, ids, attempts, refs, states, messages, receipts, outputs, now, len(dispatches), n).Scan(&matched, &logged)
	if err != nil {
		return nil, false, err
	}
	if matched != n && logged == 0 {
		return nil, false, nil
	}
	if matched != n || logged != n {
		return nil, false, errors.New("未能完整登记批量执行结果")
	}
	return closed, true, nil
}
