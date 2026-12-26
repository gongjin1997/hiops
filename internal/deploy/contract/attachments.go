package contract

import (
	"context"
	"database/sql"
	"strings"
)

const MaxArchive = 32 << 20

type AttachmentQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func FindTemplateAttachment(ctx context.Context, db AttachmentQueryer, ref, app string) (name string, content []byte, filePath string, err error) {
	err = db.QueryRowContext(ctx, `SELECT filename, coalesce(body, ''::bytea), coalesce(metadata->>'filePath', '')
 FROM software_artifacts
 WHERE artifact_type='template_attachment' AND id=$1 AND ($2='' OR app_id=$2)`, ref, app).
		Scan(&name, &content, &filePath)
	return name, content, filePath, err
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
