package artifact

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/software"
	"hiops/internal/store"
)

const ManualUploadSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `manual_upload (
 app text NOT NULL,actor text NOT NULL,token text NOT NULL,version text NOT NULL,indexed boolean NOT NULL,origin text NOT NULL DEFAULT '',last_hash bytea,
 record_id text,PRIMARY KEY(app,actor,token));
CREATE TABLE ` + store.BootstrapTablePrefix + `manual_part (
 seq bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,app text NOT NULL,actor text NOT NULL,token text NOT NULL,part_key text,part_index integer,sha bytea NOT NULL,contents bytea NOT NULL,
 FOREIGN KEY(app,actor,token) REFERENCES ` + store.BootstrapTablePrefix + `manual_upload ON DELETE CASCADE,UNIQUE(app,actor,token,part_key));
CREATE INDEX ` + store.BootstrapTablePrefix + `manual_part_order ON ` + store.BootstrapTablePrefix + `manual_part(app,actor,token,seq);
CREATE FUNCTION ` + store.BootstrapTablePrefix + `clean_manual_upload() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.source='ManualUpload' THEN
  DELETE FROM ` + store.BootstrapTablePrefix + `manual_upload WHERE record_id=OLD.id;
  IF NOT EXISTS (SELECT 1 FROM ops_file_t WHERE appid=OLD.appid AND file_url=OLD.file_url) THEN
   DELETE FROM ` + store.BootstrapTablePrefix + `transfer_file WHERE appid=OLD.appid AND pathname='/'||OLD.file_url;
  END IF;
 END IF;
 RETURN OLD;
END $$;
CREATE TRIGGER ` + store.BootstrapTablePrefix + `removed_manual_object AFTER DELETE ON ops_file_t FOR EACH ROW EXECUTE FUNCTION ` + store.BootstrapTablePrefix + `clean_manual_upload();`

// ManualUploadRetentionSchema adds upload session timestamps and an index for
// cleaning up abandoned incomplete chunk sessions after timeout (Migration v130, PerEnvironment: true).
const ManualUploadRetentionSchema = `
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_upload ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_upload ADD COLUMN IF NOT EXISTS updated_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS ` + store.BootstrapTablePrefix + `manual_upload_incomplete_idx
 ON ` + store.BootstrapTablePrefix + `manual_upload (updated_at) WHERE record_id IS NULL;
`

// ManualUploadDiskStageSchema moves manual upload part payloads out of PostgreSQL bytea
// into disk-staged files under software.StagingDirectory() (Migration v132, P3-05 audit 5.4 #2).
const ManualUploadDiskStageSchema = `
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_part ADD COLUMN IF NOT EXISTS size_bytes bigint NOT NULL DEFAULT 0;
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_part ADD COLUMN IF NOT EXISTS stage_path text NOT NULL DEFAULT '';
ALTER TABLE ` + store.BootstrapTablePrefix + `manual_part ALTER COLUMN contents SET DEFAULT ''::bytea;
`

const manualUploadPath = wire.FoundationAPI + "file/upLoadFileToS3"

type manualPart struct {
	token, version, name, temporary, partKey string
	index                                    *int64
	hash                                     []byte
	// incoming is the request's file, streamed to the staging root while
	// hashing; the caller removes it unless it was moved into a session.
	incoming string
	size     int64
}

type stagedPartRef struct {
	stagePath string
	sizeBytes int64
	contents  []byte
}

func manualStageRoot() (string, error) {
	root := filepath.Join(software.StagingDirectory(), "manual-uploads")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	return root, nil
}

func manualSessionDir(app, actor, token string) string {
	h := sha256.Sum256([]byte(app + "\x00" + actor + "\x00" + token))
	return hex.EncodeToString(h[:16])
}

func moveStagedPartFile(app, actor, token, incoming string) (string, error) {
	root, err := manualStageRoot()
	if err != nil {
		return "", err
	}
	sessDir := manualSessionDir(app, actor, token)
	fullDir := filepath.Join(root, sessDir)
	if err := os.MkdirAll(fullDir, 0700); err != nil {
		return "", err
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	fileName := "part-" + hex.EncodeToString(rnd[:])
	finalPath := filepath.Join(fullDir, fileName)
	if err := os.Rename(incoming, finalPath); err != nil {
		return "", err
	}
	return path.Join(sessDir, fileName), nil
}

func removeStagedPartFile(relPath string) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return
	}
	clean := filepath.Clean(filepath.FromSlash(relPath))
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return
	}
	root := filepath.Join(software.StagingDirectory(), "manual-uploads")
	full := filepath.Join(root, clean)
	_ = os.Remove(full)
	dir := filepath.Dir(full)
	if dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		_ = os.Remove(dir)
	}
}

