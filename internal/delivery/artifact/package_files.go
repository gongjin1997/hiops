package artifact

import (
	"context"
	"errors"
	"net/http"
	"path"
	"regexp"
	"strings"

	"hiops/internal/delivery/wire"
)

const PackageDefinitionPath = wire.RuleModelPrefix + "manage/getjson"

var packageFileVersion = regexp.MustCompile(`^[a-zA-Z0-9.-]+$`)

func registerPackageDefinitions(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts wire.Options) {
	wire.MountExact(m, wrap, "POST", PackageDefinitionPath, func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		in, err := wire.LegacyInputs(r)
		version := wire.Str(in["version"])
		if err != nil || wire.Str(in["projectId"]) == "" || version == "" || !wire.ValidTemplatePath(version) || strings.Contains(version, "/") {
			wire.Write(w, r, wire.Bad("工程ID或版本号无效"))
			return
		}
		result, err := PackageDefinitions(r.Context(), opts, version)
		if err != nil {
			wire.Write(w, r, wire.Bad("无法读取齐套版本目录"))
			return
		}
		wire.Write(w, r, wire.Success(result))
	})
}

// The release selects the first matching manifest within each immediate product
// directory. Preserve the file store's order and disregard root or nested files.
func PackageDefinitions(ctx context.Context, opts wire.Options, version string) ([]wire.Object, error) {
	list := func(dir string) ([]templateFile, error) {
		if opts.VersionSourceDir != "" {
			prefix := strings.TrimPrefix(strings.TrimPrefix(dir, version), "/")
			rows, e := templateKitFiles(opts.VersionSourceDir, version, prefix)
			for i := range rows {
				rows[i].ObjectKey = path.Join(version, rows[i].ObjectKey)
			}
			return rows, e
		}
		entries, e := opts.Storage.ListDirectory(ctx, opts.VersionSourceBucket, strings.TrimSuffix(dir, "/")+"/")
		if e != nil {
			return nil, e
		}
		rows := make([]templateFile, 0, len(entries))
		for _, v := range entries {
			kind := "file"
			if v.Folder {
				kind = "folder"
			}
			rows = append(rows, templateFile{Type: kind, ObjectKey: strings.TrimSuffix(v.Key, "/"), FileName: path.Base(v.Key)})
		}
		return rows, nil
	}
	dirs, e := list(version)
	if e != nil {
		return nil, e
	}
	results := []wire.Object{}
	hasDirs := false
	for _, dir := range dirs {
		if dir.Type != "folder" {
			continue
		}
		hasDirs = true
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		files, e := list(dir.ObjectKey)
		if e != nil {
			return nil, e
		}
		for _, f := range files {
			if f.Type == "file" && strings.HasSuffix(f.FileName, ".json") && (strings.HasPrefix(f.FileName, "package") || strings.Contains(f.FileName, dir.FileName)) {
				results = append(results, wire.Object{"name": f.FileName, "path": f.ObjectKey})
				break
			}
		}
	}
	if !hasDirs {
		return nil, errors.New("版本目录没有制品")
	}
	return results, nil
}
