package artifact

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

const BucketListPath = httpx.LegacyPrefix + "/model/api/deploy/bucket/list"
const ProjectParamsPath = httpx.LegacyPrefix + "/model/api/project/manage/getProjectParams"

// The released params object also has storage credential fields. Only the
// settings used as browser metadata are selected from the dictionary.
var projectParamKeys = map[string]string{
	httpx.LegacyStoreConfigFromKey:     "from",
	"storageType":                      "storageType",
	"envConfig_cachePath":              "cachePath",
	"envConfig_imageRepo":              "imageRepo",
	"envConfig_imageOrga":              "imageOrga",
	"envConfig_ruleSetId":              "ruleSetId",
	"envConfig_sourceDirPath":          "sourceDirPath",
	"envConfig_targetDirPath":          "targetDirPath",
	"envConfig_mountDirPath":           "mountDirPath",
	httpx.LegacyGlobalStoreEndpointKey: "host",
	"envConfig_sourceBucket":           "sourceBucket",
	"envConfig_targetBucket":           "targetBucket",
}

func RegisterTemplateQueries(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	var buckets http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		names, err := bucketList(r.Context(), opts)
		var out wire.Result
		switch {
		case errors.Is(err, objectstore.ErrStoreConfiguration) && opts.VersionSourceDir == "":
			out = wire.Bad("缺少全局配置参数：" + httpx.LegacyGlobalStoreEndpointKey)
		case errors.Is(err, objectstore.ErrStoreConfiguration):
			out = wire.Bad("未配置有效的模板制品存储")
		case err != nil:
			out = wire.Result{Code: "201", Message: "读取制品存储桶列表失败", Data: []string{}}
		default:
			out = wire.Success(names)
		}
		wire.Write(w, r, out)
	})
	if wrap != nil {
		buckets = wrap(buckets)
	}
	mux.Handle("GET "+BucketListPath, buckets)
	mux.Handle("GET "+BucketListPath+"/{$}", buckets)
	registerTemplateFileList(mux, wrap, opts)
	wire.Mount(mux, wrap, ProjectParamsPath, []wire.Route{
		{Method: "POST", Suffix: "", Body: false, Invoke: func(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
			return projectParams(r.Context(), tx, opts)
		}},
	}, base, opts.Storage)
}

func bucketList(ctx context.Context, opts wire.Options) ([]string, error) {
	if opts.VersionSourceDir == "" {
		names, err := opts.Storage.ListBuckets(ctx)
		if err == nil && (opts.Storage.DefaultBucket != "" || opts.VersionSourceBucket != "") {
			names = slices.DeleteFunc(names, func(name string) bool {
				return !wire.TemplateBucketAllowed(opts, name)
			})
		}
		return names, err
	}
	return storageDirectories(opts.VersionSourceDir)
}

func projectParams(ctx context.Context, tx *sql.Tx, opts wire.Options) (wire.Result, error) {
	keys := make([]string, 0, len(projectParamKeys))
	for key := range projectParamKeys {
		keys = append(keys, key)
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT ON (code) code,coalesce(value,'')
 FROM config_dictionaries WHERE namespace='delivery' AND code=ANY($1) ORDER BY code,id`, pq.Array(keys))
	if err != nil {
		return wire.Result{}, err
	}
	defer rows.Close()
	params := make(map[string]string, len(keys))
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return wire.Result{}, err
		}
		if value != "" && !wire.OpaquePreparationValue(value) {
			params[projectParamKeys[key]] = value
		}
	}
	if err = rows.Err(); err != nil {
		return wire.Result{}, err
	}
	if !validParamHost(params["host"]) {
		delete(params, "host")
	}
	storage := params["storageType"]
	switch {
	case opts.VersionSourceDir != "":
		if !filepath.IsAbs(opts.VersionSourceDir) {
			return wire.Bad("未配置有效的模板制品存储"), nil
		}
		if !strings.EqualFold(storage, httpx.LegacyStorageTypeMountUpper) {
			params["storageType"] = httpx.LegacyStorageTypeMountUpper
		}
		if params["sourceDirPath"] == "" {
			params["sourceDirPath"] = opts.VersionSourceDir
		}
		if params["mountDirPath"] == "" {
			params["mountDirPath"] = opts.VersionSourceDir
		}
	case opts.Storage.IsNative():
		params["storageType"] = "LOCAL"
		params["sourceBucket"] = opts.Storage.DefaultBucket
		params["targetBucket"] = opts.Storage.DefaultBucket
		delete(params, "host")
		delete(params, "cachePath")
	case opts.Storage.Endpoint != "":
		if !strings.EqualFold(storage, httpx.LegacyStoreTypeUpper) {
			params["storageType"] = httpx.LegacyStoreTypeUpper
		}
		if params["host"] == "" && validParamHost(opts.Storage.Endpoint) {
			params["host"] = opts.Storage.Endpoint
		}
		if params["sourceBucket"] == "" {
			if opts.VersionSourceBucket != "" {
				params["sourceBucket"] = opts.VersionSourceBucket
			} else if opts.Storage.DefaultBucket != "" {
				params["sourceBucket"] = opts.Storage.DefaultBucket
			}
		}
		if params["targetBucket"] == "" && opts.Storage.DefaultBucket != "" {
			params["targetBucket"] = opts.Storage.DefaultBucket
		}
	}
	if strings.EqualFold(params["storageType"], httpx.LegacyStorageTypeMountUpper) {
		delete(params, "host")
		delete(params, "sourceBucket")
		delete(params, "targetBucket")
	} else {
		delete(params, "sourceDirPath")
		delete(params, "targetDirPath")
		delete(params, "mountDirPath")
	}
	if len(params) == 0 {
		return wire.Bad("缺少全局配置参数：envConfig_cachePath"), nil
	}
	registry, err := opts.EnvironmentRegistry(ctx, tx)
	if err != nil {
		return wire.Result{}, err
	}
	if registry.Target.URL != "" && registry.Target.Namespace != "" {
		for key, value := range registry.RuleValues() {
			params[key] = wire.Str(value)
		}
	}
	return wire.Success(params), nil
}

func validParamHost(host string) bool {
	if !strings.Contains(host, "://") {
		host = "http://" + host
	}
	u, err := url.Parse(host)
	return err == nil && u.Hostname() != "" && u.User == nil &&
		(u.Scheme == "http" || u.Scheme == "https") && !strings.ContainsAny(host, "@?#")
}
