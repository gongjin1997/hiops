package delivery

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

const projectImportSelection = Prefix + "/import/select"
const FilePreviewPath = httpx.LegacyPrefix + "/model/api/deploy/file/view/" + httpx.LegacyStoreType
const fileDownloadPath = httpx.LegacyPrefix + "/model/api/deploy/file/download/" + httpx.LegacyStoreType

func registerProjectFiles(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mountExact(m, wrap, "POST", projectImportSelection, func(w http.ResponseWriter, r *http.Request) {
		files, e := projectDefinitions(r.Context(), opts)
		if e != nil {
			wire.Write(w, r, bad("无法读取工程导入目录，请检查文件源或仓库配置"))
			return
		}
		wire.Write(w, r, success(files))
	})
	for _, preview := range []bool{true, false} {
		method, endpoint := "GET", fileDownloadPath
		if preview {
			method, endpoint = "POST", FilePreviewPath
		}
		mountExact(m, wrap, method, endpoint, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			data, e := legacyInputs(r)
			if e != nil {
				wire.Write(w, r, bad("文件请求格式错误"))
				return
			}
			key, bucket := str(data["path"]), str(data["bucketName"])
			source, finish, allowed := libraryFileOptions(w, r, opts, bucket, true)
			if !allowed {
				return
			}
			defer finish()
			body, size, e := openProjectFile(r.Context(), source, bucket, key)
			if e != nil {
				wire.Write(w, r, bad("文件不存在或来源无效"))
				return
			}
			defer body.Close()
			if preview {
				raw, e := io.ReadAll(io.LimitReader(body, (16<<20)+1))
				if e != nil || len(raw) > 16<<20 {
					wire.Write(w, r, bad("文件过大或读取失败，请下载原文件"))
					return
				}
				wire.Write(w, r, success(string(raw)))
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(key)}))
			if size >= 0 {
				w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			}
			_, _ = io.Copy(w, body)
		})
	}
}
func libraryFileOptions(w http.ResponseWriter, r *http.Request, opts Options, bucket string, content bool) (Options, func(), bool) {
	if opts.OpenLibraryRead == nil || opts.VersionSourceDir != "" || !opts.Storage.IsNative() ||
		(bucket != "" && bucket != objectstore.NativeBucket) {
		return opts, func() {}, true
	}
	tx, ok := opts.OpenLibraryRead(w, r, content)
	if !ok {
		return opts, nil, false
	}
	opts.Storage = opts.Storage.WithTx(tx)
	return opts, func() { _ = tx.Rollback() }, true
}

func openProjectFile(ctx context.Context, opts Options, bucket, key string) (io.ReadCloser, int64, error) {
	return openProjectFileFrom(ctx, opts, bucket, key, "")
}

// ParameterImportSourceID binds queued reads to the configured source across
// restarts. Two host directories can be mounted at exactly the same container path.
func ParameterImportSourceID(dir, registered string) string {
	if registered != "" {
		return "registered:" + registered
	}
	if dir == "" {
		return ""
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "directory:unavailable"
	}
	return parameterDirectoryID(info)
}

func parameterDirectoryID(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return "directory:" + strconv.FormatUint(uint64(stat.Dev), 10) + ":" + strconv.FormatUint(stat.Ino, 10)
}

func openProjectFileFrom(ctx context.Context, opts Options, bucket, key, sourceID string) (io.ReadCloser, int64, error) {
	if !validTemplatePath(key) {
		return nil, 0, errors.New("invalid file path")
	}
	if opts.VersionSourceDir == "" {
		if bucket == "" {
			bucket = opts.Storage.DefaultBucket
		}
		if !templateBucketAllowed(opts, bucket) {
			return nil, 0, errors.New("unregistered bucket")
		}
		return opts.Storage.OpenObject(ctx, bucket, key)
	}
	if !filepath.IsAbs(opts.VersionSourceDir) {
		return nil, 0, errors.New("invalid storage location")
	}
	if bucket != "" {
		if !validTemplatePath(bucket) || strings.Contains(bucket, "/") {
			return nil, 0, errors.New("invalid directory")
		}
		key = path.Join(bucket, key)
	}
	root, e := os.OpenRoot(opts.VersionSourceDir)
	if e != nil {
		return nil, 0, e
	}
	defer root.Close()
	if strings.HasPrefix(sourceID, "directory:") {
		// Stat and open relative to the same directory handle, even if its
		// path is rebound between the two calls.
		info, err := root.Stat(".")
		if err != nil || parameterDirectoryID(info) != sourceID {
			return nil, 0, errors.New("服务参数目录与受理时的文件源不一致")
		}
	}
	f, e := root.Open(filepath.FromSlash(key))
	if e != nil {
		return nil, 0, e
	}
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, 0, errors.New("not a regular file")
	}
	return f, info.Size(), nil
}
func projectDefinitions(ctx context.Context, opts Options) ([]templateFile, error) {
	keyword := opts.ImportPathKeyword
	if keyword == "" {
		keyword = "deploy_project"
	}
	result := []templateFile{}
	add := func(bucket, key string, at time.Time) {
		if !strings.EqualFold(path.Ext(key), ".json") {
			return
		}
		millis := at.UnixMilli()
		result = append(result, templateFile{BucketName: bucket, ObjectKey: key, Type: "file", FileName: path.Base(key), UpdateDate: &millis})
	}
	if opts.VersionSourceDir != "" {
		root, e := os.OpenRoot(opts.VersionSourceDir)
		if e != nil {
			return nil, e
		}
		defer root.Close()
		e = fs.WalkDir(root.FS(), ".", func(key string, item fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e := ctx.Err(); e != nil {
				return e
			}
			depth := strings.Count(key, "/") + 1
			if item.IsDir() {
				if depth >= 3 || depth == 2 && !strings.Contains(key, keyword) {
					return fs.SkipDir
				}
				return nil
			}
			if depth == 3 && item.Type().IsRegular() && strings.Contains(path.Dir(key), keyword) {
				info, e := item.Info()
				if e != nil {
					return e
				}
				add("", key, info.ModTime())
			}
			return nil
		})
		if e != nil {
			return nil, e
		}
	} else {
		bucket := opts.VersionSourceBucket
		if bucket == "" {
			bucket = opts.Storage.DefaultBucket
		}
		level := []string{""}
		for depth := 0; depth < 2; depth++ {
			next := []string{}
			for _, prefix := range level {
				dirs, e := opts.Storage.ListDirectory(ctx, bucket, prefix)
				if e != nil {
					return nil, e
				}
				for _, entry := range dirs {
					if entry.Folder {
						next = append(next, entry.Key)
					}
				}
			}
			level = next
		}
		for _, prefix := range level {
			if !strings.Contains(prefix, keyword) {
				continue
			}
			rows, e := opts.Storage.ListDirectory(ctx, bucket, prefix)
			if e != nil {
				return nil, e
			}
			for _, entry := range rows {
				if !entry.Folder && (opts.ImportDayCount <= 0 || int(time.Since(entry.Modified).Hours()/24) < opts.ImportDayCount) {
					add(bucket, entry.Key, entry.Modified)
				}
			}
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if *result[i].UpdateDate == *result[j].UpdateDate {
			return result[i].ObjectKey < result[j].ObjectKey
		}
		return *result[i].UpdateDate > *result[j].UpdateDate
	})
	return result, nil
}
