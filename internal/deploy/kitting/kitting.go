package kitting

import (
	"context"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

const maxKittingObjects = 200
const maxKittingTransfer = 64 << 20

type kittingCatalog struct {
	models       map[string]contract.Document
	groups       map[string]contract.Document
	configs      map[string]contract.Document
	listedModels map[string]bool
}

func (s Service) RegisterKitting(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("GET "+contract.SyncPrefix+"/kitting/{version}", access(s.Handle(s.queryKitting)))
	m.Handle("PUT "+contract.SyncPrefix+"/importKitting", access(s.Handle(s.importKitting)))
}

func (s Service) queryKitting(r *http.Request, _ contract.Document) (contract.Reply, error) {
	catalog, err := s.readKitting(r.Context(), contract.AppID(r), r.PathValue("version"), r.URL.Query().Get("storageType"))
	if err != nil {
		return contract.Reply{}, err
	}
	summary := catalog.summary(contract.AppID(r), nil, nil)
	if len(summary) == 0 {
		return contract.Reply{}, contract.ModelError("导入模板失败，制品读取失败")
	}
	return contract.Reply{Code: "200", Data: summary}, nil
}

func (s Service) importKitting(r *http.Request, in contract.Document) (contract.Reply, error) {
	models, err := selectedKittingIDs(in, "modelIds")
	if err != nil {
		return contract.Reply{}, err
	}
	groups, err := selectedKittingIDs(in, "groupIds")
	if err != nil {
		return contract.Reply{}, err
	}
	if len(models)+len(groups) == 0 {
		return contract.Reply{}, contract.ModelError("导入id不能为空")
	}
	version := in.String("version")
	data, err := s.importSelectedKittingWithPrefix(r.Context(), contract.AppID(r), r.Header.Get("userid"), version, in.String("storageType"), in.String("prefixPath"), models, groups)
	if err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "file.kitting.import", version)
	return contract.Reply{Code: "200", Data: data}, nil
}

func (s Service) importSelectedKitting(ctx context.Context, app, actor, version, storage string, models, groups map[string]bool) (contract.Document, error) {
	return s.importSelectedKittingWithPrefix(ctx, app, actor, version, storage, "", models, groups)
}

func (s Service) importSelectedKittingWithPrefix(ctx context.Context, app, actor, version, storage, prefix string, models, groups map[string]bool) (contract.Document, error) {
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
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, key := range attachment.OrderedDocumentIDs(selected.configs) {
		if err := attachment.SaveBundleConfig(ctx, tx, app, actor, selected.configs[key]); err != nil {
			return nil, err
		}
	}
	imported := map[string]string{}
	for _, id := range attachment.OrderedDocumentIDs(selected.models) {
		if _, err := attachment.ImportBundleMember(ctx, tx, app, actor, id, bundle, selected.models, imported, map[string]bool{}, true, true, s.CredentialKey); err != nil {
			return nil, err
		}
	}
	for _, id := range attachment.OrderedDocumentIDs(selected.groups) {
		if _, err := attachment.ImportGroupArchive(ctx, tx, app, actor, attachment.TemplateFile{Doc: selected.groups[id]}, s.CredentialKey, true); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return selected.summary(app, models, groups), nil
}

func selectedKittingIDs(in contract.Document, key string) (map[string]bool, error) {
	values, ok := in[key].([]any)
	if in[key] != nil && !ok || len(values) > maxKittingObjects {
		return nil, contract.ModelError("齐套模板选择无效")
	}
	ids, err := contract.DocumentIDs(values)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !attachment.ValidObjectJSONName(id + ".json") {
			return nil, contract.ModelError("齐套模板标识无效")
		}
		out[id] = true
	}
	return out, nil
}

