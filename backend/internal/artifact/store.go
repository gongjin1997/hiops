// Package artifact stores immutable, content-verified files. The same ordered
// manifest backs a browser upload, a server import and a ranged Agent download.
package artifact

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"regexp"
	"time"

	"hiops/internal/environment/filestore"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

// BlockBytes is the wire and storage granularity. There is no part count limit.
const BlockBytes = 4 << 20

const Software = "software"

var (
	ErrInvalid    = errors.New("制品长度或 SHA-256 无效")
	ErrConflict   = errors.New("制品块与已接收内容或下一写入位置不一致，请续传")
	ErrIntegrity  = errors.New("制品内容与校验值不符，请重新选择文件")
	ErrIncomplete = errors.New("制品未上传完成或已提交")
	ErrStorage    = errors.New("无法读写指定的制品存储，请检查连接、凭据和桶版本")
	digestPattern = regexp.MustCompile("^[0-9a-f]{64}$")
)

type Store struct {
	DB  *sql.DB
	Key string
}

// Owner is supplied by the authenticated caller, never from upload data.
// Only product versions are staged with an empty environment.
type Owner struct{ Env, Actor, Purpose string }

type File struct {
	ID                    string
	Size                  int64
	SHA256, SHA512        string
	Format, ArchiveSHA512 string
	UTF8Text, Nonblank    bool `json:"-"`
}

type Upload struct {
	File
	Expected                int64
	target, expectedHash    string
	state256, state512      []byte
	tail, wrappedKey, probe []byte
}

func (u Upload) Ready() bool { return u.SHA256 != "" }

const uploadColumns = `id,size_bytes,coalesce(sha256,''),coalesce(sha512,''),package_format,archive_sha512,
 coalesce(expected_size,-1),target,coalesce(expected_sha256,''),state256,state512,text_utf8,text_nonblank,text_tail,wrapped_key,manifest_probe`

func scan(row *sql.Row) (Upload, error) {
	var u Upload
	err := row.Scan(&u.ID, &u.Size, &u.SHA256, &u.SHA512, &u.Format, &u.ArchiveSHA512, &u.Expected, &u.target, &u.expectedHash, &u.state256, &u.state512, &u.UTF8Text, &u.Nonblank, &u.tail, &u.wrappedKey, &u.probe)
	return u, err
}

// Begin resumes only this actor's matching, unpublished file. The selected
// target is copied once, even when a binding changes between retries.
func (s Store) Begin(ctx context.Context, o Owner, size int64, digest string) (Upload, error) {
	if size < 0 || !digestPattern.MatchString(digest) {
		return Upload{}, ErrInvalid
	}
	u, err := s.begin(ctx, o, size, digest)
	if err == nil && size == 0 && !u.Ready() {
		return s.appendBlock(ctx, o, u, nil, "", true)
	}
	return u, err
}

func (s Store) begin(ctx context.Context, o Owner, size int64, digest string) (Upload, error) {
	if o.Actor == "" || o.Purpose == "" {
		return Upload{}, ErrInvalid
	}
	id := store.UID()
	wrapped, err := s.makeKey(o, id)
	if err != nil {
		return Upload{}, err
	}
	return scan(s.DB.QueryRowContext(ctx, `INSERT INTO artifact_files(id,environment_id,store_id,owner_id,purpose,expected_size,expected_sha256,wrapped_key)
 SELECT $1,nullif($2,''),store_id,$3,$4,nullif($5::bigint,-1),nullif($6,''),nullif($7::bytea,''::bytea) FROM artifact_storage WHERE singleton
 ON CONFLICT (scope,owner_id,purpose,expected_sha256,expected_size)
 WHERE published_at IS NULL AND expected_sha256 IS NOT NULL DO UPDATE SET modified_at=now()
 RETURNING `+uploadColumns, id, o.Env, o.Actor, o.Purpose, size, digest, wrapped))
}

func (s Store) status(ctx context.Context, o Owner, id string) (Upload, error) {
	return scan(s.DB.QueryRowContext(ctx, "SELECT "+uploadColumns+` FROM artifact_files
 WHERE id=$1 AND scope=$2 AND owner_id=$3 AND purpose=$4 AND published_at IS NULL`, id, o.Env, o.Actor, o.Purpose))
}

