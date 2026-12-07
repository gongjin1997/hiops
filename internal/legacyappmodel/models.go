// Package legacyappmodel serves the application deployment template API.
package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"liveops/internal/legacyobject"
)

const ServicePrefix = "/liveops/opsAppDeploy/api"
const Prefix = ServicePrefix + "/appModel"

// Schema runs in the installed schema and in each environment's business schema.
// Duplicate historical documents can still be inspected and repaired in place.
const Schema = `
CREATE INDEX liveops_appmodel_name_version ON liveops_deployment_doc
 ((payload->>'appId'), (payload->>'amName'), (payload->>'amVersion'))
 WHERE family='dp_appmodel_t';
CREATE INDEX liveops_appmodel_update_date ON liveops_deployment_doc
 ((payload->>'amType'), (payload->>'lasteUpadteDate') DESC, seq DESC)
 WHERE family='dp_appmodel_t';
`

const modelFamily = "dp_appmodel_t"
const modelGroupFamily = "dp_appmodelgroup_t"
const timeFormat = "2006-01-02 15:04:05"

type document map[string]any

type service struct {
	db                                  *sql.DB
	audit                               func(*http.Request, string, string)
	provider                            *Provider
	store                               legacyobject.ObjectStore
	credentialKey                       string
	configWorkKey                       string
	kittingSFSRoot                      string
	kittingBucket                       string
	checkManagedTargets                 func(*http.Request, []string) (bool, error)
	iacInstallMinion                    IACInstallMinionBackend
	modelFileApproval                   string
	iacAgent                            IACAgentOperations
	authorizeStackConfigText            func(*http.Request, *sql.Tx) (bool, error)
	stackStatus                         StackStatusBackend
	bindPackageNodes                    PackageNodeBinder
	bindIACScriptNodes                  IACScriptNodeBinder
	ingressProject, ingressAppID        string
	resourceAgent                       ResourceAgentOperation
	authorizeWork                       func(context.Context, string) (bool, error)
	parameterEnvironment, parameterApp  string
	authorizeParameterDefaults          func(context.Context, *sql.Tx, string) (bool, error)
	authorizeDeploymentDictionary       func(context.Context, *sql.Tx, string) (bool, error)
	authorizeProtectedParameterDefaults func(context.Context, *sql.Tx, string) (bool, error)
	authorizeMasterReport               func(context.Context, *sql.Tx, string, string) (bool, error)
	authorizeHistoricalDNS              func(*http.Request, *sql.Tx) (bool, error)
	authorizeHistoricalGauss            func(*http.Request, *sql.Tx) (bool, error)
	authorizeCSBStack                   func(context.Context, *sql.Tx, string, string, bool) (bool, error)
	authorizeRuntimeWrite               func(context.Context, *sql.Tx, string, string) (bool, error)
	authorizeLibraryModel               func(*http.Request, *sql.Tx, bool) (bool, error)
	authorizeLibraryRead                func(*http.Request, *sql.Tx) (bool, error)
}

type modelError string

func (e modelError) Error() string { return string(e) }

type reply struct {
	Code    string   `json:"code"`
	Data    any      `json:"data,omitempty"`
	Total   *int     `json:"total,omitempty"`
	Message string   `json:"msg,omitempty"`
	Fields  document `json:"-"`
}

type operation func(*http.Request, document) (reply, error)

func Register(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string)) {
	RegisterWithProvider(m, db, access, audit, nil)
}

func RegisterWithProvider(m *http.ServeMux, db *sql.DB, access func(http.Handler) http.Handler, audit func(*http.Request, string, string), provider *Provider) {
	RegisterWithStorage(m, db, access, audit, provider, legacyobject.ObjectStore{})
}

