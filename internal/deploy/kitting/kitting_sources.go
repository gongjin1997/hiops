package kitting

import (
	"context"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func (s Service) openKitMount(version string) (*os.Root, error) {
	if s.KittingKitRoot == "" {
		return nil, contract.ModelError("当前实例未配置齐套挂载目录")
	}
	source, err := os.OpenRoot(s.KittingKitRoot)
	if err != nil {
		return nil, contract.ModelError("无法读取齐套挂载目录")
	}
	defer source.Close()
	release, err := source.OpenRoot(version)
	if err != nil {
		return nil, contract.ModelError("齐套挂载目录中不存在所选齐套版本目录")
	}
	return release, nil
}

func (s Service) readKitMount(app, version string) (kittingCatalog, error) {
	catalog := newKittingCatalog()
	root, err := s.openKitMount(version)
	if err != nil {
		return catalog, err
	}
	defer root.Close()
	count, total := 0, 0
	err = fs.WalkDir(root.FS(), "templates", func(name string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return contract.ModelError("读取齐套挂载目录失败")
		}
		if item.IsDir() {
			if name == "templates/package" || name == "templates/iac" {
				return fs.SkipDir
			}
			count++
			if count > maxKittingObjects {
				return contract.ModelError("齐套制品目录过多")
			}
			return nil
		}
		if !item.Type().IsRegular() || path.Ext(name) != ".json" {
			return nil
		}
		count++
		if count > maxKittingObjects || total >= maxKittingTransfer {
			return contract.ModelError("齐套制品数量或大小超过限制")
		}
		raw, err := readKitRegularFile(root, name, min(16<<20, int64(maxKittingTransfer-total)))
		if err != nil {
			return contract.ModelError("读取齐套挂载模板 JSON 失败")
		}
		total += len(raw)
		doc, err := contract.DecodeDocument(raw)
		if err != nil {
			return contract.ModelError("齐套模板 JSON 无效")
		}
		if doc.String("appId") != app {
			return nil
		}
		return catalog.addKittingDocument(doc, app, true)
	})
	return catalog, err
}

func readKitRegularFile(root *os.Root, name string, limit int64) ([]byte, error) {
	meta, err := root.Lstat(name)
	if err != nil || !meta.Mode().IsRegular() || meta.Size() > limit {
		return nil, contract.ModelError("齐套制品文件无效或过大")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, contract.ModelError("齐套制品文件过大")
	}
	return data, nil
}

// kittingThirdPrefix scopes the optional original prefixPath to the selected
// version within the administrator-configured kit mount.
func (s Service) kittingThirdPrefix(version, storage, prefix string) (string, error) {
	if err := validateKittingVersion(version); err != nil {
		return "", err
	}
	if prefix == "" {
		return "", nil
	}
	if storage != httpx.LegacyStorageTypeMount && storage != recordformat.V1().Reference.Mount || s.KittingKitRoot == "" || strings.ContainsAny(prefix, "\\:\x00\r\n") {
		return "", contract.ModelError("第三方目录必须位于当前齐套挂载版本")
	}
	candidate := prefix
	if filepath.IsAbs(candidate) {
		rel, err := filepath.Rel(filepath.Join(s.KittingKitRoot, version), candidate)
		if err != nil {
			return "", contract.ModelError("第三方目录必须位于当前齐套挂载版本")
		}
		candidate = filepath.ToSlash(rel)
	} else {
		candidate = strings.TrimPrefix(filepath.ToSlash(candidate), version+"/")
	}
	if candidate == "." || candidate == version {
		return "", nil
	}
	if !fs.ValidPath(candidate) || len(candidate) > 1024 {
		return "", contract.ModelError("第三方目录必须位于当前齐套挂载版本")
	}
	return candidate, nil
}

