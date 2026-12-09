package delivery

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/delivery/wire"
)

const serviceLogTable = "legacy_deploy_service_log"
const serviceHistoryTable = "legacy_deploy_service_history"
const serviceLogSort = " ORDER BY deploy_level,batch_id,template_name,id"

var serviceLogFields = []preparationField{
	{"id", "id"}, {"project_id", "projectId"}, {"service_id", "serviceId"}, {"service_name", "serviceName"},
	{"template_name", "templateName"}, {"app_id", "appId"}, {"deploy_type", "deployType"}, {"deploy_parameter", "deployParameter"},
	{"deploy_level", "deployLevel"}, {"batch_id", "batchId"}, {"stage", "stage"}, {"status", "status"},
	{"callback_parameter", "callbackParameter"}, {"deploy_result", "deployResult"}, {"deploy_detail", "deployDetail"},
	{"start_result", "startResult"}, {"dialing_test", "dialingTest"}, {"begin_time", "beginTime"}, {"end_time", "endTime"},
	{"retry_time", "retryTime"}, {"description", "description"}, {"created_by", "createdBy"}, {"created_time", "createdTime"},
	{"last_updated_by", "lastUpdatedBy"}, {"last_updated_time", "lastUpdatedTime"},
}

var serviceHistoryFields = []preparationField{
	{"id", "id"}, {"project_id", "projectId"}, {"service_id", "serviceId"}, {"status", "status"},
	{"deploy_history", "deployHistory"}, {"description", "description"}, {"created_by", "createdBy"}, {"created_time", "createdTime"},
	{"last_updated_by", "lastUpdatedBy"}, {"last_updated_time", "lastUpdatedTime"},
}

func (s service) serviceLog(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	ctx, q := r.Context(), r.URL.Query()
	projectID, id := q.Get("projectId"), q.Get("id")
	if strings.TrimSpace(projectID) == "" {
		return bad("projectId不能为空"), nil
	}
	where := " WHERE project_id=$1"
	args := []any{projectID}
	if id != "" {
		where += " AND id=$2"
		args = append(args, id)
	} else if level := q.Get("deployLevel"); level != "" {
		where += " AND deploy_level=$2"
		args = append(args, level)
	}
	logs, err := prepRows(ctx, tx, serviceLogFields, serviceLogTable, where+serviceLogSort, args...)
	if err != nil || len(logs) == 0 {
		return success(logs), err
	}
	history, err := prepRows(ctx, tx, serviceHistoryFields, serviceHistoryTable, " WHERE project_id=$1 ORDER BY created_time DESC,id", projectID)
	if err != nil {
		return result{}, err
	}
	var scene string
	if len(history) > 0 {
		err = tx.QueryRowContext(ctx, `SELECT run_type FROM legacy_deploy_schedule WHERE project_id=$1`, projectID).Scan(&scene)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return result{}, err
		}
		scene = strings.TrimPrefix(scene, "paused/")
	}
	byService := make(map[string][]object)
	for _, item := range history {
		key := str(item["serviceId"])
		byService[key] = append(byService[key], item)
	}
	for _, log := range logs {
		items := byService[str(log["id"])]
		if items == nil {
			items = []object{}
		}
		log["serviceHostoryList"], log["deployScene"], log["iacStatus"], log["iacEndTime"] = items, scene, "", nil
	}
	return success(logs), nil
}

func lockDeliveryProject(ctx context.Context, tx *sql.Tx, project string) (*string, error) {
	if err := lockPreparation(ctx, tx, "service-project/"+project); err != nil {
		return nil, err
	}
	var kind *string
	err := tx.QueryRowContext(ctx, `SELECT type FROM legacy_deploy_project WHERE id=$1`, project).Scan(&kind)
	return kind, err
}