func (s service) register(m *http.ServeMux, access func(http.Handler) http.Handler) {
	s.registerModels(m, access)
	s.registerVersionedModels(m, access)
	s.registerComponentTemplates(m, access)
	s.registerGroups(m, access)
	s.registerGroupExecution(m, access)
	s.registerArchives(m, access)
	s.registerUploads(m, access)
	s.registerSubscriptions(m, access)
	s.registerStacks(m, access)
	s.registerJobs(m, access)
	s.registerEC2(m, access)
	s.registerGroupArchives(m, access)
	s.registerObjectImports(m, access)
	s.registerKitting(m, access)
	s.registerObjectPush(m, access)
	s.registerConfigQueries(m, access)
	s.registerTenantManager(m, access)
	s.registerTenants(m, access)
	s.registerResourceQueries(m, access)
	s.registerOpenServiceQueries(m, access)
	m.Handle("POST "+CSBOrderPath, s.subscriptionAccess(csbSubscriptionScope, access, s.handle(s.createCSBOrder)))
	m.Handle("POST "+CSBReportRetryPath, access(s.handle(s.retryCSBReport)))
	m.Handle("GET "+CSBOrderPath, access(http.HandlerFunc(s.listCSBOrders)))
	m.Handle("POST "+ResourceStackPrefix+"/queryService", access(s.handle(s.queryResourceStack)))
	m.Handle("POST "+ResourceStackPrefix+"/modifyStatckStatus", access(s.handle(s.modifyResourceStackStatus)))
	m.Handle("POST "+ResourceStackPrefix+"/modifyTaskStatusByInitToEnv", access(s.handle(s.modifyInitTaskStatus)))
	m.Handle("POST "+ResourceStackPrefix+"/initToenv", access(s.handle(s.initializeEnvironmentResources)))
	m.Handle("POST "+ResourceStackPrefix+"/v2.0/createService", s.subscriptionAccess("resource-open", access, s.handle(s.openResourceStackV2)))
	s.registerCloudAccounts(m, access)
	m.Handle("GET "+IACTemplatePrefix+"/job", access(s.handle(s.queryIACTemplateJob)))
	m.Handle("GET "+IACJobPrefix+"/logs/{id}", access(s.handle(s.queryIACJobLogs)))
	m.Handle("POST "+IACExecScriptPath, access(s.handle(s.executeIACScript)))
	m.Handle("POST "+IACJobPrefix+"/create", access(s.handleIACJobCreate()))
	m.Handle("POST "+IACJobPrefix+"/execJob", access(s.handle(s.executeLegacyIACPackage)))
	m.Handle("POST "+IACTemplatePrefix+"/deploy", access(s.handle(s.deployIACTemplate)))
}

func (s service) registerModels(m *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, op := range map[string]operation{
		"query":  s.query,
		"save":   s.save,
		"update": s.update,
		"delete": s.delete,
	} {
		m.Handle("POST "+Prefix+"/"+name, access(s.handle(op)))
	}
}

func IsRead(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch r.URL.Path {
	case Prefix + "/query", GroupPrefix + "/query", GroupPrefix + "/jobStack",
		FilePrefix + "/clearModelFiles", FilePrefix + "/queryOpsManFiles", SubscribePrefix + "/config/list", SubscribePrefix + "/list",
		StackPrefix + "/queryGroup", StackPrefix + "/queryStack", StackPrefix + "/queryStackLog",
		EC2Prefix + "/query", EC2Prefix + "/queryImages", EC2Prefix + "/flavorTypes", EC2Prefix + "/flavors", EC2TaskPrefix + "/query", DeployPrefix + "/queryConfigs",
		DeployPrefix + "/queryGroup", StackPrefix + "/querAppConfig", TenantManagerPrefix + "/query", ResourceStackPrefix + "/queryService", CloudAccountPrefix + "/query",
		TenantPrefix + "/queryTenatDatas", MetaSourcePrefix + "/queryMetaSrcByType", MetaSourcePrefix + "/queryOpSubs",
		OpenServicePrefix + "/queryOpenServer", OpenServicePrefix + "/queryServerName",
		ComponentTemplatePrefix + "/query", VersionedModelPrefix + "/query", AppModelVersionPrefix + "/queryVersion",
		VersionedGroupPrefix + "/query", AppModelGroupVersionPref + "/queryVersion":
		return true
	}
	return false
}

func (s service) handle(op operation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := requestObject(w, r)
		var result reply
		if err != nil {
			result = reply{Code: "201", Message: "请求内容须为 JSON 对象"}
		} else {
			result, err = op(r, in)
			if err != nil {
				result = errorReply(err)
			}
		}
		writeReply(w, result)
	})
}

func errorReply(err error) reply {
	var business modelError
	if errors.As(err, &business) {
		return reply{Code: "201", Message: business.Error()}
	}
	log.Printf("LiveOps application templates: %v", err)
	return reply{Code: "201", Message: "应用模板操作失败，请稍后重试"}
}

