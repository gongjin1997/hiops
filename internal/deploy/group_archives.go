package deploy

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const groupArchiveFamily = "appdeploy_group_archive"

func (s service) registerGroupArchives(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+GroupPrefix+"/export", access(s.handle(s.exportGroup)))
	m.Handle("POST "+GroupPrefix+"/export/json", access(s.exportGroupJSON()))
	m.Handle("GET "+GroupPrefix+"/dwnloadsFIleSlice/{groupId}/{begin}/{end}", access(http.HandlerFunc(s.groupArchiveRange)))
	m.Handle("POST "+GroupPrefix+"/importPackage/{uuid}/{index}/{last}", access(s.uploadChunk("group")))
}

func groupArchiveMembers(ctx context.Context, tx *sql.Tx, app, id string) (document, []document, error) {
	group, err := findDocument(ctx, tx, modelGroupFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, modelError("运行组不存在")
	}
	if err != nil {
		return nil, nil, err
	}
	members := make([]document, 0)
	seen := map[string]bool{}
	var appendModel func(string) error
	appendModel = func(id string) error {
		if seen[id] {
			return nil
		}
		if len(seen) >= 200 || !groupKey.MatchString(id) || len(id) > 255 {
			return modelError("运行组包含无效或过多的模板")
		}
		seen[id] = true
		// Group access does not grant permission to export another application's
		// template contents and uploaded files.
		model, err := findDocument(ctx, tx, modelFamily, id, "amId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return modelError(fmt.Sprintf("成员模板[%s]已不存在或不属于当前应用", id))
		}
		if err != nil {
			return err
		}
		for _, step := range model.objects("steps") {
			var ref string
			switch step.string("stepType") {
			case "app":
				ref = step.string("amId")
			case "sleepStep":
				ref = step.string("startAmId")
			}
			if ref != "" {
				if err := appendModel(ref); err != nil {
					return err
				}
			}
		}
		members = append(members, model)
		return nil
	}
	for _, member := range group.objects("amMembers") {
		if err := appendModel(member.string("amId")); err != nil {
			return nil, nil, err
		}
	}
	if len(members) == 0 {
		return nil, nil, modelError("运行组没有成员模板")
	}
	delete(group, "packageFile")
	return group, members, nil
}

func (s service) exportGroup(r *http.Request, in document) (reply, error) {
	id, ctx, app := in.string("id"), r.Context(), appID(r)
	if id == "" {
		return reply{}, modelError("id不能为空")
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	var filename string
	var size int
	err = tx.QueryRowContext(ctx, `SELECT a.payload->>'name', (a.payload->>'size')::int
FROM `+store.LegacyTablePrefix+`deployment_doc a JOIN `+store.LegacyTablePrefix+`deployment_doc g ON g.id=a.id
WHERE a.family=$1 AND g.family=$2 AND a.id=$3 AND a.payload->>'appId'=$4 AND g.payload->>'appId'=$4
 AND g.payload->>'packageFile'='`+httpx.LegacyPackageScheme+`'||g.id AND a.payload->>'credentialProjection'='1'`, groupArchiveFamily, modelGroupFamily, id, app).Scan(&filename, &size)
	if err == nil {
		return reply{Code: "200", Data: document{"fileName": filename, "size": size}}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return reply{}, err
	}
	group, models, err := groupArchiveMembers(ctx, tx, app, id)
	if err != nil {
		return reply{}, err
	}
	filename = archiveFilename(group.string("groupName")+"_"+group.string("groupVersion")) + ".zip"
	raw, err := buildGroupArchive(ctx, tx, app, group, models)
	if err != nil {
		return reply{}, err
	}
	size = len(raw)
	if err = saveDocument(ctx, tx, groupArchiveFamily, id, document{"appId": app, "name": filename, "content": raw, "size": size, "credentialProjection": "1"}); err != nil {
		return reply{}, err
	}
	group["packageFile"] = httpx.LegacyPackageScheme + id
	if err = saveDocument(ctx, tx, modelGroupFamily, id, group); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: document{"fileName": filename, "size": size}}, nil
}

