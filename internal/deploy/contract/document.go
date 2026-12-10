package contract

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/objectstore"
	hiopsstore "hiops/internal/store"
)

const (
	FilePrefix                = ServicePrefix + "/file"
	MetaSourcePrefix          = ServicePrefix + "/metasource"
	SyncPrefix                = ServicePrefix + "/appModelSync"
	ComponentTemplatePrefix   = ServicePrefix + "/component/template"
	ComponentTypeGeneral      = "通用"
	ComponentStatusActive     = "active"
	ComponentStatusDisabled   = "已停用"
	VersionedModelPrefix      = Prefix + "/version"
	AppModelVersionPrefix     = ServicePrefix + "/appModelVersion"
	VersionedGroupPrefix      = GroupPrefix + "/version"
	AppModelGroupVersionPref  = ServicePrefix + "/appModelGroupVersion"
	ModelFamily               = "dp_appmodel_t"
	ModelGroupFamily          = "dp_appmodelgroup_t"
	ModelGroupJobFamily       = "dp_appmodelgroupjob_t"
	ModelJobFamily            = "dp_appmodel_job_t"
	TaskFamily                = "dp_appmodel_task_t"
	TaskLogFamily             = "dp_appmodel_tasklog_t"
	JobLogFamily              = "dp_appmodel_joblog_t"
	StackGroupFamily          = "dp_stack_group_t"
	StackDataFamily           = "dp_stack_data_t"
	StackLogFamily            = "dp_stack_log_t"
	StackConfigWorkFamily     = hiopsstore.LegacyTablePrefix + "stack_config_work"
	StackConfigSource         = "stack-config"
	GroupArchiveFamily        = "appdeploy_group_archive"
	IACJobFamily              = "iac_job_t"
	IACSubJobFamily           = "iac_sub_job_t"
	TimeFormat                = "2006-01-02 15:04:05"
	VersionedModelFamily      = "dp_appmodel_new_t"
	VersionedModelGroupFamily = "dp_appmodelgroup_new_t"
)

// Schema runs in the installed schema and in each environment's business schema.
// Duplicate historical documents can still be inspected and repaired in place.
const Schema = `
CREATE INDEX ` + hiopsstore.LegacyTablePrefix + `appmodel_name_version ON ` + hiopsstore.LegacyTablePrefix + `deployment_doc
 ((payload->>'appId'), (payload->>'amName'), (payload->>'amVersion'))
 WHERE family='dp_appmodel_t';
CREATE INDEX ` + hiopsstore.LegacyTablePrefix + `appmodel_update_date ON ` + hiopsstore.LegacyTablePrefix + `deployment_doc
 ((payload->>'amType'), (payload->>'lasteUpadteDate') DESC, seq DESC)
 WHERE family='dp_appmodel_t';
`