func writeReply(w http.ResponseWriter, result reply) {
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

func (d document) string(key string) string {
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

func (d document) objects(key string) []document {
	values, _ := d[key].([]any)
	result := make([]document, len(values))
	for i, value := range values {
		obj, _ := value.(map[string]any)
		result[i] = obj
	}
	return result
}

func appID(r *http.Request) string { return r.Header.Get("appid") }

func (s service) query(r *http.Request, in document) (reply, error) {
	page, size, err := pagination(in)
	if err != nil {
		return reply{}, err
	}
	ids, err := queryIDs(in)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	if err = s.checkLibraryModel(r, tx, false); err != nil {
		return reply{}, err
	}
	app := appID(r)
	where := ` FROM liveops_deployment_doc
WHERE family='dp_appmodel_t' AND (payload->>'appId'=$1 OR upper(payload->>'share')='Y')
  AND (cardinality($2::text[])=0 OR id=ANY($2) OR payload->>'amId'=ANY($2))
  AND ($3='' OR payload->>'amType'=$3)
  AND ($4='' OR strpos(payload->>'amName',$4)>0)
  AND ($5='' OR strpos(payload->>'amVersion',$5)>0)
  AND (NOT $6::boolean OR (payload->>'amType'='app' AND payload->'steps' @> '[{"stepType":"startStep"}]'))`
	startOnly := in.string("hasStart") == "true"
	args := []any{app, pq.Array(ids), in.string("amType"), in.string("amName"), in.string("amVersion"), startOnly}
	result := reply{Code: "200"}
	query := "SELECT id,payload" + where + " ORDER BY payload->>'lasteUpadteDate' DESC NULLS LAST,seq DESC"
	if page > 0 {
		var total int
		if err = tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); err != nil {
			return reply{}, err
		}
		result.Total = &total
		query += " LIMIT $7 OFFSET $8"
		args = append(args, size, (page-1)*size)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return reply{}, err
	}
	models, err := readDocuments(rows, "amId")
	if err != nil {
		return reply{}, err
	}

	related := map[string]document{}
	for _, model := range models {
		projectECSCredentials(model, model.string("appId") == app)
		steps := make([]document, 0)
		for _, step := range model.objects("steps") {
			if step == nil || startOnly && step.string("stepType") != "startStep" {
				continue
			}
			step["params"] = queryParams(step)
			if strings.EqualFold(step.string("stepType"), "app") {
				id := step.string("amId")
				child, found := related[id]
				if !found {
					child, err = findDocument(ctx, tx, modelFamily, id, "amId", app, true)
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return reply{}, err
					}
					if child != nil {
						projectECSCredentials(child, child.string("appId") == app)
					}
					related[id] = child
				}
				if child == nil {
					step["isError"] = "该应用模型已经不存在!"
					step["amName"] = step["stepName"]
				} else {
					step["amName"], step["amVersion"], step["descInfo"], step["steps"] = child["amName"], child["amVersion"], child["descInfo"], child["steps"]
				}
			}
			steps = append(steps, step)
		}
		model["steps"] = steps
	}
	result.Data = models
	return result, tx.Commit()
}

func pagination(in document) (int64, int64, error) {
	if in.string("pageNum") == "" || in.string("pageSize") == "" {
		return 0, 0, nil
	}
	page, e1 := strconv.ParseInt(in.string("pageNum"), 10, 32)
	size, e2 := strconv.ParseInt(in.string("pageSize"), 10, 32)
	if e1 != nil || e2 != nil || page < 1 || size < 1 {
		return 0, 0, modelError("pageNum或pageSize参数必须大于0的正整数!")
	}
	return page, size, nil
}

func queryIDs(in document) ([]string, error) {
	if raw := in.string("amIds"); raw != "" {
		return strings.Split(raw, ","), nil
	}
	if raw, ok := in["amIds"].([]any); ok && len(raw) != 0 {
		return documentIDs(raw)
	}
	if id := in.string("amId"); id != "" {
		return []string{id}, nil
	}
	return []string{}, nil
}

