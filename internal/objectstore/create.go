package objectstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"

	"io"
	"net/http"
)

var ErrObjectExists = errors.New("同名对象已存在")
var ErrObjectConditionUnsupported = errors.New("对象存储服务不支持此写入条件")

// CreateObject writes an object only when the name is still free. An existing
// object is never replaced and is reported as ErrObjectExists.
func (o ObjectStore) CreateObject(ctx context.Context, bucket, key string, body io.Reader, size int64) error {
	o = o.Resolve(ctx)
	if o.IsNative() {
		return o.createNative(ctx, bucket, key, body, size)
	}
	res, err := o.upload(ctx, bucket, key, body, size, true)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusPreconditionFailed || res.StatusCode == http.StatusConflict {
		return ErrObjectExists
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if objectConditionUnsupported(res) {
			return ErrObjectConditionUnsupported
		}
		return errors.New("对象存储未确认写入")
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

func (o ObjectStore) createNative(ctx context.Context, bucket, key string, body io.Reader, size int64) error {
	name, err := o.nativePath(bucket, key, false)
	if err != nil {
		return err
	}
	n := o.native
	write := func(tx *sql.Tx) error {
		inserted, err := tx.ExecContext(ctx, `INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
 VALUES($1,$2,''::bytea,sha256(''::bytea),$3) ON CONFLICT DO NOTHING`, n.app, name, n.owner)
		if err != nil {
			return err
		}
		count, err := inserted.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrObjectExists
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
