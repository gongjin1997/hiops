package legacyappmodel

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"reflect"
	"strings"
	"time"
)

const FilePrefix = ServicePrefix + "/file"
const maxArchive = 32 << 20
const attachmentFamily = "appdeploy_attachment"

type templateFile struct {
	doc   document
	files map[string][]byte
}

func (s service) registerArchives(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+FilePrefix+"/downLoadAppModel/json", access(s.exportModel(false)))
	m.Handle("POST "+FilePrefix+"/downLoadAppModel", access(s.exportModel(true)))
	m.Handle("POST "+FilePrefix+"/upLoadAppModel", access(s.uploadModel()))
}

func (s service) exportModel(archive bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := requestObject(w, r)
		if err != nil {
			writeReply(w, errorReply(err))
			return
		}
		value, filename, err := s.modelDownload(r, in.string("amId"), archive)
		if err != nil {
			writeReply(w, errorReply(err))
			return
		}
		contentType := "application/json"
		if archive {
			contentType = "application/zip"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(value)
	})
}

func requestObject(w http.ResponseWriter, r *http.Request) (document, error) {
	in := document{}
	if r.Method == http.MethodGet || r.Body == http.NoBody || r.ContentLength == 0 {
		return in, nil
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.UseNumber()
	if err := decoder.Decode(&in); err != nil || in == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, modelError("请求内容须为 JSON 对象")
	}
	return in, nil
}

func (s service) modelDownload(r *http.Request, id string, archive bool) ([]byte, string, error) {
	if id == "" {
		return nil, "", modelError("传入参数amId不能为空!")
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	model, err := findDocument(ctx, tx, modelFamily, id, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", modelError("应用模型不存在或没有权限进行导出操作!")
	}
	if err != nil {
		return nil, "", err
	}
	projectECSCredentials(model, false)
	filename := archiveFilename(model.string("amName") + "_" + model.string("amVersion"))
	if !archive {
		if err := exportBundleConfig(ctx, tx, app, model); err != nil {
			return nil, "", err
		}
		objects, err := s.prepareJSONExportAttachments(ctx, tx, app, []document{model}, false)
		if err != nil {
			return nil, "", err
		}
		raw, err := json.MarshalIndent(model, "", "  ")
		if err != nil {
			return nil, "", err
		}
		if err := tx.Commit(); err != nil {
			return nil, "", err
		}
		if err := s.publishJSONExportAttachments(ctx, r.Header.Get("userid"), objects); err != nil {
			return nil, "", err
		}
		return raw, filename + ".json", nil
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	written := map[string]string{}
	for _, step := range model.objects("steps") {
		key := attachmentField(step)
		reference := step.string(key)
		if key == "" || externalAttachment(reference) {
			continue
		}
		entry, registered := written[reference]
		if !registered {
			file, err := findDocument(ctx, tx, attachmentFamily, reference, "id", app, false)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, "", modelError("模板引用的附件未登记，请先重新上传文件")
			}
			if err != nil {
				return nil, "", err
			}
			raw, err := json.Marshal(file["content"])
			if err != nil {
				return nil, "", err
			}
			var data []byte
			if err = json.Unmarshal(raw, &data); err != nil {
				return nil, "", err
			}
			if buffer.Len()+len(data) > maxArchive {
				return nil, "", modelError("模板包超过导出限制")
			}
			entry = "files/" + uuid() + "/" + archiveFilename(file.string("name"))
			if err = zipWrite(writer, entry, data); err != nil {
				return nil, "", err
			}
			written[reference] = entry
		}
		step[key] = entry
	}
	raw, err := json.MarshalIndent(model, "", "  ")
	if err != nil {
		return nil, "", err
	}
	if err = zipWrite(writer, "data.json", raw); err == nil {
		err = writer.Close()
	}
	return buffer.Bytes(), filename + ".zip", err
}

func archiveFilename(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune("/\\:", r) {
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

func zipWrite(writer *zip.Writer, name string, raw []byte) error {
	target, err := writer.Create(name)
	if err == nil {
		_, err = target.Write(raw)
	}
	return err
}

func (s service) uploadModel() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filename, content, err := uploadedFile(w, r)
		if err == nil && !strings.EqualFold(path.Ext(filename), ".zip") {
			err = modelError("只能上传zip文件!")
		}
		var result reply
		if err == nil {
			result, err = s.importModelArchive(r, content)
		}
		if err != nil {
			result = errorReply(err)
		}
		writeReply(w, result)
	})
}

