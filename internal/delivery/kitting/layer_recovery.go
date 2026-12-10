package kitting

import (
	"context"
	"database/sql"
	"errors"
	"os"

	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/kitting/oci"
	"hiops/internal/delivery/wire"
	"hiops/internal/store"
)

var errMissingKittingLayer = errors.New("已登记的基础镜像中未找到与目标清单和文件系统摘要相符的内容层")

func kittingBaseArchives(ctx context.Context, tx *sql.Tx, version, target string) ([]string, error) {
	rows, e := tx.QueryContext(ctx, `SELECT DISTINCT metadata->>'origpath' AS source FROM `+store.LegacyTablePrefix+`package_items
 WHERE version_id=$1 AND id<>$2 AND coalesce(metadata->>'origpath','')<>'' AND
 (metadata->>'restoreRole'='base-image' OR metadata->>'packcate'='Base Image' OR metadata->>'type' IN ('base-image','baseimage'))
 ORDER BY source LIMIT $3`, version, target, catalog.MaxKittingArtifacts+1)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var sources []string
	for rows.Next() {
		var src string
		if e = rows.Scan(&src); e != nil {
			return nil, e
		}
		if !wire.ValidTemplatePath(src) || len(sources) >= catalog.MaxKittingArtifacts {
			return nil, wire.RuleArgumentError("基础镜像目录或条目数量无效")
		}
		sources = append(sources, src)
	}
	return sources, rows.Err()
}

// An incomplete target may borrow only bytes proven by its own configuration
// and, for OCI, by its original encoded descriptor. Paths come from the same
// version's persisted base-image rows. No filesystem layers are executed.
func (j packageJob) layerRecovery(ctx context.Context, directory string, remaining *int64) oci.MissingImageLayer {
	if !j.restoreImage {
		return nil
	}
	byDiffID := make(map[string][]oci.Blob)
	next := 0
	return func(diffID string, descriptor *oci.Blob) (oci.Blob, error) {
		for {
			for _, blob := range byDiffID[diffID] {
				if descriptor == nil || blob.Digest == descriptor.Digest && blob.Size == descriptor.Size && blob.MediaType == descriptor.MediaType {
					return blob, nil
				}
			}
			if e := ctx.Err(); e != nil {
				return oci.Blob{}, e
			}
			if next >= len(j.baseArchives) || *remaining <= 0 {
				return oci.Blob{}, errMissingKittingLayer
			}
			base := j
			base.src = j.baseArchives[next]
			next++
			body, size, e := base.openMoveSource(ctx)
			if e != nil {
				continue
			}
			if size > oci.MaxImageArchiveBytes {
				body.Close()
				continue
			}
			baseDir, e := os.MkdirTemp(directory, "base-")
			if e != nil {
				body.Close()
				return oci.Blob{}, e
			}
			image, e := oci.StageDockerArchive(ctx, body, baseDir, j.imageArchitecture, remaining, nil)
			body.Close()
			if e != nil {
				_ = os.RemoveAll(baseDir)
				continue
			}
			diffIDs := image.DiffIDs()
			for i, layer := range image.Layers {
				key := diffIDs[i]
				byDiffID[key] = append(byDiffID[key], layer)
			}
		}
	}
}
