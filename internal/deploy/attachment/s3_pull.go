package attachment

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

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

const maxBulkTemplates = 200

func (s Service) pullTemplateObjects(r *http.Request, in contract.Document) (contract.Reply, error) {
	ctx, app := r.Context(), contract.AppID(r)
	s.Store = s.Store.Resolve(ctx)
	if !s.Store.Configured() || s.Store.DefaultBucket == "" {
		return contract.Reply{}, contract.ModelError("未配置应用部署对象存储")
	}
	if supplied := in.String("appid"); supplied != "" && supplied != app {
		return contract.Reply{}, contract.ModelError("不能导入其他应用下的模板文件")
	}
	version := in.String("version")
	if version == "" {
		var err error
		version, err = runconfig.New(s.Service).ReleaseSetting(ctx, s.DB, "releaseVersion")
		if err != nil {
			return contract.Reply{}, err
		}
	}
	prefix, err := TemplateRoot(app, version)
	if err != nil {
		return contract.Reply{}, err
	}
	filter := strings.EqualFold(in.String("filter"), "true")
	models := map[string]contract.Document{}
	groups := map[string]contract.Document{}
	if err := s.readObjectBatch(ctx, in, prefix+"models/", "modelFiles", "amId", filter, models); err != nil {
		return contract.Reply{}, err
	}
	if err := s.readObjectBatch(ctx, in, prefix+"groups/", "groupFiles", "id", filter, groups); err != nil {
		return contract.Reply{}, err
	}
	if filter && len(models)+len(groups) == 0 {
		return contract.Reply{}, contract.ModelError("导入对象不能为空")
	}
	for _, group := range groups {
		for _, member := range group.Objects("amMembers") {
			if err := s.readReferencedModel(ctx, prefix, app, member.String("amId"), models); err != nil {
				return contract.Reply{}, err
			}
		}
	}
	for _, model := range models {
		if err := s.readReferencedModel(ctx, prefix, app, model.String("amId"), models); err != nil {
			return contract.Reply{}, err
		}
	}
	configs, err := s.readBatchConfigs(ctx, prefix, models, groups)
	if err != nil {
		return contract.Reply{}, err
	}
	files := make(map[string][]byte)
	remaining := int64(MaxJSONBundleAttachments)
	for _, model := range models {
		if err := s.ResolveJSONBundleAttachments(ctx, app, model, files, &remaining); err != nil {
			return contract.Reply{}, err
		}
	}
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	actor := r.Header.Get("userid")
	groupsSaved, modelsSaved, configsSaved := []string{}, []string{}, []string{}
	for _, configID := range OrderedDocumentIDs(configs) {
		if err := SaveBundleConfig(ctx, tx, app, actor, configs[configID]); err != nil {
			return contract.Reply{}, err
		}
		configsSaved = append(configsSaved, configID)
	}
	saved := map[string]string{}
	visit := func(arch TemplateFile, id string) (string, error) {
		return ImportBundleMember(ctx, tx, app, actor, id, arch, models, saved, map[string]bool{}, true, false, s.CredentialKey)
	}
	for _, modelID := range OrderedDocumentIDs(models) {
		if _, err := visit(TemplateFile{Files: files}, modelID); err != nil {
			return contract.Reply{}, err
		}
	}
	for _, modelID := range OrderedDocumentIDs(models) {
		if saved[modelID] != "" {
			modelsSaved = append(modelsSaved, modelID)
		}
	}
	for _, groupID := range OrderedDocumentIDs(groups) {
		group := groups[groupID]
		if _, err := contract.FindDocument(ctx, tx, contract.ModelGroupFamily, groupID, "id", app, false); err == nil {
			continue
		} else if !errors.Is(err, sql.ErrNoRows) {
			return contract.Reply{}, err
		}
		var foreign bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+hiopsstore.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2)`, contract.ModelGroupFamily, groupID).Scan(&foreign); err != nil {
			return contract.Reply{}, err
		}
		if foreign {
			return contract.Reply{}, contract.ModelError("不能导入其他应用下的运行组文件")
		}
		id, err := ImportGroupArchive(ctx, tx, app, actor, TemplateFile{Doc: group}, s.CredentialKey)
		if err != nil {
			return contract.Reply{}, err
		}
		groupsSaved = append(groupsSaved, id)
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "file.pull", prefix)
	return contract.Reply{Code: "200", Data: contract.Document{"groups": groupsSaved, "models": modelsSaved, "configs": configsSaved}}, nil
}

func TemplateRoot(app, version string) (string, error) {
	if !contract.GroupKey.MatchString(app) || app == "." || app == ".." {
		return "", contract.ModelError("应用标识无效")
	}
	if version != "" && (len(version) > 64 || !contract.GroupKey.MatchString(version) || version == "." || strings.Contains(version, "..")) {
		return "", contract.ModelError("版本号格式错误")
	}
	root := httpx.LegacyTemplateReleaseRoot + "/"
	if version != "" {
		root += version + "/"
	}
	return root + app + "/templates/", nil
}

func OrderedDocumentIDs(items map[string]contract.Document) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func (s Service) readObjectBatch(ctx context.Context, in contract.Document, prefix, namesField, idKey string, filter bool, docs map[string]contract.Document) error {
	entries, err := s.Store.ListDirectory(ctx, "", prefix)
	if err != nil {
		return contract.ModelError("读取模板仓库目录失败")
	}
	request := map[string]bool{}
	if filter {
		raw, _ := in[namesField].([]any)
		allowed, err := contract.DocumentIDs(raw)
		if err != nil || len(allowed) > maxBulkTemplates {
			return contract.ModelError("筛选模板文件列表无效")
		}
		for _, name := range allowed {
			if !ValidObjectJSONName(name) {
				return contract.ModelError("模板文件名格式错误")
			}
			request[name] = true
		}
	}
	for _, entry := range entries {
		if entry.Folder {
			continue
		}
		name := path.Base(entry.Key)
		if !ValidObjectJSONName(name) || filter && !request[name] {
			continue
		}
		if len(docs) >= maxBulkTemplates {
			return contract.ModelError("仓库单次导入数量超过限制")
		}
		doc, err := s.readTemplateObject(ctx, entry.Key, idKey, strings.TrimSuffix(name, ".json"))
		if err != nil {
			return err
		}
		docs[doc.String(idKey)] = doc
	}
	return nil
}

func ValidObjectJSONName(name string) bool {
	id, ok := strings.CutSuffix(name, ".json")
	return ok && len(id) <= 255 && contract.GroupKey.MatchString(id) && id != "." && id != ".."
}

func (s Service) readTemplateObject(ctx context.Context, key, idKey, id string) (contract.Document, error) {
	b, err := s.Store.GetLimited(ctx, "", key, 16<<20)
	if err != nil {
		return nil, contract.ModelError("读取仓库 JSON 失败")
	}
	d, err := contract.DecodeDocument(b)
	if err != nil || d.String(idKey) != id {
		return nil, contract.ModelError("仓库 JSON 标识和对象文件名不一致")
	}
	return d, nil
}

func (s Service) readReferencedModel(ctx context.Context, prefix, app, parent string, models map[string]contract.Document) error {
	return s.readReferencedModelOnce(ctx, prefix, app, parent, models, map[string]bool{})
}

func (s Service) readReferencedModelOnce(ctx context.Context, prefix, app, id string, models map[string]contract.Document, seen map[string]bool) error {
	if seen[id] {
		return nil
	}
	if !ValidObjectJSONName(id+".json") || len(seen) >= maxBulkTemplates {
		return contract.ModelError("模板引用无效或引用数超过限制")
	}
	seen[id] = true
	m := models[id]
	if m == nil {
		var owner string
		err := s.DB.QueryRowContext(ctx, `SELECT coalesce(payload->>'appId','') FROM `+hiopsstore.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, contract.ModelFamily, id).Scan(&owner)
		if err == nil {
			if owner != app {
				return contract.ModelError("不能导入其他应用下的模板文件")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if len(models) >= maxBulkTemplates {
			return contract.ModelError("仓库单次导入数量超过限制")
		}
		m, err = s.readTemplateObject(ctx, prefix+"models/"+id+".json", "amId", id)
		if err != nil {
			return err
		}
		models[id] = m
	}
	for _, step := range m.Objects("steps") {
		if ref := StepDependency(step); ref != "" {
			if err := s.readReferencedModelOnce(ctx, prefix, app, ref, models, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s Service) readBatchConfigs(ctx context.Context, root string, collections ...map[string]contract.Document) (map[string]contract.Document, error) {
	configs := map[string]contract.Document{}
	for _, items := range collections {
		for _, item := range items {
			id := item.String("defaultFlageId")
			if id == "" || strings.EqualFold(id, "global") || configs[id] != nil {
				continue
			}
			if !ValidObjectJSONName(id+".json") || len(configs) >= maxBulkTemplates {
				return nil, contract.ModelError("默认配置标签无效或数量过多")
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

func StepDependency(point contract.Document) string {
	switch point.String("stepType") {
	case "app":
		return point.String("amId")
	case "sleepStep":
		return point.String("startAmId")
	}
	return ""
}

func ImportBundleMember(ctx context.Context, tx *sql.Tx, app, actor, id string, archive TemplateFile, nodes map[string]contract.Document, uploaded map[string]string, visiting map[string]bool, pull, replace bool, installationKey string) (string, error) {
	if output := uploaded[id]; output != "" {
		return output, nil
	}
	if visiting[id] {
		return "", contract.ModelError("模板之间存在循环依赖")
	}
	existing, err := contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, false)
	if err == nil && (!replace || nodes[id] == nil) {
		return existing.String("amId"), nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if pull && existing == nil {
		var foreign bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+hiopsstore.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2)`, contract.ModelFamily, id).Scan(&foreign); err != nil {
			return "", err
		}
		if foreign {
			return "", contract.ModelError("不能导入其他应用下的模板文件")
		}
	}
	child := nodes[id]
	if child == nil {
		return "", contract.ModelError(fmt.Sprintf("文件包缺少成员模板[%s]数据", id))
	}
	visiting[id] = true
	defer delete(visiting, id)
	for _, step := range child.Objects("steps") {
		key := ""
		switch step.String("stepType") {
		case "app":
			key = "amId"
		case "sleepStep":
			key = "startAmId"
		}
		if ref := step.String(key); key != "" && ref != "" {
			value, err := ImportBundleMember(ctx, tx, app, actor, ref, archive, nodes, uploaded, visiting, pull, replace, installationKey)
			if err != nil {
				return "", err
			}
			step[key] = value
		}
	}
	newID, err := StoreModelDocument(ctx, tx, app, actor, TemplateFile{Doc: child, Files: archive.Files}, replace, installationKey)
	if err != nil {
		return "", err
	}
	uploaded[id] = newID
	return newID, nil
}

