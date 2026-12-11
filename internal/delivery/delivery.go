// Package delivery implements the released project and progress controllers
// and assembles the capability subpackages.
package delivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

const ServicePrefix = wire.Prefix + "/service"

type service struct {
	wire.Service
}

func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, configured ...wire.Options) {
	var options wire.Options
	if len(configured) > 0 {
		options = configured[0]
	}
	projectID := strings.TrimSpace(options.ProjectID)
	if projectID == "" {
		projectID = "main"
	}
	base := wire.Service{DB: db, CredentialKey: options.CredentialKey, ProjectID: projectID}
	s := service{Service: base}
	routes := []wire.Route{
		{Method: "GET", Suffix: "", Body: false, Invoke: s.list},
		{Method: "GET", Suffix: "/year/statistic", Body: false, Invoke: s.yearStatistic},
		{Method: "POST", Suffix: "", Body: true, Invoke: s.create},
		{Method: "PUT", Suffix: "", Body: true, Invoke: s.update},
		{Method: "DELETE", Suffix: "", Body: false, Invoke: s.removeWithPreparationLock},
		{Method: "GET", Suffix: "/export", Body: false, Invoke: s.export},
		{Method: "POST", Suffix: "/import", Body: true, Invoke: s.importProject},
		{Method: "POST", Suffix: "/import/" + httpx.LegacyStoreType, Body: true, Invoke: s.importProject},
		{Method: "POST", Suffix: "/update/stage/status", Body: true, Invoke: s.updateStage},
		{Method: "GET", Suffix: "/progress", Body: false, Invoke: s.view},
		{Method: "POST", Suffix: "/progress/history", Body: true, Invoke: s.history},
	}
	for _, phase := range []string{"preparation", "preparation/globalparam/from", "preparation/globalparam/to", "deploy", "check"} {
		routes = append(routes, wire.Route{Method: "POST", Suffix: "/progress/" + phase, Body: true, Invoke: func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
			return s.advance(tx, r, in, phase)
		}})
	}
	for _, action := range []string{"cancel", "success", "fail"} {
		routes = append(routes, wire.Route{Method: "POST", Suffix: "/progress/" + action, Body: false, Invoke: func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
			return s.finish(tx, r, action)
		}})
	}
	wire.Mount(mux, wrap, wire.Prefix, routes, base, options.Storage)
	preparation.RegisterCatalog(mux, base, wrap, options)
	preparation.Register(mux, base, wrap, options)
	wire.Mount(mux, wrap, ServicePrefix, []wire.Route{
		{Method: "GET", Suffix: "/log", Body: false, Invoke: s.serviceLog},
		{Method: "POST", Suffix: "/init", Body: false, Invoke: s.initServiceLog},
		{Method: "POST", Suffix: "/cancel", Body: false, Invoke: s.cancelServiceLog},
		{Method: "POST", Suffix: "/suspend", Body: false, Invoke: s.suspendServiceLog},
	}, base, options.Storage)
	parameter.RegisterDeliveryParameters(mux, base, wrap, options)
	artifact.RegisterProjectVersions(mux, wrap, options)
	artifact.RegisterTemplateQueries(mux, base, wrap, options)
	specification.Register(mux, base, wrap, options)
	artifact.RegisterRules(mux, base, wrap, options)
	artifact.RegisterRepositories(mux, base, wrap, options)
	artifact.RegisterPackages(mux, base, wrap, options)
	kitting.RegisterPackageWork(mux, base, wrap, options)
	catalog.Register(mux, base, wrap, options)
	kitting.RegisterKittingMove(mux, base, wrap, options)
	kitting.RegisterImagePublication(mux, base, wrap, options)
	kitting.RegisterKittingServicePush(mux, base, wrap, options)
	artifact.RegisterObjectTransfer(mux, base, wrap, options)
	parameter.RegisterGlobalParameters(mux, base, wrap, options)
	parameter.RegisterApplicationParameters(mux, base, wrap, options)
	parameter.RegisterSources(mux, base, wrap, options)
	parameter.RegisterCertificates(mux, base, wrap, options)
	artifact.RegisterProjectFiles(mux, wrap, options)
}

