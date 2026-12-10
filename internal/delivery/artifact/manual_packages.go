package artifact

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/store"
)

const ManualUploadSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `manual_upload (
 app text NOT NULL,actor text NOT NULL,token text NOT NULL,version text NOT NULL,indexed boolean NOT NULL,origin text NOT NULL DEFAULT '',last_hash bytea,
 record_id text,PRIMARY KEY(app,actor,token));
CREATE TABLE ` + store.LegacyTablePrefix + `manual_part (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,app text NOT NULL,actor text NOT NULL,token text NOT NULL,part_key text,part_index integer,sha bytea NOT NULL,contents bytea NOT NULL,
 FOREIGN KEY(app,actor,token) REFERENCES ` + store.LegacyTablePrefix + `manual_upload ON DELETE CASCADE,UNIQUE(app,actor,token,part_key));
CREATE INDEX ` + store.LegacyTablePrefix + `manual_part_order ON ` + store.LegacyTablePrefix + `manual_part(app,actor,token,seq);
CREATE FUNCTION ` + store.LegacyTablePrefix + `clean_manual_upload() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.source='ManualUpload' THEN
  DELETE FROM ` + store.LegacyTablePrefix + `manual_upload WHERE record_id=OLD.id;
  IF NOT EXISTS (SELECT 1 FROM ops_file_t WHERE appid=OLD.appid AND file_url=OLD.file_url) THEN
   DELETE FROM ` + store.LegacyTablePrefix + `transfer_file WHERE appid=OLD.appid AND pathname='/'||OLD.file_url;
  END IF;
 END IF;
 RETURN OLD;
END $$;
CREATE TRIGGER ` + store.LegacyTablePrefix + `removed_manual_object AFTER DELETE ON ops_file_t FOR EACH ROW EXECUTE FUNCTION ` + store.LegacyTablePrefix + `clean_manual_upload();`

// ManualUploadRetentionSchema adds upload session timestamps and an index for
// cleaning up abandoned incomplete chunk sessions after timeout (Migration v130, PerEnvironment: true).
const ManualUploadRetentionSchema = `
ALTER TABLE ` + store.LegacyTablePrefix + `manual_upload ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE ` + store.LegacyTablePrefix + `manual_upload ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS ` + store.LegacyTablePrefix + `manual_upload_incomplete_idx
 ON ` + store.LegacyTablePrefix + `manual_upload (updated_at) WHERE record_id IS NULL;
`

const manualUploadPath = wire.FoundationAPI + "file/upLoadFileToS3"

type manualPart struct {
	token, version, name, temporary, partKey string
	index                                    *int64
	bytes, hash                              []byte
}
type manualReader struct {
	rows    *sql.Rows
	pending *bytes.Reader
}

func (r *manualReader) Read(target []byte) (int, error) {
	for r.pending == nil || r.pending.Len() == 0 {
		if !r.rows.Next() {
			if e := r.rows.Err(); e != nil {
				return 0, e
			}
			return 0, io.EOF
		}
		var content []byte
		if e := r.rows.Scan(&content); e != nil {
			return 0, e
		}
		r.pending = bytes.NewReader(content)
	}
	return r.pending.Read(target)
}

var manualVersion = regexp.MustCompile(`^[\p{L}0-9._-]{1,32}$`)

func manualFilename(name string) bool {
	return len(name) > 0 && len(name) <= 253 && path.Base(name) == name && wire.ValidTemplatePath(name) && !strings.ContainsAny(name, "\r\n")
}

