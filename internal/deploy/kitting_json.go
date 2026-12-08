package deploy

import (
	"database/sql"
	"hiops/internal/httpx"
	"net/http"
	"path"
	"path/filepath"
	"strings"
)

func isKittingTemplatePath(rest string) bool {
	return strings.HasPrefix(rest, "templates/") &&
		!strings.HasPrefix(rest, "templates/package/") &&
		!strings.HasPrefix(rest, "templates/iac/")
}

// readJSONImportSource recognizes the original explicit and inferred release
// arguments without allowing a request to reach an unconfigured bucket or file.
func (s service) readJSONImportSource(r *http.Request, in document) ([]byte, string, string, error) {
	ctx, app := r.Context(), appID(r)
	if source, ok := in["text"].(string); ok && source != "" && in.string("jsonPath") == "" {
		return []byte(source), "", "", nil
	}
	ref := in.string("jsonPath")
	if ref == "" {
		return nil, "", "", modelError("Input parameter [jsonPath] can not be null!")
	}
	bucket := in.string("bucket")
	if filepath.IsAbs(ref) && bucket == "" && s.kittingKitRoot != "" {
		rel, err := filepath.Rel(s.kittingKitRoot, ref)
		if err == nil && validKittingFileKey(filepath.ToSlash(rel)) {
			ref = "/" + filepath.ToSlash(rel)
		}
	}
	key := strings.TrimPrefix(strings.TrimPrefix(ref, "S3File:"), "/")
	version, rest, ok := strings.Cut(key, "/")
	if ok && strings.HasPrefix(rest, "templates/iac/") {
		return nil, "", "", modelError("已停用外部 IaC 模板目录，请使用原生模板目录 templates/")
	}
	if ok && isKittingTemplatePath(rest) {
		if err := validateKittingVersion(version); err != nil || !validKittingFileKey(rest) || !strings.EqualFold(path.Ext(key), ".json") {
			return nil, "", "", modelError("齐套模板 JSON 路径无效")
		}
		if explicit := in.string("kittingVersion"); explicit != "" && explicit != version {
			return nil, "", "", modelError("齐套版本与模板对象路径不一致")
		}
		if strings.HasPrefix(ref, "/") && bucket == "" && s.kittingKitRoot != "" {
			root, err := s.openKitMount(version)
			if err != nil {
				return nil, "", "", err
			}
			defer root.Close()
			value, err := readKitRegularFile(root, rest, 16<<20)
			return value, version, httpx.LegacyStorageTypeMount, err
		}
		source, err := s.kittingSourceBucket(ctx)
		if err != nil {
			return nil, "", "", err
		}
		if source == "" || (bucket != "" && bucket != source) || !s.store.Configured() {
			return nil, "", "", modelError("齐套对象须在当前环境的已配置桶内")
		}
		value, err := s.readImportLibraryObject(r, source, key)
		if err != nil {
			return nil, "", "", modelError("无法读取当前环境的齐套模板 JSON")
		}
		return value, version, httpx.LegacyStoreType, nil
	}
	key, ok = modelObjectKey(app, ref)
	if !ok {
		return nil, "", "", modelError("JSON 对象须在当前应用目录")
	}
	if !s.store.Configured() || s.store.DefaultBucket == "" || bucket != "" && bucket != s.store.DefaultBucket {
		return nil, "", "", modelError("对象存储桶不属于当前应用配置")
	}
	version = in.string("kittingVersion")
	if version != "" {
		if err := validateKittingVersion(version); err != nil {
			return nil, "", "", err
		}
	}
	value, err := s.readImportLibraryObject(r, bucket, key)
	if err != nil {
		return nil, "", "", modelError("从对象存储读取 JSON 文件失败或超出 16 MiB")
	}
	return value, version, httpx.LegacyStoreType, nil
}

func (s service) readImportLibraryObject(r *http.Request, bucket, key string) ([]byte, error) {
	ctx := r.Context()
	store := s.store
	if store.IsNative() && s.authorizeLibraryRead != nil {
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		ok, err := s.authorizeLibraryRead(r, tx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, modelError("当前环境尚未授予此文件权限")
		}
		store = store.WithTx(tx)
	}
	return store.GetLimited(ctx, bucket, key, 16<<20)
}
