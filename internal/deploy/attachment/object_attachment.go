package attachment

import (
	"crypto/md5"
	"crypto/sha256"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"net/http"
	"path"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func (s Service) downloadObjectAttachment(r *http.Request, in contract.Document) (contract.Reply, error) {
	source := in.String("sourceFilePath")
	if source == "" {
		return contract.Reply{}, contract.ModelError("源文件路径参数不能为空!")
	}
	size, digest, _, key, valid := runconfig.ParseRuntimeAttachment(source)
	if !valid {
		return contract.Reply{}, contract.ModelError("源文件路径、文件大小或 MD5 格式无效")
	}
	app := contract.AppID(r)
	if !appAttachmentKey(app, key) {
		return contract.Reply{}, contract.ModelError("制品不属于当前应用")
	}
	var content []byte
	var err error
	store := s.Store.Resolve(r.Context())
	if !store.Configured() || store.DefaultBucket == "" {
		return contract.Reply{}, contract.ModelError("未配置应用部署对象存储")
	}
	content, err = store.GetLimited(r.Context(), "", key, size)
	if err != nil {
		return contract.Reply{}, contract.ModelError("制品读取失败或超过声明大小")
	}
	if int64(len(content)) != size || !strings.EqualFold(digest, fmt.Sprintf("%x", md5.Sum(content))) {
		return contract.Reply{}, contract.ModelError("对象存储附件的大小或 MD5 不匹配")
	}
	ref := fmt.Sprintf(httpx.LegacyFileScheme+"%x", sha256.Sum256([]byte(app+"\x00"+key+"\x00"+fmt.Sprintf("%x", sha256.Sum256(content)))))
	tx, err := s.LockWrites(r.Context())
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	exists, err := contract.TemplateAttachmentExists(r.Context(), tx, ref, app)
	if err == nil && !exists {
		err = contract.SaveTemplateAttachment(r.Context(), tx, app, ref, contract.ArchiveFilename(path.Base(key)), content, r.Header.Get("userid"))
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "file.download.object", ref)
	return contract.Reply{Code: "200", Fields: contract.Document{
		"sourceFilePath": key, "fileSize": size, "fileMd5": digest, "targetPath": ref,
	}}, nil
}

func appAttachmentKey(app, key string) bool {
	if !contract.GroupKey.MatchString(app) || app == "." || app == ".." || key == "" || len(key) > 1024 ||
		path.Clean(key) != key || strings.HasPrefix(key, "/") || strings.ContainsAny(key, ":\\\x00\r\n") {
		return false
	}
	if strings.HasPrefix(key, app+"/") {
		return true
	}
	parts := strings.Split(key, "/")
	if len(parts) == 5 && (parts[0] == httpx.LegacyTemplateReleaseRoot || parts[0] == recordformat.V1().Template.ArchiveRoot) && parts[2] == app && parts[3] == "files" {
		return true
	}
	if len(parts) != 5 && len(parts) != 6 || (parts[0] != httpx.LegacyTemplateReleaseRoot && parts[0] != recordformat.V1().Template.ArchiveRoot) {
		return false
	}
	return parts[len(parts)-4] == app && parts[len(parts)-3] == "templates" && parts[len(parts)-2] == "files"
}