func (s service) create(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	if invalid := wire.ValidateProject(in, false); invalid != "" {
		return wire.Bad(invalid), nil
	}
	found, err := wire.ProjectExists(r.Context(), tx, wire.Str(in["name"]), "")
	if err != nil {
		return wire.Result{}, err
	}
	if found {
		return wire.Domain("项目名重复"), nil
	}
	fields := wire.Object{}
	for _, k := range []string{"name", "version", "envConfigPath", "type", "description"} {
		if v := in[k]; v != nil {
			fields[k] = wire.Str(v)
		}
	}
	id, err := wire.CreateProject(r.Context(), tx, fields, wire.Actor(r), nil)
	return wire.Success(id), err
}

func (s service) update(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	if invalid := wire.ValidateProject(in, true); invalid != "" {
		return wire.Bad(invalid), nil
	}
	id := wire.Str(in["id"])
	found, err := wire.ProjectExists(r.Context(), tx, wire.Str(in["name"]), id)
	if err != nil {
		return wire.Result{}, err
	}
	if found {
		return wire.Domain("项目名重复"), nil
	}
	_, err = tx.ExecContext(r.Context(), `UPDATE delivery_projects SET name=$2,version=coalesce(nullif($3,''),version),type=$4,env_config_path=coalesce(nullif($5,''),env_config_path),description=coalesce(nullif($6,''),description),last_updated_by=$7,last_updated_time=clock_timestamp() WHERE id=$1`, id, wire.Str(in["name"]), wire.Str(in["version"]), wire.Str(in["type"]), wire.Str(in["envConfigPath"]), wire.Str(in["description"]), wire.Actor(r))
	return wire.Success(nil), err
}

func (s service) importProject(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	for _, k := range []string{"name", "version", "type"} {
		if wire.Str(in[k]) == "" {
			return wire.Bad(k + "不能为空"), nil
		}
	}
	name := wire.Str(in["name"])
	found, err := wire.ProjectExists(r.Context(), tx, name, "")
	if err != nil {
		return wire.Result{}, err
	}
	if found {
		var count int
		if err = tx.QueryRowContext(r.Context(), "SELECT count(*) FROM delivery_projects WHERE name ~ $1", name).Scan(&count); err != nil {
			return wire.Result{}, err
		}
		in["name"] = name + strconv.Itoa(count)
	}
	track := wire.AsObject(in["optionTrack"])
	if in["optionTrack"] != nil && track == nil {
		return wire.SystemError(), nil
	}
	id, err := wire.CreateProject(r.Context(), tx, in, wire.Actor(r), track)
	return wire.Success(id), err
}

func (s service) remove(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	id := wire.ProjectID(r)
	if id == "" {
		return wire.MissingID(), nil
	}
	for _, table := range []struct{ name, key string }{{"delivery_service_histories", "project_id"}, {"delivery_service_logs", "project_id"}, {"delivery_project_progresses", "id"}, {"delivery_projects", "id"}, {"delivery_project_schedules", "project_id"}} {
		if _, err := tx.ExecContext(r.Context(), "DELETE FROM "+table.name+" WHERE "+table.key+"=$1", id); err != nil {
			return wire.Result{}, err
		}
	}
	return wire.Success(nil), nil
}

func (s service) updateStage(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	if message := wire.ValidateStage(in, false); message != "" {
		return wire.Bad(message), nil
	}
	_, err := tx.ExecContext(r.Context(), `UPDATE delivery_projects SET stage=$2,stage_status=coalesce(nullif($3,''),stage_status),last_updated_by=$4,last_updated_time=clock_timestamp() WHERE id=$1`, wire.Str(in["id"]), wire.Str(in["stage"]), wire.Str(in["stageStatus"]), wire.Actor(r))
	return wire.Result{Code: "200", Data: []any{}, Message: "Success"}, err
}

