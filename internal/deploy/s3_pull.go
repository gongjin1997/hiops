package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	hiopsstore "hiops/internal/store"
	"net/http"
	"path"
	"slices"
	"strings"
)

const maxBulkTemplates = 200

func (s service) pullTemplateObjects(r *http.Request, in document) (reply, error) {
	ctx, app := r.Context(), appID(r)
	if !s.store.Configured() || s.store.DefaultBucket == "" {
		return reply{}, modelError("未配置应用部署对象存储")
	}
	if supplied := in.string("appid"); supplied != "" && supplied != app {
		return reply{}, modelError("不能导入其他应用下的模板文件")
	}
	version := in.string("version")
	if version == "" {
		var err error
		version, err = s.releaseSetting(ctx, s.db, "releaseVersion")
		if err != nil {
			return reply{}, err
		}
	}
	prefix, err := templateRoot(app, version)
	if err != nil {
		return reply{}, err
	}
	filter := strings.EqualFold(in.string("filter"), "true")
	models := map[string]document{}
	groups := map[string]document{}
	if err := s.readObjectBatch(ctx, in, prefix+"models/", "modelFiles", "amId", filter, models); err != nil {
		return reply{}, err
	}
	if err := s.readObjectBatch(ctx, in, prefix+"groups/", "groupFiles", "id", filter, groups); err != nil {
		return reply{}, err
	}
	if filter && len(models)+len(groups) == 0 {
		return reply{}, modelError("导入对象不能为空")
	}
	for _, group := range groups {
		for _, member := range group.objects("amMembers") {
			if err := s.readReferencedModel(ctx, prefix, app, member.string("amId"), models); err != nil {
				return reply{}, err
			}
		}
	}
	for _, model := range models {
		if err := s.readReferencedModel(ctx, prefix, app, model.string("amId"), models); err != nil {
			return reply{}, err
		}
	}
	configs, err := s.readBatchConfigs(ctx, prefix, models, groups)
	if err != nil {
		return reply{}, err
	}
	files := make(map[string][]byte)
	remaining := int64(maxJSONBundleAttachments)
	for _, model := range models {
		if err := s.resolveJSONBundleAttachments(ctx, app, model, files, &remaining); err != nil {
			return reply{}, err
		}
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	actor := r.Header.Get("userid")
	groupsSaved, modelsSaved, configsSaved := []string{}, []string{}, []string{}
	for _, configID := range orderedDocumentIDs(configs) {
		if err := saveBundleConfig(ctx, tx, app, actor, configs[configID]); err != nil {
			return reply{}, err
		}
		configsSaved = append(configsSaved, configID)
	}
	saved := map[string]string{}
	visit := func(arch templateFile, id string) (string, error) {
		return importBundleMember(ctx, tx, app, actor, id, arch, models, saved, map[string]bool{}, true, false, s.credentialKey)
	}
	for _, modelID := range orderedDocumentIDs(models) {
		if _, err := visit(templateFile{files: files}, modelID); err != nil {
			return reply{}, err
		}
	}
	for _, modelID := range orderedDocumentIDs(models) {
		if saved[modelID] != "" {
			modelsSaved = append(modelsSaved, modelID)
		}
	}
	for _, groupID := range orderedDocumentIDs(groups) {
		group := groups[groupID]
		if _, err := findDocument(ctx, tx, modelGroupFamily, groupID, "id", app, false); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return reply{}, err
		}
		var foreign bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+hiopsstore.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2)`, modelGroupFamily, groupID).Scan(&foreign); err != nil {
			return reply{}, err
		}
		if foreign {
			return reply{}, modelError("不能导入其他应用下的运行组文件")
		}
		id, err := importGroupArchive(ctx, tx, app, actor, templateFile{doc: group}, s.credentialKey)
		if err != nil {
			return reply{}, err
		}
		groupsSaved = append(groupsSaved, id)
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "file.pull", prefix)
	return reply{Code: "200", Data: document{"groups": groupsSaved, "models": modelsSaved, "configs": configsSaved}}, nil
}

func templateRoot(app, version string) (string, error) {
	if !groupKey.MatchString(app) || app == "." || app == ".." {
		return "", modelError("应用标识无效")
	}
	if version != "" && (len(version) > 64 || !groupKey.MatchString(version) || version == "." || strings.Contains(version, "..")) {
		return "", modelError("版本号格式错误")
	}
	root := httpx.LegacyTemplateReleaseRoot + "/"
	if version != "" {
		root += version + "/"
	}
	return root + app + "/templates/", nil
}

func orderedDocumentIDs(items map[string]document) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (s service) readObjectBatch(ctx context.Context, in document, prefix, namesField, idKey string, filter bool, docs map[string]document) error {
	entries, err := s.store.ListDirectory(ctx, "", prefix)
	if err != nil {
		return modelError("读取模板仓库目录失败")
	}
	request := map[string]bool{}
	if filter {
		raw, _ := in[namesField].([]any)
		allowed, err := documentIDs(raw)
		if err != nil || len(allowed) > maxBulkTemplates {
			return modelError("筛选模板文件列表无效")
		}
		for _, name := range allowed {
			if !validObjectJSONName(name) {
				return modelError("模板文件名格式错误")
			}
			request[name] = true
		}
	}
	for _, entry := range entries {
		if entry.Folder {
			continue
		}
		name := path.Base(entry.Key)
		if !validObjectJSONName(name) || filter && !request[name] {
			continue
		}
		if len(docs) >= maxBulkTemplates {
			return modelError("仓库单次导入数量超过限制")
		}
		doc, err := s.readTemplateObject(ctx, entry.Key, idKey, strings.TrimSuffix(name, ".json"))
		if err != nil {
			return err
		}
		docs[doc.string(idKey)] = doc
	}
	return nil
}

func validObjectJSONName(name string) bool {
	id, ok := strings.CutSuffix(name, ".json")
	return ok && len(id) <= 255 && groupKey.MatchString(id) && id != "." && id != ".."
}

func (s service) readTemplateObject(ctx context.Context, key, idKey, id string) (document, error) {
	b, err := s.store.GetLimited(ctx, "", key, 16<<20)
	if err != nil {
		return nil, modelError("读取仓库 JSON 失败")
	}
	d, err := decodeDocument(b)
	if err != nil || d.string(idKey) != id {
		return nil, modelError("仓库 JSON 标识和对象文件名不一致")
	}
	return d, nil
}

func (s service) readReferencedModel(ctx context.Context, prefix, app, parent string, models map[string]document) error {
	return s.readReferencedModelOnce(ctx, prefix, app, parent, models, map[string]bool{})
}

func (s service) readReferencedModelOnce(ctx context.Context, prefix, app, id string, models map[string]document, seen map[string]bool) error {
	if seen[id] {
		return nil
	}
	if !validObjectJSONName(id+".json") || len(seen) >= maxBulkTemplates {
		return modelError("模板引用无效或引用数超过限制")
	}
	seen[id] = true
	m := models[id]
	if m == nil {
		var owner string
		err := s.db.QueryRowContext(ctx, `SELECT coalesce(payload->>'appId','') FROM `+hiopsstore.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, modelFamily, id).Scan(&owner)
		if err == nil {
			if owner != app {
				return modelError("不能导入其他应用下的模板文件")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if len(models) >= maxBulkTemplates {
			return modelError("仓库单次导入数量超过限制")
		}
		m, err = s.readTemplateObject(ctx, prefix+"models/"+id+".json", "amId", id)
		if err != nil {
			return err
		}
		models[id] = m
	}
	for _, step := range m.objects("steps") {
		if ref := stepDependency(step); ref != "" {
			if err := s.readReferencedModelOnce(ctx, prefix, app, ref, models, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s service) readBatchConfigs(ctx context.Context, root string, collections ...map[string]document) (map[string]document, error) {
	configs := map[string]document{}
	for _, items := range collections {
		for _, item := range items {
			id := item.string("defaultFlageId")
			if id == "" || strings.EqualFold(id, "global") || configs[id] != nil {
				continue
			}
			if !validObjectJSONName(id+".json") || len(configs) >= maxBulkTemplates {
				return nil, modelError("默认配置标签无效或数量过多")
			}
			config, err := s.readTemplateObject(ctx, root+"configs/"+id+".json", "confId", id)
			if err != nil {
				return nil, err
			}
			configs[id] = config
		}
	}
	return configs, nil
}

func stepDependency(point document) string {
	switch point.string("stepType") {
	case "app":
		return point.string("amId")
	case "sleepStep":
		return point.string("startAmId")
	}
	return ""
}

func importBundleMember(ctx context.Context, tx *sql.Tx, app, actor, id string, archive templateFile, nodes map[string]document, uploaded map[string]string, visiting map[string]bool, pull, replace bool, installationKey string) (string, error) {
	if output := uploaded[id]; output != "" {
		return output, nil
	}
	if visiting[id] {
		return "", modelError("模板之间存在循环依赖")
	}
	existing, err := findDocument(ctx, tx, modelFamily, id, "amId", app, false)
	if err == nil && (!replace || nodes[id] == nil) {
		return existing.string("amId"), nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if pull && existing == nil {
		var foreign bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+hiopsstore.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2)`, modelFamily, id).Scan(&foreign); err != nil {
			return "", err
		}
		if foreign {
			return "", modelError("不能导入其他应用下的模板文件")
		}
	}
	child := nodes[id]
	if child == nil {
		return "", modelError(fmt.Sprintf("文件包缺少成员模板[%s]数据", id))
	}
	visiting[id] = true
	defer delete(visiting, id)
	for _, step := range child.objects("steps") {
		key := ""
		switch step.string("stepType") {
		case "app":
			key = "amId"
		case "sleepStep":
			key = "startAmId"
		}
		if ref := step.string(key); key != "" && ref != "" {
			value, err := importBundleMember(ctx, tx, app, actor, ref, archive, nodes, uploaded, visiting, pull, replace, installationKey)
			if err != nil {
				return "", err
			}
			step[key] = value
		}
	}
	newID, err := storeModelDocument(ctx, tx, app, actor, templateFile{doc: child, files: archive.files}, replace, installationKey)
	if err != nil {
		return "", err
	}
	uploaded[id] = newID
	return newID, nil
}