func documentIDs(raw []any) ([]string, error) {
	ids := make([]string, 0, len(raw))
	for _, value := range raw {
		id, ok := value.(string)
		if !ok || strings.TrimSpace(id) == "" || len(id) > 255 {
			return nil, modelError("模板标识无效")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func readDocuments(rows *sql.Rows, idKey string) ([]document, error) {
	defer rows.Close()
	result := make([]document, 0)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		doc, err := decodeDocument(raw)
		if err != nil {
			return nil, err
		}
		doc[idKey] = id
		if idKey == "amId" {
			if err := normalizeInstallDeclarations(doc, doc.objects("steps")); err != nil {
				return nil, err
			}
			normalizeStackDeclarations(doc)
		}
		result = append(result, doc)
	}
	return result, rows.Err()
}

func decodeDocument(raw []byte) (document, error) {
	var d document
	err := json.Unmarshal(raw, &d)
	return d, err
}

func findDocument(ctx context.Context, tx *sql.Tx, family, id, idKey, app string, shared bool) (document, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `
SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2
 AND (payload->>'appId'=$3 OR ($4 AND upper(payload->>'share')='Y'))`, family, id, app, shared).Scan(&raw)
	if err != nil {
		return nil, err
	}
	doc, err := decodeDocument(raw)
	if err == nil {
		doc[idKey] = id
		if family == modelFamily {
			if err := normalizeInstallDeclarations(doc, doc.objects("steps")); err != nil {
				return nil, err
			}
			normalizeStackDeclarations(doc)
		}
	}
	return doc, err
}

func (s service) save(r *http.Request, in document) (reply, error) {
	return s.saveModel(r, in, false)
}

func (s service) update(r *http.Request, in document) (reply, error) {
	return s.saveModel(r, in, true)
}

func (s service) saveModel(r *http.Request, in document, update bool) (reply, error) {
	id := strings.ReplaceAll(uuid(), "-", "")
	if update {
		id = in.string("amId")
		if id == "" || len(id) > 255 {
			return reply{}, modelError("应用模型主键参数amId不能为空!")
		}
	}
	app := appID(r)
	ctx := r.Context()
	if err := s.checkModelXACTemplates(ctx, app, r.Header.Get("userid"), in); err != nil {
		return reply{}, err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	if err = persistModelFields(ctx, tx, app, r.Header.Get("userid"), id, in, update, s.credentialKey); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	if update {
		s.record(r, "update", id)
		return reply{Code: "200"}, nil
	}
	s.record(r, "save", id)
	return reply{Code: "200", Data: id}, nil
}

func persistModelFields(ctx context.Context, tx *sql.Tx, app, actor, id string, in document, update bool, installationKey string) error {
	now := time.Now().Format(timeFormat)
	var err error
	var previousSteps []document
	model := document{"amId": id, "appId": app, "appName": app, "createDate": now, "createBy": actor, "deployNum": "0"}
	if update {
		model, err = findDocument(ctx, tx, modelFamily, id, "amId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return modelError("模板不存在或不可编辑")
		}
		if err != nil {
			return err
		}
		previousSteps = model.objects("steps")
	}
	for _, key := range []string{"amName", "amVersion", "share", "descInfo", "defaultFlageId", "defaultFlageName"} {
		if _, ok := in[key]; ok {
			model[key] = in.string(key)
		}
	}
	if err = validateTemplateFields(model); err != nil {
		return err
	}
	if !update {
		model["amType"] = strings.ToLower(in.string("amType"))
	}
	switch model.string("amType") {
	case "app", "cluster", "component", "infra":
	default:
		return modelError("类型参数amType仅支持 app、cluster、component 或 infra")
	}
	model["lasteUpadteDate"], model["lasteUpdateBy"] = now, actor
	steps := in.objects("steps")
	if err = prepareSteps(ctx, tx, app, id, model, steps); err != nil {
		return err
	}
	if err = persistECSCredentials(ctx, tx, installationKey, app, id, model, previousSteps, steps); err != nil {
		return err
	}

	var duplicate bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS ( SELECT 1 FROM liveops_deployment_doc WHERE family='dp_appmodel_t'
 AND payload->>'appId'=$1 AND payload->>'amName'=$2 AND payload->>'amVersion'=$3 AND id<>$4)`,
		app, model.string("amName"), model.string("amVersion"), id).Scan(&duplicate)
	if err != nil {
		return err
	}
	if duplicate {
		return modelError("应用名和版本已经存在!")
	}
	if err = saveDocument(ctx, tx, modelFamily, id, model); err != nil {
		return err
	}
	if update {
		if err = pruneFiles(ctx, tx, app, previousSteps); err != nil {
			return err
		}
		if err = refreshDependents(ctx, tx, app, id, model["stepParams"]); err != nil {
			return err
		}
		if err = invalidateGroupPackages(ctx, tx, app, []string{id}); err != nil {
			return err
		}
	}
	return nil
}

func validateTemplateFields(model document) error {
	if strings.TrimSpace(model.string("amName")) == "" || strings.TrimSpace(model.string("amVersion")) == "" || strings.TrimSpace(model.string("share")) == "" {
		return modelError("请求参数amName/amVersion/share不能为空!")
	}
	if len(model.string("amName")) > 1024 || len(model.string("amVersion")) > 1024 || len(model.string("descInfo")) > 16000 {
		return modelError("应用模板名称、版本或说明超出长度")
	}
	if strings.EqualFold(model.string("share"), "Y") {
		model["share"] = "Y"
	} else {
		model["share"] = "N"
	}
	return nil
}

func lockModelWrites(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':liveops-appmodel',0))`)
	return err
}

func (s service) lockWrites(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	err = lockModelWrites(ctx, tx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func saveDocument(ctx context.Context, tx *sql.Tx, family, id string, doc document) error {
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,$2,$3)
ON CONFLICT(family,id) DO UPDATE SET payload=EXCLUDED.payload`, family, id, raw)
	return err
}

func refreshDependents(ctx context.Context, tx *sql.Tx, app, id string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE liveops_deployment_doc d SET payload=jsonb_set(payload,'{steps}',(
 SELECT jsonb_agg(CASE WHEN step->>'amId'=$2 THEN jsonb_set(step,'{stepParams}',$3::jsonb) ELSE step END ORDER BY ord)
 FROM jsonb_array_elements(d.payload->'steps') WITH ORDINALITY AS items(step,ord)))
WHERE family='dp_appmodel_t' AND payload->>'appId'=$1 AND payload->'steps' @> jsonb_build_array(jsonb_build_object('amId',$2::text))`, app, id, raw)
	return err
}

func invalidateGroupPackages(ctx context.Context, tx *sql.Tx, app string, ids []string) error {
	_, err := tx.ExecContext(ctx, `
WITH RECURSIVE affected(id) AS (
 SELECT unnest($2::text[]) UNION
 SELECT d.id FROM liveops_deployment_doc d JOIN affected a ON
  d.payload->'steps' @> jsonb_build_array(jsonb_build_object('amId',a.id))
  OR d.payload->'steps' @> jsonb_build_array(jsonb_build_object('startAmId',a.id))
 WHERE d.family='dp_appmodel_t' AND d.payload->>'appId'=$1
), invalidated AS (UPDATE liveops_deployment_doc SET payload=payload-'packageFile' 
WHERE family='dp_appmodelgroup_t' AND payload->>'appId'=$1 AND payload ? 'packageFile'
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(payload->'amMembers')='array'
   THEN payload->'amMembers' ELSE '[]'::jsonb END) m WHERE m->>'amId' IN (SELECT id FROM affected)) RETURNING id)
DELETE FROM liveops_deployment_doc WHERE family='appdeploy_group_archive' AND payload->>'appId'=$1 AND id IN (SELECT id FROM invalidated)`, app, pq.Array(ids))
	return err
}

func (s service) delete(r *http.Request, in document) (reply, error) {
	raw, _ := in["amIds"].([]any)
	if len(raw) == 0 {
		return reply{}, modelError("需要删除的amIds列表不能为空!")
	}
	ids, err := documentIDs(raw)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	app := appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	var foreign bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
	WHERE family='dp_appmodel_t' AND id=ANY($1) AND payload->>'appId' IS DISTINCT FROM $2)`, pq.Array(ids), app).Scan(&foreign)
	if err != nil {
		return reply{}, err
	}
	if foreign {
		return reply{}, modelError("模板不存在或不可删除")
	}
	rows, err := tx.QueryContext(ctx, `DELETE FROM liveops_deployment_doc WHERE family='dp_appmodel_t' AND payload->>'appId'=$1 AND id=ANY($2) RETURNING id,payload`, app, pq.Array(ids))
	if err != nil {
		return reply{}, err
	}
	removed, err := readDocuments(rows, "amId")
	if err != nil {
		return reply{}, err
	}
	for _, model := range removed {
		if err = deleteECSCredentials(ctx, tx, app, model.string("amId")); err != nil {
			return reply{}, err
		}
		if err = pruneFiles(ctx, tx, app, model.objects("steps")); err != nil {
			return reply{}, err
		}
	}
	if err = invalidateGroupPackages(ctx, tx, app, ids); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "delete", strings.Join(ids, ","))
	return reply{Code: "200"}, nil
}

func (s service) record(r *http.Request, operation, id string) {
	if s.audit != nil {
		s.audit(r, operation, id)
	}
}

func stepError(position int, step document, message string) error {
	return modelError(fmt.Sprintf("执行第%d个steps步骤[%s]校验异常：%s", position, step.string("stepName"), message))
}
