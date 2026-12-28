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

// Download holds a bounded legacy file or a verified, private ciphertext
// snapshot. Never open a second mutable S3 response after verifying the first.
type Download struct {
	Size     int64
	Digest   string
	legacy   []byte
	snapshot *os.File
	file     frames.Identity
	key      string
}

func (d *Download) Close() error {
	clear(d.legacy)
	d.key = ""
	if d.snapshot == nil {
		return nil
	}
	return d.snapshot.Close()
}

func (d *Download) Write(ctx context.Context, dst io.Writer) error {
	if d.snapshot == nil {
		n, err := dst.Write(d.legacy)
		if err == nil && int64(n) != d.Size {
			return io.ErrShortWrite
		}
		return err
	}
	return d.file.Open(ctx, d.key, d.snapshot, -1, dst)
}

func (e Executor) Download(ctx context.Context, env, actor, run, id string) (*Download, error) {
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	d := &Download{}
	err = store.InEnvironment(ctx, tx, env, func() error {
		b, err := lookup(ctx, tx, env, id)
		if err != nil {
			return err
		}
		if b.Actor != actor || b.Run != run || b.Current != execution.StatusSucceeded {
			return ErrDenied
		}
		var spool io.Writer
		if b.Stream != "" {
			// Remove the pathname immediately. A cancellation or process exit
			// releases the ciphertext even if no HTTP response can be sent.
			d.snapshot, err = os.CreateTemp("", "hiops-collection-*")
			if err != nil {
				return err
			}
			if err = os.Remove(d.snapshot.Name()); err != nil {
				_ = d.snapshot.Close()
				_ = os.Remove(d.snapshot.Name())
				d.snapshot = nil
				return err
			}
			spool = d.snapshot
			d.key = e.Key
			d.file = b.identity()
		}
		d.legacy, err = b.read(ctx, tx, e.Key, spool)
		if err != nil {
			return err
		}
		if d.snapshot != nil {
			if _, err = d.snapshot.Seek(0, io.SeekStart); err != nil {
				return err
			}
			// No plaintext or success audit if authority or the lease changed
			// during the initial S3 read.
			current, err := lookup(ctx, tx, env, id)
			if err != nil || current.owner() != b.owner() || current.Current != execution.StatusSucceeded ||
				current.Status != "success" || current.Cancel || !current.Valid || !current.Verified || current.identity() != d.file ||
				authorized(ctx, tx, env, actor, current.Plan) != nil {
				return ErrDenied
			}
			if !time.Now().Before(current.Expires) {
				return ErrExpired
			}
		}
		d.Size, d.Digest = b.Size, b.Digest
		return audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorType: "user", ActorID: actor, Action: "ops.file_collect.download", ResourceType: "ops", ResourceID: id, Outcome: "success", Detail: map[string]any{"runId": run, "size": b.Size}})
	})
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrDenied
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}
