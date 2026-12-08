package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"io"
	"net/http"
	"regexp"
	"time"
)

var timestampedUploadName = regexp.MustCompile(`^([0-9]{13}).+`)

func (s service) legacyAttachmentUpload() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, original, bytes, err := legacyMultipartAttachment(w, r)
		var result reply
		if err == nil {
			result, err = s.storeLegacyAttachment(r, name, original, bytes)
		}
		if err != nil {
			result = errorReply(err)
		}
		writeReply(w, result)
	})
}

func legacyMultipartAttachment(w http.ResponseWriter, r *http.Request) (string, string, []byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxArchive+65536)
	reader, err := r.MultipartReader()
	if err != nil {
		return "", "", nil, modelError("请上传一个 multipart 文件")
	}
	original := r.Header.Get("originname")
	var name string
	var content []byte
	for i := 0; ; i++ {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || i >= 8 {
			return "", "", nil, modelError("上传文件内容无效")
		}
		switch part.FormName() {
		case "file":
			filename := part.FileName()
			if name != "" || !validLegacyUploadName(filename) {
				return "", "", nil, modelError("只允许上传一个有效文件")
			}
			name = filename
			content, err = io.ReadAll(io.LimitReader(part, maxArchive+1))
			if err != nil || len(content) == 0 || len(content) > maxArchive {
				return "", "", nil, modelError("上传文件不能为空或文件过大")
			}
		case "originname":
			if part.FileName() != "" {
				return "", "", nil, modelError("原文件名格式无效")
			}
			raw, readErr := io.ReadAll(io.LimitReader(part, 1025))
			if readErr != nil || len(raw) > 1024 || original != "" && original != string(raw) {
				return "", "", nil, modelError("原文件名格式无效")
			}
			original = string(raw)
		}
	}
	if name == "" || original != "" && (name == original || !validLegacyUploadName(original)) {
		return "", "", nil, modelError("上传文件名或原文件名无效")
	}
	return name, original, content, nil
}

func validLegacyUploadName(name string) bool {
	return name != "" && len(name) <= 255 && name != "." && name != ".." && archiveFilename(name) == name
}

func (s service) storeLegacyAttachment(r *http.Request, name, original string, content []byte) (reply, error) {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	batch := name
	if match := timestampedUploadName.FindStringSubmatch(name); match != nil {
		batch = match[1]
	}
	sum := sha256.Sum256([]byte(app + "\x00" + actor + "\x00" + batch + "\x00legacy-attachment"))
	id := fmt.Sprintf("%x", sum)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	row, err := findDocument(ctx, tx, uploadFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		row = document{"appId": app, "name": name, "created": time.Now().Unix()}
	} else if err != nil {
		return reply{}, err
	}
	if row.string("name") != name {
		return reply{}, modelError("同一批次的分片文件名不一致")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	if ref := row.string("result"); ref != "" {
		if original == row.string("original") && digest == row.string("digest") {
			return reply{Code: "200", Data: ref}, nil
		}
		return reply{}, modelError("此批次已合并")
	}
	prior, err := base64.StdEncoding.DecodeString(row.string("content"))
	if err != nil {
		return reply{}, err
	}
	if len(prior)+len(content) > maxArchive {
		return reply{}, modelError("上传文件总量超出 32 MiB")
	}
	raw := append(prior, content...)
	var ref string
	if original != "" {
		ref = httpx.LegacyFileScheme + uuid()
		if err := saveDocument(ctx, tx, attachmentFamily, ref, document{"appId": app, "name": original, "content": raw}); err != nil {
			return reply{}, err
		}
		row["result"], row["original"], row["digest"] = ref, original, digest
		delete(row, "content")
	} else {
		row["content"] = raw
	}
	if err := saveDocument(ctx, tx, uploadFamily, id, row); err != nil {
		return reply{}, err
	}
	if err := cleanupUploadSessions(ctx, tx); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	result := reply{Code: "200"}
	if ref != "" {
		result.Data = ref
		s.record(r, "file.upload", ref)
	}
	return result, nil
}

func cleanupUploadSessions(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND (payload->>'created')::bigint < $2`,
		uploadFamily, time.Now().Add(-24*time.Hour).Unix())
	return err
}