func (s service) export(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	id := wire.ProjectID(r)
	if id == "" {
		return wire.MissingID(), nil
	}
	var name, version string
	var kind, desc, progressID, track *string
	err := tx.QueryRowContext(r.Context(), `SELECT p.name,p.version,p.type,p.description,d.id,d.deploy_option_track FROM delivery_projects p LEFT JOIN delivery_project_progresses d ON d.id=p.id WHERE p.id=$1`, id).Scan(&name, &version, &kind, &desc, &progressID, &track)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Domain("项目不存在"), nil
	}
	if err != nil {
		return wire.Result{}, err
	}
	if progressID == nil {
		return wire.SystemError(), nil
	}
	obj := wire.EmptyObj()
	if track != nil && strings.TrimSpace(*track) != "" {
		obj, err = wire.DecodeDoc(*track)
		if err != nil {
			return wire.SystemError(), nil
		}
	}
	h, ok := obj["currentHistory"]
	if !ok {
		h = wire.EmptyObj()
	}
	obj["importHistory"] = h
	obj["currentHistory"] = h
	data := wire.Object{"name": name, "version": version, "type": kind, "description": desc, "optionTrack": obj}
	return wire.Success(data), nil
}

type project struct {
	id, name, version, kind, env, stage, stageStatus, status, user, description string
	created, begin, end                                                         *time.Time
}

func (p project) view() wire.Object {
	return wire.Object{"id": p.id, "name": p.name, "version": p.version, "type": p.kind, "envConfigPath": p.env, "stage": p.stage, "stageStatus": p.stageStatus, "status": p.status, "finish": p.finished(), "description": p.description, "createdBy": p.user, "createdTime": wire.Date(p.created), "beginTime": wire.Date(p.begin), "endTime": wire.Date(p.end), "lastUpdatedBy": "", "lastUpdatedTime": nil, "deployProgress": nil}
}

func (p project) finished() bool {
	return wire.StageFinished(p.stage)
}

const projectSelect = `SELECT id,name,version,coalesce(type,''),coalesce(env_config_path,''),coalesce(stage,''),coalesce(stage_status,''),coalesce(status,''),coalesce(created_by,''),coalesce(description,''),created_time,begin_time,end_time FROM delivery_projects`

func (p *project) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&p.id, &p.name, &p.version, &p.kind, &p.env, &p.stage, &p.stageStatus, &p.status, &p.user, &p.description, &p.created, &p.begin, &p.end)
}

func loadProject(ctx context.Context, tx *sql.Tx, id string, lock bool) (project, error) {
	var p project
	q := projectSelect + " WHERE id=$1"
	if lock {
		q += " FOR UPDATE"
	}
	err := p.scan(tx.QueryRowContext(ctx, q, id))
	return p, err
}

func (s service) view(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	id := wire.ProjectID(r)
	if id == "" {
		return wire.MissingID(), nil
	}
	p, err := loadProject(r.Context(), tx, id, false)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Domain("部署工程不存在"), nil
	}
	if err != nil {
		return wire.Result{}, err
	}
	data := p.view()
	var from, to, prep, state, check, track, history, createdBy, desc string
	var created *time.Time
	err = tx.QueryRowContext(r.Context(), `SELECT coalesce(global_param_from,''),coalesce(global_param_to,''),coalesce(deploy_preparation,''),coalesce(deploy_state,''),coalesce(deploy_check,''),coalesce(deploy_option_track,''),coalesce(operate_history,''),coalesce(created_by,''),coalesce(description,''),created_time FROM delivery_project_progresses WHERE id=$1`, id).Scan(&from, &to, &prep, &state, &check, &track, &history, &createdBy, &desc, &created)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wire.Result{}, err
	}
	if err == nil {
		data["deployProgress"] = wire.Object{"id": id, "globalParamFrom": from, "globalParamTo": to, "deployPreparation": prep, "deployState": state, "deployCheck": check, "deployOptionTrack": track, "operateHistory": history, "createdBy": createdBy, "createdTime": wire.Date(created), "lastUpdatedBy": "", "lastUpdatedTime": nil, "description": desc}
	}
	return wire.Success(data), nil
}