func readManualPart(w http.ResponseWriter, r *http.Request) (manualPart, error) {
	var part manualPart
	r.Body = http.MaxBytesReader(w, r.Body, 65<<20)
	reader, e := r.MultipartReader()
	if e != nil {
		return part, wire.RuleArgumentError("请上传 multipart 文件")
	}
	present := false
	for {
		form, e := reader.NextPart()
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return part, wire.RuleArgumentError("上传内容格式错误")
		}
		if form.FormName() != "file" {
			form.Close()
			continue
		}
		name := form.FileName()
		if present || !manualFilename(name) || len(name) < 13 || strings.IndexFunc(name, func(ch rune) bool { return unicode.Is(unicode.Han, ch) }) >= 0 {
			form.Close()
			return part, wire.RuleArgumentError("临时文件名或分片无效")
		}
		part.temporary = name
		part.token = name[:13]
		if !manualFilename(part.token) {
			form.Close()
			return part, wire.RuleArgumentError("上传标识无效")
		}
		part.bytes, e = io.ReadAll(io.LimitReader(form, (64<<20)+1))
		form.Close()
		if e != nil || len(part.bytes) > 64<<20 {
			return part, wire.RuleArgumentError("文件分片读取失败或超限")
		}
		present = true
	}
	if !present {
		return part, wire.RuleArgumentError("未找到上传文件")
	}
	part.name = r.Header.Get("originname")
	if part.name != "" && !manualFilename(part.name) {
		return part, wire.RuleArgumentError("原文件名无效")
	}
	part.version = r.Header.Get("version")
	if part.version == "undefined" {
		part.version = ""
	}
	if part.version != "" && !manualVersion.MatchString(part.version) {
		return part, wire.RuleArgumentError("文件版本无效")
	}
	part.partKey = r.Header.Get("Idempotency-Key")
	if ix := r.Header.Get("chunkindex"); ix != "" {
		n, e := strconv.ParseInt(ix, 10, 32)
		if e != nil || n < 0 {
			return part, wire.RuleArgumentError("分片编号无效")
		}
		part.index = &n
		part.partKey = "part/" + strconv.FormatInt(n, 10)
	}
	if len(part.partKey) > 256 {
		return part, wire.RuleArgumentError("分片标识过长")
	}
	h := sha256.Sum256(part.bytes)
	part.hash = h[:]
	return part, nil
}

