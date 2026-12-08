package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hiops/internal/store"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const GroupPrefix = ServicePrefix + "/appModelGroup"

const modelGroupJobFamily = "dp_appmodelgroupjob_t"
const modelJobFamily = "dp_appmodel_job_t"

var groupKey = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

func (s service) registerGroups(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, op := range map[string]operation{
		"query":    s.queryGroups,
		"save":     s.saveGroup,
		"update":   s.updateGroup,
		"delete":   s.deleteGroup,
		"jobStack": s.groupJobs,
	} {
		mux.Handle("POST "+GroupPrefix+"/"+name, access(s.handle(op)))
	}
	mux.Handle("GET "+GroupPrefix+"/prepare/{id}", access(s.handle(s.prepareGroup)))
}

func listDefaults(in document) (int64, int64, error) {
	if in.string("pageNum") == "" {
		in["pageNum"] = "1"
	}
	if in.string("pageSize") == "" {
		in["pageSize"] = "15"
	}
	return pagination(in)
}

func (s service) queryGroups(r *http.Request, in document) (reply, error) {
	return s.listGroups(r, in, modelGroupFamily)
}

func (s service) groupJobs(r *http.Request, in document) (reply, error) {
	return s.listGroups(r, in, modelGroupJobFamily)
}

func (s service) listGroups(r *http.Request, in document, family string) (reply, error) {
	page, size, err := listDefaults(in)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	app := appID(r)
	where := ` FROM ` + store.LegacyTablePrefix + `deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND ($3='' OR id=$3)
 AND ($4='' OR payload->>'groupName'=$4) AND ($5='' OR payload->>'serviceName'=$5)
 AND ($6='' OR payload->>'microService'=$6) AND ($7='' OR payload->>'groupId'=$7)`
	args := []any{family, app, in.string("id"), in.string("groupName"), in.string("serviceName"), in.string("microService"), in.string("groupId")}
	var total int
	if err = tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); err != nil {
		return reply{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,payload"+where+" ORDER BY payload->>'createTime' DESC NULLS LAST,seq DESC LIMIT $8 OFFSET $9", append(args, size, (page-1)*size)...)
	if err != nil {
		return reply{}, err
	}
	groups, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	if in.string("id") != "" {
		for _, group := range groups {
			if family == modelGroupFamily {
				params, paramErr := groupParameters(ctx, tx, app, group)
				var invalid modelError
				if paramErr != nil && !errors.As(paramErr, &invalid) {
					return reply{}, paramErr
				}
				group["stepParams"] = params
			} else {
				if err = fillGroupJobs(ctx, tx, app, group); err != nil {
					return reply{}, err
				}
			}
		}
	}
	return reply{Code: "200", Total: &total, Data: groups}, tx.Commit()
}

func (s service) saveGroup(r *http.Request, in document) (reply, error) {
	return s.writeGroup(r, in, false)
}

func (s service) updateGroup(r *http.Request, in document) (reply, error) {
	return s.writeGroup(r, in, true)
}

func (s service) writeGroup(r *http.Request, in document, update bool) (reply, error) {
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	app, actor := appID(r), r.Header.Get("userid")
	now := time.Now().Format(timeFormat)
	id := uuid()
	group := document{"id": id, "appId": app, "createBy": actor, "createTime": now, "deployNum": 0}
	if update {
		id = in.string("id")
		if id == "" {
			return reply{}, modelError("id不能为空")
		}
		group, err = findDocument(ctx, tx, modelGroupFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("运行组不存在或不在当前应用")
		}
		if err != nil {
			return reply{}, err
		}
		group["lastUpdateBy"], group["lastUpdateTime"] = actor, now
	}
	if err = setGroupFields(ctx, tx, app, group, in); err != nil {
		return reply{}, err
	}
	var duplicate bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodelgroup_t'
 AND payload->>'appId'=$1 AND payload->>'groupName'=$2 AND payload->>'groupVersion'=$3 AND id<>$4)`, app, group.string("groupName"), group.string("groupVersion"), id).Scan(&duplicate)
	if err != nil {
		return reply{}, err
	}
	if duplicate {
		return reply{}, modelError("已有相同版本的运行组存在")
	}
	delete(group, "packageFile")
	delete(group, "stepParams")
	if _, err = tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, groupArchiveFamily, id, app); err != nil {
		return reply{}, err
	}
	if err = saveDocument(ctx, tx, modelGroupFamily, id, group); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	action := "group.save"
	if update {
		action = "group.update"
	}
	s.record(r, action, id)
	return reply{Code: "200"}, nil
}

func setGroupFields(ctx context.Context, tx *sql.Tx, app string, group, in document) error {
	for _, field := range []string{"groupName", "groupVersion", "serviceName", "microService"} {
		value := in.string(field)
		if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > 64 || field != "groupName" && !groupKey.MatchString(value) {
			return modelError("运行组字段 " + field + " 无效")
		}
		group[field] = value
	}
	if utf8.RuneCountInString(in.string("descInfo")) > 256 {
		return modelError("运行组说明长度不能超过 256")
	}
	for _, field := range []string{"descInfo", "defaultFlageId", "defaultFlageName"} {
		if _, ok := in[field]; ok {
			group[field] = in.string(field)
		}
	}
	members := in.objects("amMembers")
	if len(members) < 1 || len(members) > 100 {
		return modelError("模板成员数量超过允许范围（1 - 100）")
	}
	validated := make([]document, 0, len(members))
	for _, member := range members {
		id, alias := member.string("amId"), member.string("aliaName")
		if id == "" || strings.TrimSpace(alias) == "" || utf8.RuneCountInString(alias) > 64 {
			return modelError("模板成员 ID 或别名无效")
		}
		model, err := findDocument(ctx, tx, modelFamily, id, "amId", app, true)
		if errors.Is(err, sql.ErrNoRows) {
			return modelError(fmt.Sprintf("成员模板[%s]已不存在或不可访问", id))
		}
		if err != nil {
			return err
		}
		validated = append(validated, document{"amId": id, "amName": model["amName"], "aliaName": alias})
	}
	group["amMembers"] = validated
	return nil
}

func (s service) deleteGroup(r *http.Request, in document) (reply, error) {
	id := in.string("id")
	if id == "" {
		return reply{}, modelError("id不能为空")
	}
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, modelGroupFamily, id, appID(r))
	if err != nil {
		return reply{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return reply{}, err
	}
	if n == 0 {
		return reply{}, modelError("运行组不存在或不在当前应用")
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, groupArchiveFamily, id, appID(r)); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "group.delete", id)
	return reply{Code: "200"}, nil
}

func (s service) prepareGroup(r *http.Request, _ document) (reply, error) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	app := appID(r)
	group, err := findDocument(ctx, tx, modelGroupFamily, r.PathValue("id"), "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("运行组不存在或不在当前应用")
	}
	if err != nil {
		return reply{}, err
	}
	params, err := groupParameters(ctx, tx, app, group)
	if err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: document{"stepParams": params}}, tx.Commit()
}

func groupParameters(ctx context.Context, tx *sql.Tx, app string, group document) ([]document, error) {
	parameters := make([]document, 0)
	seen := make(map[string]bool)
	for _, member := range group.objects("amMembers") {
		id := member.string("amId")
		model, err := findDocument(ctx, tx, modelFamily, id, "amId", app, true)
		if errors.Is(err, sql.ErrNoRows) {
			return parameters, modelError(fmt.Sprintf("成员模板[%s]已不存在", id))
		}
		if err != nil {
			return nil, err
		}
		for _, param := range model.objects("stepParams") {
			name := param.string("name")
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			param["desc"] = "[" + model.string("amName") + "]" + param.string("desc")
			parameters = append(parameters, param)
		}
	}
	return parameters, nil
}

func fillGroupJobs(ctx context.Context, tx *sql.Tx, app string, group document) error {
	for _, member := range group.objects("groupMembers") {
		id := member.string("jobId")
		if id == "" {
			continue
		}
		job, err := findDocument(ctx, tx, modelJobFamily, id, "jobId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			delete(member, "job")
			continue
		}
		if err != nil {
			return err
		}
		for _, param := range job.objects("inputParams") {
			if param["mapped"] == true {
				delete(param, "value")
			}
		}
		member["job"] = job
	}
	return nil
}
