package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy"
	"hiops/internal/objectstore"
)

type engineeringTemplateSource struct {
	dir, bucket string
	objects     objectstore.ObjectStore
	apps        deploy.DeliveryKitting
}

func (s *Server) engineeringTemplateSource() engineeringTemplateSource {
	options := s.options.Delivery
	dir, bucket := options.TemplateTargetDir, options.TemplateTargetBucket
	if dir == "" && bucket == "" {
		dir = options.VersionSourceDir
	}
	if bucket == "" {
		bucket = options.Storage.DefaultBucket
	}
	if bucket == "" {
		bucket = options.VersionSourceBucket
	}
	sources := deploy.StorageSources{Objects: options.Storage, CredentialKey: options.CredentialKey, KittingKitRoot: dir, KittingBucket: bucket}
	return engineeringTemplateSource{dir: dir, bucket: bucket, objects: options.Storage, apps: deploy.DeliveryKitting{DB: s.DB, Sources: sources}}
}

func (src engineeringTemplateSource) mode() string {
	if src.dir != "" {
		return httpx.LegacyStorageTypeMount
	}
	return httpx.LegacyStoreType
}

type engineeringProjectTemplate struct{ id, version, description string }

func (s *Server) templateProject(ctx context.Context, id string) (engineeringProjectTemplate, error) {
	var info engineeringProjectTemplate
	e := s.DB.QueryRowContext(ctx, `SELECT id,coalesce(version,''),coalesce(description,'') FROM legacy_deploy_project WHERE id=$1`, id).Scan(&info.id, &info.version, &info.description)
	if errors.Is(e, sql.ErrNoRows) {
		return info, basicInvalid("工程不存在")
	}
	if e == nil && (len(info.version) > 128 || !fs.ValidPath(info.version) || info.version == "." || strings.ContainsAny(info.version, "/\\")) {
		return info, basicInvalid("工程版本无效")
	}
	return info, e
}

func validIaCFile(filename string) bool {
	if !fs.ValidPath(filename) || strings.ContainsAny(filename, "\\\x00") || strings.Count(filename, "/") != 1 || len(filename) > 512 {
		return false
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".json", ".yaml", ".yml":
		return true
	}
	return false
}

type templateSourceEntry struct {
	name string
	dir  bool
}

func (src engineeringTemplateSource) list(ctx context.Context, prefix string) ([]templateSourceEntry, error) {
	var result []templateSourceEntry
	if src.dir != "" {
		if !filepath.IsAbs(src.dir) {
			return nil, errors.New("模板目录无效")
		}
		root, e := os.OpenRoot(src.dir)
		if e != nil {
			return nil, e
		}
		defer root.Close()
		items, e := fs.ReadDir(root.FS(), prefix)
		if errors.Is(e, fs.ErrNotExist) {
			return []templateSourceEntry{}, nil
		}
		if e != nil {
			return nil, e
		}
		for _, f := range items {
			if f.IsDir() || f.Type().IsRegular() {
				result = append(result, templateSourceEntry{f.Name(), f.IsDir()})
			}
		}
	} else {
		entries, e := src.objects.ListDirectory(ctx, src.bucket, prefix+"/")
		if e != nil {
			return nil, e
		}
		for _, f := range entries {
			key := strings.TrimSuffix(f.Key, "/")
			if path.Dir(key) != prefix || !fs.ValidPath(key) {
				continue
			}
			result = append(result, templateSourceEntry{path.Base(key), f.Folder})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].name < result[j].name })
	return result, nil
}

func (src engineeringTemplateSource) document(ctx context.Context, version, filename string) (map[string]any, string, error) {
	if !validIaCFile(filename) {
		return nil, "", basicInvalid("IaC 模板必须为服务目录下的 JSON 或 YAML 文件")
	}
	key := path.Join(version, "templates/iac", filename)
	var body io.ReadCloser
	if src.dir != "" {
		if !filepath.IsAbs(src.dir) {
			return nil, "", basicInvalid("模板目录无效")
		}
		root, e := os.OpenRoot(src.dir)
		if e != nil {
			return nil, "", e
		}
		defer root.Close()
		info, e := root.Lstat(key)
		if e != nil || !info.Mode().IsRegular() {
			return nil, "", basicInvalid("模板文件不存在或不是普通文件")
		}
		body, e = root.Open(key)
		if e != nil {
			return nil, "", e
		}
	} else {
		var e error
		body, _, e = src.objects.OpenObject(ctx, src.bucket, key)
		if e != nil {
			return nil, "", e
		}
	}
	defer body.Close()
	raw, e := io.ReadAll(io.LimitReader(body, (8<<20)+1))
	if e != nil || len(raw) > 8<<20 {
		return nil, "", basicInvalid("模板文件不完整或超过大小限制")
	}
	var data map[string]any
	var extra any
	if strings.EqualFold(path.Ext(key), ".json") {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if d.Decode(&data) != nil || d.Decode(&extra) != io.EOF {
			return nil, "", basicInvalid("模板 JSON 无效")
		}
	} else {
		d := yaml.NewDecoder(bytes.NewReader(raw))
		if d.Decode(&data) != nil || d.Decode(&extra) != io.EOF {
			return nil, "", basicInvalid("模板 YAML 无效")
		}
	}
	meta, _ := data["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	if strings.TrimSpace(name) == "" || len([]rune(name)) > 255 {
		return nil, "", basicInvalid("模板缺少有效的 metadata.name")
	}
	return data, name, nil
}

func (src engineeringTemplateSource) selectIaC(ctx context.Context, version string) ([]portalInput, error) {
	prefix := path.Join(version, "templates/iac")
	services, e := src.list(ctx, prefix)
	if e != nil {
		return nil, e
	}
	rows := []portalInput{}
	for _, service := range services {
		if !service.dir {
			continue
		}
		if e = ctx.Err(); e != nil {
			return nil, e
		}
		files, e := src.list(ctx, path.Join(prefix, service.name))
		if e != nil {
			return nil, e
		}
		if len(files) == 0 || files[0].dir {
			continue
		}
		name := path.Join(service.name, files[0].name)
		_, display, e := src.document(ctx, version, name)
		if e != nil {
			continue
		}
		id, e := wire.NewID()
		if e != nil {
			return nil, e
		}
		rows = append(rows, portalInput{"id": id, "name": display, "version": "", "deployType": "iac", "fileName": files[0].name, "filePath": name, "status": "noImport"})
	}
	return rows, nil
}
