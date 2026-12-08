package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

const uploadFamily = "appdeploy_upload"

func (s service) registerUploads(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+FilePrefix+"/upLoadFileTo", access(s.legacyAttachmentUpload()))
	mux.Handle("POST "+FilePrefix+"/downLoadOpsManFiles", access(s.handle(s.downloadObjectAttachment)))
	mux.Handle("POST "+FilePrefix+"/queryOpsManFiles", access(s.handle(s.queryObjectAttachments)))
	mux.Handle("POST "+FilePrefix+"/chunkUpLoadFile/{uuid}/{index}/{last}", access(s.uploadChunk("attachment")))
	mux.Handle("POST "+FilePrefix+"/importAppModel/{uuid}/{index}/{last}", access(s.uploadChunk("model")))
	mux.Handle("POST "+FilePrefix+"/clearModelFiles", access(s.handle(s.inspectFiles)))
}

func (s service) uploadChunk(kind string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, content, err := uploadedFile(w, r)
		var result reply
		if err == nil {
			result, err = s.storeChunk(r, name, content, kind)
		}
		if err != nil {
			result = errorReply(err)
		}
		writeReply(w, result)
	})
}

func (s service) storeChunk(r *http.Request, name string, content []byte, kind string) (reply, error) {
	id := r.PathValue("uuid")
	index, err := strconv.Atoi(r.PathValue("index"))
	last, errLast := strconv.ParseBool(r.PathValue("last"))
	if len(id) < 1 || len(id) > 128 || !groupKey.MatchString(id) || err != nil || index < 0 || index > 1023 || errLast != nil {
		return reply{}, modelError("上传分片参数无效")
	}
	if kind != "attachment" && !strings.EqualFold(path.Ext(name), ".zip") {
		return reply{}, modelError("上传文件格式错误")
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	identity := sha256.Sum256([]byte(app + "\x00" + actor + "\x00" + id + "\x00" + kind))
	id = hex.EncodeToString(identity[:])
	digest := sha256.Sum256(content)
	hexDigest := hex.EncodeToString(digest[:])
	const previous = `SELECT payload FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE family='appdeploy_upload' AND id=$1`
	var raw []byte
	var data document
	err = tx.QueryRowContext(ctx, previous, id).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if index != 0 {
			return reply{}, modelError("请从第 0 个分片开始上传")
		}
		data = document{"name": name, "appId": app, "next": "0", "created": time.Now().Unix()}
	case err == nil:
		data, err = decodeDocument(raw)
		if err != nil {
			return reply{}, err
		}
	default:
		return reply{}, err
	}
	if data.string("name") != name {
		return reply{}, modelError("分片文件名发生变化")
	}
	next, err := strconv.Atoi(data.string("next"))
	if err != nil {
		return reply{}, err
	}
	if index == next-1 && data.string("digest") == hexDigest && data["last"] == last {
		return reply{Code: "200", Data: data["result"]}, nil
	}
	if index != next || data["last"] == true {
		return reply{}, modelError("上传分片顺序无效")
	}
	existing, err := base64.StdEncoding.DecodeString(data.string("content"))
	if err != nil {
		return reply{}, err
	}
	if len(existing)+len(content) > maxArchive {
		return reply{}, modelError("上传文件总量超出 32 MiB")
	}
	content = append(existing, content...)
	data["next"], data["digest"], data["last"] = strconv.Itoa(index+1), hexDigest, last
	delete(data, "content")
	result := reply{Code: "200"}
	if last && kind != "attachment" {
		file, parseErr := readTemplateArchive(content)
		if parseErr != nil {
			return reply{}, parseErr
		}
		var imported string
		var err error
		if kind == "group" {
			imported, err = importGroupArchive(ctx, tx, app, actor, file, s.credentialKey)
		} else {
			imported, err = importModelDocument(ctx, tx, app, actor, file, s.credentialKey)
		}
		if err != nil {
			return reply{}, err
		}
		data["model"] = imported
	} else if last {
		ref := httpx.LegacyFileScheme + uuid()
		if err := saveDocument(ctx, tx, attachmentFamily, ref, document{"appId": app, "name": archiveFilename(name), "content": content}); err != nil {
			return reply{}, err
		}
		result.Data, data["result"] = ref, ref
	} else {
		data["content"] = content
	}
	if err = saveDocument(ctx, tx, uploadFamily, id, data); err != nil {
		return reply{}, err
	}
	if err := cleanupUploadSessions(ctx, tx); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	if last && kind != "attachment" {
		s.record(r, "file.import", data.string("model"))
	}
	return result, nil
}

