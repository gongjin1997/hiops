package attachment

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func (s Service) RegisterObjectPush(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+contract.SyncPrefix+"/pushModels", access(s.Handle(s.pushModels)))
	mux.Handle("POST "+contract.SyncPrefix+"/pushModelGroup", access(s.Handle(s.pushModelGroup)))
	mux.Handle("POST "+contract.SyncPrefix+"/importFromS3", access(s.Handle(s.pullTemplateObjects)))
}

func (s Service) pushModels(r *http.Request, in contract.Document) (contract.Reply, error) {
	raw, _ := in["ids"].([]any)
	if len(raw) == 0 || len(raw) > 100 {
		return contract.Reply{}, contract.ModelError("推送模板数量必须在 1 到 100 之间")
	}
	ids, err := contract.DocumentIDs(raw)
	if err != nil {
		return contract.Reply{}, err
	}
	return s.pushTemplateObjects(r, in, ids, "")
}

func (s Service) pushModelGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	group := in.String("id")
	if group == "" {
		return contract.Reply{}, contract.ModelError("运行组id不能为空")
	}
	return s.pushTemplateObjects(r, in, nil, group)
}

type objectToPush struct {
	key         string
	contentType string
	body        []byte
}

type modelPush struct {
	id, family, current string
	objects             []objectToPush
}

func (s Service) pushTemplateObjects(r *http.Request, in contract.Document, ids []string, groupID string) (contract.Reply, error) {
	ctx, app := r.Context(), contract.AppID(r)
	s.Store = s.Store.Resolve(ctx).WithOwner(r.Header.Get("userid"))
	if !s.Store.Configured() || s.Store.DefaultBucket == "" {
		return contract.Reply{}, contract.ModelError("未配置应用部署对象存储")
	}
	version := in.String("version")
	if version == "" {
		var err error
		version, err = runconfig.New(s.Service).ReleaseSetting(ctx, s.DB, "releaseVersion")
		if err != nil {
			return contract.Reply{}, err
		}
	}
	prefix, err := TemplateRoot(app, version)
	if err != nil {
		return contract.Reply{}, err
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	var group contract.Document
	var models []contract.Document
	if groupID == "" {
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			model, err := contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				return contract.Reply{}, contract.ModelError("推送模板不存在或不属于当前应用")
			}
			if err != nil {
				return contract.Reply{}, err
			}
			models = append(models, model)
		}
	} else {
		group, models, err = GroupArchiveMembers(ctx, tx, app, groupID)
		if err != nil {
			return contract.Reply{}, err
		}
	}
	configIDs := make(map[string]bool)
	sources := append([]contract.Document(nil), models...)
	if group != nil {
		sources = append(sources, group)
	}
	var configPlans []objectToPush
	for _, item := range sources {
		id := item.String("defaultFlageId")
		if id == "" || strings.EqualFold(id, "global") || configIDs[id] {
			continue
		}
		configIDs[id] = true
		plan, err := prepareConfigPush(ctx, tx, prefix, app, id)
		if err != nil {
			return contract.Reply{}, err
		}
		configPlans = append(configPlans, plan)
	}
	plans := make([]modelPush, 0, len(models)+1)
	for _, model := range models {
		plan, err := prepareModelPush(ctx, tx, prefix, app, model)
		if err != nil {
			return contract.Reply{}, err
		}
		plans = append(plans, plan)
	}
	if group != nil {
		if !contract.GroupKey.MatchString(groupID) {
			return contract.Reply{}, contract.ModelError("运行组标识无效")
		}
		raw, err := json.Marshal(group)
		if err != nil {
			return contract.Reply{}, err
		}
		plans = append(plans, modelPush{id: groupID, family: contract.ModelGroupFamily, current: "success", objects: []objectToPush{
			{key: prefix + "groups/" + groupID + ".json", contentType: "application/json", body: raw},
		}})
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	configsResult := map[string][]string{"success": {}, "fail": {}}
	for _, plan := range configPlans {
		id := strings.TrimSuffix(strings.TrimPrefix(plan.key, prefix+"configs/"), ".json")
		status := "success"
		if err := s.Store.Put(ctx, "", plan.key, plan.contentType, plan.body); err != nil {
			status = "fail"
		}
		configsResult[status] = append(configsResult[status], id)
	}
	modelsResult := map[string][]string{"success": {}, "includeFile": {}, "fail": {}}
	groupsResult := map[string][]string{"success": {}, "fail": {}}
	for _, plan := range plans {
		status := plan.current
		if plan.family == contract.ModelGroupFamily && (len(modelsResult["fail"]) > 0 || len(configsResult["fail"]) > 0) {
			status = "fail"
		} else {
			for _, item := range plan.objects {
				if err = s.Store.Put(ctx, "", item.key, item.contentType, item.body); err != nil {
					status = "fail"
					break
				}
			}
		}
		if plan.family == contract.ModelGroupFamily {
			groupsResult[status] = append(groupsResult[status], plan.id)
		} else {
			modelsResult[status] = append(modelsResult[status], plan.id)
		}
		if err = s.savePushReceipt(r, plan, status); err != nil {
			return contract.Reply{}, err
		}
	}
	data := contract.Document{"models": modelsResult, "configs": contract.Document{}}
	if len(configPlans) != 0 {
		data["configs"] = configsResult
	}
	if group != nil {
		data["groups"] = groupsResult
	}
	status := "200"
	message := ""
	if len(modelsResult["fail"])+len(groupsResult["fail"])+len(configsResult["fail"]) != 0 {
		status, message = "201", "部分模板、配置或运行组未推送成功，请检查结果"
	}
	return contract.Reply{Code: status, Data: data, Message: message}, nil
}