func (s service) manualUpload(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts wire.Options) {
	wire.MountExact(m, wrap, "POST", manualUploadPath, func(w http.ResponseWriter, r *http.Request) {
		part, e := readManualPart(w, r)
		var out wire.Object
		if e == nil {
			out, e = s.acceptManualPart(r, opts, part)
		}
		if e != nil {
			out = wire.Object{"code": "201", "msg": wire.FoundationMessage(e)}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
}

func allowedManualFile(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	var allowed string
	e := tx.QueryRowContext(ctx, "SELECT coalesce(ext_value1,value,'') FROM config_dictionaries WHERE namespace='platform' AND code='commonFileTypeWhiteList' AND parent_code='FileTypeWhiteListGroup' ORDER BY dic_id LIMIT 1").Scan(&allowed)
	if e != nil {
		return false, e
	}
	name = strings.ToLower(name)
	for _, ext := range strings.Split(allowed, ",") {
		ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
		if ext != "" && strings.HasSuffix(name, "."+ext) {
			return true, nil
		}
	}
	return false, nil
}

const manualDescriptor = `jsonb_build_object('id',id,'fileName',filename,'fileUrl',storage_location,'fileSize',size_bytes::text,'version',version,'appid',app_id,
 'source',source,'type',file_type,'fileMd5',digest,'createdBy',created_by,'lastUpdatedBy',updated_by,'createdDate',created_at,'lastUpdatedDate',updated_at)`

func (s service) acceptManualPart(r *http.Request, opts wire.Options, p manualPart) (wire.Object, error) {
	ctx := r.Context()
	app, user := r.Header.Get("ops-appid"), wire.Actor(r)
	if app == "" || user == "" {
		return nil, wire.RuleArgumentError("缺少所属环境或用户")
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	for _, name := range []string{p.temporary, p.name} {
		if name == "" {
			continue
		}
		ok, e := allowedManualFile(ctx, tx, name)
		if e != nil {
			return nil, e
		}
		if !ok {
			return nil, wire.RuleArgumentError("文件类型不在环境白名单中")
		}
	}

	_, e = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`manual_upload(app,actor,token,indexed,version) VALUES($1,$2,$3,$5,coalesce(nullif($4::text,''),to_char(clock_timestamp(),'YYYY-MM-DD_HH24MISSMS'))) ON CONFLICT DO NOTHING`, app, user, p.token, p.version, p.index != nil)
	if e != nil {
		return nil, e
	}
	var version, origin string
	var indexed bool
	var id sql.NullString
	var finalHash []byte
	e = tx.QueryRowContext(ctx, `SELECT version,origin,record_id,last_hash,indexed FROM `+store.LegacyTablePrefix+`manual_upload WHERE (app,actor,token)=($1,$2,$3) FOR UPDATE`, app, user, p.token).Scan(&version, &origin, &id, &finalHash, &indexed)
	if e != nil {
		return nil, e
	}
	if indexed != (p.index != nil) {
		return nil, wire.RuleArgumentError("同一上传的分片编号模式不一致")
	}
	if p.version != "" && p.version != version {
		return nil, wire.RuleArgumentError("同一上传的文件版本发生变化")
	}
	if origin != "" {
		if p.name != origin || p.name == "" || !bytes.Equal(p.hash, finalHash) {
			return nil, wire.RuleArgumentError("已确认的最终分片与本次请求不一致")
		}
		if id.Valid {
			return manualReceipt(ctx, tx, app, id.String)
		}
		if e = tx.Commit(); e != nil {
			return nil, e
		}
		return s.publishManualPart(r, opts, p, app, user, version)
	}
	var key any
	if p.partKey != "" {
		key = p.partKey
	}
	res, e := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`manual_part(app,actor,token,part_key,sha,contents,part_index) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(app,actor,token,part_key) DO NOTHING`, app, user, p.token, key, p.hash, p.bytes, p.index)
	if e != nil {
		return nil, e
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var digest []byte
		if e = tx.QueryRowContext(ctx, "SELECT sha FROM "+store.LegacyTablePrefix+"manual_part WHERE (app,actor,token,part_key)=($1,$2,$3,$4)", app, user, p.token, p.partKey).Scan(&digest); e != nil {
			return nil, e
		}
		if !bytes.Equal(digest, p.hash) {
			return nil, wire.RuleArgumentError("重复分片内容不一致")
		}
	}
	if _, e = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`manual_upload SET updated_at=clock_timestamp() WHERE (app,actor,token)=($1,$2,$3)`, app, user, p.token); e != nil {
		return nil, e
	}
	if p.name == "" {
		return wire.Object{"code": "200"}, tx.Commit()
	}
	if indexed {
		var contiguous bool
		if e = tx.QueryRowContext(ctx, "SELECT min(part_index) IN (0,1) AND max(part_index)=$4 AND max(part_index)-min(part_index)+1=count(*) FROM "+store.LegacyTablePrefix+"manual_part WHERE (app,actor,token)=($1,$2,$3)", app, user, p.token, *p.index).Scan(&contiguous); e != nil {
			return nil, e
		}
		if !contiguous {
			return nil, wire.RuleArgumentError("分片不连续")
		}
	}
	objectKey := path.Join(app, "ManualUpload", version, p.name)
	_, e = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "manual-package/"+objectKey)
	if e != nil {
		return nil, e
	}
	var size int64
	var occupied bool
	e = tx.QueryRowContext(ctx, `SELECT (SELECT sum(octet_length(contents)) FROM `+store.LegacyTablePrefix+`manual_part WHERE (app,actor,token)=($1,$2,$3)),
 EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`manual_upload WHERE app=$1 AND version=$4 AND origin=$5 AND record_id IS NULL AND (actor,token)<>($2,$3))`, app, user, p.token, version, p.name).Scan(&size, &occupied)
	if e != nil {
		return nil, e
	}
	if occupied {
		return nil, wire.RuleArgumentError("该文件版本正在写入")
	}
	if size > (1<<30)-1 {
		return nil, wire.RuleArgumentError("文件超过本地存储容量")
	}
	var matches bool
	e = tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM software_artifacts WHERE artifact_type <> 'software_version' AND app_id=$1 AND storage_location=$4 AND source='ManualUpload'
 AND digest IS DISTINCT FROM (SELECT md5(string_agg(contents,''::bytea ORDER BY part_index,seq)) FROM `+store.LegacyTablePrefix+`manual_part WHERE (app,actor,token)=($1,$2,$3)))`, app, user, p.token, objectKey).Scan(&matches)
	if e != nil {
		return nil, e
	}
	if !matches {
		return nil, wire.RuleArgumentError("该文件版本已用于其他内容")
	}
	// Freeze the complete byte sequence and generated version before contacting storage.
	// A missing acknowledgement leaves the same signed object key available for retry.
	if _, e = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"manual_upload SET origin=$4,last_hash=$5 WHERE (app,actor,token)=($1,$2,$3)", app, user, p.token, p.name, p.hash); e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return s.publishManualPart(r, opts, p, app, user, version)
}

func manualReceipt(ctx context.Context, tx *sql.Tx, app, id string) (wire.Object, error) {
	var data json.RawMessage
	err := tx.QueryRowContext(ctx, "SELECT "+manualDescriptor+" FROM software_artifacts WHERE id=$1 AND app_id=$2", id, app).Scan(&data)
	return wire.Object{"code": "200", "data": data}, err
}

