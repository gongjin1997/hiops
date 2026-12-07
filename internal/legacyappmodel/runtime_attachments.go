package legacyappmodel

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

func parseRuntimeAttachment(raw string) (int64, string, string, string, bool) {
	sizeText, rest, split := strings.Cut(raw, ":")
	hash, location, withHash := strings.Cut(rest, ":")
	provider, key, withKey := strings.Cut(location, ":")
	size, countErr := strconv.ParseInt(sizeText, 10, 64)
	_, digestErr := hex.DecodeString(hash)
	valid := split && withHash && withKey && countErr == nil && size > 0 && size <= maxArchive &&
		len(hash) == 32 && digestErr == nil && (provider == "S3File" || provider == "CloudDragon")
	return size, hash, provider, key, valid
}

func (s service) queryRuntimeAttachments(r *http.Request, in document, app, source string, page, size int64) (reply, error) {
	c := s.provider.cloudRuntime
	bucket := c.catalog.AttachmentBucket
	if bucket == "" {
		bucket = s.store.DefaultBucket
	}
	if !validCloudComputeID(bucket) {
		return reply{}, modelError("未配置应用部署制品桶")
	}
	headers := map[string]string{
		"pageNum": strconv.FormatInt(page, 10), "pageSize": strconv.FormatInt(size, 10), "bucketName": bucket,
	}
	if source != "" {
		headers["source"] = source
	}
	data, err := c.attachmentRuntimeRequest(r, app, c.catalog.AttachmentListKey, headers, nil)
	if err != nil {
		return reply{}, err
	}
	if data.string("status") != "0000" {
		return reply{}, modelError("制品目录提供方未确认查询")
	}
	total, err := strconv.Atoi(data.string("total"))
	if err != nil || total < 0 {
		return reply{}, modelError("制品目录响应缺少有效记录数")
	}
	items := []document{}
	nameFilter := fieldAlias(in, "fileName", "name")
	for _, listed := range data.objects("list") {
		ref := fieldAlias(listed, "sourceFilePath", "filePath")
		if _, _, _, _, found := parseRuntimeAttachment(ref); !found {
			loc := ref
			if loc == "" {
				loc = fieldAlias(listed, "fileId", "key")
			}
			provider := listed.string("source")
			if provider == "" {
				provider = source
			}
			ref = fmt.Sprintf("%s:%s:%s:%s", listed.string("fileSize"), listed.string("fileMd5"), provider, loc)
		}
		count, digest, provider, key, valid := parseRuntimeAttachment(ref)
		if !valid || !appAttachmentKey(app, key) || source != "" && source != provider {
			continue
		}
		name := archiveFilename(path.Base(key))
		if nameFilter != "" && !strings.Contains(name, nameFilter) {
			continue
		}
		items = append(items, document{"fileId": key, "fileName": name, "name": name,
			"filePath": ref, "sourceFilePath": ref, "fileSize": count, "fileMd5": digest, "source": provider})
	}
	return reply{Code: "200", Fields: document{"pageNum": page, "pageSize": size, "total": total, "data": items}}, nil
}

func (s service) downloadRuntimeAttachment(r *http.Request, app, key string, size int64) ([]byte, error) {
	c := s.provider.cloudRuntime
	bucket := c.catalog.AttachmentBucket
	if bucket == "" {
		bucket = s.store.DefaultBucket
	}
	if !validCloudComputeID(bucket) {
		return nil, modelError("未配置应用部署制品桶")
	}
	data, err := c.attachmentRuntimeRequest(r, app, c.catalog.AttachmentDownloadKey, nil,
		document{"s3FilePath": key, "bucketName": bucket})
	if err != nil {
		return nil, err
	}
	if data.string("code") != "200" {
		return nil, modelError("制品下载未获提供方确认")
	}
	target := data.string("data")
	if filepath.IsAbs(target) {
		target, err = filepath.Rel(c.catalog.AttachmentRoot, target)
		if err != nil {
			return nil, err
		}
	}
	if !filepath.IsLocal(target) || filepath.Clean(target) != target || strings.ContainsAny(target, "\x00\r\n") ||
		!strings.HasPrefix(target, app+string(filepath.Separator)) {
		return nil, modelError("制品下载路径不在已登记的共享目录")
	}
	root, err := os.OpenRoot(c.catalog.AttachmentRoot)
	if err != nil {
		return nil, modelError("无法读取制品共享目录")
	}
	defer root.Close()
	dir, err := root.Lstat(app)
	if err != nil || !dir.IsDir() {
		return nil, modelError("无法读取当前应用的下载目录")
	}
	scope, err := root.OpenRoot(app)
	if err != nil {
		return nil, modelError("无法读取当前应用的下载目录")
	}
	defer scope.Close()
	local := strings.TrimPrefix(target, app+string(filepath.Separator))
	stat, err := scope.Stat(local)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() != size {
		return nil, modelError("下载制品文件与声明大小不一致")
	}
	file, err := scope.Open(local)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, size+1))
}

func (c *CloudRuntime) attachmentRuntimeRequest(r *http.Request, app, operation string, headers map[string]string, body document) (document, error) {
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, c.endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, modelError("原运行时制品请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", app)
	req.Header.Set("userid", r.Header.Get("userid"))
	req.Header.Set("appkey", operation)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, modelError("原运行时制品提供方不可用")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, modelError("原运行时制品提供方拒绝请求")
	}
	payload, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(payload) > 2<<20 {
		return nil, modelError("原运行时制品回执无效")
	}
	result, err := decodeDocument(payload)
	if err != nil || result.string("code") != "200" || objectField(result, "data") == nil {
		return nil, modelError("原运行时制品提供方未确认请求")
	}
	return objectField(result, "data"), nil
}
