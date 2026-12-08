package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path"
	"strings"

	"hiops/internal/objectstore"
	"hiops/internal/store"
)

type saltStackConfigRegistration struct {
	ConfigID string `json:"configId"`
	Target   string `json:"target"`
	SHA256   string `json:"sha256"`
}

func (entry saltStackConfigRegistration) valid() bool {
	digest, err := hex.DecodeString(entry.SHA256)
	return validCloudComputeID(entry.ConfigID) && path.IsAbs(entry.Target) && entry.Target != "/" &&
		path.Clean(entry.Target) == entry.Target && !strings.ContainsAny(entry.Target, "\r\n\x00") &&
		err == nil && len(digest) == sha256.Size && entry.SHA256 == strings.ToLower(entry.SHA256)
}

func (s service) prepareStackConfig(ctx context.Context, app, directory, selector string, approved saltStackConfigRegistration) (document, error) {
	fields := strings.Fields(selector)
	if len(fields) != 2 || !validCloudComputeID(fields[1]) || fields[1] == "." || fields[1] == ".." ||
		fields[0] != approved.ConfigID || !path.IsAbs(directory) || path.Join(directory, fields[1]) != approved.Target {
		return nil, modelError("堆栈配置和远程目标与登记不一致")
	}
	var fileName string
	var version int
	var sealed []byte
	err := s.db.QueryRowContext(ctx, "SELECT f.file_name,f.current_version,r.contents FROM "+store.LegacyTablePrefix+"config_file f"+
		" JOIN "+store.LegacyTablePrefix+"config_revision r ON r.file_id=f.id AND r.revision=f.current_version"+
		" WHERE f.id=$1 AND f.appid=$2", approved.ConfigID, app).Scan(&fileName, &version, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, modelError("当前应用的配置或版本不可访问")
	}
	if err != nil {
		return nil, err
	}
	if !validCloudComputeID(fileName) || fileName == "." || fileName == ".." {
		return nil, modelError("配置文件名称无效")
	}
	body, err := objectstore.OpenCredential(s.credentialKey, "config/"+approved.ConfigID, sealed)
	if err != nil {
		return nil, modelError("配置版本无法读取")
	}
	digest := sha256.Sum256([]byte(body))
	if hex.EncodeToString(digest[:]) != approved.SHA256 {
		return nil, modelError("配置当前版本与已登记内容校验值不同")
	}
	return document{"id": approved.ConfigID, "name": fileName, "content": body, "target": approved.Target, "version": version}, nil
}