func saveBundleConfig(ctx context.Context, tx *sql.Tx, app, actor string, bundle document) error {
	id := bundle.string("confId")
	if !validObjectJSONName(id+".json") || strings.TrimSpace(bundle.string("labelName")) == "" {
		return modelError("默认配置的标签名或 ID 无效")
	}
	parameters, err := portableBundleConfigValues(bundle)
	if err != nil {
		return err
	}
	var existing string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'appId','') FROM legacy_config_center_docs
 WHERE kind='ops_configlabel_t' AND id=$1`, id).Scan(&existing)
	if err == nil {
		if existing != app {
			return modelError("配置标签不属于当前应用")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	label := document{"confId": id, "appId": app, "labelName": bundle["labelName"], "attribute": bundle["attribute"], "createdBy": actor}
	data, err := json.Marshal(label)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES('ops_configlabel_t',$1,$2)`, id, data); err != nil {
		return err
	}
	for _, param := range parameters {
		key, kind := param.string("key"), param.string("type")
		rowID := uuid()
		row := document{"paramsId": rowID, "confId": id, "appId": app, "key": key, "type": kind, "name": param["name"], "value": param["value"], "desc": param["desc"], "createdBy": actor}
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES ('ops_configparams_t',$1,$2)`, rowID, raw); err != nil {
			return err
		}
	}
	return nil
}

func portableBundleConfigValues(bundle document) ([]document, error) {
	if raw := bundle["configs"]; raw != nil {
		values, ok := raw.([]any)
		if !ok || len(values) > 1000 {
			return nil, modelError("模板配置参数列表无效")
		}
	}
	seen := map[string]bool{}
	parameters := []document{}
	for _, param := range bundle.objects("configs") {
		key, kind := param.string("key"), strings.ToLower(param.string("type"))
		if key == "" || seen[key] {
			return nil, modelError("配置参数键为空或重复")
		}
		seen[key] = true
		switch kind {
		case "pwd", "password":
			if param["redacted"] != true || param["value"] != nil {
				return nil, modelError("配置包含密码项，请在目标环境单独配置")
			}
			continue
		case "string", "json", "hosts":
		default:
			return nil, modelError("配置包参数类型无效")
		}
		param["type"] = kind
		parameters = append(parameters, param)
	}
	return parameters, nil
}
