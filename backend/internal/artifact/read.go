package artifact

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

// Reader holds one verified block and no open DB connection. A range may start
// anywhere in the file without reading or allocating the prefix.
type Reader struct {
	File
	ctx           context.Context
	q             Queryer
	scope, target string
	bucket        objectstore.Store
	offset, part  int64
	data          []byte
	deadline      *http.ResponseController
}

func Open(ctx context.Context, q Queryer, key, scope, id string) (*Reader, error) {
	r := &Reader{ctx: ctx, q: q, scope: scope, part: -1}
	err := q.QueryRowContext(ctx, `SELECT id,size_bytes,sha256,sha512,package_format,archive_sha512,target
 FROM artifact_files WHERE id=$1 AND scope=$2 AND published_at IS NOT NULL`, id, scope).
		Scan(&r.ID, &r.Size, &r.SHA256, &r.SHA512, &r.Format, &r.ArchiveSHA512, &r.target)
	if err != nil {
		return nil, err
	}
	if r.target != "" {
		r.bucket, err = remote(ctx, q, r.target, key)
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *Reader) load(part int64) error {
	if part == r.part {
		return nil
	}
	var digest, version string
	var size int
	var data []byte
	err := r.q.QueryRowContext(r.ctx, `SELECT b.sha256,b.size_bytes,coalesce(b.version_id,''),b.body
 FROM artifact_parts p JOIN artifact_blocks b USING(scope,target,sha256)
 WHERE p.file_id=$1 AND p.part_no=$2 AND p.scope=$3 AND p.target=$4`, r.ID, part, r.scope, r.target).
		Scan(&digest, &size, &version, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrIntegrity
	}
	if err != nil {
		return err
	}
	if int64(size) != min(BlockBytes, r.Size-part*BlockBytes) {
		return ErrIntegrity
	}
	if r.target != "" {
		data, err = r.bucket.ReadBlock(r.ctx, key(r.scope, digest), version, size, digest)
		if err != nil {
			return errors.Join(ErrStorage, err)
		}
	} else if len(data) != size || store.SHA256Hex(data) != digest {
		return ErrIntegrity
	}
	r.data, r.part = data, part
	return nil
}

func (r *Reader) Read(dst []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(dst) == 0 {
		return 0, nil
	}
	if r.offset >= r.Size {
		return 0, io.EOF
	}
	if r.deadline != nil {
		_ = r.deadline.SetWriteDeadline(time.Now().Add(httpx.LongTransferTimeout))
	}
	if err := r.load(r.offset / BlockBytes); err != nil {
		return 0, err
	}
	n := copy(dst, r.data[r.offset%BlockBytes:])
	r.offset += int64(n)
	return n, nil
}

func (r *Reader) Seek(offset int64, whence int) (int64, error) {
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = r.offset
	case io.SeekEnd:
		base = r.Size
	default:
		return 0, ErrInvalid
	}
	if offset < -base || offset > math.MaxInt64-base {
		return 0, ErrInvalid
	}
	r.offset = base + offset
	return r.offset, nil
}

// VerifyStart lets a caller reject a damaged object before committing headers.
func (r *Reader) VerifyStart() error {
	if r.Size == 0 {
		return nil
	}
	return r.load(0)
}

// Serve uses a sliding idle deadline. A slow but advancing transfer is never
// cut off after a fixed total time. Agent requests pass an empty filename.
func (r *Reader) Serve(w http.ResponseWriter, req *http.Request, filename string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", "application/octet-stream")
	}
	h.Set("ETag", `"`+r.SHA256+`"`)
	if filename != "" {
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	}
	if strings.Contains(req.Header.Get("Range"), ",") {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	r.deadline = http.NewResponseController(w)
	http.ServeContent(w, req, filename, time.Time{}, r)
}
