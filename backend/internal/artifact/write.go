package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"database/sql"
	"encoding"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"math"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/store"
)

// Stage streams a local import or CLI body through the same manifest writer.
// The caller compares any declared size/digest and publishes in its own tx.
func (s Store) Stage(ctx context.Context, o Owner, src io.Reader) (file File, err error) {
	u, err := s.begin(ctx, o, -1, "")
	if err != nil {
		return File{}, err
	}
	id := u.ID
	defer func() {
		if err != nil {
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = s.Discard(clean, o, id)
		}
	}()
	src = agentproto.PayloadReader(ctx, src)
	buf := make([]byte, BlockBytes)
	for {
		n, readErr := readBlock(src, buf)
		last := errors.Is(readErr, io.EOF)
		if readErr != nil && !last {
			return File{}, readErr
		}
		u, err = s.appendBlock(ctx, o, u, buf[:n], store.SHA256Hex(buf[:n]), last)
		if err != nil {
			return File{}, err
		}
		if last {
			return u.File, nil
		}
	}
}

// Preserve an unexpected EOF reported by the source (for example a lost
// client connection); io.ReadFull would conflate it with a valid short tail.
func readBlock(src io.Reader, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		count, err := src.Read(buf[n:])
		n += count
		if err != nil {
			return n, err
		}
		if count == 0 {
			return n, io.ErrNoProgress
		}
	}
	return n, nil
}

// Put accepts a single complete block at a known byte offset. A retransmit
// after a lost response is a no-op only for the same part and hash.
func (s Store) Put(ctx context.Context, o Owner, id string, offset int64, data []byte, digest string) (Upload, error) {
	if offset < 0 || offset%BlockBytes != 0 || len(data) < 1 || len(data) > BlockBytes || store.SHA256Hex(data) != digest {
		return Upload{}, ErrInvalid
	}
	u, err := s.status(ctx, o, id)
	if err != nil {
		return Upload{}, err
	}
	if offset > u.Size || offset >= u.Expected || int64(len(data)) != min(BlockBytes, u.Expected-offset) {
		return Upload{}, ErrConflict
	}
	if offset < u.Size {
		return s.retry(ctx, u, offset, digest)
	}
	return s.appendBlock(ctx, o, u, data, digest, u.Expected-offset == int64(len(data)))
}

func (s Store) retry(ctx context.Context, u Upload, offset int64, digest string) (Upload, error) {
	var prior string
	err := s.DB.QueryRowContext(ctx, `SELECT coalesce(plain_sha256,sha256) FROM artifact_parts WHERE file_id=$1 AND part_no=$2`, u.ID, offset/BlockBytes).Scan(&prior)
	if err != nil {
		return Upload{}, err
	}
	if digest != prior {
		return Upload{}, ErrConflict
	}
	return u, nil
}

// A non-final checkpoint always ends on both algorithms' block boundary.
// It contains no trailing file bytes. Persist it atomically with the part,
// so restarts don't require a full second pass to finish large uploads.
func advance(h hash.Hash, state, data []byte, last bool) ([]byte, string, error) {
	if state != nil {
		if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(state); err != nil {
			return nil, "", ErrIntegrity
		}
	}
	_, _ = h.Write(data)
	if last {
		return nil, hex.EncodeToString(h.Sum(nil)), nil
	}
	next, err := h.(encoding.BinaryMarshaler).MarshalBinary()
	return next, "", err
}

func (u *Upload) advance(data []byte, last bool) error {
	if u.Size > math.MaxInt64-int64(len(data)) {
		return ErrInvalid
	}
	var err error
	u.state256, u.SHA256, err = advance(sha256.New(), u.state256, data, last)
	if err != nil {
		return err
	}
	if last && u.expectedHash != "" && u.expectedHash != u.SHA256 {
		return ErrIntegrity
	}
	u.state512, u.SHA512, err = advance(sha512.New(), u.state512, data, last)
	u.advanceText(data, last)
	u.Size += int64(len(data))
	return err
}

// Keep just an unfinished UTF-8 character across upload requests. A script
// can be selected by metadata without reading a single block from storage.
func (u *Upload) advanceText(data []byte, last bool) {
	if !u.UTF8Text {
		return
	}
	if len(u.tail) > 0 {
		n := len(u.tail)
		var prefix [utf8.UTFMax]byte
		copy(prefix[:], u.tail)
		n += copy(prefix[n:], data)
		r, width := utf8.DecodeRune(prefix[:n])
		skip := width - len(u.tail)
		u.tail = nil
		if (r == utf8.RuneError && width == 1) || skip < 0 {
			u.UTF8Text, u.Nonblank = false, false
			return
		}
		u.Nonblank = u.Nonblank || !unicode.IsSpace(r)
		data = data[skip:]
	}
	if !last && len(data) > 0 {
		start := len(data) - 1
		for start > 0 && len(data)-start < utf8.UTFMax && !utf8.RuneStart(data[start]) {
			start--
		}
		if !utf8.FullRune(data[start:]) {
			u.tail = bytes.Clone(data[start:])
			data = data[:start]
		}
	}
	u.UTF8Text = bytes.IndexByte(data, 0) < 0 && utf8.Valid(data)
	u.Nonblank = u.UTF8Text && (u.Nonblank || len(bytes.TrimSpace(data)) > 0)
	if !u.UTF8Text {
		u.tail = nil
	}
}

