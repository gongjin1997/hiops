package deploy

import (
	"context"
	"fmt"
	"hiops/internal/httpx"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func (s service) kittingSourceBucket(ctx context.Context) (string, error) {
	if s.kittingBucket != "" {
		return s.kittingBucket, nil
	}
	value, err := s.releaseSetting(ctx, s.db, "kittingBucket")
	if err != nil {
		return "", err
	}
	if value == "" {
		return s.store.DefaultBucket, nil
	}
	if !groupKey.MatchString(value) || len(value) > 64 || value == "." || value == ".." {
		return "", modelError("齐套字典的对象存储桶无效")
	}
	return value, nil
}

func (s service) openKitMount(version string) (*os.Root, error) {
	if s.kittingKitRoot == "" {
		return nil, modelError("当前实例未配置齐套挂载目录")
	}
	source, err := os.OpenRoot(s.kittingKitRoot)
	if err != nil {
		return nil, modelError("无法读取齐套挂载目录")
	}
	defer source.Close()
	release, err := source.OpenRoot(version)
	if err != nil {
		return nil, modelError("齐套挂载目录中不存在所选齐套版本目录")
	}
	return release, nil
}

func (s service) readKitMount(app, version string) (kittingCatalog, error) {
	catalog := newKittingCatalog()
	root, err := s.openKitMount(version)
	if err != nil {
		return catalog, err
	}
	defer root.Close()
	count, total := 0, 0
	err = fs.WalkDir(root.FS(), "templates", func(name string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return modelError("读取齐套挂载目录失败")
		}
		if item.IsDir() {
			if name == "templates/package" || name == "templates/iac" {
				return fs.SkipDir
			}
			count++
			if count > maxKittingObjects {
				return modelError("齐套制品目录过多")
			}
			return nil
		}
		if !item.Type().IsRegular() || path.Ext(name) != ".json" {
			return nil
		}
		count++
		if count > maxKittingObjects || total >= maxKittingTransfer {
			return modelError("齐套制品数量或大小超过限制")
		}
		raw, err := readKitRegularFile(root, name, min(16<<20, int64(maxKittingTransfer-total)))
		if err != nil {
			return modelError("读取齐套挂载模板 JSON 失败")
		}
		total += len(raw)
		doc, err := decodeDocument(raw)
		if err != nil {
			return modelError("齐套模板 JSON 无效")
		}
		if doc.string("appId") != app {
			return nil
		}
		return catalog.addKittingDocument(doc, app, true)
	})
	return catalog, err
}

func readKitRegularFile(root *os.Root, name string, limit int64) ([]byte, error) {
	meta, err := root.Lstat(name)
	if err != nil || !meta.Mode().IsRegular() || meta.Size() > limit {
		return nil, modelError("齐套制品文件无效或过大")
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
		return nil, modelError("齐套制品文件过大")
	}
	return data, nil
}

// kittingThirdPrefix scopes the optional original prefixPath to the selected
// version within the administrator-configured kit mount.
func (s service) kittingThirdPrefix(version, storage, prefix string) (string, error) {
	if err := validateKittingVersion(version); err != nil {
		return "", err
	}
	if prefix == "" {
		return "", nil
	}
	if storage != httpx.LegacyStorageTypeMount || s.kittingKitRoot == "" || strings.ContainsAny(prefix, "\\:\x00\r\n") {
		return "", modelError("第三方目录必须位于当前齐套挂载版本")
	}
	candidate := prefix
	if filepath.IsAbs(candidate) {
		rel, err := filepath.Rel(filepath.Join(s.kittingKitRoot, version), candidate)
		if err != nil {
			return "", modelError("第三方目录必须位于当前齐套挂载版本")
		}
		candidate = filepath.ToSlash(rel)
	} else {
		candidate = strings.TrimPrefix(filepath.ToSlash(candidate), version+"/")
	}
	if candidate == "." || candidate == version {
		return "", nil
	}
	if !fs.ValidPath(candidate) || len(candidate) > 1024 {
		return "", modelError("第三方目录必须位于当前齐套挂载版本")
	}
	return candidate, nil
}

func (s service) kittingPackageFiles(ctx context.Context, version, storage, thirdPrefix string, models map[string]document) (templateFile, error) {
	if err := validateKittingVersion(version); err != nil {
		return templateFile{}, err
	}
	if storage != httpx.LegacyStorageTypeMount && storage != "s3" && storage != httpx.LegacyStoreType && storage != "" {
		return templateFile{}, modelError("当前实例未配置所选齐套制品来源")
	}
	files := templateFile{files: map[string][]byte{}}
	total := 0
	var root *os.Root
	var bucket string
	defer func() {
		if root != nil {
			_ = root.Close()
		}
	}()
	for _, model := range models {
		for _, step := range model.objects("steps") {
			field := attachmentField(step)
			if field == "" {
				continue
			}
			key := strings.TrimPrefix(step.string("kittingFile"), "/")
			dir := "templates/package/"
			var digest string
			var size int64
			if key == "" {
				ref := step.string(field)
				thirdParty, explicit := strings.CutPrefix(ref, "third_party:")
				if explicit {
					dir, key = "third_party/", strings.TrimPrefix(thirdParty, "/")
					key = strings.TrimPrefix(key, "third_party/")
				} else if strings.HasPrefix(ref, "S3File:") || strings.Contains(ref, ":S3File:") {
					object, hash, length, err := parseJSONBundleAttachment(ref)
					if err != nil {
						return templateFile{}, err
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
				return templateFile{}, modelError("齐套附件路径无效")
			}
			entry := dir + key
			if _, exists := files.files[entry]; !exists {
				limit := int64(maxKittingTransfer - total)
				if limit < 1 || len(files.files) >= maxKittingObjects {
					return templateFile{}, modelError("齐套附件数量或大小超过限制")
				}
				var raw []byte
				var err error
				if storage == httpx.LegacyStorageTypeMount {
					if root == nil {
						root, err = s.openKitMount(version)
						if err != nil {
							return templateFile{}, err
						}
					}
					source := entry
					if dir == "third_party/" && thirdPrefix != "" {
						source = thirdPrefix + "/" + entry
					}
					raw, err = readKitRegularFile(root, source, min(limit, int64(maxArchive)))
				} else {
					if bucket == "" {
						bucket, err = s.kittingSourceBucket(ctx)
						if err != nil {
							return templateFile{}, err
						}
					}
					raw, err = s.store.GetLimited(ctx, bucket, version+"/"+entry, min(limit, int64(maxArchive)))
					if err != nil && dir == "third_party/" && isMissingBundleObject(err) {
						// Older object storage releases placed third_party at the root of the dedicated
						// release bucket. Keep the fallback in that same configured bucket.
						raw, err = s.store.GetLimited(ctx, bucket, entry, min(limit, int64(maxArchive)))
					}
				}
				if err != nil || len(raw) == 0 {
					return templateFile{}, modelError(fmt.Sprintf("无法读取齐套附件 %s", path.Base(key)))
				}
				total += len(raw)
				files.files[entry] = raw
			}
			if !validBundleAttachmentBytes(files.files[entry], digest, size) {
				return templateFile{}, modelError("齐套附件摘要或长度不一致")
			}
			step[field] = entry
			if field == "sqlFile" && storage == httpx.LegacyStorageTypeMount {
				step["storageType"] = httpx.LegacyStorageTypeMount
			}
		}
	}
	return files, nil
}

func validKittingFileKey(key string) bool {
	return fs.ValidPath(key) && key != "." && len(key) <= 1024 && !strings.ContainsAny(key, "\\:\x00\r\n")
}
