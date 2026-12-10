package attachment

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"io"
	"mime"
	"net/http"
	"path"
	"reflect"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
	modelpkg "hiops/internal/deploy/model"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

const attachmentFamily = "appdeploy_attachment"

type TemplateFile struct {
	Doc   contract.Document
	Files map[string][]byte
}

func (s Service) RegisterArchives(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+contract.FilePrefix+"/downLoadAppModel/json", access(s.exportModel(false)))
	m.Handle("POST "+contract.FilePrefix+"/downLoadAppModel", access(s.exportModel(true)))
	m.Handle("POST "+contract.FilePrefix+"/upLoadAppModel", access(s.uploadModel()))
}

func (s Service) exportModel(archive bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := contract.RequestObject(w, r)
		if err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
			return
		}
		value, filename, err := s.modelDownload(r, in.String("amId"), archive)
		if err != nil {
			contract.WriteReply(w, contract.ErrorReply(err))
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

func (s Service) modelDownload(r *http.Request, id string, archive bool) ([]byte, string, error) {
	if id == "" {
		return nil, "", contract.ModelError("传入参数amId不能为空!")
	}
	ctx, app := r.Context(), contract.AppID(r)
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	model, err := contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", contract.ModelError("应用模型不存在或没有权限进行导出操作!")
	}
	if err != nil {
		return nil, "", err
	}
	filename := contract.ArchiveFilename(model.String("amName") + "_" + model.String("amVersion"))
	if !archive {
		if err := ExportBundleConfig(ctx, tx, app, model); err != nil {
			return nil, "", err
		}
		objects, err := s.prepareJSONExportAttachments(ctx, tx, app, []contract.Document{model}, false)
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
	for _, step := range model.Objects("steps") {
		key := contract.AttachmentField(step)
		reference := step.String(key)
		if key == "" || contract.ExternalAttachment(reference) {
			continue
		}
		entry, registered := written[reference]
		if !registered {
			fileName, data, _, err := contract.FindTemplateAttachment(ctx, tx, reference, app)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, "", contract.ModelError("模板引用的附件未登记，请先重新上传文件")
			}
			if err != nil {
				return nil, "", err
			}
			if buffer.Len()+len(data) > contract.MaxArchive {
				return nil, "", contract.ModelError("模板包超过导出限制")
			}
			entry = "files/" + contract.UUID() + "/" + contract.ArchiveFilename(fileName)
			if err = ZipWrite(writer, entry, data); err != nil {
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
	if err = ZipWrite(writer, "data.json", raw); err == nil {
		err = writer.Close()
	}
	return buffer.Bytes(), filename + ".zip", err
}

func ZipWrite(writer *zip.Writer, name string, raw []byte) error {
	target, err := writer.Create(name)
	if err == nil {
		_, err = target.Write(raw)
	}
	return err
}

func (s Service) uploadModel() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		filename, content, err := uploadedFile(w, r)
		if err == nil && !strings.EqualFold(path.Ext(filename), ".zip") {
			err = contract.ModelError("只能上传zip文件!")
		}
		var result contract.Reply
		if err == nil {
			result, err = s.importModelArchive(r, content)
		}
		if err != nil {
			result = contract.ErrorReply(err)
		}
		contract.WriteReply(w, result)
	})
}

func uploadedFile(w http.ResponseWriter, r *http.Request) (string, []byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, contract.MaxArchive+65536)
	reader, err := r.MultipartReader()
	if err != nil {
		return "", nil, contract.ModelError("请上传一个 multipart 文件")
	}
	for {
		part, err := reader.NextPart()
		if err != nil {
			return "", nil, contract.ModelError("上传文件不能为空或文件过大")
		}
		if part.FormName() != "file" || part.FileName() == "" {
			continue
		}
		content, err := io.ReadAll(io.LimitReader(part, contract.MaxArchive+1))
		if err != nil || len(content) == 0 || len(content) > contract.MaxArchive {
			return "", nil, contract.ModelError("上传文件不能为空或文件过大")
		}
		return part.FileName(), content, nil
	}
}

func ReadTemplateArchive(content []byte) (TemplateFile, error) {
	reader, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
	if err != nil || len(reader.File) > 256 {
		return TemplateFile{}, contract.ModelError("模板压缩包无效或条目过多")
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
			return TemplateFile{}, contract.ModelError("压缩包含无效文件名或文件类型")
		}
		if _, exists := files[name]; exists {
			return TemplateFile{}, contract.ModelError("压缩包含重复文件名")
		}
		if item.UncompressedSize64 > contract.MaxArchive-total {
			return TemplateFile{}, contract.ModelError("模板压缩包解压后超过大小限制")
		}
		r, err := item.Open()
		if err != nil {
			return TemplateFile{}, contract.ModelError("模板压缩包无法读取")
		}
		raw, err := io.ReadAll(io.LimitReader(r, int64(contract.MaxArchive-total)+1))
		r.Close()
		if err != nil || uint64(len(raw)) != item.UncompressedSize64 {
			return TemplateFile{}, contract.ModelError("模板压缩包无法读取或长度不一致")
		}
		total += uint64(len(raw))
		files[name] = raw
	}
	raw, exists := files["data.json"]
	if !exists {
		return TemplateFile{}, contract.ModelError("数据文件读取失败!请检查压缩文件中的data.json文件!")
	}
	doc, err := contract.DecodeDocument(raw)
	if err != nil || doc == nil {
		return TemplateFile{}, contract.ModelError("压缩文件中的data.json文件数据格式必须是json类型!")
	}
	return TemplateFile{Doc: doc, Files: files}, nil
}

