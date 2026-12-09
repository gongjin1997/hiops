package deploy

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"hiops/internal/httpx"
	"strings"

	"hiops/internal/objectstore"
)

// releaseSetting reuses the original system dictionary and environment-local
// global parameters. The scope is selected by the database connection.
type releaseSettingsReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s service) releaseSetting(ctx context.Context, source releaseSettingsReader, code string) (string, error) {
	var table bool
	if err := source.QueryRowContext(ctx, `SELECT to_regclass('config_dictionaries') IS NOT NULL`).Scan(&table); err != nil || !table {
		return "", err
	}
	var value string
	err := source.QueryRowContext(ctx, `SELECT coalesce(ext_value1,value,'') FROM config_dictionaries WHERE namespace='platform' AND code=$1`, code).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "IAC_PARAM(") {
		return value, nil
	}
	key := strings.TrimSuffix(strings.TrimPrefix(value, "IAC_PARAM("), ")")
	if !strings.HasSuffix(value, ")") || len(key) > 64 || !groupKey.MatchString(key) || key == "." || key == ".." {
		return "", modelError("发布字典的全局配置引用无效")
	}
	var tag string
	err = source.QueryRowContext(ctx, `SELECT coalesce(key_value,''),coalesce(encrypt_tag,'') FROM legacy_deploy_parameter_version
WHERE parameter_type='global' AND version_tag='last' AND appid='ALL' AND key_name=$1
ORDER BY last_updated_time DESC NULLS LAST,id LIMIT 1`, key).Scan(&value, &tag)
	if errors.Is(err, sql.ErrNoRows) {
		return "", modelError("发布字典引用的全局配置不存在")
	}
	if err != nil {
		return "", err
	}
	const protected = httpx.LegacySecretPrefix
	if encoded, ok := strings.CutPrefix(value, protected); ok {
		raw, err := base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return "", modelError("无法读取发布字典配置")
		}
		clear, err := objectstore.OpenCredential(s.credentialKey, "ALL/"+key, raw)
		if err != nil {
			return "", modelError("无法读取发布字典配置")
		}
		return strings.TrimSpace(clear), nil
	}
	if tag == "1" || tag == "true" || strings.HasPrefix(value, "SM4GCM:") || strings.HasPrefix(value, "AESGCM:") {
		return "", modelError("发布字典引用的历史密文需迁入当前环境密钥")
	}
	return strings.TrimSpace(value), nil
}
