package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/execution"
)

// The basic target and kernel target share the same random ID. No lookup
// by filename, display name or "latest matching host" is allowed.
type binding struct {
	Range                                                           *agentproto.CollectionRange
	Env, App, Run, Step, Target, Job, Actor, Node, Host, Credential string
	Current, Status, Digest, Pin                                    string
	User, Message                                                   string
	Size                                                            int64
	Timely, Valid, Cancel, Verified                                 bool
	Expires                                                         time.Time
	Plan                                                            Plan
}

func lookup(ctx context.Context, tx *sql.Tx, env, id string) (binding, error) {
	b := binding{Env: env, Target: id}
	var raw, rangeData []byte
	err := tx.QueryRowContext(ctx, `SELECT o.appid,r.id,s.id,j.job,r.actor,t.node_id,t.node_name,t.credential_hash,k.status,t.status,s.input_json,
 j.parameters->>'user',coalesce(t.receipt->>'message',''),
 j.parameters->'collectionRange',coalesce(j.parameters->>'archivePin',''),
 coalesce(j.digest,''),coalesce(j.size_bytes,0),j.deadline>clock_timestamp(),t.cancel_requested_at IS NOT NULL,
 coalesce(t.finished_at,j.deadline),
 coalesce(t.receipt->'success'='true'::jsonb AND t.receipt->>'sha256'=j.digest AND t.receipt->>'fileUser'=j.parameters->>'user',false),
 EXISTS(SELECT 1 FROM node_agents n WHERE n.environment_id=r.environment_id AND n.id=t.node_id
 AND n.name=t.node_name AND n.address=t.address
 AND n.token_hash=t.credential_hash AND n.disabled_at IS NULL
 AND NOT `+hostref.NodeRetired("n")+`)
 FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 JOIN ops_jobs o ON o.job_oid=j.job JOIN exec_targets k ON k.id=t.id
 JOIN exec_steps s ON s.id=k.step_id AND s.run_id=k.run_id JOIN exec_runs r ON r.id=s.run_id
 WHERE t.id=$1 AND r.environment_id=$2 AND r.kind='ops_job' AND s.executor_type=$3 AND s.step_key='file-collect'
 AND k.target_kind='host' AND k.target_key=t.node_name AND r.id=o.four_name AND j.requester=r.actor
 AND j.fingerprint=$4 AND j.kind='pushfile'
 AND (j.parameters->'collection') IS NOT DISTINCT FROM (s.input_json->'collection')
 AND o.created_by='execution-kernel' AND j.parameters->>'path'=s.input_json->>'path'
 AND j.parameters->>'user'=s.input_json->'nodeUsers'->>t.node_name
 AND (t.status NOT IN ('queued','running') OR EXISTS (
   SELECT 1 FROM ops_collection_objects a WHERE a.environment_id=r.environment_id AND a.job=t.job
   AND a.target_id=t.id AND a.archive_pin=j.parameters->>'archivePin' AND a.expires_at>clock_timestamp()))
 FOR UPDATE OF j`, id, env, execution.OpsCollectType, Prefix+id).Scan(&b.App, &b.Run, &b.Step, &b.Job, &b.Actor, &b.Node, &b.Host, &b.Credential, &b.Current, &b.Status, &raw, &b.User, &b.Message,
		&rangeData, &b.Pin, &b.Digest, &b.Size, &b.Timely, &b.Cancel, &b.Expires, &b.Verified, &b.Valid)
	if err != nil {
		return b, err
	}
	b.Expires = b.Expires.Add(Retention)
	if json.Unmarshal(raw, &b.Plan) != nil || b.App != b.Plan.App || b.Pin == "" {
		return b, ErrDenied
	}
	if b.Plan.Collection != nil && b.Status == "success" {
		if json.Unmarshal(rangeData, &b.Range) != nil || b.Range == nil {
			return b, ErrDenied
		}
		expected, ok := agentproto.CollectionWindow(b.Range.SourceSize, b.Plan.Collection.TailBytes)
		if !ok || expected != *b.Range || expected.Length != b.Size {
			return b, ErrDenied
		}
	}
	return b, nil
}

func (b binding) checkAgent(r *http.Request, tx *sql.Tx, app, state string) error {
	if b.Plan.Collection != nil && !SupportsOptions(r) {
		return ErrDenied
	}
	if b.Cancel || !b.Valid || !b.Timely || b.Current != "running" || b.Status != state || b.App != app ||
		!declares(r, b.User) {
		return ErrDenied
	}
	return authorized(r.Context(), tx, b.Env, b.Actor, b.Plan)
}

