package delivery

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"os"
)

var errMissingKittingLayer = errors.New("已登记的基础镜像中未找到与目标清单和文件系统摘要相符的内容层")

func kittingBaseArchives(ctx context.Context, tx *sql.Tx, version, target string) ([]string, error) {
	rows, e := tx.QueryContext(ctx, `SELECT DISTINCT metadata->>'origpath' AS source FROM `+store.LegacyTablePrefix+`package_items
 WHERE version_id=$1 AND id<>$2 AND coalesce(metadata->>'origpath','')<>'' AND
 (metadata->>'restoreRole' IN ('base-image','heam-base-image') OR metadata->>'packcate'='Base Image' OR metadata->>'type'='baseimage')
 ORDER BY source LIMIT $3`, version, target, maxKittingArtifacts+1)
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
		if !validTemplatePath(src) || len(sources) >= maxKittingArtifacts {
			return nil, ruleArgumentError("基础镜像目录或条目数量无效")
		}
		sources = append(sources, src)
	}
	return sources, rows.Err()
}

// An incomplete target may borrow only bytes proven by its own configuration
// and, for OCI, by its original encoded descriptor. Paths come from the same
// version's persisted base-image rows. No filesystem layers are executed.
func (j packageJob) layerRecovery(ctx context.Context, directory string, remaining *int64) missingImageLayer {
	if !j.restoreImage {
		return nil
	}
	byDiffID := make(map[string][]kittingBlob)
	next := 0
	return func(diffID string, descriptor *kittingBlob) (kittingBlob, error) {
		for {
			for _, blob := range byDiffID[diffID] {
				if descriptor == nil || blob.Digest == descriptor.Digest && blob.Size == descriptor.Size && blob.MediaType == descriptor.MediaType {
					return blob, nil
				}
			}
			if e := ctx.Err(); e != nil {
				return kittingBlob{}, e
			}
			if next >= len(j.baseArchives) || *remaining <= 0 {
				return kittingBlob{}, errMissingKittingLayer
			}
			base := j
			base.src = j.baseArchives[next]
			next++
			body, size, e := base.openMoveSource(ctx)
			if e != nil {
				continue
			}
			if size > maxImageArchiveBytes {
				body.Close()
				continue
			}
			baseDir, e := os.MkdirTemp(directory, "base-")
			if e != nil {
				body.Close()
				return kittingBlob{}, e
			}
			image, e := stageDockerArchive(ctx, body, baseDir, j.imageArchitecture, remaining, nil)
			body.Close()
			if e != nil {
				_ = os.RemoveAll(baseDir)
				continue
			}
			for i, layer := range image.Layers {
				key := image.diffIDs[i]
				byDiffID[key] = append(byDiffID[key], layer)
			}
		}
	}
}
