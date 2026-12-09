package software

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/store"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

const TransferPrefix = store.LegacyURLPrefix + "/opsFile/api/fileManager/"
const TransferSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `transfer_batch(
 appid text NOT NULL, file_id text NOT NULL, pathname text NOT NULL, size bigint NOT NULL CHECK(size>0),
 complete boolean NOT NULL DEFAULT false,created_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(appid,file_id));
CREATE TABLE ` + store.LegacyTablePrefix + `transfer_chunk(
 appid text NOT NULL,file_id text NOT NULL,part integer NOT NULL CHECK(part>=0),sha256 bytea NOT NULL,contents bytea,
 PRIMARY KEY(appid,file_id,part),FOREIGN KEY(appid,file_id) REFERENCES ` + store.LegacyTablePrefix + `transfer_batch ON DELETE CASCADE);
CREATE TABLE ` + store.LegacyTablePrefix + `transfer_file(appid text NOT NULL,pathname text NOT NULL,contents bytea NOT NULL,sha256 bytea NOT NULL,
 owner_id text NOT NULL,updated_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(appid,pathname));`

type AuthorizeFile func(*http.Request, *sql.Tx, string, bool) (bool, error)

type transferStore struct {
	db        *sql.DB
	authorize AuthorizeFile
}

var errTransferDenied = errors.New("当前环境尚未授予此文件权限")

type transferIssue string

func (e transferIssue) Error() string { return string(e) }
func transferFail(w http.ResponseWriter, err error) {
	text := "文件操作失败"
	var domain transferIssue
	if errors.As(err, &domain) {
		text = string(domain)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]string{"code": "201", "msg": text})
}
func RegisterTransfer(m *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, check ...AuthorizeFile) {
	s := transferStore{db: db}
	if len(check) > 0 {
		s.authorize = check[0]
	}
	for name, fn := range map[string]http.HandlerFunc{"upLoadFile": s.upload, "downLoadFile": s.download} {
		var h http.Handler = fn
		if wrap != nil {
			h = wrap(h)
		}
		m.Handle("POST "+TransferPrefix+name, h)
	}
}

