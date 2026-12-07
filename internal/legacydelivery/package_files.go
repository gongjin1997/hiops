package legacydelivery

import (
	"context"
	"errors"
	"net/http"
	"path"
	"regexp"
	"strings"

	"liveops/internal/legacymodel"
)

const packageDefinitionPath = ruleModel + "manage/getjson"

var packageFileVersion = regexp.MustCompile(`^[a-zA-Z0-9.-]+$`)

func registerPackageDefinitions(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mountExact(m, wrap, "POST", packageDefinitionPath, func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		in, err := legacyInputs(r)
		version := str(in["version"])
		if err != nil || str(in["projectId"]) == "" || version == "" || !validTemplatePath(version) || strings.Contains(version, "/") {
			legacymodel.Write(w, r, bad("工程ID或版本号无效"))
			return
		}
		result, err := packageDefinitions(r.Context(), opts, version)
		if err != nil {
			legacymodel.Write(w, r, bad("无法读取齐套版本目录"))
			return
		}
		legacymodel.Write(w, r, success(result))
	})
}

// The release selects the first matching manifest within each immediate product
// directory. Preserve the file store's order and disregard root or nested files.
func packageDefinitions(ctx context.Context, opts Options, version string) ([]object, error) {
	list := func(dir string) ([]templateFile, error) {
		if opts.VersionSourceDir != "" {
			prefix := strings.TrimPrefix(strings.TrimPrefix(dir, version), "/")
			rows, e := templateSFSFiles(opts.VersionSourceDir, version, prefix)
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
	results := []object{}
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
				results = append(results, object{"name": f.FileName, "path": f.ObjectKey})
				break
			}
		}
	}
	if !hasDirs {
		return nil, errors.New("版本目录没有制品")
	}
	return results, nil
}
