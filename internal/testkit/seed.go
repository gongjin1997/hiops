package testkit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/httpx"
)

// SeedTemplateAttachment stores a template attachment the way installed data holds it, replacing an earlier one.
func SeedTemplateAttachment(ctx context.Context, tx *sql.Tx, app, ref, name string, content []byte, actor string) error {
	sum := sha256.Sum256(content)
	_, err := tx.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, filename, digest, size_bytes,
 storage_kind, storage_location, source, body, created_by, updated_by
) VALUES($1,$2,$2,'template_attachment',$3,$3,$4,$5,'inline',$1,'TemplateAttachment',$6,$7,$7)
 ON CONFLICT(id) DO UPDATE SET project_id=excluded.project_id, app_id=excluded.app_id, digest=excluded.digest, size_bytes=excluded.size_bytes, body=excluded.body`,
		ref, app, name, hex.EncodeToString(sum[:]), int64(len(content)), content, actor)
	return err
}

// SeedRepositoryFile registers a file of the software repository; source is "local" or an object store name.
func SeedRepositoryFile(ctx context.Context, db *sql.DB, app, id, name, source, key string) error {
	kind := "object_store"
	if strings.EqualFold(source, "local") {
		kind = "local"
	}
	_, err := db.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, storage_kind, storage_location, source
) VALUES($1,$2,$2,'repository',$3,'',$3,$4,$5,$6)`, id, app, name, kind, key, source)
	return err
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

// SeedLegacyRetirements 只在旧台账中标记退役，保留节点登记和心跳，验证两套台账的兼容性。
func SeedLegacyRetirements(ctx context.Context, db *sql.DB, project string, nodes ...string) error {
	_, err := db.ExecContext(ctx, `WITH groups AS (
 INSERT INTO cmdb_inventory_groups(project_id,id,tree,parent_id,name) VALUES
 ($1,'test-b','business',NULL,'lab-b'),($1,'test-r','resource',NULL,'lab-r') ON CONFLICT DO NOTHING
 ), models AS (
 INSERT INTO cmdb_inventory_models(project_id,id,name,fields) VALUES ($1,'lab-model','test-model','[]') ON CONFLICT DO NOTHING
 )
 INSERT INTO cmdb_inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs,retired_at)
 SELECT $1,'old-'||id,'lab-model','old-'||id,'old-'||id,'staging','test-b','test-r',id,'{}',now()
 FROM unnest($2::text[]) AS n(id)`, project, pq.Array(nodes))
	return err
}
