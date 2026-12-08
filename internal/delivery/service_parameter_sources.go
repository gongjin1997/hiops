package delivery

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const serviceParameterSelect = httpx.LegacyPrefix + "/model/api/deploy/service/param/select/" + httpx.LegacyStoreType
const ServiceParameterImportPath = httpx.LegacyPrefix + "/model/api/deploy/service/param/import/" + httpx.LegacyStoreType
const integrationParamFiles = httpx.LegacyPrefix + "/model/api/deploy/integration/import/service/param"
const ParameterImportSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `service_parameter_import (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 project text NOT NULL REFERENCES legacy_deploy_project(id) ON DELETE CASCADE,
 file_path text NOT NULL, version text NOT NULL, actor text NOT NULL, UNIQUE(project,file_path));`

func registerParameterSources(m *http.ServeMux, s service, wrap func(http.Handler) http.Handler, opts Options) {
	mountExact(m, wrap, "POST", serviceParameterSelect, func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("projectId")
		var version string
		if err := s.db.QueryRowContext(r.Context(), "SELECT version FROM legacy_deploy_project WHERE id=$1", project).Scan(&version); err != nil {
			wire.Write(w, r, bad("交付工程不存在"))
			return
		}
		files, err := serviceParamFiles(r.Context(), opts, version)
		if err != nil {
			wire.Write(w, r, bad("读取服务参数目录失败"))
			return
		}
		out := make([]object, 0, len(files))
		for _, f := range files {
			out = append(out, object{"filePath": f, "status": "noImport"})
		}
		wire.Write(w, r, success(out))
	})
	mountExact(m, wrap, "POST", integrationParamFiles, func(w http.ResponseWriter, r *http.Request) {
		var files []string
		if !decodeParameterFiles(w, r, &files) || len(files) == 0 {
			wire.Write(w, r, bad("服务参数文件列表不能为空"))
			return
		}
		messages := []string{}
		for _, f := range files {
			if strings.TrimSpace(f) == "" {
				continue
			}
			items, err := readParameterFile(r.Context(), opts, f)
			count := 0
			if err == nil {
				var tx *sql.Tx
				tx, err = s.db.BeginTx(r.Context(), nil)
				if err == nil {
					var changed []object
					changed, err = s.storeFileParameters(tx, r, items)
					count = len(changed)
					if err == nil {
						err = tx.Commit()
					} else {
						tx.Rollback()
					}
				}
			}
			msg := parameterImportMessage(len(items), count, err)
			messages = append(messages, fmt.Sprintf("导入文件“%s”结果：%s", f, msg))
		}
		wire.Write(w, r, success(messages))
	})
	mountExact(m, wrap, "POST", ServiceParameterImportPath, func(w http.ResponseWriter, r *http.Request) {
		var files []object
		if !decodeParameterFiles(w, r, &files) || len(files) == 0 {
			wire.Write(w, r, bad("服务参数文件列表不能为空"))
			return
		}
		writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) { return queueParameterFiles(tx, r, opts, files) })
	})
}
func decodeParameterFiles(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	var extra any
	return dec.Decode(dst) == nil && dec.Decode(&extra) == io.EOF
}
func parameterImportMessage(total, changes int, err error) string {
	if err != nil {
		return foundationMessage(err)
	}
	return fmt.Sprintf("总共导入%d个服务参数，其中更改%d个", total, changes)
}
func parameterFileType(key string) bool {
	ext := path.Ext(strings.ToLower(key))
	return ext == ".json" || ext == ".xlsx"
}
func versionParameterDir(version string) (string, error) {
	if !validTemplatePath(version) || strings.Contains(version, "/") {
		return "", ruleArgumentError("工程版本路径无效")
	}
	return version + "/service_config", nil
}
func serviceParamFiles(ctx context.Context, opts Options, version string) ([]string, error) {
	dir, err := versionParameterDir(version)
	if err != nil {
		return nil, err
	}
	files := []string{}
	if opts.VersionSourceDir != "" {
		root, err := os.OpenRoot(opts.VersionSourceDir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		err = fs.WalkDir(root.FS(), dir, func(name string, e fs.DirEntry, failure error) error {
			if failure != nil {
				if name == dir && errors.Is(failure, fs.ErrNotExist) {
					return nil
				}
				return failure
			}
			if e.Type().IsRegular() && parameterFileType(name) {
				files = append(files, strings.TrimPrefix(name, dir+"/"))
			}
			return ctx.Err()
		})
		return files, err
	}
	queue := []string{dir + "/"}
	for len(queue) > 0 {
		prefix := queue[0]
		queue = queue[1:]
		entries, e := opts.Storage.ListDirectory(ctx, opts.VersionSourceBucket, prefix)
		if e != nil {
			return nil, e
		}
		for _, v := range entries {
			if v.Folder {
				queue = append(queue, v.Key)
			} else if parameterFileType(v.Key) {
				files = append(files, v.Key)
			}
		}
	}
	sort.Strings(files)
	return files, nil
}
func normalizeParameterFile(version, file string) (string, error) {
	dir, err := versionParameterDir(version)
	if err != nil {
		return "", err
	}
	if !validTemplatePath(file) || !parameterFileType(file) {
		return "", ruleArgumentError("服务参数文件路径无效")
	}
	if strings.HasPrefix(file, dir+"/") {
		return file, nil
	}
	// The kit mount picker returns paths relative to the version's parameter directory.
	// A full path belonging to another version may not be rebound here.
	if strings.Contains("/"+file, "/service_config/") {
		return "", ruleArgumentError("文件不属于当前工程版本")
	}
	return dir + "/" + file, nil
}
func readParameterFile(ctx context.Context, opts Options, file string) ([]object, error) {
	return readParameterFileFrom(ctx, opts, file, "")
}
func readParameterFileFrom(ctx context.Context, opts Options, file, sourceID string) ([]object, error) {
	if !validTemplatePath(file) || !parameterFileType(file) {
		return nil, ruleArgumentError("不支持的服务参数文件")
	}
	bucket := opts.VersionSourceBucket
	if opts.VersionSourceDir != "" {
		bucket = ""
	}
	body, _, err := openProjectFileFrom(ctx, opts, bucket, file, sourceID)
	if err != nil {
		return nil, ruleArgumentError("服务参数文件不可读")
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, preparationBookLimit+1))
	if err != nil || len(b) > preparationBookLimit {
		return nil, ruleArgumentError("服务参数文件读取失败或超过工作簿容量")
	}
	var rows []object
	if strings.EqualFold(path.Ext(file), ".xlsx") {
		rows, err = serviceParameterBookRows(bytes.NewReader(b))
		if err != nil {
			return nil, ruleArgumentError("服务参数工作簿格式无效")
		}
	} else {
		if err = json.Unmarshal(b, &rows); err != nil {
			return nil, ruleArgumentError("服务参数 JSON 须为数组")
		}
		for _, v := range rows {
			if v == nil {
				continue
			}
			name := v["name"]
			if trimServiceParameterImport(str(name)) == "" {
				name = v["key"]
			}
			v["keyName"] = name
			v["keyValue"] = v["value"]
		}
	}
	return uniqueServiceParameterRows(rows), nil
}
func (s service) storeFileParameters(tx *sql.Tx, r *http.Request, rows []object) ([]object, error) {
	changes := []object{}
	_, problem, err := s.saveParametersChanged(tx, r, "service", rows, trimServiceParameterImport, &changes)
	if err != nil {
		return nil, err
	}
	if problem != "" {
		return nil, ruleArgumentError(problem)
	}
	return changes, nil
}
func parameterStage(tx *sql.Tx, ctx context.Context, id string) (object, object, error) {
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT coalesce(deploy_preparation,'{}') FROM legacy_deploy_progress WHERE id=$1 FOR UPDATE", id).Scan(&raw)
	if err != nil {
		return nil, nil, err
	}
	return decodeParameterStage(raw)
}

