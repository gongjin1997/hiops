package version

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/lib/pq"
)

type VersionSources struct {
	Items []string `json:"items"`
}

// 只建议名称规范的两级目录。限制每层和整次扫描的工作量，避免打开引入窗口就遍历交付库。
func (s *Service) versionSources(ctx context.Context) (VersionSources, error) {
	out := VersionSources{Items: []string{}}
	root, err := s.openKitRoot()
	if err != nil {
		return out, err
	}
	defer root.Close()
	products, err := sourceEntries(root, ".", 128)
	if err != nil {
		return out, errOpenKitRoot
	}
	var standard pq.StringArray
	remaining := 1024
	for _, product := range products {
		if remaining == 0 {
			break
		}
		if !sourceFolder(product) {
			continue
		}
		versions, _ := sourceEntries(root, product.Name(), min(128, remaining))
		remaining -= len(versions)
		for _, release := range versions {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			if !sourceFolder(release) {
				continue
			}
			key := product.Name() + "/" + release.Name()
			// 清单有自己的产品编码和版本号，不能按目录名过滤。直到提交才读文件内容。
			if info, err := root.Lstat(filepath.FromSlash(key + "/" + defaultManifest)); err == nil {
				if info.Mode().IsRegular() {
					out.Items = append(out.Items, key)
				}
				continue
			}
			// 标准目录除服务外至多还有版本模板和参数两个文件。
			files, _ := sourceEntries(root, key, 3)
			if slices.ContainsFunc(files, sourceFolder) {
				standard = append(standard, key)
			}
		}
	}
	if len(standard) > 0 {
		var pending pq.StringArray
		err = s.DB.QueryRowContext(ctx, `SELECT ARRAY(
 SELECT candidate FROM unnest($1::text[]) AS candidate
 WHERE NOT EXISTS (SELECT 1 FROM delivery_product_versions
 WHERE product=split_part(candidate,'/',1) AND version=split_part(candidate,'/',2) AND `+readyVersion+`))`, standard).Scan(&pending)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, pending...)
	}
	slices.Sort(out.Items)
	out.Items = out.Items[:min(len(out.Items), versionPageSize)]
	return out, nil
}

func sourceFolder(e os.DirEntry) bool {
	return e.IsDir() && versionStrPattern.MatchString(e.Name())
}

func sourceEntries(root *os.Root, key string, limit int) ([]os.DirEntry, error) {
	d, err := root.Open(filepath.FromSlash(key))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	items, err := d.ReadDir(limit)
	if err == io.EOF {
		return items, nil
	}
	return items, err
}