func uploadedFile(w http.ResponseWriter, r *http.Request) (string, []byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxArchive+65536)
	reader, err := r.MultipartReader()
	if err != nil {
		return "", nil, modelError("请上传一个 multipart 文件")
	}
	for {
		part, err := reader.NextPart()
		if err != nil {
			return "", nil, modelError("上传文件不能为空或文件过大")
		}
		if part.FormName() != "file" || part.FileName() == "" {
			continue
		}
		content, err := io.ReadAll(io.LimitReader(part, maxArchive+1))
		if err != nil || len(content) == 0 || len(content) > maxArchive {
			return "", nil, modelError("上传文件不能为空或文件过大")
		}
		return part.FileName(), content, nil
	}
}

func readTemplateArchive(content []byte) (templateFile, error) {
	reader, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil || len(reader.File) > 256 {
		return templateFile{}, modelError("模板压缩包无效或条目过多")
	}
	files := make(map[string][]byte)
	total := uint64(0)
	for _, item := range reader.File {
		name := item.Name
		if item.FileInfo().IsDir() {
			continue
		}
		if !item.Mode().IsRegular() || path.Clean(name) != name ||
			strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || name == ".." || strings.Contains(name, "\\") {
			return templateFile{}, modelError("压缩包含无效文件名或文件类型")
		}
		if _, exists := files[name]; exists {
			return templateFile{}, modelError("压缩包含重复文件名")
		}
		if item.UncompressedSize64 > maxArchive-total {
			return templateFile{}, modelError("模板压缩包解压后超过大小限制")
		}
		r, err := item.Open()
		if err != nil {
			return templateFile{}, modelError("模板压缩包无法读取")
		}
		raw, err := io.ReadAll(io.LimitReader(r, int64(maxArchive-total)+1))
		r.Close()
		if err != nil || uint64(len(raw)) != item.UncompressedSize64 {
			return templateFile{}, modelError("模板压缩包无法读取或长度不一致")
		}
		total += uint64(len(raw))
		files[name] = raw
	}
	raw, exists := files["data.json"]
	if !exists {
		return templateFile{}, modelError("数据文件读取失败!请检查压缩文件中的data.json文件!")
	}
	doc, err := decodeDocument(raw)
	if err != nil || doc == nil {
		return templateFile{}, modelError("压缩文件中的data.json文件数据格式必须是json类型!")
	}
	return templateFile{doc: doc, files: files}, nil
}

func attachmentField(step document) string {
	switch strings.ToLower(step.string("stepType")) {
	case "sendfile":
		return "filePath"
	case "gaussop":
		return "sqlFile"
	}
	return ""
}

func externalAttachment(reference string) bool {
	return strings.Contains(reference, ":S3File:") || strings.Contains(reference, ":CloudDragon:") || strings.HasPrefix(reference, "S3File:") || strings.HasPrefix(reference, "CloudDragon:") || strings.HasPrefix(reference, "${")
}

func (s service) importModelArchive(r *http.Request, raw []byte) (reply, error) {
	file, err := readTemplateArchive(raw)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	if err := s.checkModelXACTemplates(ctx, appID(r), r.Header.Get("userid"), file.doc); err != nil {
		return reply{}, err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	id, err := importModelDocument(ctx, tx, appID(r), r.Header.Get("userid"), file, s.credentialKey)
	if err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "file.import", id)
	return reply{Code: "200"}, nil
}

func importModelDocument(ctx context.Context, tx *sql.Tx, app, actor string, file templateFile, installationKey string) (string, error) {
	return storeModelDocument(ctx, tx, app, actor, file, false, installationKey)
}

