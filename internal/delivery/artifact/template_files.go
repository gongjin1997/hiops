package artifact

import (
	"context"
	"errors"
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

type TemplateFile struct {
	BucketName string `json:"bucketName"`
	ObjectKey  string `json:"objectKey"`
	Type       string `json:"type"`
	FileName   string `json:"fileName"`
	UpdateDate *int64 `json:"updateDate"`
}

type templateFile = TemplateFile

func registerTemplateFileList(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts wire.Options) {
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

func fileList(ctx context.Context, opts wire.Options, bucket, prefix string) wire.Result {
	if strings.TrimSpace(bucket) == "" {
		return wire.Bad("bucketName不能为空")
	}
	if !wire.ValidTemplatePath(bucket) || strings.Contains(bucket, "/") ||
		(prefix != "" && !wire.ValidTemplatePath(strings.TrimSuffix(prefix, "/"))) {
		return wire.Bad("文件路径无效")
	}
	if opts.VersionSourceDir != "" {
		files, err := templateKitFiles(opts.VersionSourceDir, bucket, strings.TrimSuffix(prefix, "/"))
		if errors.Is(err, objectstore.ErrStoreConfiguration) {
			return wire.Bad("未配置有效的模板制品存储")
		}
		if err != nil {
			return wire.Bad("读取齐套挂载目录内容失败")
		}
		return wire.Success(files)
	}
	if !wire.TemplateBucketAllowed(opts, bucket) {
		return wire.Bad("存储桶未授权")
	}
	entries, err := opts.Storage.ListDirectory(ctx, bucket, prefix)
	if errors.Is(err, objectstore.ErrStoreConfiguration) {
		return wire.Bad("缺少全局配置参数：" + httpx.LegacyGlobalStoreEndpointKey)
	}
	if err != nil {
		return wire.Bad("读取对象存储内容失败")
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
	return wire.Success(files)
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
