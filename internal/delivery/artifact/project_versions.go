package artifact

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

const ProjectVersionsPath = httpx.LegacyPrefix + "/model/api/project/manage/getversion"

var packageVersion = regexp.MustCompile(`^(0|[1-9][0-9]?)(\.(0|[1-9][0-9]?)){3}$`)

func RegisterProjectVersions(mux *http.ServeMux, wrap func(http.Handler) http.Handler, options wire.Options) {
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		versions, err := projectVersions(r.Context(), options)
		var out wire.Result
		switch {
		case errors.Is(err, objectstore.ErrStoreConfiguration):
			out = wire.Bad("未配置有效的工程版本制品源")
		case err != nil:
			out = wire.Result{Code: "201", Data: []string{}, Message: "读取工程版本制品源失败"}
		default:
			out = wire.Success(versions)
		}
		wire.Write(w, r, out)
	})
	if wrap != nil {
		h = wrap(h)
	}
	mux.Handle("POST "+ProjectVersionsPath, h)
	mux.Handle("POST "+ProjectVersionsPath+"/{$}", h)
}

func projectVersions(ctx context.Context, options wire.Options) ([]string, error) {
	if options.VersionSourceDir != "" {
		return versionDirectories(options.VersionSourceDir)
	}
	prefixes, err := options.Storage.ListRootPrefixes(ctx, options.VersionSourceBucket)
	if err != nil {
		return nil, err
	}
	versions := make([]string, 0)
	for _, prefix := range prefixes {
		if name, ok := strings.CutSuffix(prefix, "/"); ok && packageVersion.MatchString(name) {
			versions = append(versions, name)
		}
	}
	return versions, nil
}

func versionDirectories(root string) ([]string, error) {
	names, err := storageDirectories(root)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(names, func(name string) bool {
		return !packageVersion.MatchString(name)
	}), nil
}

func storageDirectories(root string) ([]string, error) {
	if !filepath.IsAbs(root) {
		return nil, objectstore.ErrStoreConfiguration
	}
	dir, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0)
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}
