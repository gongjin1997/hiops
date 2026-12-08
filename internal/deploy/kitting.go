package deploy

import (
	"context"
	"hiops/internal/httpx"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const maxKittingObjects = 200
const maxKittingTransfer = 64 << 20

type kittingCatalog struct {
	models       map[string]document
	groups       map[string]document
	configs      map[string]document
	listedModels map[string]bool
}

func (s service) registerKitting(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("GET "+SyncPrefix+"/kitting/{version}", access(s.handle(s.queryKitting)))
	m.Handle("PUT "+SyncPrefix+"/importKitting", access(s.handle(s.importKitting)))
}

func (s service) queryKitting(r *http.Request, _ document) (reply, error) {
	catalog, err := s.readKitting(r.Context(), appID(r), r.PathValue("version"), r.URL.Query().Get("storageType"))
	if err != nil {
		return reply{}, err
	}
	summary := catalog.summary(appID(r), nil, nil)
	if len(summary) == 0 {
		return reply{}, modelError("导入模板失败，制品读取失败")
	}
	return reply{Code: "200", Data: summary}, nil
}

func (s service) importKitting(r *http.Request, in document) (reply, error) {
	models, err := selectedKittingIDs(in, "modelIds")
	if err != nil {
		return reply{}, err
	}
	groups, err := selectedKittingIDs(in, "groupIds")
	if err != nil {
		return reply{}, err
	}
	if len(models)+len(groups) == 0 {
		return reply{}, modelError("导入id不能为空")
	}
	version := in.string("version")
	data, err := s.importSelectedKittingWithPrefix(r.Context(), appID(r), r.Header.Get("userid"), version, in.string("storageType"), in.string("prefixPath"), models, groups)
	if err != nil {
		return reply{}, err
	}
	s.record(r, "file.kitting.import", version)
	return reply{Code: "200", Data: data}, nil
}

func (s service) importSelectedKitting(ctx context.Context, app, actor, version, storage string, models, groups map[string]bool) (document, error) {
	return s.importSelectedKittingWithPrefix(ctx, app, actor, version, storage, "", models, groups)
}

func (s service) importSelectedKittingWithPrefix(ctx context.Context, app, actor, version, storage, prefix string, models, groups map[string]bool) (document, error) {
	third, err := s.kittingThirdPrefix(version, storage, prefix)
	if err != nil {
		return nil, err
	}
	catalog, err := s.readKitting(ctx, app, version, storage)
	if err != nil {
		return nil, err
	}
	selected, err := catalog.selectEntries(models, groups)
	if err != nil {
		return nil, err
	}
	bundle, err := s.kittingPackageFiles(ctx, version, storage, third, selected.models)
	if err != nil {
		return nil, err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, key := range orderedDocumentIDs(selected.configs) {
		if err := saveBundleConfig(ctx, tx, app, actor, selected.configs[key]); err != nil {
			return nil, err
		}
	}
	imported := map[string]string{}
	for _, id := range orderedDocumentIDs(selected.models) {
		if _, err := importBundleMember(ctx, tx, app, actor, id, bundle, selected.models, imported, map[string]bool{}, true, true, s.credentialKey); err != nil {
			return nil, err
		}
	}
	for _, id := range orderedDocumentIDs(selected.groups) {
		if _, err := importGroupArchive(ctx, tx, app, actor, templateFile{doc: selected.groups[id]}, s.credentialKey, true); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return selected.summary(app, models, groups), nil
}

func selectedKittingIDs(in document, key string) (map[string]bool, error) {
	values, ok := in[key].([]any)
	if in[key] != nil && !ok || len(values) > maxKittingObjects {
		return nil, modelError("齐套模板选择无效")
	}
	ids, err := documentIDs(values)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validObjectJSONName(id + ".json") {
			return nil, modelError("齐套模板标识无效")
		}
		out[id] = true
	}
	return out, nil
}

func (s service) readKitting(ctx context.Context, app, version, storage string) (kittingCatalog, error) {
	var catalog kittingCatalog
	if err := validateKittingVersion(version); err != nil {
		return catalog, err
	}
	if storage == httpx.LegacyStorageTypeMount {
		return s.readKitMount(app, version)
	}
	if storage != "" && storage != "s3" && storage != httpx.LegacyStoreType {
		return catalog, modelError("当前实例未配置所选齐套制品来源")
	}
	bucket, err := s.kittingSourceBucket(ctx)
	if err != nil {
		return catalog, err
	}
	if app == "" || !s.store.Configured() || bucket == "" {
		return catalog, modelError("未配置齐套对象存储")
	}
	catalog = newKittingCatalog()
	dirs := []string{version + "/templates/"}
	readCount, total := 0, 0
	for len(dirs) > 0 {
		if len(dirs) > maxKittingObjects {
			return catalog, modelError("齐套制品目录过多")
		}
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := s.store.ListDirectory(ctx, bucket, dir)
		if err != nil {
			return catalog, modelError("读取齐套制品目录失败")
		}
		for _, entry := range entries {
			key := strings.TrimSuffix(entry.Key, "/")
			if !fs.ValidPath(key) || key == "." || strings.ContainsAny(key, "\\:\x00\r\n") {
				return catalog, modelError("齐套制品对象路径无效")
			}
			rel, _ := strings.CutPrefix(key, version+"/")
			if rel == "templates/package" || strings.HasPrefix(rel, "templates/package/") ||
				rel == "templates/iac" || strings.HasPrefix(rel, "templates/iac/") {
				continue
			}
			if entry.Folder {
				readCount++
				if readCount > maxKittingObjects {
					return catalog, modelError("齐套制品目录或对象过多")
				}
				dirs = append(dirs, entry.Key)
				continue
			}
			if path.Ext(entry.Key) != ".json" {
				continue
			}
			readCount++
			if readCount > maxKittingObjects || total >= maxKittingTransfer {
				return catalog, modelError("齐套制品数量或大小超过限制")
			}
			raw, err := s.store.GetLimited(ctx, bucket, entry.Key, min(16<<20, int64(maxKittingTransfer-total)))
			if err != nil {
				return catalog, modelError("读取齐套模板 JSON 失败")
			}
			total += len(raw)
			doc, err := decodeDocument(raw)
			if err != nil {
				return catalog, modelError("齐套模板 JSON 无效")
			}
			if doc.string("appId") != app {
				continue
			}
			if err := catalog.addKittingDocument(doc, app, true); err != nil {
				return catalog, err
			}
		}
	}
	return catalog, nil
}

func newKittingCatalog() kittingCatalog {
	return kittingCatalog{
		models: map[string]document{}, groups: map[string]document{},
		configs: map[string]document{}, listedModels: map[string]bool{},
	}
}

func (catalog kittingCatalog) addKittingDocument(item document, app string, standalone bool) error {
	target, id := catalog.models, item.string("amId")
	if item.string("groupName") != "" {
		if !standalone {
			return modelError("齐套运行组成员须是应用模板")
		}
		target, id = catalog.groups, item.string("id")
	}
	if !validObjectJSONName(id + ".json") {
		return modelError("齐套制品的模板或运行组标识无效")
	}
	if item.string("groupName") != "" {
		if err := normalizeBundleMembers(item); err != nil {
			return err
		}
		members := item.objects("appMemberArray")
		if len(members) > maxKittingObjects {
			return modelError("齐套运行组成员超过数量限制")
		}
		for _, member := range members {
			if member.string("appId") != app {
				return modelError("齐套运行组包含其他应用模板")
			}
			if err := catalog.addKittingDocument(member, app, false); err != nil {
				return err
			}
		}
	} else if standalone {
		catalog.listedModels[id] = true
	}
	if len(catalog.models)+len(catalog.groups) >= maxKittingObjects && target[id] == nil {
		return modelError("齐套制品包含过多模板或运行组")
	}
	if current := target[id]; current != nil {
		if fieldAlias(current, "amName", "groupName") != fieldAlias(item, "amName", "groupName") ||
			fieldAlias(current, "amVersion", "groupVersion") != fieldAlias(item, "amVersion", "groupVersion") {
			return modelError("齐套制品包含同标识的不同模板")
		}
	}
	if config := objectField(item, "configData"); config != nil {
		configID := config.string("confId")
		if !validObjectJSONName(configID+".json") || config.string("appId") != "" && config.string("appId") != app {
			return modelError("齐套制品配置标签无效")
		}
		if err := collectJSONBundleConfig(item, catalog.configs); err != nil {
			return err
		}
	}
	target[id] = item
	return nil
}

func (catalog kittingCatalog) selectEntries(models, groups map[string]bool) (kittingCatalog, error) {
	selected := newKittingCatalog()
	var addModel func(string) error
	addModel = func(id string) error {
		if selected.models[id] != nil {
			return nil
		}
		model := catalog.models[id]
		if model == nil {
			return modelError("齐套制品缺少选定模板或依赖")
		}
		selected.models[id] = model
		for _, step := range model.objects("steps") {
			if dependent := stepDependency(step); dependent != "" {
				if err := addModel(dependent); err != nil {
					return err
				}
			}
		}
		selected.addConfig(catalog, model)
		return nil
	}
	for id := range models {
		if !catalog.listedModels[id] {
			return selected, modelError("齐套制品缺少选定模板")
		}
		if err := addModel(id); err != nil {
			return selected, err
		}
	}
	for id := range groups {
		group := catalog.groups[id]
		if group == nil {
			return selected, modelError("齐套制品缺少选定运行组")
		}
		for _, member := range group.objects("amMembers") {
			if err := addModel(member.string("amId")); err != nil {
				return selected, err
			}
		}
		selected.addConfig(catalog, group)
		selected.groups[id] = group
	}
	return selected, nil
}

func (catalog kittingCatalog) addConfig(source kittingCatalog, item document) {
	id := item.string("defaultFlageId")
	if doc := objectField(item, "configData"); doc != nil {
		id = doc.string("confId")
	}
	if config := source.configs[id]; config != nil {
		catalog.configs[id] = config
	}
}

func (catalog kittingCatalog) summary(app string, modelFilter, groupFilter map[string]bool) document {
	items := []document{}
	for _, id := range orderedDocumentIDs(catalog.models) {
		if modelFilter == nil && !catalog.listedModels[id] || modelFilter != nil && !modelFilter[id] {
			continue
		}
		model := catalog.models[id]
		items = append(items, document{"id": id, "type": "model", "amName": model["amName"], "amVersion": model["amVersion"], "updateDate": model["lasteUpadteDate"]})
	}
	for _, id := range orderedDocumentIDs(catalog.groups) {
		if groupFilter != nil && !groupFilter[id] {
			continue
		}
		group := catalog.groups[id]
		members := []document{}
		for _, member := range group.objects("amMembers") {
			members = append(members, document{"amId": member["amId"], "aliaName": member["aliaName"], "amName": member["amName"]})
		}
		items = append(items, document{"id": id, "type": "groupModel", "groupName": group["groupName"], "groupVersion": group["groupVersion"], "amMembers": members, "updateDate": group["lastUpdateTime"]})
	}
	if len(items) == 0 {
		return document{}
	}
	return document{app: items}
}

func validateKittingVersion(version string) error {
	if version == "" {
		return modelError("齐套版本不能为空")
	}
	if len(version) > 64 || !groupKey.MatchString(version) || version == "." || strings.Contains(version, "..") {
		return modelError("齐套版本标识无效")
	}
	return nil
}
