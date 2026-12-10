package attachment

import (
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

	"hiops/internal/deploy/contract"
)

const uploadFamily = "appdeploy_upload"

func (s Service) RegisterUploads(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+contract.FilePrefix+"/upLoadFileTo", access(s.legacyAttachmentUpload()))
	mux.Handle("POST "+contract.FilePrefix+"/downLoadOpsManFiles", access(s.Handle(s.downloadObjectAttachment)))
	mux.Handle("POST "+contract.FilePrefix+"/queryOpsManFiles", access(s.Handle(s.queryObjectAttachments)))
	mux.Handle("POST "+contract.FilePrefix+"/chunkUpLoadFile/{uuid}/{index}/{last}", access(s.uploadChunk("attachment")))
	mux.Handle("POST "+contract.FilePrefix+"/importAppModel/{uuid}/{index}/{last}", access(s.uploadChunk("model")))
	mux.Handle("POST "+contract.FilePrefix+"/clearModelFiles", access(s.Handle(s.inspectFiles)))
}

func (s Service) uploadChunk(kind string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, content, err := uploadedFile(w, r)
		var result contract.Reply
		if err == nil {
			result, err = s.storeChunk(r, name, content, kind)
		}
		if err != nil {
			result = contract.ErrorReply(err)
		}
		contract.WriteReply(w, result)
	})
}

func (s Service) storeChunk(r *http.Request, name string, content []byte, kind string) (contract.Reply, error) {
	id := r.PathValue("uuid")
	index, err := strconv.Atoi(r.PathValue("index"))
	last, errLast := strconv.ParseBool(r.PathValue("last"))
	if len(id) < 1 || len(id) > 128 || !contract.GroupKey.MatchString(id) || err != nil || index < 0 || index > 1023 || errLast != nil {
		return contract.Reply{}, contract.ModelError("上传分片参数无效")
	}
	if kind != "attachment" && !strings.EqualFold(path.Ext(name), ".zip") {
		return contract.Reply{}, contract.ModelError("上传文件格式错误")
	}
	ctx, app, actor := r.Context(), contract.AppID(r), r.Header.Get("userid")
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	identity := sha256.Sum256([]byte(app + "\x00" + actor + "\x00" + id + "\x00" + kind))
	id = hex.EncodeToString(identity[:])
	digest := sha256.Sum256(content)
	hexDigest := hex.EncodeToString(digest[:])
	const previous = `SELECT payload FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE family='appdeploy_upload' AND id=$1`
	var raw []byte
	var data contract.Document
	err = tx.QueryRowContext(ctx, previous, id).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if index != 0 {
			return contract.Reply{}, contract.ModelError("请从第 0 个分片开始上传")
		}
		data = contract.Document{"name": name, "appId": app, "next": "0", "created": time.Now().Unix()}
	case err == nil:
		data, err = contract.DecodeDocument(raw)
		if err != nil {
			return contract.Reply{}, err
		}
	default:
		return contract.Reply{}, err
	}
	if data.String("name") != name {
		return contract.Reply{}, contract.ModelError("分片文件名发生变化")
	}
	next, err := strconv.Atoi(data.String("next"))
	if err != nil {
		return contract.Reply{}, err
	}
	if index == next-1 && data.String("digest") == hexDigest && data["last"] == last {
		return contract.Reply{Code: "200", Data: data["result"]}, nil
	}
	if index != next || data["last"] == true {
		return contract.Reply{}, contract.ModelError("上传分片顺序无效")
	}
	existing, err := base64.StdEncoding.DecodeString(data.String("content"))
	if err != nil {
		return contract.Reply{}, err
	}
	if len(existing)+len(content) > contract.MaxArchive {
		return contract.Reply{}, contract.ModelError("上传文件总量超出 32 MiB")
	}
	content = append(existing, content...)
	data["next"], data["digest"], data["last"] = strconv.Itoa(index+1), hexDigest, last
	delete(data, "content")
	result := contract.Reply{Code: "200"}
	if last && kind != "attachment" {
		file, parseErr := ReadTemplateArchive(content)
		if parseErr != nil {
			return contract.Reply{}, parseErr
		}
		var imported string
		var err error
		if kind == "group" {
			imported, err = ImportGroupArchive(ctx, tx, app, actor, file, s.CredentialKey)
		} else {
			imported, err = ImportModelDocument(ctx, tx, app, actor, file, s.CredentialKey)
		}
		if err != nil {
			return contract.Reply{}, err
		}
		data["model"] = imported
	} else if last {
		ref := httpx.LegacyFileScheme + contract.UUID()
		if err := contract.SaveTemplateAttachment(ctx, tx, app, ref, contract.ArchiveFilename(name), content, actor); err != nil {
			return contract.Reply{}, err
		}
		result.Data, data["result"] = ref, ref
	} else {
		data["content"] = content
	}
	if err = contract.SaveDocument(ctx, tx, uploadFamily, id, data); err != nil {
		return contract.Reply{}, err
	}
	if err := cleanupUploadSessions(ctx, tx); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	if last && kind != "attachment" {
		s.Record(r, "file.import", data.String("model"))
	}
	return result, nil
}

func (s Service) inspectFiles(r *http.Request, _ contract.Document) (contract.Reply, error) {
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	ctx, app := r.Context(), contract.AppID(r)
	modelFiles, missing := make([]string, 0), make([]string, 0)
	known, used := map[string]bool{}, map[string]bool{}
	attachments, err := contract.ListTemplateAttachments(ctx, tx, app)
	if err != nil {
		return contract.Reply{}, err
	}
	for _, id := range attachments {
		known[id] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,payload FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 ORDER BY id`, contract.ModelFamily, app)
	if err != nil {
		return contract.Reply{}, err
	}
	models, err := contract.ReadDocuments(rows, "amId")
	if err != nil {
		return contract.Reply{}, err
	}
	for _, model := range models {
		for _, step := range model.Objects("steps") {
			ref := step.String(contract.AttachmentField(step))
			if ref == "" || contract.ExternalAttachment(ref) {
				continue
			}
			modelFiles = append(modelFiles, model.String("amId")+"-"+ref)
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
	return contract.Reply{Code: "200", Fields: contract.Document{
		"localFiles": attachments, "modelFiles": modelFiles, "localInvalidFiles": unused, "modelInvalidFiles": missing,
	}}, tx.Commit()
}
