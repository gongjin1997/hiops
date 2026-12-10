package kitting

import (
	"encoding/json"
	"net/http"
	"path"
	"strings"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
)

func (s Service) RegisterObjectImports(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+contract.FilePrefix+"/upLoadAppModel/json", access(s.Handle(s.importModelFromS3)))
	mux.Handle("POST "+contract.GroupPrefix+"/import/json", access(s.Handle(s.importGroupFromS3)))
	mux.Handle("POST "+contract.SyncPrefix+"/importJson", access(s.Handle(s.importModelOrGroupFromS3)))
}

func (s Service) importModelFromS3(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.importObjectJSON(r, in, "model", false)
}

func (s Service) importGroupFromS3(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.importObjectJSON(r, in, "groupModel", false)
}

func (s Service) importModelOrGroupFromS3(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.importObjectJSON(r, in, "", true)
}

func modelObjectKey(app, raw string) (string, bool) {
	key := strings.TrimPrefix(raw, "S3File:")
	if app == "" || !contract.GroupKey.MatchString(app) || key == "" || len(key) > 1024 ||
		path.Clean(key) != key || strings.HasPrefix(key, "/") || strings.ContainsAny(key, ":\\\x00\r\n") ||
		!strings.EqualFold(path.Ext(key), ".json") {
		return "", false
	}
	pieces := strings.Split(key, "/")
	// Published push paths include the release version. Direct uploads can also
	// place the application's files under its root prefix.
	if len(pieces) > 1 && pieces[0] == app || len(pieces) > 3 && pieces[len(pieces)-4] == app && pieces[len(pieces)-3] == "templates" {
		return key, true
	}
	return "", false
}

func (s Service) importObjectJSON(r *http.Request, in contract.Document, expectedType string, includeData bool) (contract.Reply, error) {
	if expectedType != "" && in.String("jsonPath") == "" {
		return contract.Reply{}, contract.ModelError("Input parameter [jsonPath] can not be null!")
	}
	raw, version, storage, err := s.readJSONImportSource(r, in)
	if err != nil {
		return contract.Reply{}, err
	}
	return s.importTemplateJSON(r, raw, version, storage, expectedType, includeData)
}

