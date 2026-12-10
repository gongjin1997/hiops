package kitting

import (
	"database/sql"
	"hiops/internal/httpx"
	"net/http"
	"path"
	"path/filepath"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func isKittingTemplatePath(rest string) bool {
	return strings.HasPrefix(rest, "templates/") &&
		!strings.HasPrefix(rest, "templates/package/") &&
		!strings.HasPrefix(rest, "templates/iac/")
}

// readJSONImportSource recognizes the original explicit and inferred release
// arguments without allowing a request to reach an unconfigured bucket or file.
func (s Service) readJSONImportSource(r *http.Request, in contract.Document) ([]byte, string, string, error) {
	ctx, app := r.Context(), contract.AppID(r)
	if source, ok := in["text"].(string); ok && source != "" && in.String("jsonPath") == "" {
		return []byte(source), "", "", nil
	}
	ref := in.String("jsonPath")
	if ref == "" {
		return nil, "", "", contract.ModelError("Input parameter [jsonPath] can not be null!")
	}
	bucket := in.String("bucket")
	if filepath.IsAbs(ref) && bucket == "" && s.KittingKitRoot != "" {
		rel, err := filepath.Rel(s.KittingKitRoot, ref)
		if err == nil && validKittingFileKey(filepath.ToSlash(rel)) {
			ref = "/" + filepath.ToSlash(rel)
		}
	}
	key := strings.TrimPrefix(strings.TrimPrefix(ref, "S3File:"), "/")
	version, rest, ok := strings.Cut(key, "/")
	if ok && strings.HasPrefix(rest, "templates/iac/") {
		return nil, "", "", contract.ModelError("已停用外部 IaC 模板目录，请使用原生模板目录 templates/")
	}
	if ok && isKittingTemplatePath(rest) {
		if err := validateKittingVersion(version); err != nil || !validKittingFileKey(rest) || !strings.EqualFold(path.Ext(key), ".json") {
			return nil, "", "", contract.ModelError("齐套模板 JSON 路径无效")
		}
		if explicit := in.String("kittingVersion"); explicit != "" && explicit != version {
			return nil, "", "", contract.ModelError("齐套版本与模板对象路径不一致")
		}
		if strings.HasPrefix(ref, "/") && bucket == "" && s.KittingKitRoot != "" {
			root, err := s.openKitMount(version)
			if err != nil {
				return nil, "", "", err
			}
			defer root.Close()
			value, err := readKitRegularFile(root, rest, 16<<20)
			return value, version, httpx.LegacyStorageTypeMount, err
		}
		source, err := runconfig.New(s.Service).KittingSourceBucket(ctx)
		if err != nil {
			return nil, "", "", err
		}
		resolved := s.Store.Resolve(ctx)
		if source == "" || (bucket != "" && bucket != source) || !resolved.Configured() {
			return nil, "", "", contract.ModelError("齐套对象须在当前环境的已配置桶内")
		}
		value, err := s.readImportLibraryObject(r, source, key)
		if err != nil {
			return nil, "", "", contract.ModelError("无法读取当前环境的齐套模板 JSON")
		}
		return value, version, httpx.LegacyStoreType, nil
	}
	key, ok = modelObjectKey(app, ref)
	if !ok {
		return nil, "", "", contract.ModelError("JSON 对象须在当前应用目录")
	}
	resolved := s.Store.Resolve(ctx)
	if !resolved.Configured() || resolved.DefaultBucket == "" || bucket != "" && bucket != resolved.DefaultBucket {
		return nil, "", "", contract.ModelError("对象存储桶不属于当前应用配置")
	}
	version = in.String("kittingVersion")
	if version != "" {
		if err := validateKittingVersion(version); err != nil {
			return nil, "", "", err
		}
	}
	value, err := s.readImportLibraryObject(r, bucket, key)
	if err != nil {
		return nil, "", "", contract.ModelError("从对象存储读取 JSON 文件失败或超出 16 MiB")
	}
	return value, version, httpx.LegacyStoreType, nil
}

func (s Service) readImportLibraryObject(r *http.Request, bucket, key string) ([]byte, error) {
	ctx := r.Context()
	store := s.Store
	if store.IsNative() && s.AuthorizeLibraryRead != nil {
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		ok, err := s.AuthorizeLibraryRead(r, tx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, contract.ModelError("当前环境尚未授予此文件权限")
		}
		store = store.WithTx(tx)
	}
	return store.GetLimited(ctx, bucket, key, 16<<20)
}