var (
	GroupKey            = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	ParameterRegex      = regexp.MustCompile(`\$\{([\w-]+(?:\.[\w-]+)?)(\[[^{}]*\])*\}`)
	QueryParameterRegex = regexp.MustCompile(`\$\{([\w-]+)\}`)
	HostParameterRegex  = regexp.MustCompile(`^(\$\{(\w+\.)?\w+(\[(\d,)*\d\])?\})+$`)
	SaltVariableRegex   = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")
	IACFileUserRegex    = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.-]{0,31}|[0-9]{1,10})$`)
)

// Provider is retained as an empty options placeholder for backward-compatible
// Register call signatures after deleting cloud gateway script execution.
type Provider struct{}

// ProtectedTargetAuthorizer checks whether a deployment reaching actual hosts
// requires an approved change plan and verifies any caller-declared target
// against those hosts (方案 6.7 / ISS-11).
type ProtectedTargetAuthorizer func(ctx context.Context, tx *sql.Tx, declaredTarget, changePlanID string, hosts []string, allowEmptyHosts bool) (resolvedTarget string, verifiedChangeID string, err error)

type IACAgentOperations struct {
	Authorize    func(context.Context, *sql.Tx, string) (bool, error)
	Files        IACFileRegistry
	ModelFiles   ModelFileTransport
	ModelScripts ModelScriptTransport
	Scripts      IACScriptRegistry
	Nodes        func(context.Context, *sql.Tx, string, string, string, []string) (map[string]IACNode, error)
	SaltNodes    func(context.Context, *sql.Tx, string, string, string, []string) (map[string]IACNode, error)
}

// StorageSources contains deployment object storage and its optional read-only
// directory of release versions.
type StorageSources struct {
	IACAgent                            IACAgentOperations
	AuthorizeStackConfigText            func(*http.Request, *sql.Tx) (bool, error)
	StackStatus                         StackStatusBackend
	StackCommandExec                    StackCommandBackend
	StackCheckRunner                    StackCheckRunner
	IACInstallMinion                    IACInstallMinionBackend
	ConfigWorkKey                       string
	Objects                             objectstore.ObjectStore
	CredentialKey                       string
	KittingKitRoot                      string
	KittingBucket                       string
	CheckManagedTargets                 func(*http.Request, []string) (bool, error)
	AuthorizeWork                       func(context.Context, string) (bool, error)
	ParameterEnvironment, ParameterApp  string
	AuthorizeParameterDefaults          func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeDeploymentDictionary       func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeProtectedParameterDefaults func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeStackDeploy                func(context.Context, *sql.Tx, string, string, bool) (bool, error)
	AuthorizeRuntimeWrite               func(context.Context, *sql.Tx, string, string) (bool, error)
	AuthorizeLibraryModel               func(*http.Request, *sql.Tx, bool) (bool, error)
	AuthorizeLibraryRead                func(*http.Request, *sql.Tx) (bool, error)
	AuthorizeProtectedTarget            ProtectedTargetAuthorizer
}

type Document map[string]any

func (d Document) String(key string) string {
	switch v := d[key].(type) {
	case string:
		return v
	case json.Number:
		return string(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

func (d Document) Objects(key string) []Document {
	values, _ := d[key].([]any)
	result := make([]Document, len(values))
	for i, value := range values {
		switch obj := value.(type) {
		case map[string]any:
			result[i] = obj
		case Document:
			result[i] = obj
		}
	}
	return result
}

type ModelError string

func (e ModelError) Error() string { return string(e) }

type Reply struct {
	Code    string   `json:"code"`
	Data    any      `json:"data,omitempty"`
	Total   *int     `json:"total,omitempty"`
	Message string   `json:"msg,omitempty"`
	Fields  Document `json:"-"`
}

type Operation func(*http.Request, Document) (Reply, error)

type Service struct {
	DB                                  *sql.DB
	Audit                               func(*http.Request, string, string)
	Provider                            *Provider
	Store                               objectstore.ObjectStore
	CredentialKey                       string
	ConfigWorkKey                       string
	KittingKitRoot                      string
	KittingBucket                       string
	CheckManagedTargets                 func(*http.Request, []string) (bool, error)
	IACInstallMinion                    IACInstallMinionBackend
	ModelFileApproval                   string
	IACAgent                            IACAgentOperations
	AuthorizeStackConfigText            func(*http.Request, *sql.Tx) (bool, error)
	StackStatus                         StackStatusBackend
	StackCommandExec                    StackCommandBackend
	StackCheckRunner                    StackCheckRunner
	AuthorizeWork                       func(context.Context, string) (bool, error)
	ParameterEnvironment, ParameterApp  string
	AuthorizeParameterDefaults          func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeDeploymentDictionary       func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeProtectedParameterDefaults func(context.Context, *sql.Tx, string) (bool, error)
	AuthorizeStackDeploy                func(context.Context, *sql.Tx, string, string, bool) (bool, error)
	AuthorizeRuntimeWrite               func(context.Context, *sql.Tx, string, string) (bool, error)
	AuthorizeLibraryModel               func(*http.Request, *sql.Tx, bool) (bool, error)
	AuthorizeLibraryRead                func(*http.Request, *sql.Tx) (bool, error)
	AuthorizeProtectedTarget            ProtectedTargetAuthorizer
}

func NewService(db *sql.DB, audit func(*http.Request, string, string), provider *Provider, sources StorageSources) Service {
	return Service{
		DB:                                  db,
		Audit:                               audit,
		Provider:                            provider,
		Store:                               sources.Objects,
		CredentialKey:                       sources.CredentialKey,
		ConfigWorkKey:                       sources.ConfigWorkKey,
		KittingKitRoot:                      sources.KittingKitRoot,
		KittingBucket:                       sources.KittingBucket,
		CheckManagedTargets:                 sources.CheckManagedTargets,
		IACInstallMinion:                    sources.IACInstallMinion,
		IACAgent:                            sources.IACAgent,
		AuthorizeStackConfigText:            sources.AuthorizeStackConfigText,
		StackStatus:                         sources.StackStatus,
		StackCommandExec:                    sources.StackCommandExec,
		StackCheckRunner:                    sources.StackCheckRunner,
		AuthorizeWork:                       sources.AuthorizeWork,
		ParameterEnvironment:                sources.ParameterEnvironment,
		ParameterApp:                        sources.ParameterApp,
		AuthorizeParameterDefaults:          sources.AuthorizeParameterDefaults,
		AuthorizeDeploymentDictionary:       sources.AuthorizeDeploymentDictionary,
		AuthorizeProtectedParameterDefaults: sources.AuthorizeProtectedParameterDefaults,
		AuthorizeStackDeploy:                sources.AuthorizeStackDeploy,
		AuthorizeRuntimeWrite:               sources.AuthorizeRuntimeWrite,
		AuthorizeLibraryModel:               sources.AuthorizeLibraryModel,
		AuthorizeLibraryRead:                sources.AuthorizeLibraryRead,
		AuthorizeProtectedTarget:            sources.AuthorizeProtectedTarget,
	}
}

func IsRead(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch r.URL.Path {
	case Prefix + "/query", GroupPrefix + "/query", GroupPrefix + "/jobStack",
		FilePrefix + "/clearModelFiles", FilePrefix + "/queryOpsManFiles",
		StackPrefix + "/queryGroup", StackPrefix + "/queryStack", StackPrefix + "/queryStackLog",
		DeployPrefix + "/queryConfigs", DeployPrefix + "/queryGroup", StackPrefix + "/querAppConfig",
		MetaSourcePrefix + "/queryMetaSrcByType",
		ComponentTemplatePrefix + "/query", VersionedModelPrefix + "/query", AppModelVersionPrefix + "/queryVersion",
		VersionedGroupPrefix + "/query", AppModelGroupVersionPref + "/queryVersion":
		return true
	}
	return false
}

func (s Service) Handle(op Operation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := RequestObject(w, r)
		var result Reply
		if err != nil {
			result = Reply{Code: "201", Message: "请求内容须为 JSON 对象"}
		} else {
			result, err = op(r, in)
			if err != nil {
				result = ErrorReply(err)
			}
		}
		WriteReply(w, result)
	})
}

func (s Service) LockWrites(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	err = LockModelWrites(ctx, tx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (s Service) Record(r *http.Request, operation, id string) {
	if s.Audit != nil {
		s.Audit(r, operation, id)
	}
}

func (s Service) CheckLibraryModel(r *http.Request, tx *sql.Tx, importJSON bool) error {
	if s.AuthorizeLibraryModel == nil {
		return nil
	}
	ok, err := s.AuthorizeLibraryModel(r, tx, importJSON)
	if err != nil {
		return err
	}
	if !ok {
		return ModelError("当前环境尚未授予此模板业务接口权限")
	}
	return nil
}

func ErrorReply(err error) Reply {
	var business ModelError
	if errors.As(err, &business) {
		return Reply{Code: "201", Message: business.Error()}
	}
	log.Printf("hiops application templates: %v", err)
	return Reply{Code: "201", Message: "应用模板操作失败，请稍后重试"}
}

func WriteReply(w http.ResponseWriter, result Reply) {
	w.Header().Set("Content-Type", "application/json")
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	if result.Fields != nil {
		result.Fields["code"] = result.Code
		_ = encoder.Encode(result.Fields)
		return
	}
	_ = encoder.Encode(result)
}

func RequestObject(w http.ResponseWriter, r *http.Request) (Document, error) {
	in := Document{}
	if r.Method == http.MethodGet || r.Body == http.NoBody || r.ContentLength == 0 {
		return in, nil
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.UseNumber()
	if err := decoder.Decode(&in); err != nil || in == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, ModelError("请求内容须为 JSON 对象")
	}
	return in, nil
}

func AppID(r *http.Request) string { return r.Header.Get("appid") }

func UUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

func Pagination(in Document) (int64, int64, error) {
	if in.String("pageNum") == "" || in.String("pageSize") == "" {
		return 0, 0, nil
	}
	page, e1 := strconv.ParseInt(in.String("pageNum"), 10, 32)
	size, e2 := strconv.ParseInt(in.String("pageSize"), 10, 32)
	if e1 != nil || e2 != nil || page < 1 || size < 1 {
		return 0, 0, ModelError("pageNum或pageSize参数必须大于0的正整数!")
	}
	return page, size, nil
}

func ListDefaults(in Document) (int64, int64, error) {
	if in.String("pageNum") == "" {
		in["pageNum"] = "1"
	}
	if in.String("pageSize") == "" {
		in["pageSize"] = "15"
	}
	return Pagination(in)
}

func DocumentIDs(raw []any) ([]string, error) {
	ids := make([]string, 0, len(raw))
	for _, value := range raw {
		id, ok := value.(string)
		if !ok || strings.TrimSpace(id) == "" || len(id) > 255 {
			return nil, ModelError("模板标识无效")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func DecodeDocument(raw []byte) (Document, error) {
	var d Document
	err := json.Unmarshal(raw, &d)
	return d, err
}

func ReadDocuments(rows *sql.Rows, idKey string) ([]Document, error) {
	defer rows.Close()
	result := make([]Document, 0)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		doc, err := DecodeDocument(raw)
		if err != nil {
			return nil, err
		}
		doc[idKey] = id
		if idKey == "amId" {
			if err := NormalizeInstallDeclarations(doc, doc.Objects("steps")); err != nil {
				return nil, err
			}
		}
		result = append(result, doc)
	}
	return result, rows.Err()
}

func FindDocument(ctx context.Context, tx *sql.Tx, family, id, idKey, app string, shared bool) (Document, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `
SELECT payload FROM `+hiopsstore.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2
 AND (payload->>'appId'=$3 OR ($4 AND upper(payload->>'share')='Y'))`, family, id, app, shared).Scan(&raw)
	if err != nil {
		return nil, err
	}
	doc, err := DecodeDocument(raw)
	if err == nil {
		doc[idKey] = id
		if family == ModelFamily {
			if err := NormalizeInstallDeclarations(doc, doc.Objects("steps")); err != nil {
				return nil, err
			}
		}
	}
	return doc, err
}

