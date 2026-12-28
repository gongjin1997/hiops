package testkit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"hiops/internal/httpx"
)

// SeedRepositoryFile stores an uploaded file of the software repository and returns its digest.
// Without a directory the content lives in the database, as small uploads do; otherwise it is a file in that directory.
func SeedRepositoryFile(ctx context.Context, db *sql.DB, env, id, filename string, content []byte, dir string) (string, error) {
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	kind, location := "inline", "inline://"+id
	var body any = content
	if dir != "" {
		kind, location, body = "local", filepath.Join(dir, digest), nil
		if err := os.WriteFile(location, content, 0600); err != nil {
			return "", err
		}
	}
	_, err := db.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, environment_id, artifact_type, name, version, filename, digest, size_bytes, storage_kind, storage_location, source, body
) VALUES($1,$2,'release',$1,'1.0',$3,$4,$5,$6,$7,'Release',$8)`, id, env, filename, digest, len(content), kind, location, body)
	return digest, err
}

// SignedByHiops reports whether a received webhook request carries a valid platform signature.
func SignedByHiops(r *http.Request, body []byte, secret string) bool {
	date := strings.TrimSpace(r.Header.Get(httpx.HiopsDateHeader))
	got, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(r.Header.Get(httpx.HiopsSignatureHeader))))
	if secret == "" || date == "" || err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(httpx.CanonicalHiopsHMACString(r.Method, r.URL, body, date)))
	return hmac.Equal(got, mac.Sum(nil))
}

// SeedTemplate 给需要直接构造异常输入或跨应用数据的测试写一份修订。
func SeedTemplate(ctx context.Context, db *sql.DB, app, id string, doc []byte) error {
	_, err := db.ExecContext(ctx, `WITH inserted AS (
 INSERT INTO deploy_templates(id,app_id,source_version_id) VALUES ($1,$2,nullif($3::jsonb->>'sourceVersionId','')) RETURNING id
)
INSERT INTO deploy_template_versions(template_id,version,name,description,parameters,steps,created_by,updated_by)
 SELECT id,coalesce(nullif($3::jsonb->>'version',''),'one'),coalesce(nullif($3::jsonb->>'name',''),id),
 coalesce($3::jsonb->>'description',''),coalesce(nullif($3::jsonb->'parameters','null'::jsonb),'[]'::jsonb),
 $3::jsonb->'steps','fixture','fixture' FROM inserted`, id, app, doc)
	return err
}