func (u *Upload) identifyPackage(offset int64, data []byte, last bool) {
	if offset == 0 && bytes.HasPrefix(data, []byte("\x7fELF")) {
		u.Format = "executable"
		return
	}
	probe := agentproto.SoftwareProbe(u.probe)
	u.probe = nil
	if !u.UTF8Text || (offset != 0 && len(probe) == 0) {
		return
	}
	if _, err := probe.Write(data); err != nil {
		return
	}
	if !last {
		u.probe = probe
	} else if m, err := probe.Parse(); err == nil {
		u.Format, u.ArchiveSHA512 = "elasticsearch-tar", m.SHA512
	}
}

func (s Store) appendBlock(ctx context.Context, o Owner, u Upload, data []byte, digest string, last bool) (Upload, error) {
	offset := u.Size
	cipher, err := unwrap(s.Key, o.Env, u.ID, u.wrappedKey)
	if err != nil {
		return Upload{}, err
	}
	if err := u.advancePrivate(cipher, data, last); err != nil {
		return Upload{}, err
	}
	if o.Purpose == Software {
		u.identifyPackage(offset, data, last)
	}
	var version string
	stored := digest
	var plain *string
	if cipher != nil && len(data) > 0 {
		plain = &digest
		data = cipher.key.Seal(cipher.part(offset/BlockBytes), data)
		stored = store.SHA256Hex(data)
	}
	if len(data) > 0 && u.target != "" {
		version, err = s.putRemote(ctx, o.Env, u.target, stored, data)
		if err != nil {
			return Upload{}, errors.Join(ErrStorage, err)
		}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Upload{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE artifact_files SET size_bytes=$2,sha256=nullif($3,''),sha512=nullif($4,''),
 state256=$5,state512=$6,package_format=$7,archive_sha512=$8,modified_at=now(),sealed_at=CASE WHEN $9 THEN now() END,
 text_utf8=$11,text_tail=nullif($12::bytea,''::bytea),text_nonblank=$13,manifest_probe=nullif($14::bytea,''::bytea)
 WHERE id=$1 AND size_bytes=$10 AND sealed_at IS NULL`, u.ID, u.Size, u.SHA256, u.SHA512, u.state256, u.state512, u.Format, u.ArchiveSHA512, last, offset, u.UTF8Text, u.tail, u.Nonblank, u.probe)
	if err != nil {
		return Upload{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Upload{}, err
	} else if n == 0 {
		_ = tx.Rollback()
		current, err := s.status(ctx, o, u.ID)
		if err != nil || len(data) == 0 {
			return current, err
		}
		return s.retry(ctx, current, offset, digest)
	}
	if len(data) > 0 {
		if err := savePart(ctx, tx, o.Env, u, offset, stored, version, data, plain); err != nil {
			return Upload{}, err
		}
	}
	return u, tx.Commit()
}

// Network calls never hold a row lock or a DB connection.
func (s Store) putRemote(ctx context.Context, env, target, digest string, data []byte) (string, error) {
	client, err := remote(ctx, s.DB, target, s.Key)
	if err != nil {
		return "", err
	}
	name := key(env, digest)
	var version string
	err = s.DB.QueryRowContext(ctx, `SELECT version_id FROM artifact_blocks WHERE scope=$1 AND target=$2 AND sha256=$3`, env, target, digest).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		version, err = client.PutBlock(ctx, name, data)
	}
	if err != nil {
		return "", err
	}
	_, err = client.ReadBlock(ctx, name, version, len(data), digest)
	return version, err
}

func savePart(ctx context.Context, tx *sql.Tx, scope string, u Upload, offset int64, digest, version string, data []byte, plain *string) error {
	var body any
	if u.target == "" {
		body = data
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO artifact_blocks(scope,target,sha256,size_bytes,version_id,body)
 VALUES($1,$2,$3,$4,nullif($5,''),$6) ON CONFLICT DO NOTHING`, scope, u.target, digest, len(data), version, body)
	if err != nil {
		return err
	}
	return store.RequireOne(tx.ExecContext(ctx, `INSERT INTO artifact_parts(file_id,part_no,scope,target,sha256,plain_sha256,plain_size)
 SELECT $1,$2,scope,target,sha256,$8,CASE WHEN $8::text IS NOT NULL THEN $9::integer END FROM artifact_blocks WHERE scope=$3 AND target=$4 AND sha256=$5
 AND size_bytes=$6 AND version_id IS NOT DISTINCT FROM nullif($7,'')`, u.ID, offset/BlockBytes, scope, u.target, digest, len(data), version, plain, u.Size-offset))
}
