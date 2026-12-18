package delivery

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
)

const serviceLogTable = "delivery_service_logs"
const serviceHistoryTable = "delivery_service_histories"
const serviceLogSort = " ORDER BY deploy_level,batch_id,template_name,id"

var serviceLogFields = []wire.PreparationField{
	{Column: "id", Key: "id"}, {Column: "project_id", Key: "projectId"}, {Column: "service_id", Key: "serviceId"},
	{Column: "service_name", Key: "serviceName"}, {Column: "template_name", Key: "templateName"},
	{Column: "app_id", Key: "appId"}, {Column: "deploy_type", Key: "deployType"},
	{Column: "deploy_parameter", Key: "deployParameter"}, {Column: "deploy_level", Key: "deployLevel"},
	{Column: "batch_id", Key: "batchId"}, {Column: "stage", Key: "stage"}, {Column: "status", Key: "status"},
	{Column: "callback_parameter", Key: "callbackParameter"}, {Column: "deploy_result", Key: "deployResult"},
	{Column: "deploy_detail", Key: "deployDetail"}, {Column: "start_result", Key: "startResult"},
	{Column: "dialing_test", Key: "dialingTest"}, {Column: "begin_time", Key: "beginTime"},
	{Column: "end_time", Key: "endTime"}, {Column: "retry_time", Key: "retryTime"},
	{Column: "description", Key: "description"}, {Column: "created_by", Key: "createdBy"},
	{Column: "created_time", Key: "createdTime"}, {Column: "last_updated_by", Key: "lastUpdatedBy"},
	{Column: "last_updated_time", Key: "lastUpdatedTime"},
}

var serviceHistoryFields = []wire.PreparationField{
	{Column: "id", Key: "id"}, {Column: "project_id", Key: "projectId"}, {Column: "service_id", Key: "serviceId"},
	{Column: "status", Key: "status"}, {Column: "deploy_history", Key: "deployHistory"},
	{Column: "description", Key: "description"}, {Column: "created_by", Key: "createdBy"},
	{Column: "created_time", Key: "createdTime"}, {Column: "last_updated_by", Key: "lastUpdatedBy"},
	{Column: "last_updated_time", Key: "lastUpdatedTime"},
}

func (s service) serviceLog(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	ctx, q := r.Context(), r.URL.Query()
	projectID, id := q.Get("projectId"), q.Get("id")
	if strings.TrimSpace(projectID) == "" {
		return wire.Bad("projectId不能为空"), nil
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
	logs, err := preparation.Rows(ctx, tx, serviceLogFields, serviceLogTable, where+serviceLogSort, args...)
	if err != nil || len(logs) == 0 {
		return wire.Success(logs), err
	}
	history, err := preparation.Rows(ctx, tx, serviceHistoryFields, serviceHistoryTable, " WHERE project_id=$1 ORDER BY created_time DESC,id", projectID)
	if err != nil {
		return wire.Result{}, err
	}
	// pauseReason says why a paused schedule stopped (a failed service, a missing check, a manual pause).
	var scene, pauseReason string
	err = tx.QueryRowContext(ctx, `SELECT run_type,CASE WHEN run_type LIKE 'paused/%' THEN pause_reason ELSE '' END FROM delivery_project_schedules WHERE project_id=$1`, projectID).Scan(&scene, &pauseReason)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wire.Result{}, err
	}
	if len(history) > 0 {
		scene = strings.TrimPrefix(scene, "paused/")
	} else {
		scene = ""
	}
	byService := make(map[string][]wire.Object)
	for _, item := range history {
		key := wire.Str(item["serviceId"])
		byService[key] = append(byService[key], item)
	}
	for _, log := range logs {
		items := byService[wire.Str(log["id"])]
		if items == nil {
			items = []wire.Object{}
		}
		log["serviceHostoryList"], log["deployScene"], log["iacStatus"], log["iacEndTime"], log["pauseReason"] = items, scene, "", nil, pauseReason
	}
	return wire.Success(logs), nil
}

