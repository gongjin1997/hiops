package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/environment/filestore"
	"hiops/internal/keyring"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

type location struct {
	filestore.Ref
	Object string
	remote objectstore.ObjectStore
}

func (l location) pin(env, job, target string) string {
	raw, _ := json.Marshal([]any{env, job, target, l.ID, l.Revision, l.Object})
	return store.TokenDigest(string(raw))
}

func (b binding) location(ctx context.Context, tx *sql.Tx, key string) (location, error) {
	var l location
	err := tx.QueryRowContext(ctx, `SELECT store_id,store_revision,object_key FROM ops_collection_objects
 WHERE env_id=$1 AND job=$2 AND target_id=$3 AND archive_pin=$4 AND expires_at>clock_timestamp() FOR SHARE`, b.Env, b.Job, b.Target, b.Pin).Scan(&l.ID, &l.Revision, &l.Object)
	if err != nil || b.Pin == "" || l.pin(b.Env, b.Job, b.Target) != b.Pin {
		return location{}, ErrDenied
	}
	l.remote, err = l.Resolve(ctx, tx, b.Env, key)
	if err != nil {
		return location{}, ErrDenied
	}
	return l, nil
}

func (l location) fetch(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return l.remote.GetWithLimit(ctx, l.remote.DefaultBucket, l.Object, agentproto.CollectionMaxBytes+4096)
}

// Never overwrite a previous PUT. After an ambiguous commit, reuse the
// reserved object only if both its authenticated owner and digest match.
func (b binding) upload(ctx context.Context, tx *sql.Tx, key string, sealed []byte, digest string) error {
	l, err := b.location(ctx, tx, key)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	err = l.remote.PutStreamAtVersion(ctx, l.remote.DefaultBucket, l.Object, bytes.NewReader(sealed), int64(len(sealed)), objectstore.ObjectVersion{})
	if err != nil && !errors.Is(err, objectstore.ErrObjectVersionChanged) {
		return ErrDenied
	}
	saved, err := l.fetch(ctx)
	if err != nil {
		return ErrDenied
	}
	if bytes.Equal(saved, sealed) {
		return nil
	}
	prior, err := keyring.OpenBytes(key, b.owner(), saved)
	if err != nil {
		return ErrDenied
	}
	sum := sha256.Sum256(prior)
	if hex.EncodeToString(sum[:]) != digest {
		return ErrDenied
	}
	return nil
}