func loadOrderedManualParts(ctx context.Context, tx *sql.Tx, app, user, token string) ([]stagedPartRef, int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT coalesce(stage_path,''), size_bytes, contents
FROM delivery_manual_parts
WHERE (app,actor,token)=($1,$2,$3)
ORDER BY part_index, seq`, app, user, token)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var parts []stagedPartRef
	var total int64
	for rows.Next() {
		var ref stagedPartRef
		if err := rows.Scan(&ref.stagePath, &ref.sizeBytes, &ref.contents); err != nil {
			return nil, 0, err
		}
		if ref.stagePath != "" {
			total += ref.sizeBytes
		} else {
			ref.sizeBytes = int64(len(ref.contents))
			total += ref.sizeBytes
		}
		parts = append(parts, ref)
	}
	return parts, total, rows.Err()
}

type stagedPartsReader struct {
	root    *os.Root
	parts   []stagedPartRef
	idx     int
	current io.ReadCloser
}

func openStagedPartsReader(parts []stagedPartRef) (*stagedPartsReader, error) {
	needsDisk := false
	for _, p := range parts {
		if p.stagePath != "" {
			needsDisk = true
			break
		}
	}
	var root *os.Root
	if needsDisk {
		dir, err := manualStageRoot()
		if err != nil {
			return nil, err
		}
		root, err = os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
	}
	return &stagedPartsReader{root: root, parts: parts}, nil
}

func (r *stagedPartsReader) Read(p []byte) (int, error) {
	for {
		if r.current != nil {
			n, err := r.current.Read(p)
			if n > 0 || (err != nil && !errors.Is(err, io.EOF)) {
				return n, err
			}
			_ = r.current.Close()
			r.current = nil
		}
		if r.idx >= len(r.parts) {
			return 0, io.EOF
		}
		part := r.parts[r.idx]
		r.idx++
		if part.stagePath != "" {
			f, err := r.root.Open(filepath.FromSlash(part.stagePath))
			if err != nil {
				return 0, wire.RuleArgumentError("上传暂存分片已失效，请重新上传")
			}
			r.current = f
		} else {
			r.current = io.NopCloser(bytes.NewReader(part.contents))
		}
	}
}

func (r *stagedPartsReader) Close() error {
	var err error
	if r.current != nil {
		err = errors.Join(err, r.current.Close())
		r.current = nil
	}
	if r.root != nil {
		err = errors.Join(err, r.root.Close())
		r.root = nil
	}
	return err
}

func computeStagedPartsSHA256(parts []stagedPartRef) (string, int64, error) {
	rdr, err := openStagedPartsReader(parts)
	if err != nil {
		return "", 0, err
	}
	defer rdr.Close()
	h := sha256.New()
	n, err := io.Copy(h, rdr)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

var manualVersion = regexp.MustCompile(`^[\p{L}0-9._-]{1,32}$`)

func manualFilename(name string) bool {
	return len(name) > 0 && len(name) <= 253 && path.Base(name) == name && wire.ValidTemplatePath(name) && !strings.ContainsAny(name, "\r\n")
}

func readManualPart(w http.ResponseWriter, r *http.Request) (manualPart, error) {
	var part manualPart
	httpx.AllowLongTransfer(w)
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
		e = streamManualPart(&part, form)
		form.Close()
		if e != nil {
			return part, e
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
	return part, nil
}

// streamManualPart writes one chunk to the staging root while hashing it, so a
// 64 MiB chunk never sits in memory.
func streamManualPart(part *manualPart, src io.Reader) error {
	root, e := manualStageRoot()
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(root, "incoming-*.tmp")
	if e != nil {
		return e
	}
	part.incoming = f.Name()
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(f, h), io.LimitReader(src, (64<<20)+1))
	if cerr := f.Close(); e == nil {
		e = cerr
	}
	if e != nil || n > 64<<20 {
		return wire.RuleArgumentError("文件分片读取失败或超限")
	}
	part.size, part.hash = n, h.Sum(nil)
	return nil
}

func (s service) manualUpload(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts wire.Options) {
	wire.MountExact(m, wrap, "POST", manualUploadPath, func(w http.ResponseWriter, r *http.Request) {
		part, e := readManualPart(w, r)
		defer func() {
			if part.incoming != "" {
				_ = os.Remove(part.incoming)
			}
		}()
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
	opts = opts.Resolved(ctx)
	app, user := r.Header.Get("ops-appid"), wire.Actor(r)
	if app == "" || user == "" {
		return nil, wire.RuleArgumentError("缺少所属环境或用户")
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	var stagedFileToCleanup string
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
			if stagedFileToCleanup != "" {
				removeStagedPartFile(stagedFileToCleanup)
			}
		}
	}()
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

	_, e = tx.ExecContext(ctx, `INSERT INTO delivery_manual_uploads(app,actor,token,indexed,version) VALUES($1,$2,$3,$5,coalesce(nullif($4::text,''),to_char(clock_timestamp(),'YYYY-MM-DD_HH24MISSMS'))) ON CONFLICT DO NOTHING`, app, user, p.token, p.version, p.index != nil)
	if e != nil {
		return nil, e
	}
	var version, origin string
	var indexed bool
	var id sql.NullString
	var finalHash []byte
	e = tx.QueryRowContext(ctx, `SELECT version,origin,record_id,last_hash,indexed FROM delivery_manual_uploads WHERE (app,actor,token)=($1,$2,$3) FOR UPDATE`, app, user, p.token).Scan(&version, &origin, &id, &finalHash, &indexed)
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
		committed = true
		return s.publishManualPart(r, opts, p, app, user, version)
	}
	stagePath, e := moveStagedPartFile(app, user, p.token, p.incoming)
	if e != nil {
		return nil, e
	}
	stagedFileToCleanup = stagePath
	var key any
	if p.partKey != "" {
		key = p.partKey
	}
	res, e := tx.ExecContext(ctx, `INSERT INTO delivery_manual_parts(app,actor,token,part_key,sha,contents,part_index,size_bytes,stage_path) VALUES($1,$2,$3,$4,$5,''::bytea,$6,$7,$8) ON CONFLICT(app,actor,token,part_key) DO NOTHING`, app, user, p.token, key, p.hash, p.index, p.size, stagePath)
	if e != nil {
		return nil, e
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Duplicate part_key retry: discard the newly staged duplicate file and verify SHA-256.
		removeStagedPartFile(stagePath)
		stagedFileToCleanup = ""
		var digest []byte
		if e = tx.QueryRowContext(ctx, "SELECT sha FROM delivery_manual_parts WHERE (app,actor,token,part_key)=($1,$2,$3,$4)", app, user, p.token, p.partKey).Scan(&digest); e != nil {
			return nil, e
		}
		if !bytes.Equal(digest, p.hash) {
			return nil, wire.RuleArgumentError("重复分片内容不一致")
		}
	}
	if _, e = tx.ExecContext(ctx, `UPDATE delivery_manual_uploads SET updated_at=clock_timestamp() WHERE (app,actor,token)=($1,$2,$3)`, app, user, p.token); e != nil {
		return nil, e
	}
	if p.name == "" {
		if e = tx.Commit(); e != nil {
			return nil, e
		}
		committed = true
		return wire.Object{"code": "200"}, nil
	}
	if indexed {
		var contiguous bool
		if e = tx.QueryRowContext(ctx, "SELECT min(part_index) IN (0,1) AND max(part_index)=$4 AND max(part_index)-min(part_index)+1=count(*) FROM delivery_manual_parts WHERE (app,actor,token)=($1,$2,$3)", app, user, p.token, *p.index).Scan(&contiguous); e != nil {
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
	var occupied bool
	e = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_manual_uploads WHERE app=$1 AND version=$4 AND origin=$5 AND record_id IS NULL AND (actor,token)<>($2,$3))`, app, user, p.token, version, p.name).Scan(&occupied)
	if e != nil {
		return nil, e
	}
	if occupied {
		return nil, wire.RuleArgumentError("该文件版本正在写入")
	}
	parts, size, e := loadOrderedManualParts(ctx, tx, app, user, p.token)
	if e != nil {
		return nil, e
	}
	// Local DB fallback is constrained by PostgreSQL varlena limit; external S3/MinIO streams without the 1 GiB cap.
	if opts.Storage.Endpoint == "" && size > software.MaxFileBytes {
		return nil, wire.RuleArgumentError("文件超过本地存储容量")
	}
	sha256Hex, verifiedSize, e := computeStagedPartsSHA256(parts)
	if e != nil {
		return nil, e
	}
	if verifiedSize != size {
		return nil, wire.RuleArgumentError("上传暂存分片大小不一致")
	}
	var matches bool
	e = tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM software_artifacts WHERE artifact_type <> 'software_version' AND app_id=$1 AND storage_location=$2 AND source='ManualUpload'
 AND digest IS DISTINCT FROM $3)`, app, objectKey, sha256Hex).Scan(&matches)
	if e != nil {
		return nil, e
	}
	if !matches {
		return nil, wire.RuleArgumentError("该文件版本已用于其他内容")
	}
	// Freeze the complete byte sequence and generated version before contacting storage.
	// A missing acknowledgement leaves the same signed object key available for retry.
	if _, e = tx.ExecContext(ctx, "UPDATE delivery_manual_uploads SET origin=$4,last_hash=$5 WHERE (app,actor,token)=($1,$2,$3)", app, user, p.token, p.name, p.hash); e != nil {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	committed = true
	return s.publishManualPart(r, opts, p, app, user, version)
}

func manualReceipt(ctx context.Context, tx *sql.Tx, app, id string) (wire.Object, error) {
	var data json.RawMessage
	err := tx.QueryRowContext(ctx, "SELECT "+manualDescriptor+" FROM software_artifacts WHERE id=$1 AND app_id=$2", id, app).Scan(&data)
	return wire.Object{"code": "200", "data": data}, err
}

func (s service) publishManualPart(r *http.Request, opts wire.Options, p manualPart, app, user, version string) (wire.Object, error) {
	ctx := r.Context()
	opts = opts.Resolved(ctx)
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var id sql.NullString
	e = tx.QueryRowContext(ctx, `SELECT record_id FROM delivery_manual_uploads WHERE (app,actor,token,version,origin,last_hash)=($1,$2,$3,$4,$5,$6) FOR UPDATE`, app, user, p.token, version, p.name, p.hash).Scan(&id)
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
	parts, size, e := loadOrderedManualParts(ctx, tx, app, user, p.token)
	if e != nil {
		return nil, e
	}
	sha256Hex, verifiedSize, e := computeStagedPartsSHA256(parts)
	if e != nil {
		return nil, e
	}
	if verifiedSize != size {
		return nil, wire.RuleArgumentError("上传暂存分片大小不一致")
	}
	var existingID, existingDigest string
	e = tx.QueryRowContext(ctx, "SELECT id,coalesce(digest,'') FROM software_artifacts WHERE artifact_type <> 'software_version' AND app_id=$1 AND storage_location=$2 AND source='ManualUpload' ORDER BY created_at DESC,id LIMIT 1", app, objectKey).Scan(&existingID, &existingDigest)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return nil, e
	}
	if existingID != "" && existingDigest != sha256Hex {
		return nil, wire.RuleArgumentError("该文件版本已用于其他内容")
	}
	if opts.Storage.Endpoint != "" {
		// External S3/MinIO object store: stream directly from disk-staged parts without duplicating into transfer_file.
		rdr, openErr := openStagedPartsReader(parts)
		if openErr != nil {
			return nil, openErr
		}
		e = opts.Storage.PutStream(ctx, opts.Storage.DefaultBucket, objectKey, bufio.NewReader(rdr), size)
		_ = rdr.Close()
		if e != nil {
			return nil, wire.RuleArgumentError("目标对象存储未确认写入")
		}
	} else {
		// Local DB fallback mode: persist assembled payload in transfer_file via SaveStream.
		rdr, openErr := openStagedPartsReader(parts)
		if openErr != nil {
			return nil, openErr
		}
		e = software.SaveStream(ctx, tx, app, user, logical, rdr, size)
		_ = rdr.Close()
		if e != nil {
			if errors.Is(e, software.ErrFileTooLarge) {
				return nil, wire.RuleArgumentError("文件超过本地存储容量")
			}
			return nil, e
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
			newID, p.name, objectKey, size, version, app, strings.TrimPrefix(path.Ext(p.name), "."), sha256Hex, user).Scan(&data)
		if e != nil {
			return nil, e
		}
	}
	if _, e = tx.ExecContext(ctx, "UPDATE delivery_manual_uploads SET record_id=$4 WHERE (app,actor,token)=($1,$2,$3)", app, user, p.token, newID); e != nil {
		return nil, e
	}
	if _, e = tx.ExecContext(ctx, "DELETE FROM delivery_manual_parts WHERE (app,actor,token)=($1,$2,$3)", app, user, p.token); e != nil {
		return nil, e
	}
	if r.PathValue("project") != "" {
		if e = audit.Record(ctx, tx, r.PathValue("project"), user, "foundation.file.manual-upload", newID); e != nil {
			return nil, e
		}
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	for _, part := range parts {
		removeStagedPartFile(part.stagePath)
	}
	return wire.Object{"code": "200", "data": data}, nil
}