func (s Service) readKitting(ctx context.Context, app, version, storage string) (kittingCatalog, error) {
	var catalog kittingCatalog
	if err := validateKittingVersion(version); err != nil {
		return catalog, err
	}
	if storage == httpx.LegacyStorageTypeMount || storage == recordformat.V1().Reference.Mount {
		return s.readKitMount(app, version)
	}
	if storage != "" && storage != "s3" && storage != httpx.LegacyStoreType && storage != recordformat.V1().Reference.Storage {
		return catalog, contract.ModelError("当前实例未配置所选齐套制品来源")
	}
	bucket, err := runconfig.New(s.Service).KittingSourceBucket(ctx)
	if err != nil {
		return catalog, err
	}
	if app == "" || !s.Store.Configured() || bucket == "" {
		return catalog, contract.ModelError("未配置齐套对象存储")
	}
	catalog = newKittingCatalog()
	dirs := []string{version + "/templates/"}
	readCount, total := 0, 0
	for len(dirs) > 0 {
		if len(dirs) > maxKittingObjects {
			return catalog, contract.ModelError("齐套制品目录过多")
		}
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := s.Store.ListDirectory(ctx, bucket, dir)
		if err != nil {
			return catalog, contract.ModelError("读取齐套制品目录失败")
		}
		for _, entry := range entries {
			key := strings.TrimSuffix(entry.Key, "/")
			if !fs.ValidPath(key) || key == "." || strings.ContainsAny(key, "\\:\x00\r\n") {
				return catalog, contract.ModelError("齐套制品对象路径无效")
			}
			rel, _ := strings.CutPrefix(key, version+"/")
			if rel == "templates/package" || strings.HasPrefix(rel, "templates/package/") ||
				rel == "templates/iac" || strings.HasPrefix(rel, "templates/iac/") {
				continue
			}
			if entry.Folder {
				readCount++
				if readCount > maxKittingObjects {
					return catalog, contract.ModelError("齐套制品目录或对象过多")
				}
				dirs = append(dirs, entry.Key)
				continue
			}
			if path.Ext(entry.Key) != ".json" {
				continue
			}
			readCount++
			if readCount > maxKittingObjects || total >= maxKittingTransfer {
				return catalog, contract.ModelError("齐套制品数量或大小超过限制")
			}
			raw, err := s.Store.GetLimited(ctx, bucket, entry.Key, min(16<<20, int64(maxKittingTransfer-total)))
			if err != nil {
				return catalog, contract.ModelError("读取齐套模板 JSON 失败")
			}
			total += len(raw)
			doc, err := contract.DecodeDocument(raw)
			if err != nil {
				return catalog, contract.ModelError("齐套模板 JSON 无效")
			}
			if doc.String("appId") != app {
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
		models: map[string]contract.Document{}, groups: map[string]contract.Document{},
		configs: map[string]contract.Document{}, listedModels: map[string]bool{},
	}
}

func (catalog kittingCatalog) addKittingDocument(item contract.Document, app string, standalone bool) error {
	target, id := catalog.models, item.String("amId")
	if item.String("groupName") != "" {
		if !standalone {
			return contract.ModelError("齐套运行组成员须是应用模板")
		}
		target, id = catalog.groups, item.String("id")
	}
	if !attachment.ValidObjectJSONName(id + ".json") {
		return contract.ModelError("齐套制品的模板或运行组标识无效")
	}
	if item.String("groupName") != "" {
		if err := normalizeBundleMembers(item); err != nil {
			return err
		}
		members := item.Objects("appMemberArray")
		if len(members) > maxKittingObjects {
			return contract.ModelError("齐套运行组成员超过数量限制")
		}
		for _, member := range members {
			if member.String("appId") != app {
				return contract.ModelError("齐套运行组包含其他应用模板")
			}
			if err := catalog.addKittingDocument(member, app, false); err != nil {
				return err
			}
		}
	} else if standalone {
		catalog.listedModels[id] = true
	}
	if len(catalog.models)+len(catalog.groups) >= maxKittingObjects && target[id] == nil {
		return contract.ModelError("齐套制品包含过多模板或运行组")
	}
	if current := target[id]; current != nil {
		if contract.FieldAlias(current, "amName", "groupName") != contract.FieldAlias(item, "amName", "groupName") ||
			contract.FieldAlias(current, "amVersion", "groupVersion") != contract.FieldAlias(item, "amVersion", "groupVersion") {
			return contract.ModelError("齐套制品包含同标识的不同模板")
		}
	}
	if config := contract.ObjectField(item, "configData"); config != nil {
		configID := config.String("confId")
		if !attachment.ValidObjectJSONName(configID+".json") || config.String("appId") != "" && config.String("appId") != app {
			return contract.ModelError("齐套制品配置标签无效")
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
			return contract.ModelError("齐套制品缺少选定模板或依赖")
		}
		selected.models[id] = model
		for _, step := range model.Objects("steps") {
			if dependent := attachment.StepDependency(step); dependent != "" {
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
			return selected, contract.ModelError("齐套制品缺少选定模板")
		}
		if err := addModel(id); err != nil {
			return selected, err
		}
	}
	for id := range groups {
		group := catalog.groups[id]
		if group == nil {
			return selected, contract.ModelError("齐套制品缺少选定运行组")
		}
		for _, member := range group.Objects("amMembers") {
			if err := addModel(member.String("amId")); err != nil {
				return selected, err
			}
		}
		selected.addConfig(catalog, group)
		selected.groups[id] = group
	}
	return selected, nil
}

func (catalog kittingCatalog) addConfig(source kittingCatalog, item contract.Document) {
	id := item.String("defaultFlageId")
	if doc := contract.ObjectField(item, "configData"); doc != nil {
		id = doc.String("confId")
	}
	if config := source.configs[id]; config != nil {
		catalog.configs[id] = config
	}
}

func (catalog kittingCatalog) summary(app string, modelFilter, groupFilter map[string]bool) contract.Document {
	items := []contract.Document{}
	for _, id := range attachment.OrderedDocumentIDs(catalog.models) {
		if modelFilter == nil && !catalog.listedModels[id] || modelFilter != nil && !modelFilter[id] {
			continue
		}
		model := catalog.models[id]
		items = append(items, contract.Document{"id": id, "type": "model", "amName": model["amName"], "amVersion": model["amVersion"], "updateDate": model["lasteUpadteDate"]})
	}
	for _, id := range attachment.OrderedDocumentIDs(catalog.groups) {
		if groupFilter != nil && !groupFilter[id] {
			continue
		}
		group := catalog.groups[id]
		members := []contract.Document{}
		for _, member := range group.Objects("amMembers") {
			members = append(members, contract.Document{"amId": member["amId"], "aliaName": member["aliaName"], "amName": member["amName"]})
		}
		items = append(items, contract.Document{"id": id, "type": "groupModel", "groupName": group["groupName"], "groupVersion": group["groupVersion"], "amMembers": members, "updateDate": group["lastUpdateTime"]})
	}
	if len(items) == 0 {
		return contract.Document{}
	}
	return contract.Document{app: items}
}

func validateKittingVersion(version string) error {
	if version == "" {
		return contract.ModelError("齐套版本不能为空")
	}
	if len(version) > 64 || !contract.GroupKey.MatchString(version) || version == "." || strings.Contains(version, "..") {
		return contract.ModelError("齐套版本标识无效")
	}
	return nil
}
