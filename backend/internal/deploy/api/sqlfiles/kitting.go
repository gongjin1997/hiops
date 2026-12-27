package sqlfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"unicode/utf8"

	"hiops/internal/delivery/version"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/openapi"
)

const KittingRoute = "/environments/{environment}/deploy/sql-files/kitting-check"

// KittingSQLFile is point-in-time evidence, never a persistent binding.
type KittingSQLFile struct {
	VersionID string `json:"versionId" label:"产品版本编号" required:"true"`
	RelPath   string `json:"relPath" label:"齐套相对路径" required:"true" maxLength:"512"`
	SHA256    string `json:"sha256" label:"选取时摘要" required:"true" pattern:"^[a-f0-9]{64}$"`
	SizeBytes int64  `json:"sizeBytes" label:"实读字节数" required:"true" minimum:"1" maximum:"4194304"`
}

type KittingReader func(env string, db *sql.DB, app, rel string) (int64, string, error)

func KittingOperation() openapi.OperationOverride {
	param := func(name, label string, schema map[string]any) map[string]any {
		return map[string]any{"name": name, "in": "query", "required": true, "description": label, "schema": schema}
	}
	return openapi.OperationOverride{
		Description: "仅核验当前环境可见版本中已登记的 SQL 或回退 SQL。需实际成员身份、deploy.template:write 和 delivery.project:read。只证明选取时来源一致，模板仅保存相对路径 kittingFile。",
		QueryParameters: []map[string]any{
			param("versionId", "产品版本编号", map[string]any{"type": "string", "minLength": 1}),
			param("relPath", "候选返回的原相对路径", map[string]any{"type": "string", "maxLength": 512}),
			param("sha256", "登记的 SHA-256", map[string]any{"type": "string", "pattern": "^[a-f0-9]{64}$"}),
		},
	}
}

// VerifyKitting authorizes one registration before invoking the environment
// reader. A version library record alone cannot prove runtime readability.
func (s Source) VerifyKitting(ctx context.Context, item *KittingSQLFile, read KittingReader) error {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err = s.checkMember(ctx, tx, false); err != nil {
		return err
	}
	var bound bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, s.Env).Scan(&bound); err != nil {
		return err
	}
	if !bound {
		return ErrUnavailable
	}
	size, ok, err := version.RegisteredSQLFile(ctx, tx, item.VersionID, item.RelPath, item.SHA256)
	if err != nil {
		return err
	}
	if !ok || read == nil || size != nil && (*size <= 0 || *size > maxBytes) {
		return ErrUnavailable
	}
	n, digest, err := read(s.Env, s.DB, s.App, item.RelPath)
	if err != nil {
		return err
	}
	if n <= 0 || n > maxBytes || digest != item.SHA256 || size != nil && n != *size {
		return ErrUnavailable
	}
	item.SizeBytes = n
	return nil
}

// ReadKitting 返回数据库脚本步骤实际会读到的内容的大小和摘要。目录由平台配置决定，不从请求里取。
func ReadKitting(root, rel string) (int64, string, error) {
	data, err := sqlstep.ReadKitFile(root, rel, maxBytes)
	if err != nil || len(data) == 0 || len(data) > maxBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return 0, "", ErrUnavailable
	}
	sum := sha256.Sum256(data)
	return int64(len(data)), hex.EncodeToString(sum[:]), nil
}