func prepareModelPush(ctx context.Context, tx *sql.Tx, prefix, app string, model contract.Document) (modelPush, error) {
	id := model.String("amId")
	if !contract.GroupKey.MatchString(id) || len(id) > 255 {
		return modelPush{}, contract.ModelError("推送模板标识无效")
	}
	plan := modelPush{id: id, family: contract.ModelFamily, current: "success"}
	objects, err := prepareModelAttachments(ctx, tx, prefix, app, model, false)
	if err != nil {
		return modelPush{}, err
	}
	if len(objects) != 0 {
		plan.current = "includeFile"
	}
	raw, err := json.Marshal(model)
	if err != nil {
		return plan, err
	}
	plan.objects = append(objects, objectToPush{key: prefix + "models/" + id + ".json", contentType: "application/json", body: raw})
	return plan, nil
}

func prepareModelAttachments(ctx context.Context, tx *sql.Tx, prefix, app string, model contract.Document, skipKitting bool) ([]objectToPush, error) {
	var objects []objectToPush
	total := 0
	for _, step := range model.Objects("steps") {
		key := contract.AttachmentField(step)
		ref := step.String(key)
		if key == "" || contract.ExternalAttachment(ref) || skipKitting && strings.TrimSpace(step.String("kittingFile")) != "" {
			continue
		}
		fileName, raw, _, err := contract.FindTemplateAttachment(ctx, tx, ref, app)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, contract.ModelError("模板文件未在当前应用登记")
		}
		if err != nil {
			return nil, err
		}
		total += len(raw)
		if total > contract.MaxArchive {
			return nil, contract.ModelError("模板附件超过推送限制")
		}
		sum := md5.Sum(raw)
		location := prefix + "files/" + fmt.Sprintf("%x", sum) + "-" + contract.ArchiveFilename(fileName)
		step[key] = fmt.Sprintf("%d:%x:S3File:%s", len(raw), sum, location)
		objects = append(objects, objectToPush{key: location, contentType: "application/octet-stream", body: raw})
	}
	return objects, nil
}

func (s Service) savePushReceipt(r *http.Request, plan modelPush, status string) error {
	table, hasFamily := contract.TableForFamily(plan.family)
	var result sql.Result
	var err error
	if hasFamily {
		result, err = s.DB.ExecContext(r.Context(), `UPDATE `+table+`
SET payload=payload || jsonb_build_object('pushedBy',$4::text,'pushTime',$5::text,'pushStatus',$6::text)
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, plan.family, plan.id, contract.AppID(r), r.Header.Get("userid"), time.Now().Format(contract.TimeFormat), status)
	} else {
		result, err = s.DB.ExecContext(r.Context(), `UPDATE `+table+`
SET payload=payload || jsonb_build_object('pushedBy',$3::text,'pushTime',$4::text,'pushStatus',$5::text)
WHERE id=$1 AND payload->>'appId'=$2`, plan.id, contract.AppID(r), r.Header.Get("userid"), time.Now().Format(contract.TimeFormat), status)
	}
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 1 {
		s.Record(r, "file.push", plan.id+" "+status)
	}
	return err
}
