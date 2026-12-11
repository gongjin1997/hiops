package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"time"

	"hiops/internal/deploy/contract"
)

func (s Service) RegisterGroups(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, op := range map[string]contract.Operation{
		"query":    s.queryGroups,
		"save":     s.saveGroup,
		"update":   s.updateGroup,
		"delete":   s.deleteGroup,
		"jobStack": s.groupJobs,
	} {
		mux.Handle("POST "+contract.GroupPrefix+"/"+name, access(s.Handle(op)))
	}
	mux.Handle("GET "+contract.GroupPrefix+"/prepare/{id}", access(s.Handle(s.prepareGroup)))
}

func (s Service) queryGroups(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.listGroups(r, in, contract.ModelGroupFamily)
}

func (s Service) groupJobs(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.listGroups(r, in, contract.ModelGroupJobFamily)
}

func (s Service) listGroups(r *http.Request, in contract.Document, family string) (contract.Reply, error) {
	page, size, err := contract.ListDefaults(in)
	if err != nil {
		return contract.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	app := contract.AppID(r)
	table, hasFamily := contract.TableForFamily(family)
	var where string
	var args []any
	var limitClause string
	if hasFamily {
		where = ` FROM ` + table + `
WHERE family=$1 AND payload->>'appId'=$2 AND ($3='' OR id=$3)
 AND ($4='' OR payload->>'groupName'=$4) AND ($5='' OR payload->>'serviceName'=$5)
 AND ($6='' OR payload->>'microService'=$6) AND ($7='' OR payload->>'groupId'=$7)`
		args = []any{family, app, in.String("id"), in.String("groupName"), in.String("serviceName"), in.String("microService"), in.String("groupId")}
		limitClause = " ORDER BY payload->>'createTime' DESC NULLS LAST,seq DESC LIMIT $8 OFFSET $9"
	} else {
		where = ` FROM ` + table + `
WHERE payload->>'appId'=$1 AND ($2='' OR id=$2)
 AND ($3='' OR payload->>'groupName'=$3) AND ($4='' OR payload->>'serviceName'=$4)
 AND ($5='' OR payload->>'microService'=$5) AND ($6='' OR payload->>'groupId'=$6)`
		args = []any{app, in.String("id"), in.String("groupName"), in.String("serviceName"), in.String("microService"), in.String("groupId")}
		limitClause = " ORDER BY payload->>'createTime' DESC NULLS LAST,seq DESC LIMIT $7 OFFSET $8"
	}
	var total int
	if err = tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); err != nil {
		return contract.Reply{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,payload"+where+limitClause, append(args, size, (page-1)*size)...)
	if err != nil {
		return contract.Reply{}, err
	}
	groups, err := contract.ReadDocuments(rows, "id")
	if err != nil {
		return contract.Reply{}, err
	}
	if err := rows.Err(); err != nil {
		return contract.Reply{}, err
	}
	if in.String("id") != "" {
		for _, group := range groups {
			if family == contract.ModelGroupFamily {
				params, paramErr := GroupParameters(ctx, tx, app, group)
				var invalid contract.ModelError
				if paramErr != nil && !errors.As(paramErr, &invalid) {
					return contract.Reply{}, paramErr
				}
				group["stepParams"] = params
			} else {
				if err = FillGroupJobs(ctx, tx, app, group); err != nil {
					return contract.Reply{}, err
				}
			}
		}
	}
	return contract.Reply{Code: "200", Total: &total, Data: groups}, tx.Commit()
}

func (s Service) saveGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.writeGroup(r, in, false)
}

func (s Service) updateGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.writeGroup(r, in, true)
}