func buildGroupArchive(ctx context.Context, tx *sql.Tx, app string, group document, models []document) ([]byte, error) {
	var buffer bytes.Buffer
	w := zip.NewWriter(&buffer)
	raw, err := json.Marshal(group)
	if err != nil {
		return nil, err
	}
	if err = zipWrite(w, "data.json", raw); err != nil {
		return nil, err
	}
	written, total := map[string]string{}, len(raw)
	for _, model := range models {
		for _, step := range model.objects("steps") {
			key := attachmentField(step)
			ref := step.string(key)
			if key == "" || externalAttachment(ref) {
				continue
			}
			name, ok := written[ref]
			if !ok {
				doc, err := findDocument(ctx, tx, attachmentFamily, ref, "id", app, false)
				if errors.Is(err, sql.ErrNoRows) {
					return nil, modelError("运行组模板引用的附件未登记，请重新上传")
				}
				if err != nil {
					return nil, err
				}
				attachment, err := base64.StdEncoding.DecodeString(doc.string("content"))
				if err != nil {
					return nil, err
				}
				total += len(attachment)
				if total > maxArchive {
					return nil, modelError("运行组包超过导出限制")
				}
				name = "files/" + uuid() + "/" + archiveFilename(doc.string("name"))
				if err := zipWrite(w, name, attachment); err != nil {
					return nil, err
				}
				written[ref] = name
			}
			step[key] = name
		}
		raw, err = json.Marshal(model)
		if err != nil {
			return nil, err
		}
		total += len(raw)
		if total > maxArchive || len(written)+len(models) >= 256 {
			return nil, modelError("运行组包超过导出限制")
		}
		if err = zipWrite(w, "members/"+model.string("amId")+".json", raw); err != nil {
			return nil, err
		}
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	if buffer.Len() > maxArchive {
		return nil, modelError("运行组包超过导出限制")
	}
	return buffer.Bytes(), nil
}

func (s service) exportGroupJSON() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := requestObject(w, r)
		if err != nil {
			writeReply(w, errorReply(err))
			return
		}
		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			writeReply(w, errorReply(err))
			return
		}
		defer tx.Rollback()
		group, members, err := groupArchiveMembers(ctx, tx, appID(r), in.string("id"))
		if err != nil {
			writeReply(w, errorReply(err))
			return
		}
		group["appMemberArray"], group["configData"] = members, nil
		app := appID(r)
		if err := exportBundleConfig(ctx, tx, app, group); err != nil {
			writeReply(w, errorReply(err))
			return
		}
		for _, member := range members {
			if err := exportBundleConfig(ctx, tx, app, member); err != nil {
				writeReply(w, errorReply(err))
				return
			}
		}
		objects, err := s.prepareJSONExportAttachments(ctx, tx, app, members, true)
		if err != nil {
			writeReply(w, errorReply(err))
			return
		}
		raw, err := json.MarshalIndent(group, "", "  ")
		if err != nil {
			writeReply(w, errorReply(err))
			return
		}
		if err := tx.Commit(); err != nil {
			writeReply(w, errorReply(err))
			return
		}
		if err := s.publishJSONExportAttachments(ctx, r.Header.Get("userid"), objects); err != nil {
			writeReply(w, errorReply(err))
			return
		}
		s.record(r, "group.export.json", group.string("id"))
		serveArchive(w, "application/json", archiveFilename(group.string("id"))+".json", raw)
	})
}

func serveArchive(w http.ResponseWriter, mimeType, name string, raw []byte) {
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
}

