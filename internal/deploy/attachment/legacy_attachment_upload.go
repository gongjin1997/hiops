package attachment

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

	"hiops/internal/deploy/contract"
)

var timestampedUploadName = regexp.MustCompile(`^([0-9]{13}).+`)

func (s Service) legacyAttachmentUpload() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, original, bytes, err := legacyMultipartAttachment(w, r)
		var result contract.Reply
		if err == nil {
			result, err = s.storeLegacyAttachment(r, name, original, bytes)
		}
		if err != nil {
			result = contract.ErrorReply(err)
		}
		contract.WriteReply(w, result)
	})
}

func legacyMultipartAttachment(w http.ResponseWriter, r *http.Request) (string, string, []byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, contract.MaxArchive+65536)
	reader, err := r.MultipartReader()
	if err != nil {
		return "", "", nil, contract.ModelError("请上传一个 multipart 文件")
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
			return "", "", nil, contract.ModelError("上传文件内容无效")
		}
		switch part.FormName() {
		case "file":
			filename := part.FileName()
			if name != "" || !validLegacyUploadName(filename) {
				return "", "", nil, contract.ModelError("只允许上传一个有效文件")
			}
			name = filename
			content, err = io.ReadAll(io.LimitReader(part, contract.MaxArchive+1))
			if err != nil || len(content) == 0 || len(content) > contract.MaxArchive {
				return "", "", nil, contract.ModelError("上传文件不能为空或文件过大")
			}
		case "originname":
			if part.FileName() != "" {
				return "", "", nil, contract.ModelError("原文件名格式无效")
			}
			raw, readErr := io.ReadAll(io.LimitReader(part, 1025))
			if readErr != nil || len(raw) > 1024 || original != "" && original != string(raw) {
				return "", "", nil, contract.ModelError("原文件名格式无效")
			}
			original = string(raw)
		}
	}
	if name == "" || original != "" && (name == original || !validLegacyUploadName(original)) {
		return "", "", nil, contract.ModelError("上传文件名或原文件名无效")
	}
	return name, original, content, nil
}

func validLegacyUploadName(name string) bool {
	return name != "" && len(name) <= 255 && name != "." && name != ".." && contract.ArchiveFilename(name) == name
}

func (s Service) storeLegacyAttachment(r *http.Request, name, original string, content []byte) (contract.Reply, error) {
	ctx, app, actor := r.Context(), contract.AppID(r), r.Header.Get("userid")
	batch := name
	if match := timestampedUploadName.FindStringSubmatch(name); match != nil {
		batch = match[1]
	}
	sum := sha256.Sum256([]byte(app + "\x00" + actor + "\x00" + batch + "\x00legacy-attachment"))
	id := fmt.Sprintf("%x", sum)
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	row, err := contract.FindDocument(ctx, tx, uploadFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		row = contract.Document{"appId": app, "name": name, "created": time.Now().Unix()}
	} else if err != nil {
		return contract.Reply{}, err
	}
	if row.String("name") != name {
		return contract.Reply{}, contract.ModelError("同一批次的分片文件名不一致")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	if ref := row.String("result"); ref != "" {
		if original == row.String("original") && digest == row.String("digest") {
			return contract.Reply{Code: "200", Data: ref}, nil
		}
		return contract.Reply{}, contract.ModelError("此批次已合并")
	}
	prior, err := base64.StdEncoding.DecodeString(row.String("content"))
	if err != nil {
		return contract.Reply{}, err
	}
	if len(prior)+len(content) > contract.MaxArchive {
		return contract.Reply{}, contract.ModelError("上传文件总量超出 32 MiB")
	}
	raw := append(prior, content...)
	var ref string
	if original != "" {
		ref = httpx.LegacyFileScheme + contract.UUID()
		if err := contract.SaveTemplateAttachment(ctx, tx, app, ref, original, raw, actor); err != nil {
			return contract.Reply{}, err
		}
		row["result"], row["original"], row["digest"] = ref, original, digest
		delete(row, "content")
	} else {
		row["content"] = raw
	}
	if err := contract.SaveDocument(ctx, tx, uploadFamily, id, row); err != nil {
		return contract.Reply{}, err
	}
	if err := cleanupUploadSessions(ctx, tx); err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	result := contract.Reply{Code: "200"}
	if ref != "" {
		result.Data = ref
		s.Record(r, "file.upload", ref)
	}
	return result, nil
}

func cleanupUploadSessions(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND (payload->>'created')::bigint < $2`,
		uploadFamily, time.Now().Add(-24*time.Hour).Unix())
	return err
}