func lockDeliveryProject(ctx context.Context, tx *sql.Tx, project string) (*string, error) {
	if err := preparation.Lock(ctx, tx, "service-project/"+project); err != nil {
		return nil, err
	}
	var kind *string
	err := tx.QueryRowContext(ctx, `SELECT type FROM delivery_projects WHERE id=$1`, project).Scan(&kind)
	return kind, err
}

func (s service) removeWithPreparationLock(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	project := wire.ProjectID(r)
	if project == "" {
		return wire.MissingID(), nil
	}
	ctx := r.Context()
	if err := preparation.Lock(ctx, tx, "service-project/"+project); err != nil {
		return wire.Result{}, err
	}
	// The original project handler is also exercised against pre-preparation schemas.
	var parametersExist bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('delivery_parameter_versions') IS NOT NULL`).Scan(&parametersExist); err != nil {
		return wire.Result{}, err
	}
	if parametersExist {
		if _, err := tx.ExecContext(ctx, `DELETE FROM delivery_parameter_versions WHERE version_tag='project' AND batch_id=$1`, project); err != nil {
			return wire.Result{}, err
		}
	}
	return s.remove(tx, r, in)
}

type serviceTemplate struct {
	id, service, name, app, mapping, kind, version, model string
	deployMode                                            string
	level                                                 any
	batch                                                 int64
	goRelease                                             wire.Object
}

func parseServiceTemplates(raw string) ([]serviceTemplate, string) {
	if strings.TrimSpace(raw) == "" {
		return nil, "缺少部署服务配置信息"
	}
	prep, err := wire.DecodeDoc(raw)
	if err != nil {
		return nil, "部署服务配置无法解析"
	}
	stage := wire.AsObject(prep["9"])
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
		item := wire.AsObject(value)
		v := serviceTemplate{id: wire.Str(item["id"]), service: wire.Str(item["serviceName"]), name: wire.Str(item["name"]), app: wire.Str(item["appid"]),
			mapping: wire.Str(item["mapping"]), kind: wire.Str(item["deployType"]), version: wire.Str(item["version"]), model: wire.Str(item["templateType"]),
			level: preparation.Text(item["deployLevel"]), batch: 1, goRelease: wire.AsObject(item["goRelease"])}
		rawMode := strings.TrimSpace(wire.Str(item["deployMode"]))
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
			if len(v.goRelease) == 0 || wire.Str(v.goRelease["artifactId"]) == "" || wire.Str(v.goRelease["configVersionId"]) == "" || wire.Str(v.goRelease["environment"]) == "" {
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
		if b := wire.Str(item["batch"]); b != "" {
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

func (s service) initServiceLog(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	project := r.URL.Query().Get("projectId")
	if strings.TrimSpace(project) == "" {
		return wire.Bad("projectId不能为空"), nil
	}
	ctx := r.Context()
	projectType, err := lockDeliveryProject(ctx, tx, project)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Bad("工程不存在"), nil
	}
	if err != nil {
		return wire.Result{}, err
	}
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT coalesce(deploy_preparation,'') FROM delivery_project_progresses WHERE id=$1`, project).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Bad("部署任务配置不存在"), nil
	}
	if err != nil {
		return wire.Result{}, err
	}
	templates, reason := parseServiceTemplates(raw)
	if reason != "" {
		return wire.Bad(reason), nil
	}
	if err := preparation.Lock(ctx, tx, "parameters"); err != nil {
		return wire.Result{}, err
	}
	if err := preparation.LockCatalog(ctx, tx); err != nil {
		return wire.Result{}, err
	}
	prefix, err := preparation.DictionaryLookup(ctx, tx, "test.script.version.prefix")
	if err != nil {
		return wire.Result{}, err
	}
	if err := applyServiceScripts(ctx, tx, templates, prefix); err != nil {
		return wire.Result{}, err
	}
	existing, err := preparation.Rows(ctx, tx, serviceLogFields, serviceLogTable, " WHERE project_id=$1"+serviceLogSort+" FOR UPDATE", project)
	if err != nil {
		return wire.Result{}, err
	}
	byTemplate := make(map[string]wire.Object, len(existing))
	for _, row := range existing {
		byTemplate[wire.Str(row["serviceId"])] = row
	}
	// The platform sets appid to the authorized environment's application.
	parameterApp := r.Header.Get("appid")
	parameterIndexes := map[string]parameter.TemplateParameterIndex{}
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
			index, err = parameter.ReadTemplateParameterIndex(ctx, tx, app)
			if err != nil {
				return wire.Result{}, err
			}
			parameterIndexes[app] = index
		}
		reason, err := savePreparedService(ctx, tx, project, projectType, template, byTemplate[template.id], wire.Actor(r), index)
		if err != nil || reason != "" {
			return wire.Bad(reason), err
		}
		keep[template.id] = true
	}
	for id, row := range byTemplate {
		if !keep[id] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM delivery_service_logs WHERE project_id=$1 AND id=$2`, project, row["id"]); err != nil {
				return wire.Result{}, err
			}
		}
	}
	// Project removal takes the service rows before the project row.
	var lockedID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM delivery_projects WHERE id=$1 FOR UPDATE`, project).Scan(&lockedID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return wire.Bad("工程不存在"), nil
		}
		return wire.Result{}, err
	}
	if err := parameter.SnapshotDeliveryParameters(ctx, tx, project); err != nil {
		return wire.Result{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_projects SET begin_time=clock_timestamp(),last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp()
WHERE id=$1 AND begin_time IS NULL`, project, wire.Actor(r)); err != nil {
		return wire.Result{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO delivery_project_schedules(project_id,run_type) VALUES($1,'runSingle') ON CONFLICT(project_id) DO UPDATE SET run_type=excluded.run_type`, project)
	return wire.Success(nil), err
}