// Publish links a sealed file in the same transaction as the business row.
// On rollback it remains available to resume.
func Publish(ctx context.Context, tx *sql.Tx, o Owner, id string) (File, error) {
	u, err := scan(tx.QueryRowContext(ctx, `UPDATE artifact_files SET published_at=now()
 WHERE id=$1 AND scope=$2 AND owner_id=$3 AND purpose=$4 AND sealed_at IS NOT NULL AND published_at IS NULL
 RETURNING `+uploadColumns, id, o.Env, o.Actor, o.Purpose))
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, ErrIncomplete
	}
	return u.File, err
}

// Published checks the immutable file against the job's original actor and
// purpose. Only internal references can be handed off to a node.
func Published(ctx context.Context, tx *sql.Tx, o Owner, id string) (File, error) {
	u, err := scan(tx.QueryRowContext(ctx, "SELECT "+uploadColumns+` FROM artifact_files
 WHERE id=$1 AND scope=$2 AND owner_id=$3 AND purpose=$4 AND published_at IS NOT NULL AND retired_at IS NULL FOR SHARE`, id, o.Env, o.Actor, o.Purpose))
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, ErrIncomplete
	}
	return u.File, err
}

func (s Store) Discard(ctx context.Context, o Owner, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM artifact_files WHERE id=$1 AND scope=$2 AND owner_id=$3 AND purpose=$4 AND published_at IS NULL`, id, o.Env, o.Actor, o.Purpose)
	return err
}

// Batch tracks an import across validation and publication. Staging
// happens outside the business transaction. Defer Discard before opening
// that transaction so even a failed commit cannot strand private files.
type Batch struct {
	Store Store
	Owner Owner
	ids   []string
}

func (b *Batch) Stage(ctx context.Context, src io.Reader) (File, error) {
	f, err := b.Store.Stage(ctx, b.Owner, src)
	if err == nil {
		b.ids = append(b.ids, f.ID)
	}
	return f, err
}

func (b *Batch) Publish(ctx context.Context, tx *sql.Tx) error {
	o, ids := b.Owner, b.ids
	if len(ids) == 0 {
		return nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE artifact_files SET published_at=now() WHERE scope=$1 AND owner_id=$2 AND purpose=$3
 AND sealed_at IS NOT NULL AND published_at IS NULL AND id=ANY($4)`, o.Env, o.Actor, o.Purpose, store.TextList(ids))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != int64(len(ids)) {
		return ErrIncomplete
	}
	return err
}

func (b *Batch) Discard(ctx context.Context) {
	if len(b.ids) == 0 {
		return
	}
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	o := b.Owner
	_, _ = b.Store.DB.ExecContext(clean, `DELETE FROM artifact_files WHERE scope=$1 AND owner_id=$2 AND purpose=$3
 AND published_at IS NULL AND id=ANY($4)`, o.Env, o.Actor, o.Purpose, store.TextList(b.ids))
}

// Sweep abandons idle sessions and releases unreachable database blocks. A
// remote object may belong to another installation or a backup of this DB.
// Leave its version intact for reuse and bucket lifecycle management.
func Sweep(ctx context.Context, db *sql.DB, now time.Time) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM artifact_files WHERE id IN (
 SELECT id FROM artifact_files WHERE (published_at IS NULL AND modified_at<$1) OR retired_at<$1 ORDER BY modified_at LIMIT 100 FOR UPDATE SKIP LOCKED)`, now.Add(-7*24*time.Hour)); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM artifact_blocks WHERE (scope,target,sha256) IN (
 SELECT b.scope,b.target,b.sha256 FROM artifact_blocks b WHERE NOT EXISTS(
 SELECT 1 FROM artifact_parts p WHERE (p.scope,p.target,p.sha256)=(b.scope,b.target,b.sha256))
 LIMIT 128 FOR UPDATE OF b SKIP LOCKED)`)
	return err
}

func key(env, digest string) string {
	return "hiops/artifacts/" + store.SHA256Hex([]byte(env)) + "/" + digest[:2] + "/" + digest
}

type Queryer interface {
	store.Queryer
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func remote(ctx context.Context, q Queryer, id, credentialKey string) (objectstore.Store, error) {
	client, err := filestore.ArtifactBucket(ctx, q, id, credentialKey)
	if err != nil {
		return objectstore.Store{}, errors.Join(ErrStorage, err)
	}
	return client, nil
}
