package engineering

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/kitting"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/ops"
)

type engineeringTemplateSource struct {
	dir, bucket string
	objects     objectstore.ObjectStore
	apps        kitting.DeliveryKitting
}

func (s *Service) engineeringTemplateSource() engineeringTemplateSource {
	ctx := context.Background()
	options := s.Delivery
	wasNative := options.Storage.IsNative()
	storage := options.Storage.Resolve(ctx)
	dir, bucket := options.TemplateTargetDir, options.TemplateTargetBucket
	versionBucket := options.VersionSourceBucket
	if wasNative && !storage.IsNative() && (versionBucket == "" || versionBucket == objectstore.NativeBucket) {
		versionBucket = storage.DefaultBucket
	}
	if options.ResolveDeliveryStorage != nil {
		if ds, ok := options.ResolveDeliveryStorage(ctx); ok {
			if ds.TemplateTargetDir != "" {
				dir = ds.TemplateTargetDir
			}
			if ds.TemplateTargetBucket != "" {
				bucket = ds.TemplateTargetBucket
			}
			if ds.SourceBucket != "" {
				versionBucket = ds.SourceBucket
			}
		}
	}
	if dir == "" && bucket == "" {
		dir = options.VersionSourceDir
	}
	if bucket == "" {
		bucket = storage.DefaultBucket
	}
	if bucket == "" {
		bucket = versionBucket
	}
	sources := contract.StorageSources{Objects: storage, CredentialKey: options.CredentialKey, KittingKitRoot: dir, KittingBucket: bucket}
	return engineeringTemplateSource{dir: dir, bucket: bucket, objects: storage, apps: kitting.DeliveryKitting{DB: s.DB, Sources: sources}}
}

func (src engineeringTemplateSource) mode() string {
	if src.dir != "" {
		return httpx.LegacyStorageTypeMount
	}
	return httpx.LegacyStoreType
}

type engineeringProjectTemplate struct{ id, version, description string }

func (s *Service) TemplateProject(ctx context.Context, id string) (engineeringProjectTemplate, error) {
	var info engineeringProjectTemplate
	e := s.DB.QueryRowContext(ctx, `SELECT id,coalesce(version,''),coalesce(description,'') FROM delivery_projects WHERE id=$1`, id).Scan(&info.id, &info.version, &info.description)
	if errors.Is(e, sql.ErrNoRows) {
		return info, ops.BasicInvalid("工程不存在")
	}
	if e == nil && (len(info.version) > 128 || !fs.ValidPath(info.version) || info.version == "." || strings.ContainsAny(info.version, "/\\")) {
		return info, ops.BasicInvalid("工程版本无效")
	}
	return info, e
}
