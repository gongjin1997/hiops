package attachment

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"hiops/internal/objectstore"

	"hiops/internal/deploy/contract"
)

const MaxJSONBundleAttachments = 64 << 20

// resolveJSONBundleAttachments materializes the selected package's S3 files
// before the import transaction. Bitmap, SQL, and other file bytes stay opaque.
func (s Service) ResolveJSONBundleAttachments(ctx context.Context, app string, model contract.Document, files map[string][]byte, remaining *int64) error {
	for _, step := range model.Objects("steps") {
		field := contract.AttachmentField(step)
		ref := step.String(field)
		if field == "" || !strings.HasPrefix(ref, "S3File:") && !strings.Contains(ref, ":S3File:") {
			continue
		}
		key, digest, size, err := ParseJSONBundleAttachment(ref)
		if err != nil {
			return err
		}
		if !appAttachmentKey(app, key) {
			return contract.ModelError("模板引用了当前应用范围外的对象存储附件")
		}
		store := s.Store.Resolve(ctx)
		if !store.Configured() || store.DefaultBucket == "" {
			return contract.ModelError("未配置应用部署对象存储")
		}
		fingerprint := sha256.Sum256([]byte(ref))
		entry := fmt.Sprintf("attachments/%x/%s", fingerprint, contract.ArchiveFilename(path.Base(key)))
		if _, loaded := files[entry]; !loaded {
			if *remaining < 1 || int64(len(files)) >= 1000 || size > *remaining {
				return contract.ModelError("模板附件的数量或总大小超过导入限制")
			}
			limit := min(*remaining, int64(contract.MaxArchive))
			if size > 0 {
				limit = min(limit, size)
			}
			data, err := s.Store.GetLimited(ctx, "", key, limit)
			if err != nil || len(data) == 0 {
				return contract.ModelError(fmt.Sprintf("无法读取模板附件 %s", path.Base(key)))
			}
			if !ValidBundleAttachmentBytes(data, digest, size) {
				return contract.ModelError(fmt.Sprintf("模板附件 %s 的大小或 MD5 不匹配", path.Base(key)))
			}
			*remaining -= int64(len(data))
			files[entry] = data
		}
		step[field] = entry
	}
	return nil
}

func ParseJSONBundleAttachment(ref string) (key string, digest string, size int64, err error) {
	if key, ok := strings.CutPrefix(ref, "S3File:"); ok {
		return key, "", 0, nil
	}
	prefix, key, found := strings.Cut(ref, ":S3File:")
	bytes, digest, valid := strings.Cut(prefix, ":")
	size, sizeErr := strconv.ParseInt(bytes, 10, 64)
	_, digestErr := hex.DecodeString(digest)
	if !found || !valid || sizeErr != nil || digestErr != nil || len(digest) != 32 || size < 1 || size > int64(contract.MaxArchive) {
		return "", "", 0, contract.ModelError("模板的对象存储附件引用无效")
	}
	return key, digest, size, nil
}

func ValidBundleAttachmentBytes(data []byte, digest string, size int64) bool {
	return (size == 0 || int64(len(data)) == size) && (digest == "" || strings.EqualFold(digest, fmt.Sprintf("%x", md5.Sum(data))))
}

func IsMissingBundleObject(err error) bool {
	return errors.Is(err, objectstore.ErrObjectNotFound)
}
