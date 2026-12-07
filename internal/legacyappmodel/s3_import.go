package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path"
	"strings"

	"liveops/internal/legacyobject"
)

const SyncPrefix = ServicePrefix + "/appModelSync"

func (s service) registerObjectImports(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+FilePrefix+"/upLoadAppModel/json", access(s.handle(s.importModelFromS3)))
	mux.Handle("POST "+GroupPrefix+"/import/json", access(s.handle(s.importGroupFromS3)))
	mux.Handle("POST "+SyncPrefix+"/importJson", access(s.handle(s.importModelOrGroupFromS3)))
}

func (s service) importModelFromS3(r *http.Request, in document) (reply, error) {
	return s.importObjectJSON(r, in, "model", false)
}

func (s service) importGroupFromS3(r *http.Request, in document) (reply, error) {
	return s.importObjectJSON(r, in, "groupModel", false)
}

func (s service) importModelOrGroupFromS3(r *http.Request, in document) (reply, error) {
	return s.importObjectJSON(r, in, "", true)
}

func modelObjectKey(app, raw string) (string, bool) {
	key := strings.TrimPrefix(raw, "S3File:")
	if app == "" || !groupKey.MatchString(app) || key == "" || len(key) > 1024 ||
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

func (s service) importObjectJSON(r *http.Request, in document, expectedType string, includeData bool) (reply, error) {
	if expectedType != "" && in.string("jsonPath") == "" {
		return reply{}, modelError("Input parameter [jsonPath] can not be null!")
	}
	raw, version, storage, err := s.readJSONImportSource(r, in)
	if err != nil {
		return reply{}, err
	}
	return s.importTemplateJSON(r, raw, version, storage, expectedType, includeData)
}

func (s service) importTemplateJSON(r *http.Request, raw []byte, version, storage, expectedType string, includeData bool) (reply, error) {
	app := appID(r)
	model, err := decodeDocument(raw)
	if err != nil || model == nil {
		return reply{}, modelError("导入 JSON 格式异常")
	}
	if err := normalizeBundleMembers(model); err != nil {
		return reply{}, err
	}
	if version != "" && model.string("appId") != app {
		return reply{}, modelError("齐套模板不属于当前应用")
	}
	modelType := "model"
	if model.string("amId") == "" && model.string("id") != "" && len(model.objects("appMemberArray")) > 0 {
		modelType = "groupModel"
	}
	if expectedType != "" && modelType != expectedType {
		return reply{}, modelError("JSON 文件不是所请求的模板类型")
	}
	if err := s.checkModelXACTemplates(r.Context(), app, r.Header.Get("userid"), model); err != nil {
		return reply{}, err
	}
	configs := map[string]document{}
	if err := collectJSONBundleConfig(model, configs); err != nil {
		return reply{}, err
	}
	files := make(map[string][]byte)
	if version != "" {
		parts := map[string]document{}
		if modelType == "model" {
			parts[model.string("amId")] = model
		}
		for _, member := range model.objects("appMemberArray") {
			if member.string("appId") != app {
				return reply{}, modelError("齐套运行组包含其他应用模板")
			}
			id := member.string("amId")
			if id == "" || parts[id] != nil {
				return reply{}, modelError("齐套运行组成员无效或重复")
			}
			parts[id] = member
		}
		archive, err := s.kittingPackageFiles(r.Context(), version, storage, "", parts)
		if err != nil {
			return reply{}, err
		}
		files = archive.files
	}
	remaining := int64(maxJSONBundleAttachments)
	for _, file := range files {
		remaining -= int64(len(file))
	}
	if modelType == "model" {
		if err := s.resolveJSONBundleAttachments(r.Context(), app, model, files, &remaining); err != nil {
			return reply{}, err
		}
	}
	if modelType == "groupModel" {
		for _, member := range model.objects("appMemberArray") {
			if err := collectJSONBundleConfig(member, configs); err != nil {
				return reply{}, err
			}
			if err := s.resolveJSONBundleAttachments(r.Context(), app, member, files, &remaining); err != nil {
				return reply{}, err
			}
			id := member.string("amId")
			if !groupKey.MatchString(id) || len(id) > 255 {
				return reply{}, modelError("运行组成员模板 JSON 无效")
			}
			raw, err := json.Marshal(member)
			if err != nil {
				return reply{}, err
			}
			name := "members/" + id + ".json"
			if _, present := files[name]; present {
				return reply{}, modelError("运行组成员模板 ID 重复")
			}
			files[name] = raw
		}
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	if modelType == "model" {
		if err = s.checkLibraryModel(r, tx, true); err != nil {
			return reply{}, err
		}
	}
	if err = lockModelWrites(ctx, tx); err != nil {
		return reply{}, err
	}
	target := templateFile{doc: model, files: files}
	actor := r.Header.Get("userid")
	for _, configID := range orderedDocumentIDs(configs) {
		if err := saveBundleConfig(ctx, tx, app, actor, configs[configID]); err != nil {
			return reply{}, err
		}
	}
	var id string
	if modelType == "groupModel" {
		id, err = importGroupArchive(ctx, tx, app, actor, target, s.credentialKey, version != "" && includeData)
	} else {
		id, err = storeModelDocument(ctx, tx, app, actor, target, version != "" && includeData, s.credentialKey)
	}
	if err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "file.import.json", id)
	out := reply{Code: "200"}
	if includeData {
		out.Data = document{"id": id, "type": modelType}
	}
	return out, nil
}

// collectJSONBundleConfig validates the bundled label and binds its generated
// document to the default label used when the imported template is deployed.
func collectJSONBundleConfig(item document, configs map[string]document) error {
	if item["configData"] == nil {
		return nil
	}
	config := objectField(item, "configData")
	id := config.string("confId")
	if config == nil || !validObjectJSONName(id+".json") || strings.TrimSpace(config.string("labelName")) == "" {
		return modelError("模板配置标签无效")
	}
	if current := item.string("defaultFlageId"); current != "" && !strings.EqualFold(current, "global") && current != id {
		return modelError("模板的默认配置标识与包内标签不一致")
	}
	if previous := configs[id]; previous != nil {
		oldJSON, oldErr := json.Marshal(previous)
		newJSON, newErr := json.Marshal(config)
		if oldErr != nil || newErr != nil || string(oldJSON) != string(newJSON) {
			return modelError("模板包内同一配置标识的内容不一致")
		}
	}
	if value, exists := config["configs"]; exists && value != nil {
		if entries, ok := value.([]any); !ok || len(entries) > 1000 {
			return modelError("模板配置参数列表无效")
		}
	}
	item["defaultFlageId"] = id
	configs[id] = config
	return nil
}

// StorageSources contains deployment object storage and its optional read-only
// directory of release versions.
// PackageNodeBinder resolves the exact enrolled node identities and current
// deployment grant in the environment transaction. The opaque node binding
// changes if a node is re-enrolled under the same name or address.
type PackageNodeBinder func(context.Context, *sql.Tx, string, string, map[string]string) (map[string]string, error)

type StorageSources struct {
	IACAgent                            IACAgentOperations
	AuthorizeStackConfigText            func(*http.Request, *sql.Tx) (bool, error)
	StackStatus                         StackStatusBackend
	IACInstallMinion                    IACInstallMinionBackend
	BindPackageNodes                    PackageNodeBinder
	BindIACScriptNodes                  IACScriptNodeBinder
	ConfigWorkKey                       string
	Objects                             legacyobject.ObjectStore
	CredentialKey                       string
	KittingSFSRoot                      string
	KittingBucket                       string
	CheckManagedTargets                 func(*http.Request, []string) (bool, error)
	IngressProject, IngressAppID        string
	ResourceAgent                       ResourceAgentOperation
	AuthorizeWork                       func(context.Context, string) (bool, error)
	ParameterEnvironment, ParameterApp  string
	AuthorizeParameterDefaults          func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeDeploymentDictionary       func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeProtectedParameterDefaults func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeMasterReport               func(context.Context, *sql.Tx, string, string) (bool, error)
	AuthorizeHistoricalDNS              func(*http.Request, *sql.Tx) (bool, error)
	AuthorizeHistoricalGauss            func(*http.Request, *sql.Tx) (bool, error)
	AuthorizeCSBStack                   func(context.Context, *sql.Tx, string, string, bool) (bool, error)
	AuthorizeRuntimeWrite               func(context.Context, *sql.Tx, string, string) (bool, error)
	AuthorizeLibraryModel               func(*http.Request, *sql.Tx, bool) (bool, error)
	AuthorizeLibraryRead                func(*http.Request, *sql.Tx) (bool, error)
}

func RegisterWithStorage(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string), provider *Provider, store legacyobject.ObjectStore, key ...string) {
	sources := StorageSources{Objects: store}
	if len(key) > 0 {
		sources.CredentialKey = key[0]
	}
	RegisterWithStorageSources(m, db, access, audit, provider, sources)
}