func (s Service) kittingPackageFiles(ctx context.Context, version, storage, thirdPrefix string, models map[string]contract.Document) (attachment.TemplateFile, error) {
	if err := validateKittingVersion(version); err != nil {
		return attachment.TemplateFile{}, err
	}
	if storage != httpx.LegacyStorageTypeMount && storage != recordformat.V1().Reference.Mount && storage != "s3" && storage != httpx.LegacyStoreType && storage != recordformat.V1().Reference.Storage && storage != "" {
		return attachment.TemplateFile{}, contract.ModelError("当前实例未配置所选齐套制品来源")
	}
	files := attachment.TemplateFile{Files: map[string][]byte{}}
	total := 0
	var root *os.Root
	var bucket string
	defer func() {
		if root != nil {
			_ = root.Close()
		}
	}()
	for _, model := range models {
		for _, step := range model.Objects("steps") {
			field := contract.AttachmentField(step)
			if field == "" {
				continue
			}
			key := strings.TrimPrefix(step.String("kittingFile"), "/")
			dir := "templates/package/"
			var digest string
			var size int64
			if key == "" {
				ref := step.String(field)
				thirdParty, explicit := strings.CutPrefix(ref, "third_party:")
				if explicit {
					dir, key = "third_party/", strings.TrimPrefix(thirdParty, "/")
					key = strings.TrimPrefix(key, "third_party/")
				} else if strings.HasPrefix(ref, "S3File:") || strings.Contains(ref, ":S3File:") {
					object, hash, length, err := attachment.ParseJSONBundleAttachment(ref)
					if err != nil {
						return attachment.TemplateFile{}, err
					}
					object = strings.TrimPrefix(object, "/")
					object = strings.TrimPrefix(object, version+"/")
					switch {
					case strings.HasPrefix(object, "templates/package/"):
						key = strings.TrimPrefix(object, "templates/package/")
					case strings.HasPrefix(object, "third_party/"):
						dir, key = "third_party/", strings.TrimPrefix(object, "third_party/")
					default:
						continue
					}
					digest, size = hash, length
				} else {
					continue
				}
			}
			if !validKittingFileKey(key) {
				return attachment.TemplateFile{}, contract.ModelError("齐套附件路径无效")
			}
			entry := dir + key
			if _, exists := files.Files[entry]; !exists {
				limit := int64(maxKittingTransfer - total)
				if limit < 1 || len(files.Files) >= maxKittingObjects {
					return attachment.TemplateFile{}, contract.ModelError("齐套附件数量或大小超过限制")
				}
				var raw []byte
				var err error
				if storage == httpx.LegacyStorageTypeMount || storage == recordformat.V1().Reference.Mount {
					if root == nil {
						root, err = s.openKitMount(version)
						if err != nil {
							return attachment.TemplateFile{}, err
						}
					}
					source := entry
					if dir == "third_party/" && thirdPrefix != "" {
						source = thirdPrefix + "/" + entry
					}
					raw, err = readKitRegularFile(root, source, min(limit, int64(contract.MaxArchive)))
				} else {
					if bucket == "" {
						bucket, err = runconfig.New(s.Service).KittingSourceBucket(ctx)
						if err != nil {
							return attachment.TemplateFile{}, err
						}
					}
					raw, err = s.Store.GetLimited(ctx, bucket, version+"/"+entry, min(limit, int64(contract.MaxArchive)))
					if err != nil && dir == "third_party/" && attachment.IsMissingBundleObject(err) {
						// Older object storage releases placed third_party at the root of the dedicated
						// release bucket. Keep the fallback in that same configured bucket.
						raw, err = s.Store.GetLimited(ctx, bucket, entry, min(limit, int64(contract.MaxArchive)))
					}
				}
				if err != nil || len(raw) == 0 {
					return attachment.TemplateFile{}, contract.ModelError(fmt.Sprintf("无法读取齐套附件 %s", path.Base(key)))
				}
				total += len(raw)
				files.Files[entry] = raw
			}
			if !attachment.ValidBundleAttachmentBytes(files.Files[entry], digest, size) {
				return attachment.TemplateFile{}, contract.ModelError("齐套附件摘要或长度不一致")
			}
			step[field] = entry
			if field == "sqlFile" && (storage == httpx.LegacyStorageTypeMount || storage == recordformat.V1().Reference.Mount) {
				step["storageType"] = httpx.LegacyStorageTypeMount
			}
		}
	}
	return files, nil
}

func validKittingFileKey(key string) bool {
	return fs.ValidPath(key) && key != "." && len(key) <= 1024 && !strings.ContainsAny(key, "\\:\x00\r\n")
}