func SaveBundleConfig(ctx context.Context, tx *sql.Tx, app, actor string, bundle contract.Document) error {
	id := bundle.String("confId")
	if !ValidObjectJSONName(id+".json") || strings.TrimSpace(bundle.String("labelName")) == "" {
		return contract.ModelError("默认配置的标签名或 ID 无效")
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
			return contract.ModelError("配置标签不属于当前应用")
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	label := contract.Document{"confId": id, "appId": app, "labelName": bundle["labelName"], "attribute": bundle["attribute"], "createdBy": actor}
	data, err := json.Marshal(label)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES('ops_configlabel_t',$1,$2)`, id, data); err != nil {
		return err
	}
	for _, param := range parameters {
		key, kind := param.String("key"), param.String("type")
		rowID := contract.UUID()
		row := contract.Document{"paramsId": rowID, "confId": id, "appId": app, "key": key, "type": kind, "name": param["name"], "value": param["value"], "desc": param["desc"], "createdBy": actor}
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

func portableBundleConfigValues(bundle contract.Document) ([]contract.Document, error) {
	if raw := bundle["configs"]; raw != nil {
		values, ok := raw.([]any)
		if !ok || len(values) > 1000 {
			return nil, contract.ModelError("模板配置参数列表无效")
		}
	}
	seen := map[string]bool{}
	parameters := []contract.Document{}
	for _, param := range bundle.Objects("configs") {
		key, kind := param.String("key"), strings.ToLower(param.String("type"))
		if key == "" || seen[key] {
			return nil, contract.ModelError("配置参数键为空或重复")
		}
		seen[key] = true
		switch kind {
		case "pwd", "password":
			if param["redacted"] != true || param["value"] != nil {
				return nil, contract.ModelError("配置包含密码项，请在目标环境单独配置")
			}
			continue
		case "string", "json", "hosts":
		default:
			return nil, contract.ModelError("配置包参数类型无效")
		}
		param["type"] = kind
		parameters = append(parameters, param)
	}
	return parameters, nil
}
