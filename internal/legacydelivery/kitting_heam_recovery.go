package legacydelivery

import (
	"context"
	"path"
)

func (b *kittingCatalogBuilder) addHEAMBaseImages(ctx context.Context, manifest kittingManifest) error {
	partition := false
	for _, item := range b.catalog.items {
		if str(item["heam"]) == "1" && str(item["requiresRestore"]) == "1" {
			partition = true
			break
		}
	}
	if !partition || b.source.list == nil {
		return nil
	}
	folders, err := b.source.list(ctx, path.Dir(manifest.key))
	if err != nil {
		return ctx.Err()
	}
	for _, folder := range folders {
		if !folder.dir {
			continue
		}
		entries, err := b.source.list(ctx, folder.key)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		for _, entry := range entries {
			if entry.dir || path.Base(entry.key) != "package.json" || b.seen[entry.key] {
				continue
			}
			child, err := b.source.readManifest(ctx, entry.key)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				continue
			}
			b.seen[entry.key] = true
			for _, raw := range anySlice(child.content["Artifacts"]) {
				row := asObject(raw)
				if firstKittingValue(row, "Type", "type") != "baseimage" {
					continue
				}
				item, err := b.artifact(child, row, "Service-Product", "")
				if err != nil {
					return err
				}
				item["restoreRole"] = "heam-base-image"
				if err = b.addItem(item); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