func (s service) advance(tx *sql.Tx, r *http.Request, in wire.Object, phase string) (wire.Result, error) {
	if message := wire.ValidateStage(in, true); message != "" {
		return wire.Bad(message), nil
	}
	props := wire.AsObject(in["stageProperties"])
	if props == nil {
		return wire.Bad("must not be null"), nil
	}
	id, stage := wire.Str(in["id"]), wire.Str(in["stage"])
	ctx := r.Context()
	p, err := loadProject(ctx, tx, id, true)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return wire.Result{}, err
	}
	if p.finished() {
		return wire.Domain("部署工程已结束，不允许修改"), nil
	}
	col := map[string]string{"preparation": "deploy_preparation", "deploy": "deploy_state", "check": "deploy_check", "preparation/globalparam/from": "global_param_from", "preparation/globalparam/to": "global_param_to"}[phase]
	state := strings.Split(phase, "/")[0]
	_, err = tx.ExecContext(ctx, "UPDATE delivery_projects SET status=$2,stage=$3,stage_status=$4,last_updated_by=$5,last_updated_time=clock_timestamp() WHERE id=$1", id, state, stage, wire.Str(in["stageStatus"]), wire.Actor(r))
	if err != nil {
		return wire.Result{}, err
	}
	var old, track string
	err = tx.QueryRowContext(ctx, "SELECT coalesce("+col+",''),coalesce(deploy_option_track,'') FROM delivery_project_progresses WHERE id=$1 FOR UPDATE", id).Scan(&old, &track)
	options := wire.AsObject(in["optionTrackProperties"])
	if errors.Is(err, sql.ErrNoRows) {
		if strings.Contains(phase, "globalparam/") && len(options) == 0 {
			return wire.Success(id), nil
		}
		return wire.SystemError(), nil
	}
	if err != nil {
		return wire.Result{}, err
	}
	out := props
	if !strings.Contains(phase, "globalparam/") {
		out, err = wire.DecodeDoc(old)
		if err != nil {
			return wire.SystemError(), nil
		}
		if phase == "preparation" {
			merged := wire.AsObject(out[stage])
			if merged == nil {
				merged = wire.EmptyObj()
			}
			for k, v := range props {
				merged[k] = v
			}
			props = merged
		}
		out[stage] = props
	}
	update := col + "=$2"
	if state == "preparation" || len(options) > 0 {
		update += ",last_updated_time=clock_timestamp()"
	}
	args := []any{id, wire.Document(out)}
	if len(options) > 0 {
		obj := wire.EmptyObj()
		if strings.TrimSpace(track) != "" {
			obj, err = wire.DecodeDoc(track)
			if err != nil {
				return wire.SystemError(), nil
			}
		}
		for k, v := range options {
			obj[k] = v
		}
		update += ",deploy_option_track=$3"
		args = append(args, wire.Document(obj))
	}
	_, err = tx.ExecContext(ctx, "UPDATE delivery_project_progresses SET "+update+" WHERE id=$1", args...)
	return wire.Success(id), err
}

func appendHistory(ctx context.Context, tx *sql.Tx, id string, item wire.Object) (bool, error) {
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT operate_history FROM delivery_project_progresses WHERE id=$1 FOR UPDATE", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var items []json.RawMessage
	if err = json.Unmarshal([]byte(raw), &items); err != nil {
		return false, err
	}
	encoded, err := json.Marshal(item)
	if err != nil {
		return false, err
	}
	items = append(items, encoded)
	rawItems, err := json.Marshal(items)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE delivery_project_progresses SET operate_history=$2 WHERE id=$1", id, string(rawItems))
	return true, err
}

func (s service) history(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	if m := wire.ValidateHistory(in); m != "" {
		return wire.Bad(m), nil
	}
	item := wire.Object{"id": wire.Str(in["id"]), "stage": wire.Str(in["stage"]), "operateType": wire.Str(in["operateType"]), "operateResult": wire.Str(in["operateResult"]), "userId": wire.Actor(r), "operateTime": time.Now().UnixMilli()}
	if d := in["description"]; d != nil {
		item["description"] = wire.Str(d)
	}
	ok, err := appendHistory(r.Context(), tx, wire.Str(in["id"]), item)
	if !ok && err == nil {
		return wire.SystemError(), nil
	}
	return wire.Success(nil), err
}