func (s service) removeWithPreparationLock(tx *sql.Tx, r *http.Request, in object) (result, error) {
	project := projectID(r)
	if project == "" {
		return missingID(), nil
	}
	ctx := r.Context()
	if err := lockPreparation(ctx, tx, "service-project/"+project); err != nil {
		return result{}, err
	}
	// The original project handler is also exercised against pre-preparation schemas.
	var parametersExist bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('legacy_deploy_parameter_version') IS NOT NULL`).Scan(&parametersExist); err != nil {
		return result{}, err
	}
	if parametersExist {
		if _, err := tx.ExecContext(ctx, `DELETE FROM legacy_deploy_parameter_version WHERE version_tag='project' AND batch_id=$1`, project); err != nil {
			return result{}, err
		}
	}
	return s.remove(tx, r, in)
}

type serviceTemplate struct {
	id, service, name, app, mapping, kind, version, model string
	deployMode                                            string
	level                                                 any
	batch                                                 int64
	goRelease                                             object
}

func parseServiceTemplates(raw string) ([]serviceTemplate, string) {
	if strings.TrimSpace(raw) == "" {
		return nil, "缺少部署服务配置信息"
	}
	preparation, err := decodeDoc(raw)
	if err != nil {
		return nil, "部署服务配置无法解析"
	}
	stage := asObject(preparation["9"])
	if len(stage) == 0 {
		return nil, "缺少部署服务配置信息"
	}
	rows, _ := stage["templateList"].([]any)
	if len(rows) == 0 {
		return nil, "缺少部署服务列表信息"
	}
	out := make([]serviceTemplate, 0, len(rows))
	ids := map[string]bool{}
	for _, value := range rows {
		item := asObject(value)
		v := serviceTemplate{id: str(item["id"]), service: str(item["serviceName"]), name: str(item["name"]), app: str(item["appid"]),
			mapping: str(item["mapping"]), kind: str(item["deployType"]), version: str(item["version"]), model: str(item["templateType"]),
			level: preparationText(item["deployLevel"]), batch: 1, goRelease: asObject(item["goRelease"])}
		rawMode := strings.TrimSpace(str(item["deployMode"]))
		switch strings.ToLower(rawMode) {
		case "":
			if len(v.goRelease) > 0 {
				v.deployMode = "release"
			} else {
				v.deployMode = "template"
			}
		case "template", "按模板部署":
			v.deployMode = "template"
		case "release", "按发布部署":
			v.deployMode = "release"
		default:
			return nil, "服务部署方式仅支持 template（按模板部署）或 release（按发布部署）"
		}
		if v.deployMode == "release" {
			if len(v.goRelease) == 0 || str(v.goRelease["artifactId"]) == "" || str(v.goRelease["configVersionId"]) == "" || str(v.goRelease["environment"]) == "" {
				return nil, "按发布部署的服务必须提供有效的 goRelease（制品、配置版本与部署目标）"
			}
		}
		if strings.TrimSpace(v.service) == "" {
			return nil, "serviceName不能为空"
		}
		if strings.TrimSpace(v.mapping) == "" {
			return nil, "mapping不能为空"
		}
		if v.id == "" || v.app == "" || v.kind == "" || ids[v.id] {
			return nil, "部署模板标识、应用或部署类型无效或重复"
		}
		ids[v.id] = true
		if b := str(item["batch"]); b != "" {
			batch, err := strconv.ParseInt(b, 10, 32)
			if err != nil {
				return nil, "部署批次无效"
			}
			v.batch = batch
		}
		out = append(out, v)
	}
	return out, ""
}

func (v serviceTemplate) scriptOnly(prefix string) bool {
	return prefix != "" && strings.EqualFold(v.kind, "appDeploy") && strings.EqualFold(v.model, "model") &&
		strings.HasPrefix(strings.ToLower(v.version), strings.ToLower(prefix))
}

func (s service) initServiceLog(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	project := r.URL.Query().Get("projectId")
	if strings.TrimSpace(project) == "" {
		return bad("projectId不能为空"), nil
	}
	ctx := r.Context()
	projectType, err := lockDeliveryProject(ctx, tx, project)
	if errors.Is(err, sql.ErrNoRows) {
		return bad("工程不存在"), nil
	}
	if err != nil {
		return result{}, err
	}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(deploy_preparation,'') FROM legacy_deploy_progress WHERE id=$1`, project).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return bad("部署任务配置不存在"), nil
	}
	if err != nil {
		return result{}, err
	}
	templates, reason := parseServiceTemplates(raw)
	if reason != "" {
		return bad(reason), nil
	}
	if err := lockPreparation(ctx, tx, "parameters"); err != nil {
		return result{}, err
	}
	if err := lockCatalog(ctx, tx); err != nil {
		return result{}, err
	}
	prefix, err := dictionaryLookup(ctx, tx, "test.script.version.prefix")
	if err != nil {
		return result{}, err
	}
	if err := applyServiceScripts(ctx, tx, templates, prefix); err != nil {
		return result{}, err
	}
	existing, err := prepRows(ctx, tx, serviceLogFields, serviceLogTable, " WHERE project_id=$1"+serviceLogSort+" FOR UPDATE", project)
	if err != nil {
		return result{}, err
	}
	byTemplate := make(map[string]object, len(existing))
	for _, row := range existing {
		byTemplate[str(row["serviceId"])] = row
	}
	// The platform sets appid to the authorized environment's application.
	parameterApp := r.Header.Get("appid")
	parameterIndexes := map[string]templateParameterIndex{}
	keep := map[string]bool{}
	for _, template := range templates {
		if template.scriptOnly(prefix) {
			continue
		}
		app := parameterApp
		if app == "" {
			app = template.app
		}
		index, loaded := parameterIndexes[app]
		if !loaded {
			index, err = readTemplateParameterIndex(ctx, tx, app)
			if err != nil {
				return result{}, err
			}
			parameterIndexes[app] = index
		}
		reason, err := savePreparedService(ctx, tx, project, projectType, template, byTemplate[template.id], actor(r), index)
		if err != nil || reason != "" {
			return bad(reason), err
		}
		keep[template.id] = true
	}
	for id, row := range byTemplate {
		if !keep[id] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM legacy_deploy_service_log WHERE project_id=$1 AND id=$2`, project, row["id"]); err != nil {
				return result{}, err
			}
		}
	}
	// Project removal takes the service rows before the project row.
	var lockedID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM legacy_deploy_project WHERE id=$1 FOR UPDATE`, project).Scan(&lockedID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return bad("工程不存在"), nil
		}
		return result{}, err
	}
	if err := snapshotDeliveryParameters(ctx, tx, project); err != nil {
		return result{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_project SET begin_time=clock_timestamp(),last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp()
WHERE id=$1 AND begin_time IS NULL`, project, actor(r)); err != nil {
		return result{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO legacy_deploy_schedule(project_id,run_type) VALUES($1,'runSingle') ON CONFLICT(project_id) DO UPDATE SET run_type=excluded.run_type`, project)
	return success(nil), err
}

