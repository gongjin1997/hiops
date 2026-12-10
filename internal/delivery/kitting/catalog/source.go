package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"
)

const maxKittingManifestBytes = 8 << 20
const maxKittingManifests = 128
const MaxKittingArtifacts = 1024

type KittingManifest struct {
	Key     string
	Content wire.Object
}

type KittingSource struct {
	open          func(context.Context, string) (io.ReadCloser, int64, error)
	list          func(context.Context, string) ([]kittingDirectoryEntry, error)
	sourceDir     string
	verifyDigests bool
	read          int
	bytes         int64
}

func ModelKittingSource(opts wire.Options) *KittingSource {
	return &KittingSource{
		sourceDir:     opts.VersionSourceDir,
		verifyDigests: true,
		open: func(ctx context.Context, key string) (io.ReadCloser, int64, error) {
			cur := opts.Resolved(ctx)
			bucket := ""
			if cur.VersionSourceDir == "" {
				bucket = cur.VersionSourceBucket
			}
			return artifact.OpenProjectFile(ctx, cur, bucket, key)
		},
		list: func(ctx context.Context, key string) ([]kittingDirectoryEntry, error) {
			return listKittingDirectory(ctx, opts.Resolved(ctx), key)
		},
	}
}

type kittingDirectoryEntry struct {
	key string
	dir bool
}

func listKittingDirectory(ctx context.Context, opts wire.Options, key string) ([]kittingDirectoryEntry, error) {
	opts = opts.Resolved(ctx)
	if !wire.ValidTemplatePath(key) {
		return nil, wire.RuleArgumentError("齐套目录路径无效")
	}
	var out []kittingDirectoryEntry
	if opts.VersionSourceDir != "" {
		if !filepath.IsAbs(opts.VersionSourceDir) {
			return nil, wire.RuleArgumentError("齐套挂载源路径无效")
		}
		root, err := os.OpenRoot(opts.VersionSourceDir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		directory, err := root.Open(filepath.FromSlash(key))
		if err != nil {
			return nil, err
		}
		defer directory.Close()
		rows, err := directory.ReadDir(maxKittingManifests + 1)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		for _, row := range rows {
			if row.IsDir() || row.Type().IsRegular() {
				out = append(out, kittingDirectoryEntry{path.Join(key, row.Name()), row.IsDir()})
			}
		}
	} else {
		rows, err := opts.Storage.ListDirectory(ctx, opts.VersionSourceBucket, key+"/")
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			entry := strings.TrimSuffix(row.Key, "/")
			if path.Dir(entry) == key && wire.ValidTemplatePath(entry) {
				out = append(out, kittingDirectoryEntry{entry, row.Folder})
			}
		}
	}
	if len(out) > maxKittingManifests {
		return nil, wire.RuleArgumentError("齐套目录条目超过上限")
	}
	return out, nil
}

func validKittingJSONKey(key string) bool {
	return len(key) <= 512 && wire.ValidTemplatePath(key) && strings.EqualFold(path.Ext(key), ".json")
}

func (s *KittingSource) ReadManifest(ctx context.Context, key string) (KittingManifest, error) {
	if !validKittingJSONKey(key) {
		return KittingManifest{}, wire.RuleArgumentError("齐套元数据路径无效")
	}
	if s.read >= maxKittingManifests || s.bytes >= 4*maxKittingManifestBytes {
		return KittingManifest{}, wire.RuleArgumentError("齐套元数据层级或总大小超出上限")
	}
	if err := ctx.Err(); err != nil {
		return KittingManifest{}, err
	}
	body, size, err := s.open(ctx, key)
	if err != nil {
		return KittingManifest{}, wire.RuleArgumentError("无法读取齐套元数据文件")
	}
	defer body.Close()
	if size > maxKittingManifestBytes {
		return KittingManifest{}, wire.RuleArgumentError("齐套元数据文件过大")
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxKittingManifestBytes+1))
	if err != nil {
		return KittingManifest{}, wire.RuleArgumentError("无法完整读取齐套元数据文件")
	}
	s.read++
	s.bytes += int64(len(raw))
	if len(raw) > maxKittingManifestBytes || s.bytes > 4*maxKittingManifestBytes {
		return KittingManifest{}, wire.RuleArgumentError("齐套元数据超出大小上限")
	}
	in, err := parseKittingMetadata(raw)
	return KittingManifest{Key: key, Content: in}, err
}

func parseKittingMetadata(raw []byte) (wire.Object, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var row wire.Object
	if err := d.Decode(&row); err != nil || len(row) == 0 || !errors.Is(d.Decode(new(json.RawMessage)), io.EOF) {
		return nil, wire.RuleArgumentError("齐套元数据不是单一 JSON 对象")
	}
	return row, nil
}

func kittingKind(row wire.Object) (string, error) {
	if _, hasLegacyID := row["KittingID"]; hasLegacyID {
		return "", wire.RuleArgumentError("不支持的清单格式")
	}
	if _, hasLegacyArtifacts := row["Artifacts"]; hasLegacyArtifacts {
		return "", wire.RuleArgumentError("不支持的清单格式")
	}
	if _, hasLegacyProduct := row["Product"]; hasLegacyProduct {
		return "", wire.RuleArgumentError("不支持的清单格式")
	}
	switch wire.Str(row["Type"]) {
	case "Solution", "Product", "Service-Product":
		return "", wire.RuleArgumentError("不支持的清单格式")
	}
	if _, ok := row["artifactory"].([]any); !ok {
		return "", wire.RuleArgumentError("不支持的清单格式")
	}
	if FirstKittingValue(row, "version", "Version") == "" {
		return "", wire.RuleArgumentError("不支持的清单格式")
	}
	return "platform", nil
}

// kittingRelative joins the manifest directory and an artifact/reference path.
// Platform manifest entries may represent a relative segment with one leading slash.
func kittingRelative(manifest string, parts ...string) (string, error) {
	base := path.Dir(manifest)
	for _, part := range parts {
		part = strings.TrimPrefix(part, "/")
		if part == "" {
			continue
		}
		if !wire.ValidTemplatePath(strings.TrimSuffix(part, "/")) {
			return "", wire.RuleArgumentError("制品或子清单路径无效")
		}
		base = path.Join(base, part)
	}
	if !wire.ValidTemplatePath(base) || len(base) > 512 {
		return "", wire.RuleArgumentError("制品或子清单路径无效")
	}
	return base, nil
}
