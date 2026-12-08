package delivery

import (
	"database/sql"
	"net/http"
	"path"
	"strings"

	"hiops/internal/software"
	"hiops/internal/store"
)

const downloadS3Local = foundationAPI + "file/downLoadS3FileToLocal"

func (s service) registerObjectTransfer(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	s.manualUpload(m, wrap, opts)
	s.foundationRoute(m, wrap, "POST", "file/downLoadS3FileToLocal", false, func(tx *sql.Tx, r *http.Request, in object) (object, error) {
		return s.downloadObjectLocally(tx, r, in, opts)
	})
}
func (s service) downloadObjectLocally(tx *sql.Tx, r *http.Request, in object, opts Options) (object, error) {
	opts.Storage = opts.Storage.WithTx(tx)
	key := str(in["s3FilePath"])
	bucket := str(in["bucketName"])
	if bucket == "" {
		bucket = opts.Storage.DefaultBucket
	}
	if !validTemplatePath(key) {
		return nil, ruleArgumentError("对象路径无效")
	}
	app := r.Header.Get("appid")
	if app == "" {
		app = r.Header.Get("ops-appid")
	}
	if opts.Storage.Endpoint == "" && strings.HasPrefix(key, app+"/ManualUpload/") {
		name, e := localObjectDestination(app, key, in)
		if e != nil {
			return nil, e
		}
		res, e := tx.ExecContext(r.Context(), `INSERT INTO `+store.LegacyTablePrefix+`transfer_file(appid,pathname,contents,sha256,owner_id) SELECT appid,$3,contents,sha256,$4 FROM `+store.LegacyTablePrefix+`transfer_file WHERE appid=$1 AND pathname=$2
		ON CONFLICT(appid,pathname) DO UPDATE SET contents=excluded.contents,sha256=excluded.sha256,owner_id=excluded.owner_id,updated_at=now()`, app, "/"+key, name, actor(r))
		if e != nil {
			return nil, e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return nil, e
		}
		if n != 0 {
			return object{"data": name}, nil
		}
		if !opts.Storage.IsNative() {
			return nil, ruleArgumentError("源文件不存在")
		}
	}
	if !templateBucketAllowed(opts, bucket) {
		return nil, ruleArgumentError("对象路径或环境存储桶无效")
	}
	exists, e := opts.Storage.ObjectExists(r.Context(), bucket, key)
	if e != nil || !exists {
		return nil, ruleArgumentError("源对象不存在或无法读取")
	}
	stream, size, e := opts.Storage.OpenObject(r.Context(), bucket, key)
	if e != nil {
		return nil, ruleArgumentError("源对象下载失败")
	}
	defer stream.Close()
	name, e := localObjectDestination(app, key, in)
	if e != nil {
		return nil, e
	}
	if e := software.SaveStream(r.Context(), tx, app, actor(r), name, stream, size); e != nil {
		return nil, ruleArgumentError("下载不完整，本地文件未替换")
	}
	return object{"data": name}, nil
}

func localObjectDestination(app, key string, in object) (string, error) {
	dir := "/opt/hiops/files"
	if v := str(in["randomTarget"]); v == "true" || v == "1" {
		id, err := (artifactRules{family: "foundation"}).newID()
		if err != nil {
			return "", err
		}
		dir = path.Join(dir, app, id)
	}
	return path.Join(dir, path.Base(key)), nil
}
