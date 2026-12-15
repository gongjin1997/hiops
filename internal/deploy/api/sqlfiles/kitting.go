package sqlfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"hiops/internal/delivery/version"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/openapi"
)

const KittingRoute = "/environments/{project}/deploy/sql-files/kitting-check"

// KittingSQLFile is point-in-time evidence, never a persistent binding.
type KittingSQLFile struct {
	VersionID string `json:"versionId" label:"产品版本编号" required:"true"`
	RelPath   string `json:"relPath" label:"齐套相对路径" required:"true" maxLength:"512"`
	SHA256    string `json:"sha256" label:"选取时摘要" required:"true" pattern:"^[a-f0-9]{64}$"`
	SizeBytes int64  `json:"sizeBytes" label:"实读字节数" required:"true" minimum:"1" maximum:"4194304"`
}

type KittingReader func(ctx context.Context, env string, db *sql.DB, tx *sql.Tx, app, rel string) (int64, string, error)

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
	size, ok, err := version.RegisteredSQLFile(ctx, tx, s.Env, item.VersionID, item.RelPath, item.SHA256)
	if err != nil {
		return err
	}
	if !ok || read == nil || size != nil && (*size <= 0 || *size > maxBytes) {
		return ErrUnavailable
	}
	n, digest, err := read(ctx, s.Env, s.DB, tx, s.App, item.RelPath)
	if err != nil {
		return err
	}
	if n <= 0 || n > maxBytes || digest != item.SHA256 || size != nil && n != *size {
		return ErrUnavailable
	}
	item.SizeBytes = n
	return nil
}

var errKitMetadata = errors.New("无法核验齐套 SQL 附件")

// ReadKitting returns only the size and digest of the actual input to the
// existing SQL reader. It never takes the mount from a request parameter.
func ReadKitting(ctx context.Context, tx *sql.Tx, app, root, rel string) (int64, string, error) {
	// Bound the body before using the original attachment reader. Keep both
	// lookups in the same snapshot. Do not load another application's data.
	var owned bool
	var length, declared int64
	var digest string
	err := tx.QueryRowContext(ctx, `SELECT owned,CASE WHEN owned THEN coalesce(octet_length(body),0) ELSE 0 END,
 CASE WHEN owned THEN size_bytes ELSE 0 END, CASE WHEN owned THEN digest ELSE '' END
 FROM (SELECT project_id=$2 AND app_id=$2 AS owned,body,size_bytes,digest
 FROM software_artifacts WHERE artifact_type='template_attachment' AND id=$1) a`, rel, app).Scan(&owned, &length, &declared, &digest)
	var data []byte
	switch {
	case errors.Is(err, sql.ErrNoRows):
		data, err = sqlstep.ReadKitFile(root, rel, maxBytes)
	case err != nil:
		return 0, "", errKitMetadata
	default:
		if !owned || length > maxBytes || declared < 0 || declared > maxBytes {
			return 0, "", ErrUnavailable
		}
		_, body, file, lookupErr := contract.FindTemplateAttachment(ctx, tx, rel, app)
		if lookupErr != nil {
			return 0, "", errKitMetadata
		}
		if len(body) > 0 {
			data = body
		} else {
			if root == "" || file == "" || !filepath.IsAbs(file) || filepath.Clean(file) != file {
				return 0, "", ErrUnavailable
			}
			local, e := filepath.Rel(filepath.Clean(root), file)
			if e != nil || !filepath.IsLocal(local) || strings.HasPrefix(local, "..") || strings.TrimSpace(local) != local {
				return 0, "", ErrUnavailable
			}
			data, err = sqlstep.ReadKitFile(root, local, maxBytes)
		}
	}
	if err != nil || len(data) == 0 || len(data) > maxBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return 0, "", ErrUnavailable
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if digest != "" && !strings.EqualFold(digest, actual) || declared != 0 && declared != int64(len(data)) {
		return 0, "", ErrUnavailable
	}
	return int64(len(data)), actual, nil
}