// Directory names are data: even historic absolute paths remain in the
// current environment's file store and are never resolved on the Go host.
func logicalPath(raw string) (string, error) {
	if raw == "" || len(raw) > 4096 || strings.ContainsAny(raw, "\x00\r\n\\") {
		return "", transferIssue("文件路径无效")
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == ".." {
			return "", transferIssue("文件路径无效")
		}
	}
	return path.Clean("/" + strings.TrimPrefix(raw, "/")), nil
}
func (s transferStore) upload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 65<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		transferFail(w, transferIssue("上传文件格式无效"))
		return
	}
	defer r.MultipartForm.RemoveAll()
	params := map[string]any{}
	if body := r.FormValue("body"); body != "" {
		d := json.NewDecoder(strings.NewReader(body))
		d.UseNumber()
		if err := d.Decode(&params); err != nil {
			transferFail(w, transferIssue("文件元数据无效"))
			return
		}
	}
	field := func(name string) string {
		if v := r.FormValue(name); v != "" {
			return v
		}
		if v := params[name]; v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	fileID, name := field("fileId"), field("orgName")
	folder, err := logicalPath(field("savePath"))
	if err != nil || fileID == "" || len(fileID) > 128 || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\r\n\x00") {
		transferFail(w, transferIssue("参数fileId/savePath/orgName不能为空或格式错误!"))
		return
	}
	n, err := strconv.ParseInt(field("fileSize"), 10, 64)
	if err != nil || n <= 0 || n > MaxFileBytes {
		transferFail(w, transferIssue("文件大小不在存储支持范围"))
		return
	}
	file, meta, err := r.FormFile("file")
	if err != nil {
		transferFail(w, transferIssue("上传文件不能为空!"))
		return
	}
	defer file.Close()
	raw, e := io.ReadAll(io.LimitReader(file, (64<<20)+1))
	if e != nil || int64(len(raw)) > n || len(raw) > 64<<20 || len(raw) == 0 {
		transferFail(w, transferIssue("文件切片大小无效"))
		return
	}
	part, e := strconv.ParseInt(meta.Filename, 10, 32)
	if e != nil && int64(len(raw)) == n {
		part = 0
	} else if e != nil || part < 0 {
		transferFail(w, transferIssue("分片文件名须为非负整数"))
		return
	}
	code, e := s.addPart(r.Context(), r, fileID, path.Join(folder, name), int(part), n, raw)
	if e != nil {
		if errors.Is(e, errTransferDenied) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
		}
		transferFail(w, e)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "msg": "success"})
}
func (s transferStore) addPart(ctx context.Context, r *http.Request, id, filename string, part int, size int64, data []byte) (string, error) {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	if s.authorize != nil {
		ok, err := s.authorize(r, tx, filename, true)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", errTransferDenied
		}
	}
	app := r.Header.Get("appid")
	_, e = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`transfer_batch(appid,file_id,pathname,size) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, app, id, filename, size)
	if e != nil {
		return "", e
	}
	var saved string
	var original int64
	var done bool
	e = tx.QueryRowContext(ctx, "SELECT pathname,size,complete FROM "+store.LegacyTablePrefix+"transfer_batch WHERE appid=$1 AND file_id=$2 FOR UPDATE", app, id).Scan(&saved, &original, &done)
	if e != nil {
		return "", e
	}
	if saved != filename || size != original {
		return "", transferIssue("同一文件编号的名称或总大小发生变化")
	}
	hash := sha256.Sum256(data)
	var prior []byte
	e = tx.QueryRowContext(ctx, "SELECT sha256 FROM "+store.LegacyTablePrefix+"transfer_chunk WHERE appid=$1 AND file_id=$2 AND part=$3", app, id, part).Scan(&prior)
	if e == nil {
		if !bytes.Equal(hash[:], prior) {
			return "", transferIssue("分片内容与已保存的同编号切片冲突")
		}
		if done {
			return "200", tx.Commit()
		}
	}
	if errors.Is(e, sql.ErrNoRows) {
		if done {
			return "", transferIssue("该文件编号已经完成")
		}
		_, e = tx.ExecContext(ctx, "INSERT INTO "+store.LegacyTablePrefix+"transfer_chunk(appid,file_id,part,sha256,contents) VALUES($1,$2,$3,$4,$5)", app, id, part, hash[:], data)
	}
	if e != nil {
		return "", e
	}
	var have int64
	e = tx.QueryRowContext(ctx, "SELECT coalesce(sum(octet_length(contents)),0) FROM "+store.LegacyTablePrefix+"transfer_chunk WHERE appid=$1 AND file_id=$2", app, id).Scan(&have)
	if e != nil {
		return "", e
	}
	if have > size {
		return "", transferIssue("传输的文件大小已超过源文件")
	}
	if have < size {
		return "202", tx.Commit()
	}
	// Concatenate inside PostgreSQL to keep completed payloads out of Go memory
	// during assembly. The file becomes visible together with the completion mark.
	_, e = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`transfer_file(appid,pathname,contents,sha256,owner_id)
 SELECT $1,$3,body,sha256(body),$4 FROM (SELECT string_agg(contents,''::bytea ORDER BY part) AS body FROM `+store.LegacyTablePrefix+`transfer_chunk WHERE appid=$1 AND file_id=$2) p
 ON CONFLICT(appid,pathname) DO UPDATE SET contents=excluded.contents,sha256=excluded.sha256,owner_id=excluded.owner_id,updated_at=now()`, app, id, filename, r.Header.Get("userid"))
	if e != nil {
		return "", e
	}
	_, e = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"transfer_batch SET complete=true WHERE appid=$1 AND file_id=$2", app, id)
	if e != nil {
		return "", e
	}
	_, e = tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"transfer_chunk SET contents=NULL WHERE appid=$1 AND file_id=$2", app, id)
	if e != nil {
		return "", e
	}
	if env := r.PathValue("project"); env != "" {
		if _, e = tx.ExecContext(ctx, `INSERT INTO audit_events(project_id,actor,action,target) VALUES($1,$2,'file.upload',$3)`, env, r.Header.Get("userid"), filename); e != nil {
			return "", e
		}
		if e = recordSoftwareAudit(ctx, tx, env, r.Header.Get("userid"), "file.upload", "software", filename, "", nil); e != nil {
			return "", e
		}
	}
	return "200", tx.Commit()
}
func (s transferStore) download(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"tagerFilePath"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil {
		transferFail(w, transferIssue("tagerFilePath参数不能为空!"))
		return
	}
	ServeFile(w, r, s.db, in.Path, s.authorize)
}

// ServeFile streams the selected environment's logical file from a consistent snapshot.
func ServeFile(w http.ResponseWriter, r *http.Request, db *sql.DB, pathname string, checks ...AuthorizeFile) {
	name, e := logicalPath(pathname)
	if e != nil {
		transferFail(w, e)
		return
	}
	ctx := r.Context()
	tx, e := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		transferFail(w, e)
		return
	}
	defer tx.Rollback()
	if len(checks) > 0 && checks[0] != nil {
		ok, err := checks[0](r, tx, name, false)
		if err != nil {
			transferFail(w, err)
			return
		}
		if !ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			transferFail(w, errTransferDenied)
			return
		}
	}
	var size int
	var hash string
	app := r.Header.Get("appid")
	e = tx.QueryRowContext(ctx, "SELECT octet_length(contents),encode(sha256,'hex') FROM "+store.LegacyTablePrefix+"transfer_file WHERE appid=$1 AND pathname=$2", app, name).Scan(&size, &hash)
	if errors.Is(e, sql.ErrNoRows) {
		transferFail(w, transferIssue("对应文件不存在!"))
		return
	}
	if e != nil {
		transferFail(w, e)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
	w.Header().Set("Content-Length", strconv.Itoa(size))
	w.Header().Set("ETag", `"`+hash+`"`)
	w.Header().Set("Cache-Control", "private, no-store")
	for start := 0; start < size; start += 1 << 20 {
		var chunk []byte
		e = tx.QueryRowContext(ctx, "SELECT substring(contents FROM $3::integer FOR $4::integer) FROM "+store.LegacyTablePrefix+"transfer_file WHERE appid=$1 AND pathname=$2", app, name, start+1, 1<<20).Scan(&chunk)
		if e != nil {
			return
		}
		if _, e = w.Write(chunk); e != nil {
			return
		}
	}
}
