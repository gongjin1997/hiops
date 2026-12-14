package collect

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/objectstore"
	"hiops/internal/ops/collect/frames"
)

var ErrStreamStore = errors.New("收集对象存储暂时不可用")

func WantsStream(r *http.Request) bool {
	values := r.Header.Values(agentproto.CollectionStreamHeader)
	return len(values) == 1 && values[0] == agentproto.CollectionStreamVersion
}

func (b binding) selectedRange(r *http.Request) (*agentproto.CollectionRange, error) {
	v := r.Header.Values(agentproto.CollectionSourceHeader)
	if b.Plan.Collection == nil {
		if len(v) != 0 {
			return nil, ErrDenied
		}
		return nil, nil
	}
	if !SupportsOptions(r) || len(v) != 1 {
		return nil, ErrDenied
	}
	source, err := strconv.ParseInt(v[0], 10, 64)
	if err != nil || strconv.FormatInt(source, 10) != v[0] {
		return nil, ErrDenied
	}
	out, ok := agentproto.CollectionWindow(source, b.Plan.Collection.TailBytes)
	if !ok || out.Length != r.ContentLength {
		return nil, ErrDenied
	}
	return &out, nil
}

func (b binding) matchesTransfer(r *http.Request) bool {
	if b.Plan.Collection == nil && len(r.Header.Values(agentproto.CollectionSourceHeader)) != 0 {
		return false
	}
	if b.Stream != "" {
		return WantsStream(r)
	}
	return len(r.Header.Values(agentproto.CollectionStreamHeader)) == 0
}

// EnableStream is called inside authenticated claim, under the job lock.
// Only a pinned job can negotiate. Earlier leases and SQL archives keep v1.
// Failed attempts retain their exact reservation through the lease plus
// a grace period for late S3 responses. Success replaces it with 24 hours.
func EnableStream(ctx context.Context, tx *sql.Tx, env, target, job string) error {
	var id string
	err := tx.QueryRowContext(ctx, `WITH reserved AS (
 UPDATE ops_collection_objects o SET expires_at=least(o.expires_at,j.deadline+interval '3 minutes')
 FROM ops_basic_jobs j WHERE o.env_id=$1 AND o.job=$2 AND o.target_id=$3 AND j.job=o.job
 AND j.parameters->>'archivePin'=o.archive_pin AND o.expires_at>clock_timestamp()
 RETURNING o.job)
 UPDATE ops_basic_jobs j SET parameters=j.parameters||jsonb_build_object('collectionStream',$4::text)
 FROM reserved WHERE j.job=reserved.job RETURNING j.job`, env, job, target, agentproto.CollectionStreamVersion).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		// Only a genuinely pre-migration lease has no reservation.
		var legacy bool
		if err = tx.QueryRowContext(ctx, "SELECT NOT jsonb_exists(parameters,'archivePin') FROM ops_basic_jobs WHERE job=$1", job).Scan(&legacy); err == nil && !legacy {
			return ErrDenied
		}
	}
	return err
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

func PrepareStream(r *http.Request, tx *sql.Tx, key, env, app, id, digest string) (*Transfer, error) {
	if !WantsStream(r) || r.ContentLength < 1 || r.ContentLength > agentproto.CollectionStreamMaxBytes || len(r.Header.Values("X-Content-Sha256")) != 1 {
		return nil, ErrDenied
	}
	b, err := lookup(r.Context(), tx, env, id)
	if err != nil || b.Stream == "" || b.checkAgent(r, tx, app, "running") != nil {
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

// An S3 provider can reject If-None-Match before reading the request.
// Still verify the complete incoming file before accepting any prior object.
type conditionalSink struct{ pipe *io.PipeWriter }

func (s conditionalSink) Write(p []byte) (int, error) {
	n, err := s.pipe.Write(p)
	if errors.Is(err, objectstore.ErrObjectVersionChanged) {
		return len(p), nil
	}
	return n, err
}

// Send runs without job/node locks so a cancellation can commit during a
// long upload. The worker owns only the pipe reader and is always joined.
func (t *Transfer) Send(ctx context.Context, src io.Reader) error {
	ctx, cancel := context.WithDeadline(ctx, t.b.Expires.Add(-Retention))
	defer cancel()
	encoder, err := frames.New(t.key, t.file)
	if err != nil {
		return ErrDenied
	}
	reader, writer := io.Pipe()
	uploaded := make(chan error, 1)
	go func() {
		remote := t.loc.remote
		err := remote.PutStreamAtVersion(ctx, remote.DefaultBucket, t.loc.Object, io.NopCloser(reader), encoder.Length(), objectstore.ObjectVersion{})
		_ = reader.CloseWithError(err)
		uploaded <- err
	}()
	sealErr := encoder.Seal(ctx, conditionalSink{writer}, src)
	_ = writer.CloseWithError(sealErr)
	putErr := <-uploaded
	if errors.Is(sealErr, frames.ErrInvalid) || ctx.Err() != nil {
		return ErrDenied
	}
	if sealErr != nil || putErr != nil && !errors.Is(putErr, objectstore.ErrObjectVersionChanged) {
		return ErrStreamStore
	}
	return t.loc.verifyStream(ctx, t.key, t.file, nil)
}

// Finalize must run after a fresh node and lease check. Recheck the current
// execution target under lock so cancellation and success cannot both win.
func (t *Transfer) Finalize(r *http.Request, tx *sql.Tx, complete func(agentproto.OperationResult) error) error {
	ctx := r.Context()
	b, err := lookup(ctx, tx, t.b.Env, t.b.Target)
	b.Range = t.b.Range
	if err != nil || b.Stream != t.b.Stream || b.owner() != t.file.Owner || b.Credential != t.b.Credential || b.checkAgent(r, tx, t.b.App, "running") != nil {
		return ErrDenied
	}
	var id string
	if err = tx.QueryRowContext(ctx, `SELECT k.id FROM exec_targets k JOIN ops_basic_targets t ON t.id=k.id
 WHERE k.id=$1 AND k.status='running' AND t.status='running' AND t.cancel_requested_at IS NULL
 FOR SHARE OF k FOR UPDATE OF t`, b.Target).Scan(&id); err != nil {
		return ErrDenied
	}
	if _, err = b.Plan.resolved(ctx, tx, b.Env, true); err != nil {
		return ErrDenied
	}
	if _, err = b.location(ctx, tx, t.key); err != nil {
		return err
	}
	return b.publish(ctx, tx, t.file.Digest, t.file.Length, nil, complete)
}

func (l location) verifyStream(ctx context.Context, key string, file frames.Identity, copyTo io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 110*time.Second)
	defer cancel()
	remote := l.remote
	body, length, err := remote.OpenObject(ctx, remote.DefaultBucket, l.Object)
	if errors.Is(err, objectstore.ErrObjectNotFound) {
		return ErrDenied
	}
	if err != nil {
		return ErrStreamStore
	}
	defer body.Close()
	var src io.Reader = body
	if copyTo != nil {
		src = io.TeeReader(body, copyTo)
	}
	if err = file.Open(ctx, key, src, length, io.Discard); err != nil {
		return ErrDenied
	}
	return nil
}
