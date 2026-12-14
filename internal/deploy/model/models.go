// Package legacyappmodel serves the application deployment template API.
package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/deploy/contract"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

func (s Service) RegisterModels(m *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, op := range map[string]contract.Operation{
		"query":  s.query,
		"save":   s.Save,
		"update": s.update,
		"delete": s.delete,
	} {
		m.Handle("POST "+contract.Prefix+"/"+name, access(s.Handle(op)))
	}
}

func (s Service) query(r *http.Request, in contract.Document) (contract.Reply, error) {
	page, size, err := contract.Pagination(in)
	if err != nil {
		return contract.Reply{}, err
	}
	ids, err := queryIDs(in)
	if err != nil {
		return contract.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	if err = s.CheckLibraryModel(r, tx, false); err != nil {
		return contract.Reply{}, err
	}
	app := contract.AppID(r)
	where := ` FROM deploy_templates
WHERE family='dp_appmodel_t' AND (payload->>'appId'=$1 OR upper(payload->>'share')='Y')
  AND (cardinality($2::text[])=0 OR id=ANY($2) OR payload->>'amId'=ANY($2))
  AND ($3='' OR payload->>'amType'=$3)
  AND ($4='' OR strpos(payload->>'amName',$4)>0)
  AND ($5='' OR strpos(payload->>'amVersion',$5)>0)
  AND (NOT $6::boolean OR (payload->>'amType'='app' AND payload->'steps' @> '[{"stepType":"startStep"}]'))`
	startOnly := in.String("hasStart") == "true"
	args := []any{app, pq.Array(ids), in.String("amType"), in.String("amName"), in.String("amVersion"), startOnly}
	result := contract.Reply{Code: "200"}
	query := "SELECT id,payload" + where + " ORDER BY payload->>'lasteUpadteDate' DESC NULLS LAST,seq DESC"
	if page > 0 {
		var total int
		if err = tx.QueryRowContext(ctx, "SELECT count(*)"+where, args...).Scan(&total); err != nil {
			return contract.Reply{}, err
		}
		result.Total = &total
		query += " LIMIT $7 OFFSET $8"
		args = append(args, size, (page-1)*size)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return contract.Reply{}, err
	}
	models, err := contract.ReadDocuments(rows, "amId")
	if err != nil {
		return contract.Reply{}, err
	}
	if err := rows.Err(); err != nil {
		return contract.Reply{}, err
	}

	related := map[string]contract.Document{}
	for _, model := range models {
		steps := make([]contract.Document, 0)
		for _, step := range model.Objects("steps") {
			if step == nil || startOnly && step.String("stepType") != "startStep" {
				continue
			}
			step["params"] = QueryParams(step)
			if strings.EqualFold(step.String("stepType"), "app") {
				id := step.String("amId")
				child, found := related[id]
				if !found {
					child, err = contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, true)
					if err != nil && !errors.Is(err, sql.ErrNoRows) {
						return contract.Reply{}, err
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
		AnnotateRetiredSteps(steps)
		model["steps"] = steps
	}
	result.Data = models
	return result, tx.Commit()
}

func queryIDs(in contract.Document) ([]string, error) {
	if raw := in.String("amIds"); raw != "" {
		return strings.Split(raw, ","), nil
	}
	if raw, ok := in["amIds"].([]any); ok && len(raw) != 0 {
		return contract.DocumentIDs(raw)
	}
	if id := in.String("amId"); id != "" {
		return []string{id}, nil
	}
	return []string{}, nil
}

func (s Service) Save(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.saveModel(r, in, false)
}

func (s Service) update(r *http.Request, in contract.Document) (contract.Reply, error) {
	return s.saveModel(r, in, true)
}

func (s Service) saveModel(r *http.Request, in contract.Document, update bool) (contract.Reply, error) {
	id := strings.ReplaceAll(contract.UUID(), "-", "")
	if update {
		id = in.String("amId")
		if id == "" || len(id) > 255 {
			return contract.Reply{}, contract.ModelError("应用模型主键参数amId不能为空!")
		}
	}
	app := contract.AppID(r)
	ctx := r.Context()
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	if err = PersistModelFields(ctx, tx, app, r.Header.Get("userid"), id, in, update, s.CredentialKey); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	if update {
		s.Record(r, "update", id)
		return contract.Reply{Code: "200"}, nil
	}
	s.Record(r, "save", id)
	return contract.Reply{Code: "200", Data: id}, nil
}

func PersistModelFields(ctx context.Context, tx *sql.Tx, app, actor, id string, in contract.Document, update bool, installationKey string) error {
	now := time.Now().Format(contract.TimeFormat)
	var err error
	var previousSteps []contract.Document
	model := contract.Document{"amId": id, "appId": app, "appName": app, "createDate": now, "createBy": actor, "deployNum": "0"}
	if update {
		if err := guardTemplateVersion(ctx, tx, app, "", false, id); err != nil {
			return err
		}
		model, err = contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.ModelError("模板不存在或不可编辑")
		}
		if err != nil {
			return err
		}
		previousSteps = model.Objects("steps")
	}
	for _, key := range []string{"amName", "amVersion", "share", "descInfo", "defaultFlageId", "defaultFlageName"} {
		if _, ok := in[key]; ok {
			model[key] = in.String(key)
		}
	}
	if err = ValidateTemplateFields(model); err != nil {
		return err
	}
	if !update {
		model["amType"] = strings.ToLower(in.String("amType"))
	}
	switch model.String("amType") {
	case "app", "cluster", "component", "infra":
	default:
		return contract.ModelError("类型参数amType仅支持 app、cluster、component 或 infra")
	}
	model["lasteUpadteDate"], model["lasteUpdateBy"] = now, actor
	steps := in.Objects("steps")
	if err = PrepareSteps(ctx, tx, app, id, model, steps); err != nil {
		return err
	}

	var duplicate bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS ( SELECT 1 FROM deploy_templates WHERE family='dp_appmodel_t'
 AND payload->>'appId'=$1 AND payload->>'amName'=$2 AND payload->>'amVersion'=$3 AND id<>$4)`,
		app, model.String("amName"), model.String("amVersion"), id).Scan(&duplicate)
	if err != nil {
		return err
	}
	if duplicate {
		return contract.ModelError("应用名和版本已经存在!")
	}
	if err = contract.SaveDocument(ctx, tx, contract.ModelFamily, id, model); err != nil {
		return err
	}
	if update {
		if err = contract.PruneFiles(ctx, tx, app, previousSteps); err != nil {
			return err
		}
		if err = RefreshDependents(ctx, tx, app, id, model["stepParams"]); err != nil {
			return err
		}
		if err = InvalidateGroupPackages(ctx, tx, app, []string{id}); err != nil {
			return err
		}
	}
	return nil
}

func ValidateTemplateFields(model contract.Document) error {
	if strings.TrimSpace(model.String("amName")) == "" || strings.TrimSpace(model.String("amVersion")) == "" || strings.TrimSpace(model.String("share")) == "" {
		return contract.ModelError("请求参数amName/amVersion/share不能为空!")
	}
	if len(model.String("amName")) > 1024 || len(model.String("amVersion")) > 1024 || len(model.String("descInfo")) > 16000 {
		return contract.ModelError("应用模板名称、版本或说明超出长度")
	}
	if strings.EqualFold(model.String("share"), "Y") {
		model["share"] = "Y"
	} else {
		model["share"] = "N"
	}
	return nil
}

func RefreshDependents(ctx context.Context, tx *sql.Tx, app, id string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE deploy_templates d SET payload=jsonb_set(payload,'{steps}',(
 SELECT jsonb_agg(CASE WHEN step->>'amId'=$2 THEN jsonb_set(step,'{stepParams}',$3::jsonb) ELSE step END ORDER BY ord)
 FROM jsonb_array_elements(d.payload->'steps') WITH ORDINALITY AS items(step,ord)))
WHERE family='dp_appmodel_t' AND payload->>'appId'=$1 AND payload->'steps' @> jsonb_build_array(jsonb_build_object('amId',$2::text))`, app, id, raw)
	return err
}

func InvalidateGroupPackages(ctx context.Context, tx *sql.Tx, app string, ids []string) error {
	_, err := tx.ExecContext(ctx, `
WITH RECURSIVE affected(id) AS (
 SELECT unnest($2::text[]) UNION
 SELECT d.id FROM deploy_templates d JOIN affected a ON
  d.payload->'steps' @> jsonb_build_array(jsonb_build_object('amId',a.id))
  OR d.payload->'steps' @> jsonb_build_array(jsonb_build_object('startAmId',a.id))
 WHERE d.family='dp_appmodel_t' AND d.payload->>'appId'=$1
), invalidated AS (UPDATE deploy_run_groups SET payload=payload-'packageFile' 
WHERE family='dp_appmodelgroup_t' AND payload->>'appId'=$1 AND payload ? 'packageFile'
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(payload->'amMembers')='array'
   THEN payload->'amMembers' ELSE '[]'::jsonb END) m WHERE m->>'amId' IN (SELECT id FROM affected)) RETURNING id)
DELETE FROM deploy_run_groups WHERE family='appdeploy_group_archive' AND payload->>'appId'=$1 AND id IN (SELECT id FROM invalidated)`, app, pq.Array(ids))
	return err
}

func (s Service) delete(r *http.Request, in contract.Document) (contract.Reply, error) {
	raw, _ := in["amIds"].([]any)
	if len(raw) == 0 {
		return contract.Reply{}, contract.ModelError("需要删除的amIds列表不能为空!")
	}
	ids, err := contract.DocumentIDs(raw)
	if err != nil {
		return contract.Reply{}, err
	}
	ctx := r.Context()
	app := contract.AppID(r)
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	if err := guardTemplateVersion(ctx, tx, app, "", true, ids...); err != nil {
		return contract.Reply{}, err
	}
	var foreign bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_templates
	WHERE family='dp_appmodel_t' AND id=ANY($1) AND payload->>'appId' IS DISTINCT FROM $2)`, pq.Array(ids), app).Scan(&foreign)
	if err != nil {
		return contract.Reply{}, err
	}
	if foreign {
		return contract.Reply{}, contract.ModelError("模板不存在或不可删除")
	}
	rows, err := tx.QueryContext(ctx, `DELETE FROM deploy_templates WHERE family='dp_appmodel_t' AND payload->>'appId'=$1 AND id=ANY($2) RETURNING id,payload`, app, pq.Array(ids))
	if err != nil {
		return contract.Reply{}, err
	}
	removed, err := contract.ReadDocuments(rows, "amId")
	if err != nil {
		return contract.Reply{}, err
	}
	if err := rows.Err(); err != nil {
		return contract.Reply{}, err
	}
	for _, model := range removed {
		if err = contract.PruneFiles(ctx, tx, app, model.Objects("steps")); err != nil {
			return contract.Reply{}, err
		}
	}
	if err = InvalidateGroupPackages(ctx, tx, app, ids); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "delete", strings.Join(ids, ","))
	return contract.Reply{Code: "200"}, nil
}
