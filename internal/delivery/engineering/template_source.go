package engineering

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"strings"

	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

type engineeringTemplateSource struct {
	dir, bucket string
	objects     objectstore.ObjectStore
	apps        deploy.DeliveryKitting
}

func (s *Service) engineeringTemplateSource() engineeringTemplateSource {
	options := s.Delivery
	dir, bucket := options.TemplateTargetDir, options.TemplateTargetBucket
	if dir == "" && bucket == "" {
		dir = options.VersionSourceDir
	}
	if bucket == "" {
		bucket = options.Storage.DefaultBucket
	}
	if bucket == "" {
		bucket = options.VersionSourceBucket
	}
	sources := deploy.StorageSources{Objects: options.Storage, CredentialKey: options.CredentialKey, KittingKitRoot: dir, KittingBucket: bucket}
	return engineeringTemplateSource{dir: dir, bucket: bucket, objects: options.Storage, apps: deploy.DeliveryKitting{DB: s.DB, Sources: sources}}
}

func (src engineeringTemplateSource) mode() string {
	if src.dir != "" {
		return httpx.LegacyStorageTypeMount
	}
	return httpx.LegacyStoreType
}

type engineeringProjectTemplate struct{ id, version, description string }

func (s *Service) templateProject(ctx context.Context, id string) (engineeringProjectTemplate, error) {
	var info engineeringProjectTemplate
	e := s.DB.QueryRowContext(ctx, `SELECT id,coalesce(version,''),coalesce(description,'') FROM legacy_deploy_project WHERE id=$1`, id).Scan(&info.id, &info.version, &info.description)
	if errors.Is(e, sql.ErrNoRows) {
		return info, basicInvalid("工程不存在")
	}
	if e == nil && (len(info.version) > 128 || !fs.ValidPath(info.version) || info.version == "." || strings.ContainsAny(info.version, "/\\")) {
		return info, basicInvalid("工程版本无效")
	}
	return info, e
}
