package collect

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/keyring"
)

// The basic target and kernel target share the same random ID. No lookup
// by filename, display name or "latest matching host" is allowed.
type binding struct {
	Range                                                           *agentproto.CollectionRange
	Env, App, Run, Step, Target, Job, Actor, Node, Host, Credential string
	Current, Status, Digest, Pin, Stream                            string
	User, Message                                                   string
	Size                                                            int64
	Timely, Valid, Cancel, Verified, Legacy                         bool
	Expires                                                         time.Time
	Plan                                                            Plan
}

func lookup(ctx context.Context, tx *sql.Tx, env, id string) (binding, error) {
	b := binding{Env: env, Target: id}
	var raw, rangeData []byte
	err := tx.QueryRowContext(ctx, `SELECT o.appid,r.id,s.id,j.job,r.actor,t.node_id,t.node_name,t.credential_hash,k.status,t.status,s.input_json,
 j.parameters->>'user',coalesce(t.receipt->>'message',''),
 j.parameters->'collectionRange',coalesce(j.parameters->>'archivePin',''),coalesce(j.parameters->>'collectionStream',''),
 coalesce(NOT jsonb_exists(j.parameters,'archivePin') AND EXISTS (SELECT 1 FROM store_schema_versions v
 WHERE v.version=178 AND o.created_date<v.applied_at AND j.deadline<=v.applied_at+interval '150 seconds'),false),
 coalesce(j.digest,''),coalesce(j.size_bytes,0),j.deadline>clock_timestamp(),t.cancel_requested_at IS NOT NULL,
 coalesce(t.finished_at,j.deadline),
 coalesce(t.receipt->'success'='true'::jsonb AND t.receipt->>'sha256'=j.digest AND t.receipt->>'fileUser'=j.parameters->>'user',false),
 EXISTS(SELECT 1 FROM node_agents n WHERE n.project_id=r.env_id AND n.id=t.node_id
 AND n.name=t.node_name AND n.address=t.address AND n.environment=t.environment
 AND n.token_hash=t.credential_hash AND n.disabled_at IS NULL AND n.retired_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM cmdb_inventory_assets a WHERE a.project_id=n.project_id AND a.node_id=n.id AND a.retired_at IS NOT NULL)
 AND NOT EXISTS(SELECT 1 FROM cmdb_instances i WHERE i.kind='cmdb_host_t' AND i.payload->>'host_name'=t.node_name
 AND (i.payload->>'lifecycle_status'='retired' OR coalesce(i.payload->>'retired_at','')<>'')))
 FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 JOIN ops_jobs o ON o.job_oid=j.job JOIN exec_targets k ON k.id=t.id
 JOIN exec_steps s ON s.id=k.step_id AND s.run_id=k.run_id JOIN exec_runs r ON r.id=s.run_id
 WHERE t.id=$1 AND r.env_id=$2 AND r.kind='ops_job' AND s.executor_type=$3 AND s.step_key='file-collect'
 AND k.target_kind='host' AND k.target_key=t.node_name AND r.id=o.four_name AND j.requester=r.actor
 AND j.fingerprint=$4 AND j.kind='pushfile' AND t.transport='agent'
 AND (j.parameters->'collection') IS NOT DISTINCT FROM (s.input_json->'collection')
 AND o.created_by='execution-kernel' AND j.parameters->>'path'=s.input_json->>'path'
 AND j.parameters->>'user'=coalesce(s.input_json->'nodeUsers'->>t.node_name,s.input_json->>'executeUser')
 FOR UPDATE OF j`, id, env, execution.OpsCollectType, Prefix+id).Scan(&b.App, &b.Run, &b.Step, &b.Job, &b.Actor, &b.Node, &b.Host, &b.Credential, &b.Current, &b.Status, &raw, &b.User, &b.Message,
		&rangeData, &b.Pin, &b.Stream, &b.Legacy, &b.Digest, &b.Size, &b.Timely, &b.Cancel, &b.Expires, &b.Verified, &b.Valid)
	if err != nil {
		return b, err
	}
	b.Expires = b.Expires.Add(Retention)
	if json.Unmarshal(raw, &b.Plan) != nil || b.App != b.Plan.App || (b.Pin == "" && !b.Legacy) || b.Stream != "" && (b.Legacy || b.Stream != agentproto.CollectionStreamVersion) {
		return b, ErrDenied
	}
	if b.Plan.Collection != nil {
		if b.Legacy || b.Status != "queued" && b.Stream == "" {
			return b, ErrDenied
		}
		if b.Status == "success" {
			if json.Unmarshal(rangeData, &b.Range) != nil || b.Range == nil {
				return b, ErrDenied
			}
			expected, ok := agentproto.CollectionWindow(b.Range.SourceSize, b.Plan.Collection.TailBytes)
			if !ok || expected != *b.Range || expected.Length != b.Size {
				return b, ErrDenied
			}
		}
	}
	return b, nil
}