func RegisterWithStorageSources(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string), provider *Provider, sources StorageSources) {
	s := service{db: db, audit: audit, provider: provider, store: sources.Objects, credentialKey: sources.CredentialKey, configWorkKey: sources.ConfigWorkKey, kittingSFSRoot: sources.KittingSFSRoot, kittingBucket: sources.KittingBucket, checkManagedTargets: sources.CheckManagedTargets, bindPackageNodes: sources.BindPackageNodes, ingressProject: sources.IngressProject, ingressAppID: sources.IngressAppID, resourceAgent: sources.ResourceAgent, authorizeWork: sources.AuthorizeWork, authorizeRuntimeWrite: sources.AuthorizeRuntimeWrite, parameterEnvironment: sources.ParameterEnvironment, parameterApp: sources.ParameterApp, authorizeParameterDefaults: sources.AuthorizeParameterDefaults, authorizeLibraryModel: sources.AuthorizeLibraryModel, authorizeLibraryRead: sources.AuthorizeLibraryRead}
	s.iacInstallMinion = sources.IACInstallMinion
	s.authorizeProtectedParameterDefaults = sources.AuthorizeProtectedParameterDefaults
	s.authorizeDeploymentDictionary = sources.AuthorizeDeploymentDictionary
	s.authorizeMasterReport = sources.AuthorizeMasterReport
	s.authorizeCSBStack = sources.AuthorizeCSBStack
	s.iacAgent = sources.IACAgent
	s.stackStatus = sources.StackStatus
	s.authorizeStackConfigText = sources.AuthorizeStackConfigText
	s.bindIACScriptNodes = sources.BindIACScriptNodes
	s.authorizeHistoricalDNS = sources.AuthorizeHistoricalDNS
	s.authorizeHistoricalGauss = sources.AuthorizeHistoricalGauss
	s.register(m, access)
}

func normalizeBundleMembers(item document) error {
	if members, ok := item["appMemberArray"].(string); ok {
		var list []any
		if err := json.Unmarshal([]byte(members), &list); err != nil {
			return modelError("运行组成员模板 JSON 无效")
		}
		item["appMemberArray"] = list
	}
	return nil
}

func (s service) checkLibraryModel(r *http.Request, tx *sql.Tx, importJSON bool) error {
	if s.authorizeLibraryModel == nil {
		return nil
	}
	ok, err := s.authorizeLibraryModel(r, tx, importJSON)
	if err != nil {
		return err
	}
	if !ok {
		return modelError("当前环境尚未授予此模板业务接口权限")
	}
	return nil
}
