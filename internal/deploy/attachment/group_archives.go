package attachment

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

	"hiops/internal/deploy/contract"
)

func (s Service) RegisterGroupArchives(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+contract.GroupPrefix+"/export", access(s.Handle(s.exportGroup)))
	m.Handle("POST "+contract.GroupPrefix+"/export/json", access(s.exportGroupJSON()))
	m.Handle("GET "+contract.GroupPrefix+"/dwnloadsFIleSlice/{groupId}/{begin}/{end}", access(http.HandlerFunc(s.groupArchiveRange)))
	m.Handle("POST "+contract.GroupPrefix+"/importPackage/{uuid}/{index}/{last}", access(s.uploadChunk("group")))
}

func GroupArchiveMembers(ctx context.Context, tx *sql.Tx, app, id string) (contract.Document, []contract.Document, error) {
	group, err := contract.FindDocument(ctx, tx, contract.ModelGroupFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, contract.ModelError("运行组不存在")
	}
	if err != nil {
		return nil, nil, err
	}
	members := make([]contract.Document, 0)
	seen := map[string]bool{}
	var appendModel func(string) error
	appendModel = func(id string) error {
		if seen[id] {
			return nil
		}
		if len(seen) >= 200 || !contract.GroupKey.MatchString(id) || len(id) > 255 {
			return contract.ModelError("运行组包含无效或过多的模板")
		}
		seen[id] = true
		// Group access does not grant permission to export another application's
		// template contents and uploaded files.
		model, err := contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.ModelError(fmt.Sprintf("成员模板[%s]已不存在或不属于当前应用", id))
		}
		if err != nil {
			return err
		}
		for _, step := range model.Objects("steps") {
			var ref string
			switch step.String("stepType") {
			case "app":
				ref = step.String("amId")
			case "sleepStep":
				ref = step.String("startAmId")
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
	for _, member := range group.Objects("amMembers") {
		if err := appendModel(member.String("amId")); err != nil {
			return nil, nil, err
		}
	}
	if len(members) == 0 {
		return nil, nil, contract.ModelError("运行组没有成员模板")
	}
	delete(group, "packageFile")
	return group, members, nil
}

func (s Service) exportGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	id, ctx, app := in.String("id"), r.Context(), contract.AppID(r)
	if id == "" {
		return contract.Reply{}, contract.ModelError("id不能为空")
	}
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	var filename string
	var size int
	err = tx.QueryRowContext(ctx, `SELECT a.payload->>'name', (a.payload->>'size')::int
FROM `+store.LegacyTablePrefix+`deployment_doc a JOIN `+store.LegacyTablePrefix+`deployment_doc g ON g.id=a.id
WHERE a.family=$1 AND g.family=$2 AND a.id=$3 AND a.payload->>'appId'=$4 AND g.payload->>'appId'=$4
 AND g.payload->>'packageFile'='`+httpx.LegacyPackageScheme+`'||g.id AND a.payload->>'credentialProjection'='1'`, contract.GroupArchiveFamily, contract.ModelGroupFamily, id, app).Scan(&filename, &size)
	if err == nil {
		return contract.Reply{Code: "200", Data: contract.Document{"fileName": filename, "size": size}}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return contract.Reply{}, err
	}
	group, models, err := GroupArchiveMembers(ctx, tx, app, id)
	if err != nil {
		return contract.Reply{}, err
	}
	filename = contract.ArchiveFilename(group.String("groupName")+"_"+group.String("groupVersion")) + ".zip"
	raw, err := buildGroupArchive(ctx, tx, app, group, models)
	if err != nil {
		return contract.Reply{}, err
	}
	size = len(raw)
	if err = contract.SaveDocument(ctx, tx, contract.GroupArchiveFamily, id, contract.Document{"appId": app, "name": filename, "content": raw, "size": size, "credentialProjection": "1"}); err != nil {
		return contract.Reply{}, err
	}
	group["packageFile"] = httpx.LegacyPackageScheme + id
	if err = contract.SaveDocument(ctx, tx, contract.ModelGroupFamily, id, group); err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	return contract.Reply{Code: "200", Data: contract.Document{"fileName": filename, "size": size}}, nil
}

func buildGroupArchive(ctx context.Context, tx *sql.Tx, app string, group contract.Document, models []contract.Document) ([]byte, error) {
	var buffer bytes.Buffer
	w := zip.NewWriter(&buffer)
	raw, err := json.Marshal(group)
	if err != nil {
		return nil, err
	}
	if err = ZipWrite(w, "data.json", raw); err != nil {
		return nil, err
	}
	written, total := map[string]string{}, len(raw)
	for _, model := range models {
		for _, step := range model.Objects("steps") {
			key := contract.AttachmentField(step)
			ref := step.String(key)
			if key == "" || contract.ExternalAttachment(ref) {
				continue
			}
			name, ok := written[ref]
			if !ok {
				fileName, attachment, _, err := contract.FindTemplateAttachment(ctx, tx, ref, app)
				if errors.Is(err, sql.ErrNoRows) {
					return nil, contract.ModelError("运行组模板引用的附件未登记，请重新上传")
				}
				if err != nil {
					return nil, err
				}
				total += len(attachment)
				if total > contract.MaxArchive {
					return nil, contract.ModelError("运行组包超过导出限制")
				}
				name = "files/" + contract.UUID() + "/" + contract.ArchiveFilename(fileName)
				if err := ZipWrite(w, name, attachment); err != nil {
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
		if total > contract.MaxArchive || len(written)+len(models) >= 256 {
			return nil, contract.ModelError("运行组包超过导出限制")
		}
		if err = ZipWrite(w, "members/"+model.String("amId")+".json", raw); err != nil {
			return nil, err
		}
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	if buffer.Len() > contract.MaxArchive {
		return nil, contract.ModelError("运行组包超过导出限制")
	}
	return buffer.Bytes(), nil
}

func (s Service) exportGroupJSON() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := contract.RequestObject(w, r)
		if err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		ctx := r.Context()
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		defer tx.Rollback()
		group, members, err := GroupArchiveMembers(ctx, tx, contract.AppID(r), in.String("id"))
		if err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		group["appMemberArray"], group["configData"] = members, nil
		app := contract.AppID(r)
		if err := ExportBundleConfig(ctx, tx, app, group); err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		for _, member := range members {
			if err := ExportBundleConfig(ctx, tx, app, member); err != nil {
				contract.WriteReply(w, contract.ErrorReply(err))
				return
			}
		}
		objects, err := s.prepareJSONExportAttachments(ctx, tx, app, members, true)
		if err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		raw, err := json.MarshalIndent(group, "", "  ")
		if err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		if err := tx.Commit(); err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		if err := s.publishJSONExportAttachments(ctx, r.Header.Get("userid"), objects); err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		s.Record(r, "group.export.json", group.String("id"))
		serveArchive(w, "application/json", contract.ArchiveFilename(group.String("id"))+".json", raw)
	})
}

func serveArchive(w http.ResponseWriter, mimeType, name string, raw []byte) {
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
}

func (s Service) groupArchiveRange(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("groupId")
	begin, beginErr := strconv.Atoi(r.PathValue("begin"))
	end, endErr := strconv.Atoi(r.PathValue("end"))
	if beginErr != nil || endErr != nil || begin < 0 || end < begin {
		http.Error(w, "请求异常", http.StatusBadRequest)
		return
	}
	var name, content string
	err := s.DB.QueryRowContext(r.Context(), `SELECT a.payload->>'name',a.payload->>'content'
 FROM `+store.LegacyTablePrefix+`deployment_doc g JOIN `+store.LegacyTablePrefix+`deployment_doc a ON a.id=g.id
 WHERE g.family=$1 AND a.family=$2 AND g.id=$3 AND g.payload->>'appId'=$4 AND a.payload->>'appId'=$4
   AND g.payload->>'packageFile'='`+httpx.LegacyPackageScheme+`'||g.id AND a.payload->>'credentialProjection'='1'`, contract.ModelGroupFamily, contract.GroupArchiveFamily, id, contract.AppID(r)).Scan(&name, &content)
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

func ImportGroupArchive(ctx context.Context, tx *sql.Tx, app, actor string, archive TemplateFile, installationKey string, replace ...bool) (string, error) {
	upsert := len(replace) > 0 && replace[0]
	groupID := archive.Doc.String("id")
	if !contract.GroupKey.MatchString(groupID) || len(groupID) > 255 {
		return "", contract.ModelError("运行组数据文件读取异常")
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1
 AND payload->>'appId'=$2 AND ((id=$3 AND NOT $6) OR (id<>$3 AND payload->>'groupName'=$4 AND payload->>'groupVersion'=$5)))`,
		contract.ModelGroupFamily, app, groupID, archive.Doc.String("groupName"), archive.Doc.String("groupVersion"), upsert).Scan(&duplicate); err != nil {
		return "", err
	}
	if duplicate {
		return "", contract.ModelError("当前应用运行组已存在")
	}
	// A group copied to another app receives a new ID only on a collision.
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2)`, contract.ModelGroupFamily, groupID).Scan(&used); err != nil {
		return "", err
	}
	var prior contract.Document
	if used {
		if !upsert {
			groupID = contract.UUID()
		} else {
			var err error
			prior, err = contract.FindDocument(ctx, tx, contract.ModelGroupFamily, groupID, "id", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				return "", contract.ModelError("运行组标识已被其他应用使用")
			}
			if err != nil {
				return "", err
			}
		}
	}
	nodes := map[string]contract.Document{}
	for key, raw := range archive.Files {
		if !strings.HasPrefix(key, "members/") || !strings.HasSuffix(key, ".json") {
			continue
		}
		model, err := contract.DecodeDocument(raw)
		if err != nil || model.String("amId") == "" || key != "members/"+model.String("amId")+".json" {
			return "", contract.ModelError("成员模板 JSON 无效")
		}
		nodes[model.String("amId")] = model
	}

	converted, visiting := map[string]string{}, map[string]bool{}
	for _, member := range archive.Doc.Objects("amMembers") {
		id, err := ImportBundleMember(ctx, tx, app, actor, member.String("amId"), archive, nodes, converted, visiting, upsert, upsert, installationKey)
		if err != nil {
			return "", err
		}
		member["amId"] = id
	}
	now := time.Now().Format(contract.TimeFormat)
	group := contract.Document{"id": groupID, "appId": app, "createBy": actor, "createTime": now, "deployNum": 0}
	if err := contract.SetGroupFields(ctx, tx, app, group, archive.Doc); err != nil {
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
	if err := contract.SaveDocument(ctx, tx, contract.ModelGroupFamily, groupID, group); err != nil {
		return "", err
	}
	return groupID, nil
}
