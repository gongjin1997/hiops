package contract

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

const MaxArchive = 32 << 20

type AttachmentQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func SaveTemplateAttachment(ctx context.Context, tx *sql.Tx, app, ref, name string, content []byte, actor string) error {
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	_, err := tx.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, filename, digest, size_bytes,
 storage_kind, storage_location, source, body, created_by, updated_by
) VALUES($1,$2,$2,'template_attachment',$3,$3,$4,$5,'inline',$1,'TemplateAttachment',$6,$7,$7)
ON CONFLICT(id) DO UPDATE SET
 project_id=EXCLUDED.project_id,
 app_id=EXCLUDED.app_id,
 name=EXCLUDED.name,
 filename=EXCLUDED.filename,
 digest=EXCLUDED.digest,
 size_bytes=EXCLUDED.size_bytes,
 storage_location=EXCLUDED.storage_location,
 body=EXCLUDED.body,
 updated_by=EXCLUDED.updated_by,
 updated_at=now()`,
		ref, app, name, digest, int64(len(content)), content, actor)
	return err
}

func FindTemplateAttachment(ctx context.Context, db AttachmentQueryer, ref, app string) (name string, content []byte, filePath string, err error) {
	err = db.QueryRowContext(ctx, `SELECT filename, coalesce(body, ''::bytea), coalesce(metadata->>'filePath', '')
 FROM software_artifacts
 WHERE artifact_type='template_attachment' AND id=$1 AND ($2='' OR app_id=$2)`, ref, app).
		Scan(&name, &content, &filePath)
	return name, content, filePath, err
}

func ListTemplateAttachments(ctx context.Context, tx *sql.Tx, app string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM software_artifacts
 WHERE artifact_type='template_attachment' AND app_id=$1 ORDER BY id`, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func TemplateAttachmentExists(ctx context.Context, db AttachmentQueryer, ref, app string) (bool, error) {
	var present bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM software_artifacts
 WHERE artifact_type='template_attachment' AND id=$1 AND app_id=$2
)`, ref, app).Scan(&present)
	return present, err
}

func DeleteUnusedTemplateAttachment(ctx context.Context, tx *sql.Tx, ref, app string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM software_artifacts f
 WHERE f.artifact_type='template_attachment' AND f.id=$1 AND f.app_id=$2
   AND NOT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc d WHERE d.family=$3 AND (
     d.payload->'steps' @> jsonb_build_array(jsonb_build_object('filePath',f.id)) OR
     d.payload->'steps' @> jsonb_build_array(jsonb_build_object('sqlFile',f.id))
   ))`, ref, app, ModelFamily)
	return err
}

func ArchiveFilename(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune("/\\:", r) {
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

func AttachmentField(step Document) string {
	switch strings.ToLower(step.String("stepType")) {
	case "sendfile":
		return "filePath"
	case httpx.LegacyStepDBOpLower:
		return "sqlFile"
	}
	return ""
}

func ExternalAttachment(reference string) bool {
	return strings.Contains(reference, ":S3File:") || strings.HasPrefix(reference, "S3File:") || strings.HasPrefix(reference, "${")
}

func PruneFiles(ctx context.Context, tx *sql.Tx, app string, removed []Document) error {
	for _, step := range removed {
		ref := step.String(AttachmentField(step))
		if !strings.HasPrefix(ref, httpx.LegacyFileScheme) {
			continue
		}
		if err := DeleteUnusedTemplateAttachment(ctx, tx, ref, app); err != nil {
			return err
		}
	}
	return nil
}

func ArchiveAttachment(files map[string][]byte, location string) ([]byte, string, bool) {
	if content, exists := files[location]; exists && location != "data.json" {
		return content, location, true
	}
	// Published exports retained the absolute path in data.json and wrote the
	// file under its own name. Accept only an unambiguous matching archive entry.
	base := path.Base(location)
	var match string
	for name := range files {
		if name != "data.json" && path.Base(name) == base {
			if match != "" {
				return nil, "", false
			}
			match = name
		}
	}
	return files[match], match, match != ""
}

func ValidateAttachmentReference(ctx context.Context, tx *sql.Tx, app string, step Document) error {
	ref := step.String(AttachmentField(step))
	if !strings.HasPrefix(ref, httpx.LegacyFileScheme) {
		return nil
	}
	present, err := TemplateAttachmentExists(ctx, tx, ref, app)
	if err == nil && !present {
		return ModelError("步骤引用的附件未在当前应用登记")
	}
	return err
}
