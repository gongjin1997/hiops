package legacyappmodel

import (
	"context"
	"crypto/md5"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
)

const maxObjectListTransfer = 64 << 20

func (s service) queryObjectAttachments(r *http.Request, in document) (reply, error) {
	if in.string("pageNum") == "" || in.string("pageNum") == "0" {
		in["pageNum"] = "1"
	}
	if in.string("pageSize") == "" || in.string("pageSize") == "0" {
		in["pageSize"] = "10"
	}
	page, size, err := pagination(in)
	if err != nil || size > 100 {
		return reply{}, modelError("附件查询的分页参数无效")
	}
	app := appID(r)
	if !groupKey.MatchString(app) || app == "." || app == ".." {
		return reply{}, modelError("当前应用标识无效")
	}
	source := in.string("source")
	if s.provider != nil && s.provider.cloudRuntime != nil && s.provider.cloudRuntime.catalog.AttachmentListKey != "" &&
		(source == "" || source == "CloudDragon" || source == "S3File") {
		return s.queryRuntimeAttachments(r, in, app, source, page, size)
	}
	if !s.store.Configured() || s.store.DefaultBucket == "" {
		return reply{}, modelError("未配置应用部署对象存储")
	}
	if source == "CloudDragon" {
		return reply{}, modelError("未配置 CloudDragon 制品提供方")
	}
	dir := app + "/"
	if source != "" && source != "S3File" {
		if !groupKey.MatchString(source) || source == "." || source == ".." || len(source) > 64 {
			return reply{}, modelError("文件来源无效")
		}
		dir += source + "/"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	keys, err := s.attachmentObjectKeys(ctx, app, dir, fieldAlias(in, "fileName", "name"))
	if err != nil {
		return reply{}, err
	}
	total := int64(len(keys))
	first := min((page-1)*size, total)
	end := min(first+size, total)
	items := make([]document, 0, end-first)
	remaining := int64(maxObjectListTransfer)
	for _, key := range keys[first:end] {
		if remaining < 1 {
			return reply{}, modelError("本页附件校验超过大小限制，请缩小页大小")
		}
		raw, err := s.store.GetLimited(ctx, "", key, min(remaining, int64(maxArchive)))
		if err != nil {
			return reply{}, modelError("无法读取制品供下载校验，请缩小页大小或更新制品")
		}
		remaining -= int64(len(raw))
		hash := fmt.Sprintf("%x", md5.Sum(raw))
		ref := fmt.Sprintf("%d:%s:S3File:%s", len(raw), hash, key)
		name := path.Base(key)
		items = append(items, document{
			"fileId": key, "fileName": name, "name": name,
			"filePath": ref, "sourceFilePath": ref, "fileSize": len(raw), "fileMd5": hash, "source": source,
		})
	}
	return reply{Code: "200", Fields: document{
		"pageNum": page, "pageSize": size, "total": total, "data": items,
	}}, nil
}

func (s service) attachmentObjectKeys(ctx context.Context, app, root, name string) ([]string, error) {
	dirs := []string{root}
	keys := []string{}
	count := 0
	for len(dirs) > 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := s.store.ListDirectory(ctx, "", dir)
		if err != nil {
			return nil, modelError("读取对象存储制品目录失败")
		}
		for _, entry := range entries {
			count++
			if count > 10000 {
				return nil, modelError("制品目录超过数量限制，请选择具体来源")
			}
			key := strings.TrimSuffix(entry.Key, "/")
			if !strings.HasPrefix(entry.Key, dir) || !appAttachmentKey(app, key) {
				return nil, modelError("对象存储返回了无效制品路径")
			}
			if entry.Folder {
				dirs = append(dirs, entry.Key)
				continue
			}
			if name == "" || strings.Contains(path.Base(key), name) {
				keys = append(keys, key)
			}
		}
	}
	sort.Strings(keys)
	return keys, nil
}
