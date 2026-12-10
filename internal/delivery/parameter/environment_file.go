package parameter

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"hiops/internal/delivery/wire"
)

const environmentFileLimit = 4 << 20

// EnvironmentParameter represents one exported or imported global environment parameter.
type EnvironmentParameter struct {
	AppID       string  `json:"appid"`
	Key         *string `json:"key,omitempty"`
	Value       *string `json:"value,omitempty"`
	Description *string `json:"description,omitempty"`
	Encrypt     *bool   `json:"encrypt,omitempty"`
}

// ParseEnvironmentParameters parses a JSON array of environment parameter records.
func ParseEnvironmentParameters(data []byte) ([]EnvironmentParameter, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, errors.New("参数文件内容不能为空")
	}
	if !strings.HasPrefix(trimmed, "[") {
		return nil, errors.New("参数文件必须为 JSON 数组")
	}
	var parameters []EnvironmentParameter
	if err := json.Unmarshal([]byte(trimmed), &parameters); err != nil {
		return nil, errors.New("参数文件 JSON 格式无效")
	}
	return parameters, nil
}

// ExportEnvironmentParameters exports the current global parameters for app (and ALL)
// from legacy_deploy_parameter_version, revealing encrypted values using opts.CredentialKey.
func ExportEnvironmentParameters(ctx context.Context, db *sql.DB, app string, opts wire.Options) ([]EnvironmentParameter, error) {
	if strings.TrimSpace(app) == "" {
		return nil, errors.New("应用标识不能为空")
	}
	rows, err := db.QueryContext(ctx, `SELECT coalesce(appid,''),key_name,coalesce(key_value,''),coalesce(description,''),coalesce(encrypt_tag,'')
 FROM legacy_deploy_parameter_version
 WHERE parameter_type='global' AND version_tag='last' AND appid IN ($1,'ALL')
 ORDER BY appid,key_name,id`, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EnvironmentParameter, 0)
	for rows.Next() {
		var owner, key, rawVal, desc, encTag string
		if err := rows.Scan(&owner, &key, &rawVal, &desc, &encTag); err != nil {
			return nil, err
		}
		normOwner := owner
		if strings.EqualFold(normOwner, "all") {
			normOwner = "ALL"
		}
		clear := RevealExportValue(rawVal, normOwner, key, opts.CredentialKey)
		enc := encTag == "1"
		entry := EnvironmentParameter{
			AppID:   owner,
			Key:     &key,
			Value:   &clear,
			Encrypt: &enc,
		}
		if desc != "" {
			d := desc
			entry.Description = &d
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

// ImportEnvironmentParameters validates and atomically writes global parameters
// into legacy_deploy_parameter_version for app (and ALL).
func ImportEnvironmentParameters(ctx context.Context, db *sql.DB, r *http.Request, app string, data []byte, opts wire.Options) (int, error) {
	if strings.TrimSpace(app) == "" {
		return 0, errors.New("应用标识不能为空")
	}
	parameters, err := ParseEnvironmentParameters(data)
	if err != nil {
		return 0, err
	}
	if len(parameters) == 0 {
		return 0, nil
	}
	for _, item := range parameters {
		if item.AppID != app && !strings.EqualFold(item.AppID, "all") {
			return 0, errors.New("全局变量所属应用与当前应用不匹配")
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, item := range parameters {
		owner := item.AppID
		if strings.EqualFold(owner, "all") {
			owner = "ALL"
		}
		key := ""
		if item.Key != nil {
			key = *item.Key
		}
		val := ""
		if item.Value != nil {
			val = *item.Value
		}
		clear := RevealExportValue(val, owner, key, opts.CredentialKey)
		out, err := RestoreGlobalParameter(tx, r, owner, key, clear, item.Description, item.Encrypt, opts)
		if err != nil {
			return 0, err
		}
		if out.Code != "200" {
			return 0, errors.New(out.Message)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(parameters), nil
}

func readLimitedEnvironmentFile(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, environmentFileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > environmentFileLimit {
		return nil, errors.New("环境参数文件过大")
	}
	return data, nil
}

// ImportEnvironmentParametersUpload reads a multipart "file" upload and imports it.
func ImportEnvironmentParametersUpload(ctx context.Context, db *sql.DB, r *http.Request, app string, opts wire.Options) (int, error) {
	if r.ContentLength > (environmentFileLimit + 32768) {
		return 0, errors.New("环境参数文件过大")
	}
	part, err := r.MultipartReader()
	if err != nil {
		return 0, errors.New("上传文件为空")
	}
	for {
		field, err := part.NextPart()
		if err != nil {
			return 0, errors.New("上传文件为空")
		}
		if field.FormName() != "file" || field.FileName() == "" {
			_ = field.Close()
			continue
		}
		data, err := readLimitedEnvironmentFile(field)
		_ = field.Close()
		if err != nil {
			return 0, err
		}
		return ImportEnvironmentParameters(ctx, db, r, app, data, opts)
	}
}

// ImportEnvironmentParametersObject reads an environment parameter JSON file from object storage and imports it.
func ImportEnvironmentParametersObject(ctx context.Context, db *sql.DB, r *http.Request, app, bucket, filePath string, opts wire.Options) (int, error) {
	if strings.TrimSpace(filePath) == "" {
		return 0, errors.New("对象路径不能为空")
	}
	if strings.ContainsAny(filePath, "\\\x00\r\n") {
		return 0, errors.New("对象路径无效")
	}
	for _, segment := range strings.Split(filePath, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return 0, errors.New("对象路径无效")
		}
	}
	storage := opts.Storage
	if storage.DefaultBucket == "" || (bucket != "" && bucket != storage.DefaultBucket) {
		return 0, errors.New("对象存储桶未配置或不在授权范围")
	}
	content, err := storage.GetWithLimit(ctx, storage.DefaultBucket, filePath, environmentFileLimit)
	if err != nil {
		return 0, errors.New("读取对象存储参数文件失败")
	}
	return ImportEnvironmentParameters(ctx, db, r, app, content, opts)
}