func (s Service) importModelArchive(r *http.Request, raw []byte) (contract.Reply, error) {
	file, err := ReadTemplateArchive(raw)
	if err != nil {
		return contract.Reply{}, err
	}
	ctx := r.Context()
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	id, err := ImportModelDocument(ctx, tx, contract.AppID(r), r.Header.Get("userid"), file, s.CredentialKey)
	if err != nil {
		return contract.Reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "file.import", id)
	return contract.Reply{Code: "200"}, nil
}

func ImportModelDocument(ctx context.Context, tx *sql.Tx, app, actor string, file TemplateFile, installationKey string) (string, error) {
	return StoreModelDocument(ctx, tx, app, actor, file, false, installationKey)
}

func StoreModelDocument(ctx context.Context, tx *sql.Tx, app, actor string, file TemplateFile, replace bool, installationKey string) (string, error) {
	id := file.Doc.String("amId")
	if id == "" || len(id) > 255 {
		return "", contract.ModelError("导入模板缺少有效 amId")
	}
	var existingApp string
	var previous contract.Document
	err := tx.QueryRowContext(ctx, `SELECT coalesce(payload->>'appId','') FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_t' AND id=$1`, id).Scan(&existingApp)
	if err == nil {
		if existingApp == app {
			if !replace {
				return "", contract.ModelError("当前应用模板已存在")
			}
			previous, err = contract.FindDocument(ctx, tx, contract.ModelFamily, id, "amId", app, false)
			if err != nil {
				return "", err
			}
		} else if replace {
			return "", contract.ModelError("模板标识已被其他应用使用")
		} else {
			id = contract.UUID()
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	kind := strings.ToLower(file.Doc.String("amType"))
	switch kind {
	case "app", "cluster", "component", "infra":
	default:
		return "", contract.ModelError("类型参数amType仅支持 app、cluster、component 或 infra")
	}
	now := time.Now().Format(contract.TimeFormat)
	model := contract.Document{"amId": id, "appId": app, "appName": app, "amType": kind, "createBy": actor,
		"share": "N", "deployNum": "0", "createDate": now, "lasteUpdateBy": actor, "lasteUpadteDate": now}
	for _, key := range []string{"amName", "amVersion", "descInfo", "defaultFlageId", "defaultFlageName"} {
		model[key] = file.Doc.String(key)
	}
	if err = modelpkg.ValidateTemplateFields(model); err != nil {
		return "", err
	}
	var duplicate bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family='dp_appmodel_t' AND payload->>'appId'=$1 AND payload->>'amName'=$2 AND payload->>'amVersion'=$3 AND id<>$4)`,
		app, model.String("amName"), model.String("amVersion"), id).Scan(&duplicate); err != nil {
		return "", err
	}
	if duplicate {
		return "", contract.ModelError("应用名和版本已经存在!")
	}
	steps := file.Doc.Objects("steps")
	refs := map[string]string{}
	for _, step := range steps {
		field := contract.AttachmentField(step)
		location := step.String(field)
		if field == "" || contract.ExternalAttachment(location) {
			continue
		}
		if ref, exists := refs[location]; exists {
			step[field] = ref
			continue
		}
		content, filename, exists := contract.ArchiveAttachment(file.Files, location)
		if !exists {
			return "", contract.ModelError("模板包缺少步骤引用的附件")
		}
		ref := fmt.Sprintf(httpx.LegacyFileScheme+"%x", sha256.Sum256([]byte(app+"\x00"+path.Base(filename)+"\x00"+string(content))))
		if err := contract.SaveTemplateAttachment(ctx, tx, app, ref, path.Base(filename), content, actor); err != nil {
			return "", err
		}
		step[field] = ref
		refs[location] = ref
	}
	if err = modelpkg.PrepareSteps(ctx, tx, app, id, model, steps); err != nil {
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
	if err := contract.SaveDocument(ctx, tx, contract.ModelFamily, id, model); err != nil {
		return "", err
	}
	if previous != nil {
		if err := contract.PruneFiles(ctx, tx, app, previous.Objects("steps")); err != nil {
			return "", err
		}
		if err := modelpkg.RefreshDependents(ctx, tx, app, id, model["stepParams"]); err != nil {
			return "", err
		}
		if err := modelpkg.InvalidateGroupPackages(ctx, tx, app, []string{id}); err != nil {
			return "", err
		}
	}
	return id, nil
}