func decodeParameterStage(raw string) (object, object, error) {
	prep := object{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &prep); err != nil || prep == nil {
			return nil, nil, ruleArgumentError("交付准备记录格式无效")
		}
	}
	stage := asObject(prep["6"])
	if stage == nil {
		stage = object{}
		prep["6"] = stage
	}
	return prep, stage, nil
}
func writeParameterStage(tx *sql.Tx, ctx context.Context, project, user string, prep object) error {
	_, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_progress SET deploy_preparation=$2,last_updated_by=$3,last_updated_time=clock_timestamp() WHERE id=$1`, project, document(prep), user)
	return err
}
func queueParameterFiles(tx *sql.Tx, r *http.Request, opts Options, files []object) (result, error) {
	ctx := r.Context()
	project := r.URL.Query().Get("projectId")
	user := actor(r)
	scope := opts.ParameterImport
	if !scope.bound() || user == "" {
		return bad("缺少导入环境或操作者"), nil
	}
	allowed, err := scope.Authorize(ctx, tx, user, true)
	if err != nil || !allowed {
		return bad("当前账号没有服务参数导入权限"), err
	}
	if err = lockPreparation(ctx, tx, "service-project/"+project); err != nil {
		return result{}, err
	}
	var version string
	err = tx.QueryRowContext(ctx, "SELECT version FROM legacy_deploy_project WHERE id=$1 FOR SHARE", project).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return bad("交付工程不存在"), nil
	}
	if err != nil {
		return result{}, err
	}
	prep, stage, err := parameterStage(tx, ctx, project)
	if err != nil {
		return result{}, err
	}
	list, _ := stage["serviceParameterList"].([]any)
	byFile := map[string]object{}
	for _, v := range list {
		item := asObject(v)
		if item != nil {
			byFile[str(item["filePath"])] = item
		}
	}
	if list == nil {
		list = []any{}
	}
	keys := make([]string, len(files))
	for i, input := range files {
		f, e := normalizeParameterFile(version, str(input["filePath"]))
		if e != nil {
			return bad(e.Error()), nil
		}
		keys[i] = f
	}
	count := 0
	stageChanged := false
	binding := parameterSourceBinding(opts)
	for i, input := range files {
		f := keys[i]
		item := byFile[f]
		if item == nil {
			item = object{"filePath": f, "status": "noImport"}
			byFile[f] = item
			list = append(list, item)
			stageChanged = true
		}
		status := str(input["status"])
		if status != "" && !strings.EqualFold(status, "noImport") {
			continue
		}
		res, e := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`service_parameter_import_work(project,file_path,version,actor,environment,application,source_binding)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(project,file_path) DO NOTHING`, project, f, version, user, scope.Environment, scope.Application, binding)
		if e != nil {
			return result{}, e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return result{}, e
		}
		if n != 0 {
			item["status"] = "inImport"
			delete(item, "message")
			stageChanged = true
		}
		count += int(n)
	}
	stage["serviceParameterList"] = list
	if stage["serviceParameterUpdate"] == nil {
		stage["serviceParameterUpdate"] = []object{}
		stageChanged = true
	}
	if stageChanged {
		if err = writeParameterStage(tx, ctx, project, user, prep); err != nil {
			return result{}, err
		}
	}
	return success(fmt.Sprintf("成功导入%d个文件", count)), nil
}