func SaveDocument(ctx context.Context, tx *sql.Tx, family, id string, doc Document) error {
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO `+hiopsstore.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES ($1,$2,$3)
ON CONFLICT(family,id) DO UPDATE SET payload=EXCLUDED.payload`, family, id, raw)
	return err
}

func LockModelWrites(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':hiops-appmodel',0))`)
	return err
}

func StepError(position int, step Document, message string) error {
	return ModelError(fmt.Sprintf("执行第%d个steps步骤[%s]校验异常：%s", position, step.String("stepName"), message))
}

func SetGroupFields(ctx context.Context, tx *sql.Tx, app string, group, in Document) error {
	for _, field := range []string{"groupName", "groupVersion", "serviceName", "microService"} {
		value := in.String(field)
		if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > 64 || field != "groupName" && !GroupKey.MatchString(value) {
			return ModelError("运行组字段 " + field + " 无效")
		}
		group[field] = value
	}
	if utf8.RuneCountInString(in.String("descInfo")) > 256 {
		return ModelError("运行组说明长度不能超过 256")
	}
	for _, field := range []string{"descInfo", "defaultFlageId", "defaultFlageName"} {
		if _, ok := in[field]; ok {
			group[field] = in.String(field)
		}
	}
	members := in.Objects("amMembers")
	if len(members) < 1 || len(members) > 100 {
		return ModelError("模板成员数量超过允许范围（1 - 100）")
	}
	validated := make([]Document, 0, len(members))
	for _, member := range members {
		id, alias := member.String("amId"), member.String("aliaName")
		if id == "" || strings.TrimSpace(alias) == "" || utf8.RuneCountInString(alias) > 64 {
			return ModelError("模板成员 ID 或别名无效")
		}
		model, err := FindDocument(ctx, tx, ModelFamily, id, "amId", app, true)
		if errors.Is(err, sql.ErrNoRows) {
			return ModelError(fmt.Sprintf("成员模板[%s]已不存在或不可访问", id))
		}
		if err != nil {
			return err
		}
		validated = append(validated, Document{"amId": id, "amName": model["amName"], "aliaName": alias})
	}
	group["amMembers"] = validated
	return nil
}

func ScriptTableExists(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('ops_script_t') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func TerminalJob(state string) bool {
	switch strings.ToLower(state) {
	case "fail", "success", "timeout", "stop":
		return true
	}
	return false
}

func ExternallyDispatchedJob(job Document) bool {
	return job.String("executor") == "salt-application" || job.String("providerJobId") != ""
}