func VerifyAgent(r *http.Request, tx *sql.Tx, env, app, id, state string) error {
	b, err := lookup(r.Context(), tx, env, id)
	if err != nil {
		return err
	}
	return b.checkAgent(r, tx, app, state)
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
func VerifyRead(r *http.Request, tx *sql.Tx, env, app, environment, id string) (string, bool, error) {
	b, err := lookup(r.Context(), tx, env, id)
	if err != nil {
		return "", false, err
	}
	if err = b.checkAgent(r, tx, app, "running"); err != nil {
		return "", false, err
	}
	if b.Stream != "" && !WantsStream(r) {
		return "", false, ErrDenied
	}
	options, err := b.Plan.resolved(r.Context(), tx, env, true)
	if err != nil {
		return "", false, err
	}
	return agentproto.CollectionReadBinding(id, app, environment, b.User, b.Plan.Path, options), b.Stream != "", nil
}

// AllowReplay acknowledges a lost response only while the exact receipt
// remains backed by a verified archive and the node lease is still valid.
func AllowReplay(r *http.Request, tx *sql.Tx, key, env, app, id, digest string) bool {
	b, err := lookup(r.Context(), tx, env, id)
	if err != nil || b.App != app || !b.Timely || b.Digest != digest || !b.matchesTransfer(r) || (b.Stream != "" && r.ContentLength != b.Size) ||
		(b.Current != execution.StatusRunning && b.Current != execution.StatusSucceeded) ||
		!declares(r, b.User) {
		return false
	}
	if b.Plan.Collection != nil {
		actual, err := b.selectedRange(r)
		if err != nil || b.Range == nil || *b.Range != *actual {
			return false
		}
	}
	_, err = b.read(r.Context(), tx, key, nil)
	return err == nil
}

func (b binding) owner() string {
	// b.User equals the old plan's executeUser for jobs admitted before
	// per-node accounts, so archives sealed then still open.
	data, _ := json.Marshal([]string{b.Env, b.App, b.Run, b.Step, b.Target, b.Job, b.Node, b.Actor, b.Plan.Account, b.User, b.Plan.Path, b.Host})
	if b.Plan.Collection != nil {
		extra, _ := json.Marshal([]any{b.Plan.Collection, b.Plan.DirectoryHash, b.Range})
		return Prefix + string(data) + "/" + b.Pin + "/" + string(extra)
	}
	if b.Pin != "" {
		return Prefix + string(data) + "/" + b.Pin
	}
	return Prefix + string(data)
}

// Receive keeps the bounded single-file contract. Do not stage plaintext
// in SQL or expose the storage locator to the node.
func Receive(r *http.Request, tx *sql.Tx, key, env, app, id, digest string, complete func(agentproto.OperationResult) error) error {
	ctx := r.Context()
	if r.ContentLength == 0 || r.ContentLength > agentproto.CollectionMaxBytes {
		return ErrDenied
	}
	if err := VerifyAgent(r, tx, env, app, id, "running"); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, agentproto.CollectionMaxBytes+1))
	if err != nil || (r.ContentLength >= 0 && int64(len(body)) != r.ContentLength) {
		return ErrDenied
	}
	sum := sha256.Sum256(body)
	if len(body) == 0 || len(body) > agentproto.CollectionMaxBytes || hex.EncodeToString(sum[:]) != digest {
		return ErrDenied
	}
	b, err := lookup(ctx, tx, env, id)
	if err != nil {
		return err
	}
	if b.Stream != "" || !b.matchesTransfer(r) || b.Cancel || !b.Valid || !b.Timely || b.Current != "running" || b.Status != "running" || authorized(ctx, tx, env, b.Actor, b.Plan) != nil {
		return ErrDenied
	}
	sealed, err := keyring.SealBytes(key, b.owner(), body)
	if err != nil {
		return ErrDenied
	}
	if !b.Legacy {
		if err = b.upload(ctx, tx, key, sealed, digest); err != nil {
			return err
		}
	}
	return b.publish(ctx, tx, digest, int64(len(body)), sealed, complete)
}

