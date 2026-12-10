package objectstore

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/software"
	"hiops/internal/store"
)

const NativeBucket = "delivery"
const NativeMaxSize = software.MaxFileBytes
const nativeRoot = "/" + NativeBucket + "/"
const nativeChunk = 512 << 10

var ErrInvalidObjectKey = errors.New("invalid environment object key")
var ErrObjectSizeMismatch = errors.New("object stream length differs from declared size")
var ErrNativeMetadataUnsupported = errors.New("object user metadata requires an S3-compatible object repository")
var nativeSequence atomic.Uint64

type nativeStore struct {
	db         *sql.DB
	tx         *sql.Tx
	app, owner string
}

// Native binds the object's logical root to the caller's authorized environment
// database and application. It never consults an external store.
func Native(db *sql.DB, app string) ObjectStore {
	return ObjectStore{DefaultBucket: NativeBucket, native: &nativeStore{db: db, app: app, owner: "system"}}
}

func (o ObjectStore) IsNative() bool { return o.native != nil }

// WithTx borrows the caller's transaction on the same environment database.
// Close any open object stream before committing or rolling back the transaction.
func (o ObjectStore) WithTx(tx *sql.Tx) ObjectStore {
	o.tx = tx
	if o.IsNative() {
		n := *o.native
		n.tx = tx
		o.native = &n
	}
	return o
}

// WithOwner records the current actor as the owner of native writes.
// Explicit object storage writes still use their configured account.
func (o ObjectStore) WithOwner(owner string) ObjectStore {
	if o.IsNative() {
		n := *o.native
		n.owner = owner
		o.native = &n
	}
	return o
}

func validNativeApp(app string) bool {
	return len(app) <= 256 && strings.TrimSpace(app) != "" && utf8.ValidString(app) &&
		strings.IndexFunc(app, unicode.IsControl) < 0
}

func validNativeKey(key string) bool {
	if key == "" || len(nativeRoot)+len(key) > 4096 || !utf8.ValidString(key) ||
		strings.ContainsRune(key, '\\') || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(key, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (o ObjectStore) nativePath(bucket, key string, prefix bool) (string, error) {
	if !o.Configured() || bucket != "" && bucket != NativeBucket {
		return "", ErrStoreConfiguration
	}
	if prefix && key == "" {
		return nativeRoot, nil
	}
	name := key
	if prefix {
		if !strings.HasSuffix(key, "/") {
			return "", ErrInvalidObjectKey
		}
		name = strings.TrimSuffix(key, "/")
	}
	if !validNativeKey(name) {
		return "", ErrInvalidObjectKey
	}
	return nativeRoot + key, nil
}

type nativeQueries interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (n *nativeStore) queries() nativeQueries {
	if n.tx != nil {
		return n.tx
	}
	return n.db
}

func (o ObjectStore) nativePut(ctx context.Context, bucket, key string, input io.Reader, size int64) error {
	pathname, err := o.nativePath(bucket, key, false)
	if err != nil {
		return err
	}
	if input == nil || size < -1 {
		return ErrObjectSizeMismatch
	}
	if size > NativeMaxSize {
		return ErrObjectTooLarge
	}
	n := o.native
	if !validNativeApp(n.owner) {
		return ErrStoreConfiguration
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	write := func(tx *sql.Tx) error {
		limit := NativeMaxSize
		if size >= 0 {
			limit = size
		}
		reader := &io.LimitedReader{R: input, N: limit + 1}
		err := software.SaveStream(ctx, tx, n.app, n.owner, pathname, reader, size)
		if errors.Is(err, software.ErrFileTooLarge) {
			return ErrObjectTooLarge
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return errors.Join(ErrObjectSizeMismatch, err)
		}
		return err
	}
	if n.tx != nil {
		return nativeSavepoint(ctx, n.tx, write)
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (o ObjectStore) nativeGet(ctx context.Context, bucket, key string, limit int64) ([]byte, error) {
	if limit <= 0 || limit > NativeMaxSize {
		limit = NativeMaxSize
	}
	reader, _, err := o.nativeOpen(ctx, bucket, key, limit)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

func (o ObjectStore) nativeExists(ctx context.Context, bucket, key string) (bool, error) {
	pathname, err := o.nativePath(bucket, key, false)
	if err != nil {
		return false, err
	}
	var exists bool
	err = o.native.queries().QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM `+store.LegacyTablePrefix+`transfer_file WHERE appid=$1 AND pathname=$2)`, o.native.app, pathname).Scan(&exists)
	return exists, err
}

func (o ObjectStore) nativeBuckets(ctx context.Context) ([]string, error) {
	pathname, err := o.nativePath("", "", true)
	if err != nil {
		return nil, err
	}
	var hasFiles bool
	err = o.native.queries().QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM `+store.LegacyTablePrefix+`transfer_file WHERE appid=$1 AND starts_with(pathname,$2))`, o.native.app, pathname).Scan(&hasFiles)
	if err != nil {
		return nil, err
	}
	return []string{NativeBucket}, nil
}

// DeleteObject removes exactly one object. Native storage returns false when no
// row existed. Object storage returns true for a successful delete acknowledgement.
func (o ObjectStore) DeleteObject(ctx context.Context, bucket, key string) (bool, error) {
	o = o.Resolve(ctx)
	if !o.IsNative() {
		resp, err := o.send(ctx, http.MethodDelete, bucket, key)
		if err != nil {
			return false, err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return false, nil
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return false, errors.New("object deletion failed")
		}
		return true, nil
	}
	pathname, err := o.nativePath(bucket, key, false)
	if err != nil {
		return false, err
	}
	result, err := o.native.queries().ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`transfer_file
 WHERE appid=$1 AND pathname=$2`, o.native.app, pathname)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func nativeSavepoint(ctx context.Context, tx *sql.Tx, operation func(*sql.Tx) error) error {
	name := nativeName("hiops_object_write_")
	if _, err := tx.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		return err
	}
	err := operation(tx)
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		if _, rollbackErr := tx.ExecContext(cleanup, "ROLLBACK TO SAVEPOINT "+name); rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
	}
	_, releaseErr := tx.ExecContext(cleanup, "RELEASE SAVEPOINT "+name)
	return errors.Join(err, releaseErr)
}
