package attachment

import (
	"context"
	"crypto/md5"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
)

const maxObjectListTransfer = 64 << 20

func (s Service) queryObjectAttachments(r *http.Request, in contract.Document) (contract.Reply, error) {
	if in.String("pageNum") == "" || in.String("pageNum") == "0" {
		in["pageNum"] = "1"
	}
	if in.String("pageSize") == "" || in.String("pageSize") == "0" {
		in["pageSize"] = "10"
	}
	page, size, err := contract.Pagination(in)
	if err != nil || size > 100 {
		return contract.Reply{}, contract.ModelError("附件查询的分页参数无效")
	}
	app := contract.AppID(r)
	if !contract.GroupKey.MatchString(app) || app == "." || app == ".." {
		return contract.Reply{}, contract.ModelError("当前应用标识无效")
	}
	source := strings.TrimSpace(in.String("source"))
	s.Store = s.Store.Resolve(r.Context())
	if !s.Store.Configured() || s.Store.DefaultBucket == "" {
		return contract.Reply{}, contract.ModelError("未配置应用部署对象存储")
	}
	if strings.EqualFold(source, httpx.LegacyExternalArtifactSource) || strings.EqualFold(source, recordformat.V1().Reference.ArtifactSource) {
		return contract.Reply{}, contract.ModelError("已移除外部制品库来源，仅支持对象存储、本地存储与手工上传")
	}
	dir := app + "/"
	switch source {
	case "", "S3File":
	case "Local", "ManualUpload", "ops", "tfs":
		dir += source + "/"
	default:
		return contract.Reply{}, contract.ModelError("文件来源无效，仅支持对象存储、本地存储或手工上传")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	keys, err := s.attachmentObjectKeys(ctx, app, dir, contract.FieldAlias(in, "fileName", "name"))
	if err != nil {
		return contract.Reply{}, err
	}
	total := int64(len(keys))
	first := min((page-1)*size, total)
	end := min(first+size, total)
	items := make([]contract.Document, 0, end-first)
	remaining := int64(maxObjectListTransfer)
	for _, key := range keys[first:end] {
		if remaining < 1 {
			return contract.Reply{}, contract.ModelError("本页附件校验超过大小限制，请缩小页大小")
		}
		raw, err := s.Store.GetLimited(ctx, "", key, min(remaining, int64(contract.MaxArchive)))
		if err != nil {
			return contract.Reply{}, contract.ModelError("无法读取制品供下载校验，请缩小页大小或更新制品")
		}
		remaining -= int64(len(raw))
		hash := fmt.Sprintf("%x", md5.Sum(raw))
		ref := fmt.Sprintf("%d:%s:S3File:%s", len(raw), hash, key)
		name := path.Base(key)
		items = append(items, contract.Document{
			"fileId": key, "fileName": name, "name": name,
			"filePath": ref, "sourceFilePath": ref, "fileSize": len(raw), "fileMd5": hash, "source": source,
		})
	}
	return contract.Reply{Code: "200", Fields: contract.Document{
		"pageNum": page, "pageSize": size, "total": total, "data": items,
	}}, nil
}

func (s Service) attachmentObjectKeys(ctx context.Context, app, root, name string) ([]string, error) {
	dirs := []string{root}
	keys := []string{}
	count := 0
	for len(dirs) > 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := s.Store.ListDirectory(ctx, "", dir)
		if err != nil {
			return nil, contract.ModelError("读取对象存储制品目录失败")
		}
		for _, entry := range entries {
			count++
			if count > 10000 {
				return nil, contract.ModelError("制品目录超过数量限制，请选择具体来源")
			}
			key := strings.TrimSuffix(entry.Key, "/")
			if !strings.HasPrefix(entry.Key, dir) || !appAttachmentKey(app, key) {
				return nil, contract.ModelError("对象存储返回了无效制品路径")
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
