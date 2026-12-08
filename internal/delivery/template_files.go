package delivery

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

const TemplateFileListPath = httpx.LegacyPrefix + "/model/api/deploy/file/list/" + httpx.LegacyStoreType

type templateFile struct {
	BucketName string `json:"bucketName"`
	ObjectKey  string `json:"objectKey"`
	Type       string `json:"type"`
	FileName   string `json:"fileName"`
	UpdateDate *int64 `json:"updateDate"`
}

func registerTemplateFileList(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		bucket := query.Get("bucketName")
		source, finish, allowed := libraryFileOptions(w, r, opts, bucket, false)
		if !allowed {
			return
		}
		defer finish()
		wire.Write(w, r, fileList(r.Context(), source, bucket, query.Get("dirName")))
	})
	if wrap != nil {
		h = wrap(h)
	}
	mux.Handle("GET "+TemplateFileListPath, h)
	mux.Handle("GET "+TemplateFileListPath+"/{$}", h)
}

func fileList(ctx context.Context, opts Options, bucket, prefix string) result {
	if strings.TrimSpace(bucket) == "" {
		return bad("bucketName不能为空")
	}
	if !validTemplatePath(bucket) || strings.Contains(bucket, "/") ||
		(prefix != "" && !validTemplatePath(strings.TrimSuffix(prefix, "/"))) {
		return bad("文件路径无效")
	}
	if opts.VersionSourceDir != "" {
		files, err := templateKitFiles(opts.VersionSourceDir, bucket, strings.TrimSuffix(prefix, "/"))
		if errors.Is(err, objectstore.ErrStoreConfiguration) {
			return bad("未配置有效的模板制品存储")
		}
		if err != nil {
			return bad("读取齐套挂载目录内容失败")
		}
		return success(files)
	}
	if !templateBucketAllowed(opts, bucket) {
		return bad("存储桶未授权")
	}
	entries, err := opts.Storage.ListDirectory(ctx, bucket, prefix)
	if errors.Is(err, objectstore.ErrStoreConfiguration) {
		return bad("缺少全局配置参数：" + httpx.LegacyGlobalStoreEndpointKey)
	}
	if err != nil {
		return bad("读取对象存储内容失败")
	}
	files := make([]templateFile, 0, len(entries))
	for _, entry := range entries {
		item := templateFile{BucketName: bucket, ObjectKey: entry.Key, Type: "file", FileName: path.Base(entry.Key)}
		if entry.Folder {
			item.Type = "folder"
			item.FileName += "/"
		} else if !entry.Modified.IsZero() {
			ms := entry.Modified.UnixMilli()
			item.UpdateDate = &ms
		}
		files = append(files, item)
	}
	return success(files)
}

func validTemplatePath(value string) bool {
	return value != "." && fs.ValidPath(value) && filepath.IsLocal(filepath.FromSlash(value)) &&
		!strings.ContainsAny(value, "\\\x00")
}

func templateBucketAllowed(opts Options, bucket string) bool {
	return bucket != "" && (bucket == opts.Storage.DefaultBucket || bucket == opts.VersionSourceBucket)
}

func templateKitFiles(mount, bucket, prefix string) ([]templateFile, error) {
	if !filepath.IsAbs(mount) {
		return nil, objectstore.ErrStoreConfiguration
	}
	root, err := os.OpenRoot(mount)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	bucketRoot, err := root.OpenRoot(bucket)
	if err != nil {
		return nil, err
	}
	defer bucketRoot.Close()
	listing := bucketRoot
	if prefix != "" {
		listing, err = bucketRoot.OpenRoot(filepath.FromSlash(prefix))
		if err != nil {
			return nil, err
		}
		defer listing.Close()
	}
	dir, err := listing.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	folders := []templateFile{}
	var files []templateFile
	for _, entry := range entries {
		item := templateFile{BucketName: bucket, ObjectKey: path.Join(prefix, entry.Name()), FileName: entry.Name()}
		switch {
		case entry.IsDir():
			item.Type = "folder"
			folders = append(folders, item)
		case entry.Type().IsRegular():
			item.Type = "file"
			files = append(files, item)
		}
	}
	return append(folders, files...), nil
}