func storeModelDocument(ctx context.Context, tx *sql.Tx, app, actor string, file templateFile, replace bool, installationKey string) (string, error) {
	id := file.doc.string("amId")
	if id == "" || len(id) > 255 {
		return "", modelError("导入模板缺少有效 amId")
	}
	var existingApp string
	var previous document
	err := tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'appId','') FROM liveops_deployment_doc WHERE family='dp_appmodel_t' AND id=$1`, id).Scan(&existingApp)
	if err == nil {
		if existingApp == app {
			if !replace {
				return "", modelError("当前应用模板已存在")
			}
			previous, err = findDocument(ctx, tx, modelFamily, id, "amId", app, false)
			if err != nil {
				return "", err
			}
		} else if replace {
			return "", modelError("模板标识已被其他应用使用")
		} else {
			id = uuid()
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	kind := strings.ToLower(file.doc.string("amType"))
	switch kind {
	case "app", "cluster", "component", "infra":
	default:
		return "", modelError("类型参数amType仅支持 app、cluster、component 或 infra")
	}
	now := time.Now().Format(timeFormat)
	model := document{"amId": id, "appId": app, "appName": app, "amType": kind, "createBy": actor,
		"share": "N", "deployNum": "0", "createDate": now, "lasteUpdateBy": actor, "lasteUpadteDate": now}
	for _, key := range []string{"amName", "amVersion", "descInfo", "defaultFlageId", "defaultFlageName"} {
		model[key] = file.doc.string(key)
	}
	if err = validateTemplateFields(model); err != nil {
		return "", err
	}
	var duplicate bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE family='dp_appmodel_t' AND payload->>'appId'=$1 AND payload->>'amName'=$2 AND payload->>'amVersion'=$3 AND id<>$4)`,
		app, model.string("amName"), model.string("amVersion"), id).Scan(&duplicate); err != nil {
		return "", err
	}
	if duplicate {
		return "", modelError("应用名和版本已经存在!")
	}
	steps := file.doc.objects("steps")
	refs := map[string]string{}
	for _, step := range steps {
		field := attachmentField(step)
		location := step.string(field)
		if field == "" || externalAttachment(location) {
			continue
		}
		if ref, exists := refs[location]; exists {
			step[field] = ref
			continue
		}
		content, filename, exists := archiveAttachment(file.files, location)
		if !exists {
			return "", modelError("模板包缺少步骤引用的附件")
		}
		ref := fmt.Sprintf("LiveOpsFile:%x", sha256.Sum256([]byte(app+"\x00"+path.Base(filename)+"\x00"+string(content))))
		if err := saveDocument(ctx, tx, attachmentFamily, ref, document{"appId": app, "name": path.Base(filename), "content": content}); err != nil {
			return "", err
		}
		step[field] = ref
		refs[location] = ref
	}
	if err = prepareSteps(ctx, tx, app, id, model, steps); err != nil {
		return "", err
	}
	if err = persistECSCredentials(ctx, tx, installationKey, app, id, model, previous.objects("steps"), steps); err != nil {
		return "", err
	}
	if previous != nil {
		for _, key := range []string{"createBy", "createDate", "share", "deployNum", "pushTime", "pushedBy", "pushStatus"} {
			if previous[key] != nil {
				model[key] = previous[key]
			}
		}
		same := true
		for _, key := range []string{"amName", "amVersion", "amType", "descInfo", "defaultFlageId", "defaultFlageName", "steps"} {
			old, next := previous[key], model[key]
			if key == "steps" {
				raw, _ := json.Marshal(next)
				var wire any
				_ = json.Unmarshal(raw, &wire)
				next = wire
			}
			same = same && reflect.DeepEqual(old, next)
		}
		if same {
			return id, nil
		}
	}
	if err := saveDocument(ctx, tx, modelFamily, id, model); err != nil {
		return "", err
	}
	if previous != nil {
		if err := pruneFiles(ctx, tx, app, previous.objects("steps")); err != nil {
			return "", err
		}
		if err := refreshDependents(ctx, tx, app, id, model["stepParams"]); err != nil {
			return "", err
		}
		if err := invalidateGroupPackages(ctx, tx, app, []string{id}); err != nil {
			return "", err
		}
	}
	return id, nil
}