func (b binding) publish(ctx context.Context, tx *sql.Tx, digest string, size int64, sealed []byte, complete func(agentproto.OperationResult) error) error {
	var err error
	// RefreshBasicJob clears transport buffers. Publish only after it has
	// finished, in this same transaction, with no plaintext in receipts.
	if err = complete(agentproto.OperationResult{Success: true, Message: "已核验受管文件", FileUser: b.User, SHA256: digest}); err != nil {
		return err
	}
	if !b.Legacy {
		// The transport finish time, not the admission deadline, starts the 24 h window.
		var saved string
		if err = tx.QueryRowContext(ctx, `UPDATE ops_collection_objects o SET expires_at=t.finished_at+interval '24 hours'
         FROM ops_basic_targets t WHERE o.env_id=$1 AND o.job=$2 AND o.target_id=$3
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
	// Only a job provably in flight at the v178 cutover retains its old owner and payload.
	var saved string
	return tx.QueryRowContext(ctx, `UPDATE ops_basic_jobs SET payload=$2,digest=$3,size_bytes=$4
 WHERE job=$1 AND deadline>clock_timestamp() RETURNING job`, b.Job, sealed, digest, size).Scan(&saved)
}

func (b binding) read(ctx context.Context, tx *sql.Tx, key string, spool io.Writer) ([]byte, error) {
	limit := int64(agentproto.CollectionMaxBytes)
	if b.Stream != "" {
		limit = agentproto.CollectionStreamMaxBytes
	}
	if b.Status != "success" || !b.Verified || !b.Valid || b.Size <= 0 || b.Size > limit || b.Cancel {
		return nil, ErrDenied
	}
	if err := authorized(ctx, tx, b.Env, b.Actor, b.Plan); err != nil {
		return nil, err
	}
	if !time.Now().Before(b.Expires) {
		return nil, ErrExpired
	}
	var sealed []byte
	if !b.Legacy {
		loc, err := b.location(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if b.Stream != "" {
			if err = loc.verifyStream(ctx, key, b.identity(), spool); err != nil {
				return nil, ErrDenied
			}
			// A revoke can commit during the object read. Recheck before
			// emitting a result, replaying a receipt or auditing a download.
			if _, err = b.Plan.resolved(ctx, tx, b.Env, true); err != nil {
				return nil, ErrDenied
			}
			return nil, nil
		}
		sealed, err = loc.fetch(ctx)
		if err != nil {
			return nil, ErrDenied
		}
	} else if err := tx.QueryRowContext(ctx, `SELECT payload FROM ops_basic_jobs WHERE job=$1 AND payload IS NOT NULL AND octet_length(payload)<=$2`, b.Job, agentproto.CollectionMaxBytes+4096).Scan(&sealed); err != nil {
		return nil, err
	}
	body, err := keyring.OpenBytes(key, b.owner(), sealed)
	if err != nil || int64(len(body)) != b.Size {
		return nil, ErrDenied
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != b.Digest {
		return nil, ErrDenied
	}
	return body, nil
}
