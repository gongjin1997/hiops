// Package legacydelivery implements the released project and progress controllers.
package delivery

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed schema.sql
var Schema string

const LogSchema = "ALTER TABLE legacy_deploy_service_log ADD COLUMN deploy_level varchar(64);"

const Prefix = httpx.LegacyPrefix + "/model/api/deploy/project"

type object = map[string]any
type result = wire.Response

func success(v any) result {
	if v == nil {
		v = []any{}
	}
	return result{Code: "200", Data: v, Message: "SUCCESS"}
}
func bad(s string) result { return result{Code: "5000", Data: []any{}, Message: s} }
func systemError() result { return result{Code: "201", Message: "系统错误！"} }
func dbError() result     { return result{Code: "201", Message: "数据操作失败！"} }

type service struct {
	db            *sql.DB
	credentialKey string
	projectID     string
}
type handler func(*sql.Tx, *http.Request, object) (result, error)
type route struct {
	method, suffix string
	body           bool
	invoke         handler
}

func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, configured ...Options) {
	var options Options
	if len(configured) > 0 {
		options = configured[0]
	}
	projectID := strings.TrimSpace(options.ProjectID)
	if projectID == "" {
		projectID = "main"
	}
	s := service{db: db, credentialKey: options.CredentialKey, projectID: projectID}
	routes := []route{
		{"GET", "", false, s.list}, {"GET", "/year/statistic", false, s.yearStatistic},
		{"POST", "", true, s.create}, {"PUT", "", true, s.update}, {"DELETE", "", false, s.removeWithPreparationLock},
		{"GET", "/export", false, s.export}, {"POST", "/import", true, s.importProject}, {"POST", "/import/" + httpx.LegacyStoreType, true, s.importProject}, {"POST", "/update/stage/status", true, s.updateStage},
		{"GET", "/progress", false, s.view}, {"POST", "/progress/history", true, s.history},
	}
	for _, phase := range []string{"preparation", "preparation/globalparam/from", "preparation/globalparam/to", "deploy", "check"} {
		routes = append(routes, route{"POST", "/progress/" + phase, true, func(tx *sql.Tx, r *http.Request, in object) (result, error) { return s.advance(tx, r, in, phase) }})
	}
	for _, action := range []string{"cancel", "success", "fail"} {
		routes = append(routes, route{"POST", "/progress/" + action, false, func(tx *sql.Tx, r *http.Request, in object) (result, error) { return s.finish(tx, r, action) }})
	}
	mount(mux, wrap, Prefix, routes, s, options.Storage)
	s.registerCatalog(mux, wrap, options)
	s.registerPreparation(mux, wrap, options)
	registerProjectVersions(mux, wrap, options)
	s.registerTemplateQueries(mux, wrap, options)
	s.registerSpecification(mux, wrap, options)
	s.registerRules(mux, wrap, options)
	s.registerRepositories(mux, wrap, options)
	s.registerPackages(mux, wrap, options)
	s.registerPackageWork(mux, wrap, options)
	s.registerKitting(mux, wrap, options)
	s.registerKittingMove(mux, wrap, options)
	s.registerImagePublication(mux, wrap, options)
	s.registerKittingServicePush(mux, wrap, options)
	s.registerObjectTransfer(mux, wrap, options)
	s.registerGlobalParameters(mux, wrap, options)
	s.registerApplicationParameters(mux, wrap, options)
	registerParameterSources(mux, s, wrap, options)
	s.registerCertificates(mux, wrap, options)
	registerProjectFiles(mux, wrap, options)
}
func mount(mux *http.ServeMux, wrap func(http.Handler) http.Handler, prefix string, routes []route, s service, storage objectstore.ObjectStore) {
	for _, v := range routes {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var data object
			if v.body {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					wire.Write(w, r, result{Code: "201", Message: "api请求数据解析失败"})
					return
				}
				value, problem := wire.ParseJSON(string(raw), '{')
				if problem != "" {
					wire.Write(w, r, bad(problem+"  请检查参数中的JSON类型参数"))
					return
				}
				data = asObject(value)
				if data == nil {
					wire.Write(w, r, result{Code: "201", Message: "api请求数据解析失败"})
					return
				}
			}
			if prefix == Prefix && v.suffix == "/import/"+httpx.LegacyStoreType {
				key := str(data["filePath"])
				if strings.HasSuffix(key, "/") {
					wire.Write(w, r, bad("文件路径不能以/结尾"))
					return
				}
				raw, err := storage.Get(r.Context(), str(data["bucketName"]), key)
				if err != nil {
					wire.Write(w, r, systemError())
					return
				}
				if strings.TrimSpace(string(raw)) == "" {
					wire.Write(w, r, bad("对象存储文件内容不能为空"))
					return
				}
				value, problem := wire.ParseJSON(string(raw), '{')
				if problem != "" {
					wire.Write(w, r, bad(problem+"  请检查参数中的JSON类型参数"))
					return
				}
				data = asObject(value)
				if data == nil {
					wire.Write(w, r, systemError())
					return
				}
			}
			tx, err := s.db.BeginTx(r.Context(), nil)
			if err != nil {
				wire.Write(w, r, dbError())
				return
			}
			defer tx.Rollback()
			out, err := v.invoke(tx, r, data)
			if err != nil {
				out = dbError()
			} else if out.Code == "200" {
				if err = tx.Commit(); err != nil {
					out = dbError()
				}
			}
			wire.Write(w, r, out)
		})
		if wrap != nil {
			h = wrap(h)
		}
		pattern := v.method + " " + prefix + v.suffix
		mux.Handle(pattern, h)
		mux.Handle(pattern+"/{$}", h)
	}
}
func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}
func actor(r *http.Request) string {
	if id := r.Header.Get("userid"); id != "" {
		return id
	}
	return ""
}
func document(v any) string { return str(v) }
func emptyObj() object      { return object{} }
func asObject(v any) object { o, _ := v.(map[string]any); return o }
func decodeDoc(v string) (object, error) {
	raw, problem := wire.ParseJSON(v, '{')
	o := asObject(raw)
	if problem != "" || o == nil {
		return nil, errors.New("invalid stored object")
	}
	return o, nil
}
func projectID(r *http.Request) string { return r.URL.Query().Get("id") }
func missingID() result                { return bad("id不能为空") }
func domain(message string) result     { return bad(message) }
func date(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Local().Format("2006-01-02 15:04:05")
}
func newProject(ctx context.Context, tx *sql.Tx, in object, user string, track object) (string, error) {
	id, err := wire.NewID()
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO legacy_deploy_project(id,name,version,env_config_path,type,stage,stage_status,status,created_by,created_time,last_updated_by,last_updated_time,description) VALUES($1,$2,$3,$4,$5,$6,$7,'create',$8,clock_timestamp(),$8,clock_timestamp(),$9)`, id, in["name"], in["version"], in["envConfigPath"], in["type"], in["stage"], in["stageStatus"], user, in["description"])
	if err != nil {
		return "", err
	}
	if track == nil {
		track = emptyObj()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO legacy_deploy_progress(id,global_param_from,global_param_to,deploy_preparation,deploy_state,deploy_check,deploy_option_track,operate_history,created_by,created_time,last_updated_by,last_updated_time) VALUES($1,'{}','{}','{}','{}','{}',$2,'[]',$3,clock_timestamp(),$3,clock_timestamp())`, id, document(track), user)
	return id, err
}
func duplicate(ctx context.Context, tx *sql.Tx, name, id string) (bool, error) {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "legacy-delivery-name/"+name); err != nil {
		return false, err
	}
	var yes bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM legacy_deploy_project WHERE name=$1 AND id<>$2)", name, id).Scan(&yes)
	return yes, err
}
func (s service) create(tx *sql.Tx, r *http.Request, in object) (result, error) {
	if invalid := validateProject(in, false); invalid != "" {
		return bad(invalid), nil
	}
	found, err := duplicate(r.Context(), tx, str(in["name"]), "")
	if err != nil {
		return result{}, err
	}
	if found {
		return domain("项目名重复"), nil
	}
	fields := object{}
	for _, k := range []string{"name", "version", "envConfigPath", "type", "description"} {
		if v := in[k]; v != nil {
			fields[k] = str(v)
		}
	}
	id, err := newProject(r.Context(), tx, fields, actor(r), nil)
	return success(id), err
}
func (s service) update(tx *sql.Tx, r *http.Request, in object) (result, error) {
	if invalid := validateProject(in, true); invalid != "" {
		return bad(invalid), nil
	}
	id := str(in["id"])
	found, err := duplicate(r.Context(), tx, str(in["name"]), id)
	if err != nil {
		return result{}, err
	}
	if found {
		return domain("项目名重复"), nil
	}
	_, err = tx.ExecContext(r.Context(), `UPDATE legacy_deploy_project SET name=$2,version=coalesce(nullif($3,''),version),type=$4,env_config_path=coalesce(nullif($5,''),env_config_path),description=coalesce(nullif($6,''),description),last_updated_by=$7,last_updated_time=clock_timestamp() WHERE id=$1`, id, str(in["name"]), str(in["version"]), str(in["type"]), str(in["envConfigPath"]), str(in["description"]), actor(r))
	return success(nil), err
}
func (s service) importProject(tx *sql.Tx, r *http.Request, in object) (result, error) {
	for _, k := range []string{"name", "version", "type"} {
		if str(in[k]) == "" {
			return bad(k + "不能为空"), nil
		}
	}
	name := str(in["name"])
	found, err := duplicate(r.Context(), tx, name, "")
	if err != nil {
		return result{}, err
	}
	if found {
		var count int
		if err = tx.QueryRowContext(r.Context(), "SELECT count(*) FROM legacy_deploy_project WHERE name ~ $1", name).Scan(&count); err != nil {
			return result{}, err
		}
		in["name"] = name + strconv.Itoa(count)
	}
	track := asObject(in["optionTrack"])
	if in["optionTrack"] != nil && track == nil {
		return systemError(), nil
	}
	id, err := newProject(r.Context(), tx, in, actor(r), track)
	return success(id), err
}
func (s service) remove(tx *sql.Tx, r *http.Request, in object) (result, error) {
	id := projectID(r)
	if id == "" {
		return missingID(), nil
	}
	for _, table := range []struct{ name, key string }{{"legacy_deploy_service_history", "project_id"}, {"legacy_deploy_service_log", "project_id"}, {"legacy_deploy_progress", "id"}, {"legacy_deploy_project", "id"}, {"legacy_deploy_schedule", "project_id"}} {
		if _, err := tx.ExecContext(r.Context(), "DELETE FROM "+table.name+" WHERE "+table.key+"=$1", id); err != nil {
			return result{}, err
		}
	}
	return success(nil), nil
}
func (s service) updateStage(tx *sql.Tx, r *http.Request, in object) (result, error) {
	if message := validateStage(in, false); message != "" {
		return bad(message), nil
	}
	_, err := tx.ExecContext(r.Context(), `UPDATE legacy_deploy_project SET stage=$2,stage_status=coalesce(nullif($3,''),stage_status),last_updated_by=$4,last_updated_time=clock_timestamp() WHERE id=$1`, str(in["id"]), str(in["stage"]), str(in["stageStatus"]), actor(r))
	return result{Code: "200", Data: []any{}, Message: "Success"}, err
}
func (s service) export(tx *sql.Tx, r *http.Request, in object) (result, error) {
	id := projectID(r)
	if id == "" {
		return missingID(), nil
	}
	var name, version string
	var kind, desc, progressID, track *string
	err := tx.QueryRowContext(r.Context(), `SELECT p.name,p.version,p.type,p.description,d.id,d.deploy_option_track FROM legacy_deploy_project p LEFT JOIN legacy_deploy_progress d ON d.id=p.id WHERE p.id=$1`, id).Scan(&name, &version, &kind, &desc, &progressID, &track)
	if errors.Is(err, sql.ErrNoRows) {
		return domain("项目不存在"), nil
	}
	if err != nil {
		return result{}, err
	}
	if progressID == nil {
		return systemError(), nil
	}
	obj := emptyObj()
	if track != nil && strings.TrimSpace(*track) != "" {
		obj, err = decodeDoc(*track)
		if err != nil {
			return systemError(), nil
		}
	}
	h, ok := obj["currentHistory"]
	if !ok {
		h = emptyObj()
	}
	obj["importHistory"] = h
	obj["currentHistory"] = h
	data := object{"name": name, "version": version, "type": kind, "description": desc, "optionTrack": obj}
	return success(data), nil
}