func applyServiceScripts(ctx context.Context, tx *sql.Tx, rows []serviceTemplate, prefix string) error {
	for _, row := range rows {
		if row.scriptOnly(prefix) {
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_services SET test_script_id=$3,test_type=CASE
 WHEN test_type IS NULL OR test_type='' THEN 'SCRIPT' WHEN strpos(test_type,'SCRIPT')>0 THEN test_type ELSE test_type||',SCRIPT' END
 WHERE service_name=$1 AND template_match=$2`, row.service, row.mapping, row.id); err != nil {
				return err
			}
		}
	}
	return nil
}

func savePreparedService(ctx context.Context, tx *sql.Tx, project string, projectType *string, v serviceTemplate, existing wire.Object, user string, index parameter.TemplateParameterIndex) (string, error) {
	var cat preparedChecks
	var hasDeployTimeout bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name='delivery_services' AND column_name='deploy_timeout'
)`).Scan(&hasDeployTimeout); err != nil {
		return "", err
	}
	var err error
	if hasDeployTimeout {
		err = tx.QueryRowContext(ctx, `SELECT test_type,test_script_id,deploy_timeout,start_delay,start_interval,start_timeout,test_delay,test_interval,test_maxtime
FROM delivery_services WHERE service_name=$1 AND template_match=$2 ORDER BY id LIMIT 1`, v.service, v.mapping).
			Scan(&cat.testType, &cat.script, &cat.deployTimeout, &cat.startDelay, &cat.startInterval, &cat.startTimeout, &cat.testDelay, &cat.testInterval, &cat.testMax)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT test_type,test_script_id,start_delay,start_interval,start_timeout,test_delay,test_interval,test_maxtime
FROM delivery_services WHERE service_name=$1 AND template_match=$2 ORDER BY id LIMIT 1`, v.service, v.mapping).
			Scan(&cat.testType, &cat.script, &cat.startDelay, &cat.startInterval, &cat.startTimeout, &cat.testDelay, &cat.testInterval, &cat.testMax)
	}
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
	params := deployInput(v, inputs, cat.deployTimeout)
	start, test, err := configuredChecks(ctx, tx, projectType, v, cat, inputs)
	if err != nil {
		return "", err
	}
	if existing != nil {
		start = mergePreparedCheck(existing["startResult"], start)
		test = mergePreparedCheck(existing["dialingTest"], test)
		_, err := tx.ExecContext(ctx, `UPDATE delivery_service_logs SET service_name=$2,template_name=coalesce(nullif($3,''),template_name),app_id=$4,deploy_type=$5,
deploy_level=coalesce($6,deploy_level),batch_id=$7,deploy_parameter=$8,start_result=$9,dialing_test=$10,last_updated_by=coalesce(nullif($11,''),last_updated_by),
last_updated_time=clock_timestamp() WHERE id=$1`, existing["id"], v.service, v.name, v.app, v.kind, v.level, v.batch, wire.Document(params), wire.Document(start), wire.Document(test), user)
		return "", err
	}
	id, err := wire.NewID()
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,
stage,status,deploy_parameter,callback_parameter,deploy_result,start_result,dialing_test,retry_time,created_by,created_time,last_updated_by,last_updated_time)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'','suspend',$10,'{}','{}',$11,$12,0,$13,clock_timestamp(),$13,clock_timestamp())`, id, project, v.id, v.service, v.name, v.app, v.kind, v.level, v.batch, wire.Document(params), wire.Document(start), wire.Document(test), user)
	return "", err
}

func (s service) suspendServiceLog(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	project := r.URL.Query().Get("projectId")
	if strings.TrimSpace(project) == "" {
		return wire.Bad("projectId不能为空"), nil
	}
	ctx := r.Context()
	if _, err := lockDeliveryProject(ctx, tx, project); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return wire.Bad("工程不存在"), nil
		}
		return wire.Result{}, err
	}
	_, err := tx.ExecContext(ctx, `UPDATE delivery_service_logs SET status='suspend',last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp()
WHERE project_id=$1 AND lower(status) IN ('inplan','create')`, project, wire.Actor(r))
	if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE delivery_project_schedules SET run_type='paused/'||run_type,pause_reason='已手动暂停' WHERE project_id=$1 AND run_type NOT LIKE 'paused/%'`, project)
	}
	return wire.Success(nil), err
}

func (s service) cancelServiceLog(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return wire.Bad("id不能为空"), nil
	}
	ctx := r.Context()
	var project string
	err := tx.QueryRowContext(ctx, `SELECT project_id FROM delivery_service_logs WHERE id=$1`, id).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Bad("部署任务不存在"), nil
	}
	if err != nil {
		return wire.Result{}, err
	}
	if _, err := lockDeliveryProject(ctx, tx, project); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return wire.Bad("部署任务不存在"), nil
		}
		return wire.Result{}, err
	}
	logs, err := preparation.Rows(ctx, tx, serviceLogFields, serviceLogTable, " WHERE id=$1 AND project_id=$2 FOR UPDATE", id, project)
	if err != nil {
		return wire.Result{}, err
	}
	if len(logs) == 0 {
		return wire.Bad("部署任务不存在"), nil
	}
	log := logs[0]
	stage, status := strings.ToLower(wire.Str(log["stage"])), strings.ToLower(wire.Str(log["status"]))
	switch {
	case status == "success":
		return wire.Bad("部署任务已执行成功，不能取消"), nil
	case status == "cancel":
		return wire.Bad("部署任务已取消，不能再次取消"), nil
	case stage == "deploy" && (status == "create" || status == "run"):
		return wire.Bad("任务处于部署运行中状态，不能取消"), nil
	}
	var deploy, start, test any
	for _, f := range []struct {
		stage, key string
		out        *any
	}{{"deploy", "deployResult", &deploy}, {"start", "startResult", &start}, {"test", "dialingTest", &test}} {
		if stage == f.stage {
			var fields wire.Object
			if wire.Str(log[f.key]) == "" {
				fields = wire.EmptyObj()
			} else {
				fields, _ = wire.DecodeDoc(wire.Str(log[f.key]))
			}
			if fields != nil {
				fields["status"], fields["message"] = "cancel", "用户取消"
				*f.out = wire.Document(fields)
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE delivery_service_logs SET status='cancel',begin_time=clock_timestamp(),last_updated_by=coalesce(nullif($2,''),last_updated_by),
last_updated_time=clock_timestamp(),deploy_result=coalesce($3,deploy_result),start_result=coalesce($4,start_result),dialing_test=coalesce($5,dialing_test)
WHERE id=$1`, id, wire.Actor(r), deploy, start, test)
	return wire.Success(nil), err
}