func (s service) publishManualPart(r *http.Request, opts wire.Options, p manualPart, app, user, version string) (wire.Object, error) {
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var id sql.NullString
	e = tx.QueryRowContext(ctx, `SELECT record_id FROM `+store.LegacyTablePrefix+`manual_upload WHERE (app,actor,token,version,origin,last_hash)=($1,$2,$3,$4,$5,$6) FOR UPDATE`, app, user, p.token, version, p.name, p.hash).Scan(&id)
	if e != nil {
		return nil, e
	}
	if id.Valid {
		return manualReceipt(ctx, tx, app, id.String)
	}
	objectKey := path.Join(app, "ManualUpload", version, p.name)
	logical := "/" + objectKey
	// Serialize publication of the same object key across independent upload sessions.
	_, e = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "manual-package/"+objectKey)
	if e != nil {
		return nil, e
	}
	var md5sum string
	var size int64
	e = tx.QueryRowContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`transfer_file(appid,pathname,contents,sha256,owner_id)
 SELECT $1,$4,body,sha256(body),$2 FROM (SELECT string_agg(contents,''::bytea ORDER BY part_index,seq) body FROM `+store.LegacyTablePrefix+`manual_part WHERE (app,actor,token)=($1,$2,$3)) parts
	 ON CONFLICT(appid,pathname) DO UPDATE SET contents=excluded.contents,sha256=excluded.sha256,owner_id=excluded.owner_id,updated_at=now() RETURNING md5(contents),octet_length(contents)`, app, user, p.token, logical).Scan(&md5sum, &size)
	if e != nil {
		return nil, e
	}
	var existingID, existingDigest string
	e = tx.QueryRowContext(ctx, "SELECT id,coalesce(digest,'') FROM software_artifacts WHERE artifact_type <> 'software_version' AND app_id=$1 AND storage_location=$2 AND source='ManualUpload' ORDER BY created_at DESC,id LIMIT 1", app, objectKey).Scan(&existingID, &existingDigest)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return nil, e
	}
	if existingID != "" && existingDigest != md5sum {
		return nil, wire.RuleArgumentError("该文件版本已用于其他内容")
	}
	if opts.Storage.Endpoint != "" {
		rows, e := tx.QueryContext(ctx, "SELECT contents FROM "+store.LegacyTablePrefix+"manual_part WHERE (app,actor,token)=($1,$2,$3) ORDER BY part_index,seq", app, user, p.token)
		if e != nil {
			return nil, e
		}
		e = opts.Storage.PutStream(ctx, opts.Storage.DefaultBucket, objectKey, bufio.NewReader(&manualReader{rows: rows}), size)
		rows.Close()
		if e != nil {
			return nil, wire.RuleArgumentError("目标对象存储未确认写入")
		}
	}
	newID := existingID
	var data json.RawMessage
	if newID != "" {
		e = tx.QueryRowContext(ctx, "SELECT "+manualDescriptor+" FROM software_artifacts WHERE id=$1", newID).Scan(&data)
		if e != nil {
			return nil, e
		}
	} else {
		newID, e = (artifactRules{family: "foundation"}).newID()
		if e != nil {
			return nil, e
		}

		e = tx.QueryRowContext(ctx, `INSERT INTO software_artifacts(
 id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,
 storage_kind,storage_location,source,file_type,created_by,updated_by,created_at,updated_at
) VALUES($1,$6,$6,'manual_upload',$2,$5,$2,$8,$4,'object_store',$3,'ManualUpload',$7,$9,$9,now(),now()) RETURNING `+manualDescriptor,
			newID, p.name, objectKey, size, version, app, strings.TrimPrefix(path.Ext(p.name), "."), md5sum, user).Scan(&data)
		if e != nil {
			return nil, e
		}
	}
	if _, e = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"manual_upload SET record_id=$4 WHERE (app,actor,token)=($1,$2,$3)", app, user, p.token, newID); e != nil {
		return nil, e
	}
	if _, e = tx.ExecContext(ctx, "DELETE FROM "+store.LegacyTablePrefix+"manual_part WHERE (app,actor,token)=($1,$2,$3)", app, user, p.token); e != nil {
		return nil, e
	}
	if r.PathValue("project") != "" {
		if e = audit.Record(ctx, tx, r.PathValue("project"), user, "foundation.file.manual-upload", newID); e != nil {
			return nil, e
		}
	}
	return wire.Object{"code": "200", "data": data}, tx.Commit()
}
