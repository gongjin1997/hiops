package legacyappmodel

import (
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
)

func (s service) downloadObjectAttachment(r *http.Request, in document) (reply, error) {
	source := in.string("sourceFilePath")
	if source == "" {
		return reply{}, modelError("源文件路径参数不能为空!")
	}
	size, digest, provider, key, valid := parseRuntimeAttachment(source)
	if !valid {
		return reply{}, modelError("源文件路径、文件大小或 MD5 格式无效")
	}
	app := appID(r)
	if !appAttachmentKey(app, key) {
		return reply{}, modelError("制品不属于当前应用")
	}
	var content []byte
	var err error
	if s.provider != nil && s.provider.cloudRuntime != nil && s.provider.cloudRuntime.catalog.AttachmentDownloadKey != "" {
		content, err = s.downloadRuntimeAttachment(r, app, key, size)
	} else if provider == "CloudDragon" {
		return reply{}, modelError("未配置 CloudDragon 制品提供方")
	} else {
		if !s.store.Configured() || s.store.DefaultBucket == "" {
			return reply{}, modelError("未配置应用部署对象存储")
		}
		content, err = s.store.GetLimited(r.Context(), "", key, size)
	}
	if err != nil {
		return reply{}, modelError("制品读取失败或超过声明大小")
	}
	if int64(len(content)) != size || !strings.EqualFold(digest, fmt.Sprintf("%x", md5.Sum(content))) {
		return reply{}, modelError("对象存储附件的大小或 MD5 不匹配")
	}
	ref := fmt.Sprintf("LiveOpsFile:%x", sha256.Sum256([]byte(app+"\x00"+key+"\x00"+fmt.Sprintf("%x", sha256.Sum256(content)))))
	tx, err := s.lockWrites(r.Context())
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	_, err = findDocument(r.Context(), tx, attachmentFamily, ref, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		err = saveDocument(r.Context(), tx, attachmentFamily, ref, document{
			"appId": app, "name": archiveFilename(path.Base(key)), "content": content,
		})
	}
	if err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "file.download.object", ref)
	return reply{Code: "200", Fields: document{
		"sourceFilePath": key, "fileSize": size, "fileMd5": digest, "targetPath": ref,
	}}, nil
}

func appAttachmentKey(app, key string) bool {
	if !groupKey.MatchString(app) || app == "." || app == ".." || key == "" || len(key) > 1024 ||
		path.Clean(key) != key || strings.HasPrefix(key, "/") || strings.ContainsAny(key, ":\\\x00\r\n") {
		return false
	}
	if strings.HasPrefix(key, app+"/") {
		return true
	}
	parts := strings.Split(key, "/")
	if len(parts) == 5 && parts[0] == "hcsVmRelease" && parts[2] == app && parts[3] == "files" {
		return true
	}
	if len(parts) != 5 && len(parts) != 6 || parts[0] != "hcsVmRelease" {
		return false
	}
	return parts[len(parts)-4] == app && parts[len(parts)-3] == "templates" && parts[len(parts)-2] == "files"
}
