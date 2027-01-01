package artifact

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

// Reader holds one verified block and no open DB connection. A range may start
// anywhere in the file without reading or allocating the prefix.
type Reader struct {
	File
	// BeforeBlock lets a transfer recheck a short-lived execution lease.
	BeforeBlock   func(context.Context) error
	ctx           context.Context
	q             Queryer
	scope, target string
	requestID     string
	bucket        objectstore.Store
	cipher        *fileCipher
	offset, part  int64
	data          []byte
}

func Open(ctx context.Context, q Queryer, key, scope, id string) (*Reader, error) {
	r := &Reader{ctx: ctx, q: q, scope: scope, part: -1}
	var wrapped []byte
	err := q.QueryRowContext(ctx, `SELECT id,size_bytes,sha256,sha512,package_format,archive_sha512,text_utf8,text_nonblank,target,wrapped_key
 FROM artifact_files WHERE id=$1 AND scope=$2 AND published_at IS NOT NULL`, id, scope).
		Scan(&r.ID, &r.Size, &r.SHA256, &r.SHA512, &r.Format, &r.ArchiveSHA512, &r.UTF8Text, &r.Nonblank, &r.target, &wrapped)
	if err != nil {
		return nil, err
	}
	return r.init(key, wrapped)
}

// OpenUpload allows content validation before taking business locks. Only
// this actor's sealed upload can be opened. Publish rechecks ownership in tx.
func (s Store) OpenUpload(ctx context.Context, o Owner, id string) (*Reader, error) {
	u, err := s.status(ctx, o, id)
	if err != nil {
		return nil, err
	}
	if !u.Ready() {
		return nil, ErrIncomplete
	}
	r := &Reader{File: u.File, ctx: ctx, q: s.DB, scope: o.Env, target: u.target, part: -1}
	return r.init(s.Key, u.wrappedKey)
}

func (r *Reader) init(key string, wrapped []byte) (*Reader, error) {
	var err error
	r.cipher, err = unwrap(key, r.scope, r.ID, wrapped)
	if err != nil {
		return nil, err
	}
	if r.target != "" {
		r.bucket, err = remote(r.ctx, r.q, r.target, key)
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Text materializes a document for parsers that require the complete text.
// File transfers and histories never call it to populate lists or downloads.
func (r *Reader) Text() (string, error) {
	if !r.UTF8Text || r.offset != 0 {
		return "", ErrInvalid
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	if int64(len(data)) != r.Size || store.SHA256Hex(data) != r.SHA256 {
		return "", ErrIntegrity
	}
	return string(data), nil
}

func (r *Reader) load(part int64) (loadErr error) {
	if part == r.part {
		return nil
	}
	if r.requestID != "" {
		defer func() {
			if loadErr != nil && r.ctx.Err() == nil {
				log.Printf("request failed id=%s: artifact read (type=%T)", r.requestID, loadErr)
			}
		}()
	}
	if r.BeforeBlock != nil {
		if err := r.BeforeBlock(r.ctx); err != nil {
			return err
		}
	}
	var digest, version, plain string
	var size, wire int
	var data []byte
	err := r.q.QueryRowContext(r.ctx, `SELECT b.sha256,b.size_bytes,coalesce(b.version_id,''),b.body,coalesce(p.plain_size,b.size_bytes),coalesce(p.plain_sha256,'')
 FROM artifact_parts p JOIN artifact_blocks b USING(scope,target,sha256)
 WHERE p.file_id=$1 AND p.part_no=$2 AND p.scope=$3 AND p.target=$4`, r.ID, part, r.scope, r.target).
		Scan(&digest, &size, &version, &data, &wire, &plain)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrIntegrity
	}
	if err != nil {
		return err
	}
	if int64(wire) != min(BlockBytes, r.Size-part*BlockBytes) || size > maxStoredBytes || (r.cipher == nil) != (plain == "") {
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
	if r.cipher != nil {
		data, err = r.cipher.key.Open(r.cipher.part(part), data)
		if err != nil || len(data) != wire || store.SHA256Hex(data) != plain {
			return ErrIntegrity
		}
		clear(r.data)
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

// Verify the first requested block *before* the response commits to HTTP
// 200/206. If a later block fails, retrying at that offset exposes the
// integrity error instead of indefinitely redownloading the wrong prefix.
// ServeContent remains authoritative for all range and conditional semantics.
func (r *Reader) verifyStart(req *http.Request) error {
	if r.Size == 0 || req.Method != http.MethodGet {
		return nil
	}
	offset := int64(0)
	rangeHeader := req.Header.Get("Range")
	validator := req.Header.Get("If-Range")
	if rangeHeader != "" && (validator == "" || validator == `"`+r.SHA256+`"`) {
		value, ok := strings.CutPrefix(rangeHeader, "bytes=")
		if !ok || strings.Contains(value, ",") {
			return nil
		}
		start, end, ok := strings.Cut(strings.TrimSpace(value), "-")
		if !ok {
			return nil
		}
		if start == "" {
			n, err := strconv.ParseInt(end, 10, 64)
			if err != nil || n <= 0 {
				return nil
			}
			offset = max(r.Size-n, 0)
		} else {
			n, err := strconv.ParseInt(start, 10, 64)
			if err != nil || n < 0 || n >= r.Size {
				return nil
			}
			offset = n
		}
	}
	return r.load(offset / BlockBytes)
}

func (r *Reader) Serve(w http.ResponseWriter, req *http.Request, filename string) {
	httpx.AllowLongTransfer(w)
	r.requestID = httpx.SetRequestID(w.Header(), w.Header())
	if err := r.verifyStart(req); err != nil {
		if errors.Is(err, ErrIntegrity) || errors.Is(err, objectstore.ErrIntegrity) || errors.Is(err, objectstore.ErrNotFound) {
			httpx.FailCode(w, 409, "ARTIFACT_INTEGRITY", "制品文件缺失或与登记摘要不符", nil)
		} else {
			RespondError(w, err)
		}
		return
	}
	httpx.ServeTransfer(w, req, filename, r.SHA256, r)
}