func (s service) inspectFiles(r *http.Request, _ document) (reply, error) {
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	ctx, app := r.Context(), appID(r)
	attachments, modelFiles, missing := make([]string, 0), make([]string, 0), make([]string, 0)
	known, used := map[string]bool{}, map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 ORDER BY id`, attachmentFamily, app)
	if err != nil {
		return reply{}, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return reply{}, err
		}
		known[id] = true
		attachments = append(attachments, id)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return reply{}, err
	}
	rows.Close()
	rows, err = tx.QueryContext(ctx, `SELECT id,payload FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 ORDER BY id`, modelFamily, app)
	if err != nil {
		return reply{}, err
	}
	models, err := readDocuments(rows, "amId")
	if err != nil {
		return reply{}, err
	}
	for _, model := range models {
		for _, step := range model.objects("steps") {
			ref := step.string(attachmentField(step))
			if ref == "" || externalAttachment(ref) {
				continue
			}
			modelFiles = append(modelFiles, model.string("amId")+"-"+ref)
			if !known[ref] && !used[ref] {
				missing = append(missing, ref)
			}
			used[ref] = true
		}
	}
	unused := make([]string, 0)
	for _, ref := range attachments {
		if !used[ref] {
			unused = append(unused, ref)
		}
	}
	return reply{Code: "200", Fields: document{
		"localFiles": attachments, "modelFiles": modelFiles, "localInvalidFiles": unused, "modelInvalidFiles": missing,
	}}, tx.Commit()
}

func pruneFiles(ctx context.Context, tx *sql.Tx, app string, removed []document) error {
	for _, step := range removed {
		ref := step.string(attachmentField(step))
		if !strings.HasPrefix(ref, httpx.LegacyFileScheme) {
			continue
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc f
WHERE f.family=$1 AND f.id=$2 AND f.payload->>'appId'=$3
 AND NOT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc d WHERE d.family=$4 AND (
 d.payload->'steps' @> jsonb_build_array(jsonb_build_object('filePath',f.id)) OR
 d.payload->'steps' @> jsonb_build_array(jsonb_build_object('sqlFile',f.id))
 ))`, attachmentFamily, ref, app, modelFamily)
		if err != nil {
			return err
		}
	}
	return nil
}

func archiveAttachment(files map[string][]byte, location string) ([]byte, string, bool) {
	if content, exists := files[location]; exists && location != "data.json" {
		return content, location, true
	}
	// Published exports retained the absolute path in data.json and wrote the
	// file under its own name. Accept only an unambiguous matching archive entry.
	base := path.Base(location)
	var match string
	for name := range files {
		if name != "data.json" && path.Base(name) == base {
			if match != "" {
				return nil, "", false
			}
			match = name
		}
	}
	return files[match], match, match != ""
}

func validateAttachmentReference(ctx context.Context, tx *sql.Tx, app string, step document) error {
	ref := step.string(attachmentField(step))
	if !strings.HasPrefix(ref, httpx.LegacyFileScheme) {
		return nil
	}
	var present bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3)`,
		attachmentFamily, ref, app).Scan(&present)
	if err == nil && !present {
		return modelError("步骤引用的附件未在当前应用登记")
	}
	return err
}
