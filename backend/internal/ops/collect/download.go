package collect

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"time"

	"hiops/internal/audit"
	"hiops/internal/execution"
	"hiops/internal/ops/collect/frames"
	"hiops/internal/store"
)

// Download decrypts the verified private snapshot without reopening mutable storage.
type Download struct {
	Size     int64
	Digest   string
	snapshot *os.File
	file     frames.Identity
	key      string
}

func (d *Download) Close() error {
	d.key = ""
	if d.snapshot == nil {
		return nil
	}
	return d.snapshot.Close()
}

func (d *Download) Write(ctx context.Context, dst io.Writer) error {
	return d.file.Open(ctx, d.key, frames.Read(d.snapshot), dst)
}

// Archive contains a frozen, authorized location. Reading objects is deliberately
// separated from both the initial lookup and the final decision transaction.
type Archive struct {
	b   binding
	loc location
	key string
}

func (b binding) archive(ctx context.Context, tx *sql.Tx, key string) (*Archive, error) {
	if b.Status != "success" || !b.Verified || !b.Valid || b.Size <= 0 || b.Cancel ||
		(b.Current != execution.StatusRunning && b.Current != execution.StatusSucceeded) {
		return nil, ErrDenied
	}
	if err := authorized(ctx, tx, b.Env, b.Actor, b.Plan); err != nil {
		return nil, err
	}
	if !time.Now().Before(b.Expires) {
		return nil, ErrExpired
	}
	loc, err := b.location(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	return &Archive{b: b, loc: loc, key: key}, nil
}

func (a *Archive) verify(ctx context.Context, db *sql.DB, spool io.Writer, finish func(*sql.Tx, binding) error) error {
	file := a.b.identity()
	if err := a.loc.verifyStream(ctx, a.key, file, spool); err != nil {
		return ErrDenied
	}
	// Revalidate the user, node, lease, directory, location, and exact range
	// after the last object read. No row lock spans the network transfer.
	return store.Write(ctx, db, func(tx *sql.Tx) error {
		b, err := lookup(ctx, tx, a.b.Env, a.b.Target)
		if err != nil || b.identity() != file || b.Credential != a.b.Credential || b.Lease != a.b.Lease || !b.Expires.Equal(a.b.Expires) ||
			(a.b.Current == execution.StatusSucceeded && b.Current != a.b.Current) {
			return ErrDenied
		}
		if _, err = b.archive(ctx, tx, a.key); err != nil {
			return err
		}
		if _, err = b.Plan.resolved(ctx, tx, b.Env, true); err != nil {
			return ErrDenied
		}
		if finish != nil {
			return finish(tx, b)
		}
		return nil
	})
}

func (a *Archive) VerifyReplay(ctx context.Context, db *sql.DB) bool {
	return a.verify(ctx, db, nil, func(_ *sql.Tx, b binding) error {
		if !b.Timely {
			return ErrDenied
		}
		return nil
	}) == nil
}

func (e Executor) Download(ctx context.Context, env, actor, run, id string) (*Download, error) {
	var a *Archive
	err := store.Write(ctx, e.DB, func(tx *sql.Tx) error {
		b, err := lookup(ctx, tx, env, id)
		if err != nil {
			return err
		}
		if b.Actor != actor || b.Run != run || b.Current != execution.StatusSucceeded {
			return ErrDenied
		}
		a, err = b.archive(ctx, tx, e.Key)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrDenied
	}
	if err != nil {
		return nil, err
	}
	// Unlink immediately. A cancellation or process exit releases ciphertext.
	snapshot, err := os.CreateTemp("", "hiops-collection-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(snapshot.Name()); err != nil {
		_ = snapshot.Close()
		_ = os.Remove(snapshot.Name())
		return nil, err
	}
	err = a.verify(ctx, e.DB, snapshot, func(tx *sql.Tx, b binding) error {
		if _, err := snapshot.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorType: "user", ActorID: actor, Action: "ops.file_collect.download", ResourceType: "ops", ResourceID: id, Outcome: "success", Detail: map[string]any{"runId": run, "size": b.Size}})
	})
	if err != nil {
		_ = snapshot.Close()
		return nil, err
	}
	return &Download{Size: a.b.Size, Digest: a.b.Digest, snapshot: snapshot, file: a.b.identity(), key: e.Key}, nil
}