func (s Service) importTemplateJSON(r *http.Request, raw []byte, version, storage, expectedType string, includeData bool) (contract.Reply, error) {
	app := contract.AppID(r)
	model, err := contract.DecodeDocument(raw)
	if err != nil || model == nil {
		return contract.Reply{}, contract.ModelError("导入 JSON 格式异常")
	}
	if err := normalizeBundleMembers(model); err != nil {
		return contract.Reply{}, err
	}
	if version != "" && model.String("appId") != app {
		return contract.Reply{}, contract.ModelError("齐套模板不属于当前应用")
	}
	modelType := "model"
	if model.String("amId") == "" && model.String("id") != "" && len(model.Objects("appMemberArray")) > 0 {
		modelType = "groupModel"
	}
	if expectedType != "" && modelType != expectedType {
		return contract.Reply{}, contract.ModelError("JSON 文件不是所请求的模板类型")
	}
	configs := map[string]contract.Document{}
	if err := collectJSONBundleConfig(model, configs); err != nil {
		return contract.Reply{}, err
	}
	files := make(map[string][]byte)
	if version != "" {
		parts := map[string]contract.Document{}
		if modelType == "model" {
			parts[model.String("amId")] = model
		}
		for _, member := range model.Objects("appMemberArray") {
			if member.String("appId") != app {
				return contract.Reply{}, contract.ModelError("齐套运行组包含其他应用模板")
			}
			id := member.String("amId")
			if id == "" || parts[id] != nil {
				return contract.Reply{}, contract.ModelError("齐套运行组成员无效或重复")
			}
			parts[id] = member
		}
		archive, err := s.kittingPackageFiles(r.Context(), version, storage, "", parts)
		if err != nil {
			return contract.Reply{}, err
		}
		files = archive.Files
	}
	remaining := int64(attachment.MaxJSONBundleAttachments)
	for _, file := range files {
		remaining -= int64(len(file))
	}
	if modelType == "model" {
		if err := attachment.New(s.Service).ResolveJSONBundleAttachments(r.Context(), app, model, files, &remaining); err != nil {
			return contract.Reply{}, err
		}
	}
	if modelType == "groupModel" {
		for _, member := range model.Objects("appMemberArray") {
			if err := collectJSONBundleConfig(member, configs); err != nil {
				return contract.Reply{}, err
			}
			if err := attachment.New(s.Service).ResolveJSONBundleAttachments(r.Context(), app, member, files, &remaining); err != nil {
				return contract.Reply{}, err
			}
			id := member.String("amId")
			if !contract.GroupKey.MatchString(id) || len(id) > 255 {
				return contract.Reply{}, contract.ModelError("运行组成员模板 JSON 无效")
			}
			raw, err := json.Marshal(member)
			if err != nil {
				return contract.Reply{}, err
			}
			name := "members/" + id + ".json"
			if _, present := files[name]; present {
				return contract.Reply{}, contract.ModelError("运行组成员模板 ID 重复")
			}
			files[name] = raw
		}
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	if modelType == "model" {
		if err = s.CheckLibraryModel(r, tx, true); err != nil {
			return contract.Reply{}, err
		}
	}
	if err = contract.LockModelWrites(ctx, tx); err != nil {
		return contract.Reply{}, err
	}
	target := attachment.TemplateFile{Doc: model, Files: files}
	actor := r.Header.Get("userid")
	for _, configID := range attachment.OrderedDocumentIDs(configs) {
		if err := attachment.SaveBundleConfig(ctx, tx, app, actor, configs[configID]); err != nil {
			return contract.Reply{}, err
		}
	}
	var id string
	if modelType == "groupModel" {
		id, err = attachment.ImportGroupArchive(ctx, tx, app, actor, target, s.CredentialKey, version != "" && includeData)
	} else {
		id, err = attachment.StoreModelDocument(ctx, tx, app, actor, target, version != "" && includeData, s.CredentialKey)
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "file.import.json", id)
	out := contract.Reply{Code: "200"}
	if includeData {
		out.Data = contract.Document{"id": id, "type": modelType}
	}
	return out, nil
}

// collectJSONBundleConfig validates the bundled label and binds its generated
// document to the default label used when the imported template is deployed.
func collectJSONBundleConfig(item contract.Document, configs map[string]contract.Document) error {
	if item["configData"] == nil {
		return nil
	}
	config := contract.ObjectField(item, "configData")
	id := config.String("confId")
	if config == nil || !attachment.ValidObjectJSONName(id+".json") || strings.TrimSpace(config.String("labelName")) == "" {
		return contract.ModelError("模板配置标签无效")
	}
	if current := item.String("defaultFlageId"); current != "" && !strings.EqualFold(current, "global") && current != id {
		return contract.ModelError("模板的默认配置标识与包内标签不一致")
	}
	if previous := configs[id]; previous != nil {
		oldJSON, oldErr := json.Marshal(previous)
		newJSON, newErr := json.Marshal(config)
		if oldErr != nil || newErr != nil || string(oldJSON) != string(newJSON) {
			return contract.ModelError("模板包内同一配置标识的内容不一致")
		}
	}
	if value, exists := config["configs"]; exists && value != nil {
		if entries, ok := value.([]any); !ok || len(entries) > 1000 {
			return contract.ModelError("模板配置参数列表无效")
		}
	}
	item["defaultFlageId"] = id
	configs[id] = config
	return nil
}

func normalizeBundleMembers(item contract.Document) error {
	if members, ok := item["appMemberArray"].(string); ok {
		var list []any
		if err := json.Unmarshal([]byte(members), &list); err != nil {
			return contract.ModelError("运行组成员模板 JSON 无效")
		}
		item["appMemberArray"] = list
	}
	return nil
}