func (s service) finish(tx *sql.Tx, r *http.Request, action string) (wire.Result, error) {
	id := wire.ProjectID(r)
	if id == "" {
		return wire.MissingID(), nil
	}
	ctx := r.Context()
	p, err := loadProject(ctx, tx, id, true)
	if errors.Is(err, sql.ErrNoRows) {
		if action == "cancel" {
			return wire.Domain("部署工程不存在"), nil
		}
		return wire.SystemError(), nil
	}
	if err != nil {
		return wire.Result{}, err
	}
	if action == "cancel" && (p.status == "sucess" || p.status == "fail") {
		return wire.Domain("部署工程已结束，不能修改状态"), nil
	}
	if action != "cancel" && p.finished() {
		return wire.Domain("部署工程已结束，不允许修改"), nil
	}
	// Track-1 protection (问题 39c): do not finish/accept/cancel a project while any engineering run or item is still in-flight.
	var hasEngRuns bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('delivery_engineering_runs') IS NOT NULL`).Scan(&hasEngRuns); err != nil {
		return wire.Result{}, err
	}
	if hasEngRuns {
		var inFlight int
		if err := tx.QueryRowContext(ctx, `
SELECT (
  SELECT count(*) FROM delivery_engineering_runs WHERE project=$1 AND ended IS NULL
) + (
  SELECT count(*) FROM delivery_engineering_items i
  JOIN delivery_engineering_runs r ON r.id=i.run_id
  WHERE r.project=$1 AND i.state IN ('waiting','dispatch','watch','unconfirmed','held')
)`, id).Scan(&inFlight); err != nil {
			return wire.Result{}, err
		}
		if inFlight > 0 {
			return wire.Domain("部署工程存在在途执行任务，请先终止或等待结束后再结束工程"), nil
		}
	}
	// Track-1 acceptance guard (问题 33 / P5-14): a project with zero real service deployment results
	// or with failed/unconfirmed/running services cannot be marked accepted ("sucess").
	if action == "success" {
		var totalSvc, succeededSvc, blockingSvc int
		if err := tx.QueryRowContext(ctx, `
SELECT count(*),
 count(*) FILTER (WHERE lower(coalesce(status,'')) IN ('success','sucess')),
 count(*) FILTER (WHERE lower(coalesce(status,'')) IN ('fail','failed','unconfirmed','run','running','create'))
FROM delivery_service_logs WHERE project_id=$1`, id).Scan(&totalSvc, &succeededSvc, &blockingSvc); err != nil {
			return wire.Result{}, err
		}
		if totalSvc == 0 || succeededSvc == 0 {
			return wire.Domain("部署工程尚无有效的服务部署结果，不能验收"), nil
		}
		if blockingSvc > 0 {
			return wire.Domain("部署工程仍有失败、待核对或执行中的服务，不能验收"), nil
		}
	}
	status, first, detail, second := "fail", "执行失败", "", "停止部署调度"
	switch action {
	case "success":
		status, first, second = "sucess", "执行成功", "结束部署调度"
	case "cancel":
		first, detail, second = "取消", "取消部署", "取消部署调度"
	}
	_, err = tx.ExecContext(ctx, "UPDATE delivery_projects SET status=$2,end_time=clock_timestamp(),last_updated_time=clock_timestamp(),last_updated_by=$3 WHERE id=$1", id, status, wire.Actor(r))
	if err != nil {
		return wire.Result{}, err
	}
	for i, label := range []string{first, second} {
		if i == 1 {
			if _, err = tx.ExecContext(ctx, "DELETE FROM delivery_project_schedules WHERE project_id=$1", id); err != nil {
				return wire.Result{}, err
			}
			detail = ""
		}
		item := wire.Object{"id": id, "operateTime": time.Now().UnixMilli(), "operateType": label, "operateResult": detail, "userId": wire.Actor(r)}
		if p.stage != "" {
			item["stage"] = p.stage
		}
		ok, err := appendHistory(ctx, tx, id, item)
		if err != nil {
			return wire.Result{}, err
		}
		if !ok {
			return wire.SystemError(), nil
		}
	}
	return wire.Success(nil), nil
}
