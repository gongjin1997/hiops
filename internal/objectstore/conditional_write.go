package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"hiops/internal/store"
	"io"
	"net/http"
	"strings"
)

var ErrObjectVersionChanged = errors.New("object version changed")
var ErrObjectConditionUnsupported = errors.New("object provider does not accept write condition")

// ObjectVersion is a snapshot of the object that an authorized write may replace.
type ObjectVersion struct {
	Exists bool
	ETag   string
	SHA256 [sha256.Size]byte
}

func strongObjectETag(value string) string {
	if len(value) < 2 || len(value) > 256 || value[0] != '"' || value[len(value)-1] != '"' {
		return ""
	}
	for _, ch := range value[1 : len(value)-1] {
		if ch < 0x21 || ch == '"' || ch > 0x7e {
			return ""
		}
	}
	return value
}

// PutStreamAtVersion replaces a matching version or creates an absent object.
// A remote without a strong validator relies on the caller's immediate byte
// recheck, because the released storage contract also supports plain PUT.
func (o ObjectStore) PutStreamAtVersion(ctx context.Context, bucket, key string, body io.Reader, size int64, previous ObjectVersion) error {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.putNativeAtVersion(ctx, bucket, key, body, size, previous)
	}
	if bucket == "" {
		bucket = o.DefaultBucket
	}
	if bucket == "" || strings.ContainsAny(bucket, "/\\") || bucket == "." || bucket == ".." || key == "" {
		return ErrStoreConfiguration
	}
	var match, none string
	if previous.Exists {
		match = strongObjectETag(previous.ETag)
	} else {
		none = "*"
	}
	res, err := o.sendConditionalBody(ctx, http.MethodPut, "/"+bucket+"/"+key, nil, body, "application/octet-stream", size, match, none)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusPreconditionFailed || res.StatusCode == http.StatusConflict {
		return ErrObjectVersionChanged
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if (match != "" || none != "") && objectConditionUnsupported(res) {
			return ErrObjectConditionUnsupported
		}
		return errors.New("目标仓库未确认替换")
	}
	return nil
}

func objectConditionUnsupported(res *http.Response) bool {
	if res.StatusCode != http.StatusBadRequest && res.StatusCode != http.StatusNotImplemented {
		return false
	}
	var reply struct{ Code string }
	body, err := io.ReadAll(io.LimitReader(res.Body, 8192))
	if err != nil {
		return false
	}
	if xml.Unmarshal(body, &reply) != nil && json.Unmarshal(body, &reply) != nil {
		return res.StatusCode == http.StatusNotImplemented && len(bytes.TrimSpace(body)) == 0
	}
	return reply.Code == "NotImplemented" || reply.Code == "UnsupportedHeader" || reply.Code == "NotSupported"
}

func (o ObjectStore) putNativeAtVersion(ctx context.Context, bucket, key string, body io.Reader, size int64, previous ObjectVersion) error {
	name, err := o.nativePath(bucket, key, false)
	if err != nil {
		return err
	}
	n := o.native
	write := func(tx *sql.Tx) error {
		if previous.Exists {
			var digest []byte
			err := tx.QueryRowContext(ctx, `SELECT sha256 FROM `+store.LegacyTablePrefix+`transfer_file
 WHERE appid=$1 AND pathname=$2 FOR UPDATE`, n.app, name).Scan(&digest)
			if errors.Is(err, sql.ErrNoRows) || err == nil && !bytes.Equal(digest, previous.SHA256[:]) {
				return ErrObjectVersionChanged
			}
			if err != nil {
				return err
			}
		} else {
			inserted, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`transfer_file(appid,pathname,contents,sha256,owner_id)
 VALUES($1,$2,''::bytea,sha256(''::bytea),$3) ON CONFLICT DO NOTHING`, n.app, name, n.owner)
			if err != nil {
				return err
			}
			count, err := inserted.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return ErrObjectVersionChanged
			}
		}
		return o.WithTx(tx).nativePut(ctx, bucket, key, body, size)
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
