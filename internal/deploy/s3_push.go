package deploy

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	hiopsstore "hiops/internal/store"
	"net/http"
	"strings"
	"time"
)

func (s service) registerObjectPush(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+SyncPrefix+"/pushModels", access(s.handle(s.pushModels)))
	mux.Handle("POST "+SyncPrefix+"/pushModelGroup", access(s.handle(s.pushModelGroup)))
	mux.Handle("POST "+SyncPrefix+"/importFromS3", access(s.handle(s.pullTemplateObjects)))
}

func (s service) pushModels(r *http.Request, in document) (reply, error) {
	raw, _ := in["ids"].([]any)
	if len(raw) == 0 || len(raw) > 100 {
		return reply{}, modelError("推送模板数量必须在 1 到 100 之间")
	}
	ids, err := documentIDs(raw)
	if err != nil {
		return reply{}, err
	}
	return s.pushTemplateObjects(r, in, ids, "")
}

func (s service) pushModelGroup(r *http.Request, in document) (reply, error) {
	group := in.string("id")
	if group == "" {
		return reply{}, modelError("运行组id不能为空")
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

func (s service) pushTemplateObjects(r *http.Request, in document, ids []string, groupID string) (reply, error) {
	s.store = s.store.WithOwner(r.Header.Get("userid"))
	ctx, app := r.Context(), appID(r)
	if !s.store.Configured() || s.store.DefaultBucket == "" {
		return reply{}, modelError("未配置应用部署对象存储")
	}
	version := in.string("version")
	if version == "" {
		var err error
		version, err = s.releaseSetting(ctx, s.db, "releaseVersion")
		if err != nil {
			return reply{}, err
		}
	}
	prefix, err := templateRoot(app, version)
	if err != nil {
		return reply{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	var group document
	var models []document
	if groupID == "" {
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			model, err := findDocument(ctx, tx, modelFamily, id, "amId", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				return reply{}, modelError("推送模板不存在或不属于当前应用")
			}
			if err != nil {
				return reply{}, err
			}
			models = append(models, model)
		}
	} else {
		group, models, err = groupArchiveMembers(ctx, tx, app, groupID)
		if err != nil {
			return reply{}, err
		}
	}
	configIDs := make(map[string]bool)
	sources := append([]document(nil), models...)
	if group != nil {
		sources = append(sources, group)
	}
	var configPlans []objectToPush
	for _, item := range sources {
		id := item.string("defaultFlageId")
		if id == "" || strings.EqualFold(id, "global") || configIDs[id] {
			continue
		}
		configIDs[id] = true
		plan, err := prepareConfigPush(ctx, tx, prefix, app, id)
		if err != nil {
			return reply{}, err
		}
		configPlans = append(configPlans, plan)
	}
	plans := make([]modelPush, 0, len(models)+1)
	for _, model := range models {
		plan, err := prepareModelPush(ctx, tx, prefix, app, model)
		if err != nil {
			return reply{}, err
		}
		plans = append(plans, plan)
	}
	if group != nil {
		if !groupKey.MatchString(groupID) {
			return reply{}, modelError("运行组标识无效")
		}
		raw, err := json.Marshal(group)
		if err != nil {
			return reply{}, err
		}
		plans = append(plans, modelPush{id: groupID, family: modelGroupFamily, current: "success", objects: []objectToPush{
			{key: prefix + "groups/" + groupID + ".json", contentType: "application/json", body: raw},
		}})
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	configsResult := map[string][]string{"success": {}, "fail": {}}
	for _, plan := range configPlans {
		id := strings.TrimSuffix(strings.TrimPrefix(plan.key, prefix+"configs/"), ".json")
		status := "success"
		if err := s.store.Put(ctx, "", plan.key, plan.contentType, plan.body); err != nil {
			status = "fail"
		}
		configsResult[status] = append(configsResult[status], id)
	}
	modelsResult := map[string][]string{"success": {}, "includeFile": {}, "fail": {}}
	groupsResult := map[string][]string{"success": {}, "fail": {}}
	for _, plan := range plans {
		status := plan.current
		if plan.family == modelGroupFamily && (len(modelsResult["fail"]) > 0 || len(configsResult["fail"]) > 0) {
			status = "fail"
		} else {
			for _, item := range plan.objects {
				if err = s.store.Put(ctx, "", item.key, item.contentType, item.body); err != nil {
					status = "fail"
					break
				}
			}
		}
		if plan.family == modelGroupFamily {
			groupsResult[status] = append(groupsResult[status], plan.id)
		} else {
			modelsResult[status] = append(modelsResult[status], plan.id)
		}
		if err = s.savePushReceipt(r, plan, status); err != nil {
			return reply{}, err
		}
	}
	data := document{"models": modelsResult, "configs": document{}}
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
	return reply{Code: status, Data: data, Message: message}, nil
}

func prepareModelPush(ctx context.Context, tx *sql.Tx, prefix, app string, model document) (modelPush, error) {
	id := model.string("amId")
	if !groupKey.MatchString(id) || len(id) > 255 {
		return modelPush{}, modelError("推送模板标识无效")
	}
	plan := modelPush{id: id, family: modelFamily, current: "success"}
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

func prepareModelAttachments(ctx context.Context, tx *sql.Tx, prefix, app string, model document, skipKitting bool) ([]objectToPush, error) {
	var objects []objectToPush
	total := 0
	for _, step := range model.objects("steps") {
		key := attachmentField(step)
		ref := step.string(key)
		if key == "" || externalAttachment(ref) || skipKitting && strings.TrimSpace(step.string("kittingFile")) != "" {
			continue
		}
		file, err := findDocument(ctx, tx, attachmentFamily, ref, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, modelError("模板文件未在当前应用登记")
		}
		if err != nil {
			return nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(file.string("content"))
		if err != nil {
			return nil, err
		}
		total += len(raw)
		if total > maxArchive {
			return nil, modelError("模板附件超过推送限制")
		}
		sum := md5.Sum(raw)
		location := prefix + "files/" + fmt.Sprintf("%x", sum) + "-" + archiveFilename(file.string("name"))
		step[key] = fmt.Sprintf("%d:%x:S3File:%s", len(raw), sum, location)
		objects = append(objects, objectToPush{key: location, contentType: "application/octet-stream", body: raw})
	}
	return objects, nil
}

func (s service) savePushReceipt(r *http.Request, plan modelPush, status string) error {
	result, err := s.db.ExecContext(r.Context(), `UPDATE `+hiopsstore.LegacyTablePrefix+`deployment_doc
SET payload=payload || jsonb_build_object('pushedBy',$4::text,'pushTime',$5::text,'pushStatus',$6::text)
WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, plan.family, plan.id, appID(r), r.Header.Get("userid"), time.Now().Format(timeFormat), status)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 1 {
		s.record(r, "file.push", plan.id+" "+status)
	}
	return err
}