type project struct {
	id, name, version, kind, env, stage, stageStatus, status, user, description string
	created, begin, end                                                         *time.Time
}

func (p project) view() object {
	return object{"id": p.id, "name": p.name, "version": p.version, "type": p.kind, "envConfigPath": p.env, "stage": p.stage, "stageStatus": p.stageStatus, "status": p.status, "finish": p.finished(), "description": p.description, "createdBy": p.user, "createdTime": date(p.created), "beginTime": date(p.begin), "endTime": date(p.end), "lastUpdatedBy": "", "lastUpdatedTime": nil, "deployProgress": nil}
}
func (p project) finished() bool {
	return strings.EqualFold(p.stage, "sucess") || strings.EqualFold(p.stage, "fail")
}

const projectSelect = `SELECT id,name,version,coalesce(type,''),coalesce(env_config_path,''),coalesce(stage,''),coalesce(stage_status,''),coalesce(status,''),coalesce(created_by,''),coalesce(description,''),created_time,begin_time,end_time FROM legacy_deploy_project`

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
func (s service) view(tx *sql.Tx, r *http.Request, in object) (result, error) {
	id := projectID(r)
	if id == "" {
		return missingID(), nil
	}
	p, err := loadProject(r.Context(), tx, id, false)
	if errors.Is(err, sql.ErrNoRows) {
		return domain("部署工程不存在"), nil
	}
	if err != nil {
		return result{}, err
	}
	data := p.view()
	var from, to, prep, state, check, track, history, createdBy, desc string
	var created *time.Time
	err = tx.QueryRowContext(r.Context(), `SELECT coalesce(global_param_from,''),coalesce(global_param_to,''),coalesce(deploy_preparation,''),coalesce(deploy_state,''),coalesce(deploy_check,''),coalesce(deploy_option_track,''),coalesce(operate_history,''),coalesce(created_by,''),coalesce(description,''),created_time FROM legacy_deploy_progress WHERE id=$1`, id).Scan(&from, &to, &prep, &state, &check, &track, &history, &createdBy, &desc, &created)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result{}, err
	}
	if err == nil {
		data["deployProgress"] = object{"id": id, "globalParamFrom": from, "globalParamTo": to, "deployPreparation": prep, "deployState": state, "deployCheck": check, "deployOptionTrack": track, "operateHistory": history, "createdBy": createdBy, "createdTime": date(created), "lastUpdatedBy": "", "lastUpdatedTime": nil, "description": desc}
	}
	return success(data), nil
}
func (s service) advance(tx *sql.Tx, r *http.Request, in object, phase string) (result, error) {
	if message := validateStage(in, true); message != "" {
		return bad(message), nil
	}
	props := asObject(in["stageProperties"])
	if props == nil {
		return bad("must not be null"), nil
	}
	id, stage := str(in["id"]), str(in["stage"])
	ctx := r.Context()
	p, err := loadProject(ctx, tx, id, true)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result{}, err
	}
	if p.finished() {
		return domain("部署工程已结束，不允许修改"), nil
	}
	col := map[string]string{"preparation": "deploy_preparation", "deploy": "deploy_state", "check": "deploy_check", "preparation/globalparam/from": "global_param_from", "preparation/globalparam/to": "global_param_to"}[phase]
	state := strings.Split(phase, "/")[0]
	_, err = tx.ExecContext(ctx, "UPDATE legacy_deploy_project SET status=$2,stage=$3,stage_status=$4,last_updated_by=$5,last_updated_time=clock_timestamp() WHERE id=$1", id, state, stage, str(in["stageStatus"]), actor(r))
	if err != nil {
		return result{}, err
	}
	var old, track string
	err = tx.QueryRowContext(ctx, "SELECT coalesce("+col+",''),coalesce(deploy_option_track,'') FROM legacy_deploy_progress WHERE id=$1 FOR UPDATE", id).Scan(&old, &track)
	options := asObject(in["optionTrackProperties"])
	if errors.Is(err, sql.ErrNoRows) {
		if strings.Contains(phase, "globalparam/") && len(options) == 0 {
			return success(id), nil
		}
		return systemError(), nil
	}
	if err != nil {
		return result{}, err
	}
	out := props
	if !strings.Contains(phase, "globalparam/") {
		out, err = decodeDoc(old)
		if err != nil {
			return systemError(), nil
		}
		if phase == "preparation" {
			merged := asObject(out[stage])
			if merged == nil {
				merged = emptyObj()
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
	args := []any{id, document(out)}
	if len(options) > 0 {
		obj := emptyObj()
		if strings.TrimSpace(track) != "" {
			obj, err = decodeDoc(track)
			if err != nil {
				return systemError(), nil
			}
		}
		for k, v := range options {
			obj[k] = v
		}
		update += ",deploy_option_track=$3"
		args = append(args, document(obj))
	}
	_, err = tx.ExecContext(ctx, "UPDATE legacy_deploy_progress SET "+update+" WHERE id=$1", args...)
	return success(id), err
}
func appendHistory(ctx context.Context, tx *sql.Tx, id string, item object) (bool, error) {
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT operate_history FROM legacy_deploy_progress WHERE id=$1 FOR UPDATE", id).Scan(&raw)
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
	_, err = tx.ExecContext(ctx, "UPDATE legacy_deploy_progress SET operate_history=$2 WHERE id=$1", id, string(rawItems))
	return true, err
}
func (s service) history(tx *sql.Tx, r *http.Request, in object) (result, error) {
	if m := validateHistory(in); m != "" {
		return bad(m), nil
	}
	item := object{"id": str(in["id"]), "stage": str(in["stage"]), "operateType": str(in["operateType"]), "operateResult": str(in["operateResult"]), "userId": actor(r), "operateTime": time.Now().UnixMilli()}
	if d := in["description"]; d != nil {
		item["description"] = str(d)
	}
	ok, err := appendHistory(r.Context(), tx, str(in["id"]), item)
	if !ok && err == nil {
		return systemError(), nil
	}
	return success(nil), err
}
func (s service) finish(tx *sql.Tx, r *http.Request, action string) (result, error) {
	id := projectID(r)
	if id == "" {
		return missingID(), nil
	}
	ctx := r.Context()
	p, err := loadProject(ctx, tx, id, true)
	if errors.Is(err, sql.ErrNoRows) {
		if action == "cancel" {
			return domain("部署工程不存在"), nil
		}
		return systemError(), nil
	}
	if err != nil {
		return result{}, err
	}
	if action == "cancel" && (p.status == "sucess" || p.status == "fail") {
		return domain("部署工程已结束，不能修改状态"), nil
	}
	if action != "cancel" && p.finished() {
		return domain("部署工程已结束，不允许修改"), nil
	}
	status, first, detail, second := "fail", "执行失败", "", "停止部署调度"
	switch action {
	case "success":
		status, first, second = "sucess", "执行成功", "结束部署调度"
	case "cancel":
		first, detail, second = "取消", "取消部署", "取消部署调度"
	}
	_, err = tx.ExecContext(ctx, "UPDATE legacy_deploy_project SET status=$2,end_time=clock_timestamp(),last_updated_time=clock_timestamp(),last_updated_by=$3 WHERE id=$1", id, status, actor(r))
	if err != nil {
		return result{}, err
	}
	for i, label := range []string{first, second} {
		if i == 1 {
			if _, err = tx.ExecContext(ctx, "DELETE FROM legacy_deploy_schedule WHERE project_id=$1", id); err != nil {
				return result{}, err
			}
			detail = ""
		}
		item := object{"id": id, "operateTime": time.Now().UnixMilli(), "operateType": label, "operateResult": detail, "userId": actor(r)}
		if p.stage != "" {
			item["stage"] = p.stage
		}
		ok, err := appendHistory(ctx, tx, id, item)
		if err != nil {
			return result{}, err
		}
		if !ok {
			return systemError(), nil
		}
	}
	return success(nil), nil
}