func (s service) groupArchiveRange(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("groupId")
	begin, beginErr := strconv.Atoi(r.PathValue("begin"))
	end, endErr := strconv.Atoi(r.PathValue("end"))
	if beginErr != nil || endErr != nil || begin < 0 || end < begin {
		http.Error(w, "请求异常", http.StatusBadRequest)
		return
	}
	var name, content string
	err := s.db.QueryRowContext(r.Context(), `SELECT a.payload->>'name',a.payload->>'content'
 FROM `+store.LegacyTablePrefix+`deployment_doc g JOIN `+store.LegacyTablePrefix+`deployment_doc a ON a.id=g.id
 WHERE g.family=$1 AND a.family=$2 AND g.id=$3 AND g.payload->>'appId'=$4 AND a.payload->>'appId'=$4
   AND g.payload->>'packageFile'='`+httpx.LegacyPackageScheme+`'||g.id AND a.payload->>'credentialProjection'='1'`, modelGroupFamily, groupArchiveFamily, id, appID(r)).Scan(&name, &content)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "下载文件不存在", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "读取下载文件失败", http.StatusInternalServerError)
		return
	}
	raw, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		http.Error(w, "读取下载文件失败", http.StatusInternalServerError)
		return
	}
	if begin >= len(raw) {
		http.Error(w, "请求异常", http.StatusBadRequest)
		return
	}
	serveArchive(w, "application/octet-stream", name, raw[begin:min(end, len(raw))])
}

func importGroupArchive(ctx context.Context, tx *sql.Tx, app, actor string, archive templateFile, installationKey string, replace ...bool) (string, error) {
	upsert := len(replace) > 0 && replace[0]
	groupID := archive.doc.string("id")
	if !groupKey.MatchString(groupID) || len(groupID) > 255 {
		return "", modelError("运行组数据文件读取异常")
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1
 AND payload->>'appId'=$2 AND ((id=$3 AND NOT $6) OR (id<>$3 AND payload->>'groupName'=$4 AND payload->>'groupVersion'=$5)))`,
		modelGroupFamily, app, groupID, archive.doc.string("groupName"), archive.doc.string("groupVersion"), upsert).Scan(&duplicate); err != nil {
		return "", err
	}
	if duplicate {
		return "", modelError("当前应用运行组已存在")
	}
	// A group copied to another app receives a new ID only on a collision.
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2)`, modelGroupFamily, groupID).Scan(&used); err != nil {
		return "", err
	}
	var prior document
	if used {
		if !upsert {
			groupID = uuid()
		} else {
			var err error
			prior, err = findDocument(ctx, tx, modelGroupFamily, groupID, "id", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				return "", modelError("运行组标识已被其他应用使用")
			}
			if err != nil {
				return "", err
			}
		}
	}
	nodes := map[string]document{}
	for key, raw := range archive.files {
		if !strings.HasPrefix(key, "members/") || !strings.HasSuffix(key, ".json") {
			continue
		}
		model, err := decodeDocument(raw)
		if err != nil || model.string("amId") == "" || key != "members/"+model.string("amId")+".json" {
			return "", modelError("成员模板 JSON 无效")
		}
		nodes[model.string("amId")] = model
	}

	converted, visiting := map[string]string{}, map[string]bool{}
	for _, member := range archive.doc.objects("amMembers") {
		id, err := importBundleMember(ctx, tx, app, actor, member.string("amId"), archive, nodes, converted, visiting, upsert, upsert, installationKey)
		if err != nil {
			return "", err
		}
		member["amId"] = id
	}
	now := time.Now().Format(timeFormat)
	group := document{"id": groupID, "appId": app, "createBy": actor, "createTime": now, "deployNum": 0}
	if err := setGroupFields(ctx, tx, app, group, archive.doc); err != nil {
		return "", err
	}
	if prior != nil {
		for _, key := range []string{"createBy", "createTime", "deployNum", "pushTime", "pushedBy", "pushStatus"} {
			if prior[key] != nil {
				group[key] = prior[key]
			}
		}
		group["lastUpdateBy"], group["lastUpdateTime"] = actor, now
	}
	if err := saveDocument(ctx, tx, modelGroupFamily, groupID, group); err != nil {
		return "", err
	}
	return groupID, nil
}