// VerifyRead runs on a lease-checked heartbeat immediately before opening
// the source. Neither the capability cache nor a saved claim is authority.
func VerifyRead(r *http.Request, tx *sql.Tx, env, app, id string) (string, error) {
	b, err := lookup(r.Context(), tx, env, id)
	if err != nil {
		return "", err
	}
	if err = b.checkAgent(r, tx, app, "running"); err != nil {
		return "", err
	}
	options, err := b.Plan.resolved(r.Context(), tx, env, true)
	if err != nil {
		return "", err
	}
	return agentproto.CollectionReadBinding(id, env, b.User, b.Plan.Path, options), nil
}

// AllowReplay acknowledges a lost response only while the exact receipt
// remains backed by a verified archive and the node lease is still valid.
func AllowReplay(r *http.Request, tx *sql.Tx, key, env, app, id, digest string) bool {
	b, err := lookup(r.Context(), tx, env, id)
	if err != nil || b.App != app || !b.Timely || b.Digest != digest || r.ContentLength != b.Size || len(r.Header.Values("X-Content-Sha256")) != 1 ||
		(b.Current != execution.StatusRunning && b.Current != execution.StatusSucceeded) ||
		!declares(r, b.User) {
		return false
	}
	actual, err := b.selectedRange(r)
	if err != nil || (actual != nil && (b.Range == nil || *b.Range != *actual)) {
		return false
	}
	return b.verifyArchive(r.Context(), tx, key, nil) == nil
}

func (b binding) owner() string {
	data, _ := json.Marshal([]string{b.Env, b.App, b.Run, b.Step, b.Target, b.Job, b.Node, b.Actor, b.User, b.Plan.Path, b.Host})
	if b.Plan.Collection != nil {
		extra, _ := json.Marshal([]any{b.Plan.Collection, b.Plan.DirectoryHash, b.Range})
		return Prefix + string(data) + "/" + b.Pin + "/" + string(extra)
	}
	return Prefix + string(data) + "/" + b.Pin
}

func (b binding) publish(ctx context.Context, tx *sql.Tx, digest string, size int64, complete func(agentproto.OperationResult) error) error {
	// RefreshBasicJob clears transport buffers. Publish only after it has
	// finished, in this same transaction, with no plaintext in receipts.
	err := complete(agentproto.OperationResult{Success: true, Message: "已核验受管文件", FileUser: b.User, SHA256: digest})
	if err != nil {
		return err
	}
	// The transport finish time, not the admission deadline, starts the 24 h window.
	var saved string
	if err = tx.QueryRowContext(ctx, `UPDATE ops_collection_objects o SET expires_at=t.finished_at+interval '24 hours'
 FROM ops_basic_targets t WHERE o.environment_id=$1 AND o.job=$2 AND o.target_id=$3
 AND t.id=o.target_id AND t.job=o.job AND t.status='success' RETURNING o.job`, b.Env, b.Job, b.Target).Scan(&saved); err != nil {
		return err
	}
	if b.Range != nil {
		raw, err := json.Marshal(b.Range)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE ops_basic_jobs SET parameters=jsonb_set(parameters,'{collectionRange}',$2::jsonb) WHERE job=$1`, b.Job, raw); err != nil {
			return err
		}
	}
	return tx.QueryRowContext(ctx, `UPDATE ops_basic_jobs SET payload=NULL,digest=$2,size_bytes=$3
 WHERE job=$1 AND deadline>clock_timestamp() RETURNING job`, b.Job, digest, size).Scan(&saved)
}

func (b binding) verifyArchive(ctx context.Context, tx *sql.Tx, key string, spool io.Writer) error {
	if b.Status != "success" || !b.Verified || !b.Valid || b.Size <= 0 || b.Size > agentproto.CollectionStreamMaxBytes || b.Cancel {
		return ErrDenied
	}
	if err := authorized(ctx, tx, b.Env, b.Actor, b.Plan); err != nil {
		return err
	}
	if !time.Now().Before(b.Expires) {
		return ErrExpired
	}
	loc, err := b.location(ctx, tx, key)
	if err != nil {
		return err
	}
	if err = loc.verifyStream(ctx, key, b.identity(), spool); err != nil {
		return ErrDenied
	}
	// A revoke can commit during the object read. Recheck before
	// emitting a result, replaying a receipt or auditing a download.
	if _, err = b.Plan.resolved(ctx, tx, b.Env, true); err != nil {
		return ErrDenied
	}
	return nil
}
