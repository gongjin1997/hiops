package collect

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strconv"

	"hiops/internal/agentproto"
	"hiops/internal/objectstore"
	"hiops/internal/ops/collect/frames"
)

var ErrStreamStore = errors.New("收集对象存储暂时不可用")

func (b binding) selectedRange(r *http.Request) (agentproto.CollectionRange, error) {
	v := r.Header.Values(agentproto.CollectionSourceHeader)
	if len(v) != 1 {
		return agentproto.CollectionRange{}, ErrDenied
	}
	source, err := strconv.ParseInt(v[0], 10, 64)
	out, ok := agentproto.CollectionWindow(source, b.Plan.Collection.TailBytes)
	if err != nil || strconv.FormatInt(source, 10) != v[0] || !ok || out.Length != r.ContentLength {
		return agentproto.CollectionRange{}, ErrDenied
	}
	return out, nil
}

type Transfer struct {
	b    binding
	loc  location
	file frames.Identity
	key  string
}

func (b binding) identity() frames.Identity {
	return frames.Identity{Owner: b.owner(), Length: b.Size, Digest: b.Digest}
}

func PrepareStream(r *http.Request, tx *sql.Tx, key, env, id, digest string) (*Transfer, error) {
	if r.ContentLength < 1 || len(r.Header.Values("X-Content-Sha256")) != 1 {
		return nil, ErrDenied
	}
	b, err := lookup(r.Context(), tx, env, id)
	if err != nil || b.checkAgent(r, tx, "running") != nil {
		return nil, ErrDenied
	}
	loc, err := b.location(r.Context(), tx, key)
	if err != nil {
		return nil, err
	}
	b.Range, err = b.selectedRange(r)
	if err != nil {
		return nil, err
	}
	b.Digest, b.Size = digest, r.ContentLength
	return &Transfer{b: b, loc: loc, file: b.identity(), key: key}, nil
}

// Reserve each key before writing it. A failed response, job cancellation or
// process exit leaves a durable cleanup bound based on actual progress, never
// the file length announced by the peer.
func (t *Transfer) Send(ctx context.Context, db *sql.DB, src io.Reader) error {
	return t.file.Seal(ctx, t.key, src, func(index int64, data []byte) ([]byte, error) {
		var reserved int64
		err := db.QueryRowContext(ctx, `UPDATE ops_collection_objects a SET reserved_parts=greatest(a.reserved_parts,$4)
 WHERE a.environment_id=$1 AND a.job=$2 AND a.archive_pin=$3 AND a.expires_at>clock_timestamp()
 AND EXISTS(SELECT 1 FROM ops_jobs j JOIN ops_job_targets t ON t.environment_id=j.environment_id AND t.job=j.id
 WHERE j.environment_id=a.environment_id AND j.id=a.job AND j.deadline>clock_timestamp()
 AND t.id=a.target_id AND t.status='running' AND t.cancel_requested_at IS NULL)
 RETURNING reserved_parts`, t.b.Env, t.b.Job, t.b.Pin, index+1).Scan(&reserved)
		if err != nil {
			return nil, ErrDenied
		}
		err = t.loc.remote.Create(ctx, t.loc.part(index), bytes.NewReader(data), int64(len(data)))
		if err != nil && !errors.Is(err, objectstore.ErrExists) {
			return nil, errors.Join(ErrStreamStore, err)
		}
		return t.loc.readPart(ctx, index)
	})
}

// Finalize must run after a fresh node and lease check. Recheck the current
// execution target under lock so cancellation and success cannot both win.
func (t *Transfer) Finalize(r *http.Request, tx *sql.Tx, complete func(agentproto.OperationResult) error) error {
	ctx := r.Context()
	b, err := lookup(ctx, tx, t.b.Env, t.b.Target)
	b.Range = t.b.Range
	if err != nil || b.owner() != t.file.Owner || b.Credential != t.b.Credential || b.checkAgent(r, tx, "running") != nil {
		return ErrDenied
	}
	var id string
	if err = tx.QueryRowContext(ctx, `SELECT k.id FROM exec_targets k JOIN ops_job_targets t ON t.id=k.id
 WHERE t.environment_id=$1 AND k.id=$2 AND k.status='running' AND t.status='running' AND t.cancel_requested_at IS NULL
 FOR SHARE OF k FOR UPDATE OF t`, b.Env, b.Target).Scan(&id); err != nil {
		return ErrDenied
	}
	if _, err = b.Plan.resolved(ctx, tx, b.Env, true); err != nil {
		return ErrDenied
	}
	if _, err = b.location(ctx, tx, t.key); err != nil {
		return err
	}
	return b.publish(ctx, tx, t.file.Digest, t.file.Length, complete)
}

func (l location) readPart(ctx context.Context, index int64) ([]byte, error) {
	data, err := l.remote.Read(ctx, l.part(index), frames.MaxSealed)
	if errors.Is(err, objectstore.ErrNotFound) || errors.Is(err, objectstore.ErrTooLarge) {
		return nil, ErrDenied
	}
	if err != nil {
		return nil, ErrStreamStore
	}
	return data, nil
}

func (l location) verifyStream(ctx context.Context, key string, file frames.Identity, copyTo io.Writer) error {
	err := file.Open(ctx, key, func(index int64) ([]byte, error) {
		data, err := l.readPart(ctx, index)
		if err != nil {
			return nil, err
		}
		if copyTo != nil {
			if err := frames.Save(copyTo, data); err != nil {
				return nil, err
			}
		}
		return data, nil
	}, io.Discard)
	if errors.Is(err, frames.ErrInvalid) {
		return ErrDenied
	}
	return err
}