func (s Service) writeGroup(r *http.Request, in contract.Document, update bool) (contract.Reply, error) {
	ctx := r.Context()
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	app, actor := contract.AppID(r), r.Header.Get("userid")
	now := time.Now().Format(contract.TimeFormat)
	id := contract.UUID()
	group := contract.Document{"id": id, "appId": app, "createBy": actor, "createTime": now, "deployNum": 0}
	if update {
		id = in.String("id")
		if id == "" {
			return contract.Reply{}, contract.ModelError("id不能为空")
		}
		group, err = contract.FindDocument(ctx, tx, contract.ModelGroupFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Reply{}, contract.ModelError("运行组不存在或不在当前应用")
		}
		if err != nil {
			return contract.Reply{}, err
		}
		group["lastUpdateBy"], group["lastUpdateTime"] = actor, now
	}
	if err = contract.SetGroupFields(ctx, tx, app, group, in); err != nil {
		return contract.Reply{}, err
	}
	var duplicate bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_run_groups WHERE family='dp_appmodelgroup_t'
 AND payload->>'appId'=$1 AND payload->>'groupName'=$2 AND payload->>'groupVersion'=$3 AND id<>$4)`, app, group.String("groupName"), group.String("groupVersion"), id).Scan(&duplicate)
	if err != nil {
		return contract.Reply{}, err
	}
	if duplicate {
		return contract.Reply{}, contract.ModelError("已有相同版本的运行组存在")
	}
	delete(group, "packageFile")
	delete(group, "stepParams")
	if _, err = tx.ExecContext(ctx, `DELETE FROM deploy_run_groups WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, contract.GroupArchiveFamily, id, app); err != nil {
		return contract.Reply{}, err
	}
	if err = contract.SaveDocument(ctx, tx, contract.ModelGroupFamily, id, group); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	action := "group.save"
	if update {
		action = "group.update"
	}
	s.Record(r, action, id)
	return contract.Reply{Code: "200"}, nil
}

func (s Service) deleteGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	id := in.String("id")
	if id == "" {
		return contract.Reply{}, contract.ModelError("id不能为空")
	}
	ctx := r.Context()
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM deploy_run_groups WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, contract.ModelGroupFamily, id, contract.AppID(r))
	if err != nil {
		return contract.Reply{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return contract.Reply{}, err
	}
	if n == 0 {
		return contract.Reply{}, contract.ModelError("运行组不存在或不在当前应用")
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM deploy_run_groups WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, contract.GroupArchiveFamily, id, contract.AppID(r)); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "group.delete", id)
	return contract.Reply{Code: "200"}, nil
}

func (s Service) prepareGroup(r *http.Request, _ contract.Document) (contract.Reply, error) {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	app := contract.AppID(r)
	group, err := contract.FindDocument(ctx, tx, contract.ModelGroupFamily, r.PathValue("id"), "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.Reply{}, contract.ModelError("运行组不存在或不在当前应用")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	params, err := GroupParameters(ctx, tx, app, group)
	if err != nil {
		return contract.Reply{}, err
	}
	return contract.Reply{Code: "200", Data: contract.Document{"stepParams": params}}, tx.Commit()
}

func GroupParameters(ctx context.Context, tx *sql.Tx, app string, group contract.Document) ([]contract.Document, error) {
	parameters := make([]contract.Document, 0)
	seen := make(map[string]bool)
	for _, member := range group.Objects("amMembers") {
		id := member.String("amId")
		model, err := contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, true)
		if errors.Is(err, sql.ErrNoRows) {
			return parameters, contract.ModelError(fmt.Sprintf("成员模板[%s]已不存在", id))
		}
		if err != nil {
			return nil, err
		}
		for _, param := range model.Objects("stepParams") {
			name := param.String("name")
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			param["desc"] = "[" + model.String("amName") + "]" + param.String("desc")
			parameters = append(parameters, param)
		}
	}
	return parameters, nil
}

func FillGroupJobs(ctx context.Context, tx *sql.Tx, app string, group contract.Document) error {
	for _, member := range group.Objects("groupMembers") {
		id := member.String("jobId")
		if id == "" {
			continue
		}
		job, err := contract.FindDocument(ctx, tx, contract.ModelJobFamily, id, "jobId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			delete(member, "job")
			continue
		}
		if err != nil {
			return err
		}
		for _, param := range job.Objects("inputParams") {
			if param["mapped"] == true {
				delete(param, "value")
			}
		}
		member["job"] = job
	}
	return nil
}