func applyServiceScripts(ctx context.Context, tx *sql.Tx, rows []serviceTemplate, prefix string) error {
	for _, row := range rows {
		if row.scriptOnly(prefix) {
			if _, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_service_list SET test_script_id=$3,test_type=CASE
 WHEN test_type IS NULL OR test_type='' THEN 'SCRIPT' WHEN strpos(test_type,'SCRIPT')>0 THEN test_type ELSE test_type||',SCRIPT' END
 WHERE service_name=$1 AND template_match=$2`, row.service, row.mapping, row.id); err != nil {
				return err
			}
		}
	}
	return nil
}

func savePreparedService(ctx context.Context, tx *sql.Tx, project string, projectType *string, v serviceTemplate, existing object, user string, index templateParameterIndex) (string, error) {
	var catalog preparedChecks
	err := tx.QueryRowContext(ctx, `SELECT test_type,test_script_id,start_delay,start_interval,start_timeout,test_delay,test_interval,test_maxtime
FROM legacy_deploy_service_list WHERE service_name=$1 AND template_match=$2 ORDER BY id LIMIT 1`, v.service, v.mapping).
		Scan(&catalog.testType, &catalog.script, &catalog.startDelay, &catalog.startInterval, &catalog.startTimeout, &catalog.testDelay, &catalog.testInterval, &catalog.testMax)
	if errors.Is(err, sql.ErrNoRows) {
		return "根据服务名和模板映射查询不到服务列表记录", nil
	}
	if err != nil {
		return "", err
	}
	inputs, err := serviceParameterInputs(ctx, tx, index, v.mapping)
	if err != nil {
		return "", err
	}
	params := deployInput(v, inputs)
	start, test, err := configuredChecks(ctx, tx, projectType, v, catalog, inputs)
	if err != nil {
		return "", err
	}
	if existing != nil {
		start = mergePreparedCheck(existing["startResult"], start)
		test = mergePreparedCheck(existing["dialingTest"], test)
		_, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_service_log SET service_name=$2,template_name=coalesce(nullif($3,''),template_name),app_id=$4,deploy_type=$5,
deploy_level=coalesce($6,deploy_level),batch_id=$7,deploy_parameter=$8,start_result=$9,dialing_test=$10,last_updated_by=coalesce(nullif($11,''),last_updated_by),
last_updated_time=clock_timestamp() WHERE id=$1`, existing["id"], v.service, v.name, v.app, v.kind, v.level, v.batch, document(params), document(start), document(test), user)
		return "", err
	}
	id, err := wire.NewID()
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,
stage,status,deploy_parameter,callback_parameter,deploy_result,start_result,dialing_test,retry_time,created_by,created_time,last_updated_by,last_updated_time)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'','suspend',$10,'{}','{}',$11,$12,0,$13,clock_timestamp(),$13,clock_timestamp())`,
		id, project, v.id, v.service, v.name, v.app, v.kind, v.level, v.batch, document(params), document(start), document(test), user)
	return "", err
}

func (s service) suspendServiceLog(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	project := r.URL.Query().Get("projectId")
	if strings.TrimSpace(project) == "" {
		return bad("projectId不能为空"), nil
	}
	ctx := r.Context()
	if _, err := lockDeliveryProject(ctx, tx, project); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return bad("工程不存在"), nil
		}
		return result{}, err
	}
	_, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_service_log SET status='suspend',last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp()
WHERE project_id=$1 AND lower(status) IN ('inplan','create')`, project, actor(r))
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE legacy_deploy_schedule SET run_type='paused/'||run_type WHERE project_id=$1 AND run_type NOT LIKE 'paused/%'`, project)
	}
	return success(nil), err
}

func (s service) cancelServiceLog(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return bad("id不能为空"), nil
	}
	ctx := r.Context()
	var project string
	err := tx.QueryRowContext(ctx, `SELECT project_id FROM legacy_deploy_service_log WHERE id=$1`, id).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return bad("部署任务不存在"), nil
	}
	if err != nil {
		return result{}, err
	}
	if _, err := lockDeliveryProject(ctx, tx, project); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return bad("部署任务不存在"), nil
		}
		return result{}, err
	}
	logs, err := prepRows(ctx, tx, serviceLogFields, serviceLogTable, " WHERE id=$1 AND project_id=$2 FOR UPDATE", id, project)
	if err != nil {
		return result{}, err
	}
	if len(logs) == 0 {
		return bad("部署任务不存在"), nil
	}
	log := logs[0]
	stage, status := strings.ToLower(str(log["stage"])), strings.ToLower(str(log["status"]))
	switch {
	case status == "success":
		return bad("部署任务已执行成功，不能取消"), nil
	case status == "cancel":
		return bad("部署任务已取消，不能再次取消"), nil
	case stage == "deploy" && (status == "create" || status == "run"):
		return bad("任务处于部署运行中状态，不能取消"), nil
	}
	var deploy, start, test any
	for _, f := range []struct {
		stage, key string
		out        *any
	}{{"deploy", "deployResult", &deploy}, {"start", "startResult", &start}, {"test", "dialingTest", &test}} {
		if stage == f.stage {
			var fields object
			if str(log[f.key]) == "" {
				fields = emptyObj()
			} else {
				fields, _ = decodeDoc(str(log[f.key]))
			}
			if fields != nil {
				fields["status"], fields["message"] = "cancel", "用户取消"
				*f.out = document(fields)
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE legacy_deploy_service_log SET status='cancel',begin_time=clock_timestamp(),last_updated_by=coalesce(nullif($2,''),last_updated_by),
last_updated_time=clock_timestamp(),deploy_result=coalesce($3,deploy_result),start_result=coalesce($4,start_result),dialing_test=coalesce($5,dialing_test)
WHERE id=$1`, id, actor(r), deploy, start, test)
	return success(nil), err
}
