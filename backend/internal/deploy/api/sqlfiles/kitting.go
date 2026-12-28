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

// VerifyKitting checks one registered SQL file and fills in its size. A record
// in the version library alone does not prove that the step can read the file,
// so its bytes are read below root, the kit directory of the server.
func (s Source) VerifyKitting(ctx context.Context, item *KittingSQLFile, root string) error {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err = s.checkMember(ctx, tx, false); err != nil {
		return err
	}
	size, ok, err := version.RegisteredSQLFile(ctx, tx, item.VersionID, item.RelPath, item.SHA256)
	if err != nil {
		return err
	}
	if !ok {
		return ErrUnavailable
	}
	data, err := sqlstep.ReadKitFile(root, item.RelPath, maxBytes)
	if err != nil || len(data) == 0 || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return ErrUnavailable
	}
	item.SizeBytes = int64(len(data))
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != item.SHA256 || size != nil && *size != item.SizeBytes {
		return ErrUnavailable
	}
	return nil
}
