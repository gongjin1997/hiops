package parameter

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

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const serviceParameterSelect = httpx.LegacyPrefix + "/model/api/deploy/service/param/select/" + httpx.LegacyStoreType
const ServiceParameterSelectPath = serviceParameterSelect
const ServiceParameterImportPath = httpx.LegacyPrefix + "/model/api/deploy/service/param/import/" + httpx.LegacyStoreType
const integrationParamFiles = httpx.LegacyPrefix + "/model/api/deploy/integration/import/service/param"
const IntegrationParamFilesPath = integrationParamFiles
const ParameterImportSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `service_parameter_import (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 project text NOT NULL REFERENCES legacy_deploy_project(id) ON DELETE CASCADE,
 file_path text NOT NULL, version text NOT NULL, actor text NOT NULL, UNIQUE(project,file_path));`

func RegisterSources(m *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	wire.MountExact(m, wrap, "POST", serviceParameterSelect, func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("projectId")
		var version string
		if err := s.DB.QueryRowContext(r.Context(), "SELECT version FROM legacy_deploy_project WHERE id=$1", project).Scan(&version); err != nil {
			wire.Write(w, r, wire.Bad("交付工程不存在"))
			return
		}
		files, err := serviceParamFiles(r.Context(), opts, version)
		if err != nil {
			wire.Write(w, r, wire.Bad("读取服务参数目录失败"))
			return
		}
		out := make([]wire.Object, 0, len(files))
		for _, f := range files {
			out = append(out, wire.Object{"filePath": f, "status": "noImport"})
		}
		wire.Write(w, r, wire.Success(out))
	})
	wire.MountExact(m, wrap, "POST", integrationParamFiles, func(w http.ResponseWriter, r *http.Request) {
		var files []string
		if !decodeParameterFiles(w, r, &files) || len(files) == 0 {
			wire.Write(w, r, wire.Bad("服务参数文件列表不能为空"))
			return
		}
		messages := []string{}
		for _, f := range files {
			if strings.TrimSpace(f) == "" {
				continue
			}
			items, err := ReadParameterFile(r.Context(), opts, f)
			count := 0
			if err == nil {
				var tx *sql.Tx
				tx, err = s.DB.BeginTx(r.Context(), nil)
				if err == nil {
					var changed []wire.Object
					changed, err = StoreFileParameters(base, tx, r, items)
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
		wire.Write(w, r, wire.Success(messages))
	})
	wire.MountExact(m, wrap, "POST", ServiceParameterImportPath, func(w http.ResponseWriter, r *http.Request) {
		var files []wire.Object
		if !decodeParameterFiles(w, r, &files) || len(files) == 0 {
			wire.Write(w, r, wire.Bad("服务参数文件列表不能为空"))
			return
		}
		preparation.WriteTx(base, w, r, func(tx *sql.Tx) (wire.Result, error) { return queueParameterFiles(tx, r, opts, files) })
	})
}

func decodeParameterFiles(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	var extra any
	return dec.Decode(dst) == nil && dec.Decode(&extra) == io.EOF
}

func parameterImportMessage(total, changes int, err error) string {
	if err != nil {
		return wire.FoundationMessage(err)
	}
	return fmt.Sprintf("总共导入%d个服务参数，其中更改%d个", total, changes)
}

func parameterFileType(key string) bool {
	ext := path.Ext(strings.ToLower(key))
	return ext == ".json" || ext == ".xlsx"
}

func versionParameterDir(version string) (string, error) {
	if !wire.ValidTemplatePath(version) || strings.Contains(version, "/") {
		return "", wire.RuleArgumentError("工程版本路径无效")
	}
	return version + "/service_config", nil
}

func serviceParamFiles(ctx context.Context, opts wire.Options, version string) ([]string, error) {
	opts = opts.Resolved(ctx)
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

func NormalizeParameterFile(version, file string) (string, error) {
	dir, err := versionParameterDir(version)
	if err != nil {
		return "", err
	}
	if !wire.ValidTemplatePath(file) || !parameterFileType(file) {
		return "", wire.RuleArgumentError("服务参数文件路径无效")
	}
	if strings.HasPrefix(file, dir+"/") {
		return file, nil
	}
	// The kit mount picker returns paths relative to the version's parameter directory.
	// A full path belonging to another version may not be rebound here.
	if strings.Contains("/"+file, "/service_config/") {
		return "", wire.RuleArgumentError("文件不属于当前工程版本")
	}
	return dir + "/" + file, nil
}

func ReadParameterFile(ctx context.Context, opts wire.Options, file string) ([]wire.Object, error) {
	return readParameterFileFrom(ctx, opts, file, "")
}

func ReadParameterFileFrom(ctx context.Context, opts wire.Options, file, sourceID string) ([]wire.Object, error) {
	return readParameterFileFrom(ctx, opts, file, sourceID)
}

func QueueParameterFiles(tx *sql.Tx, r *http.Request, opts wire.Options, files []wire.Object) (wire.Result, error) {
	return queueParameterFiles(tx, r, opts, files)
}

func readParameterFileFrom(ctx context.Context, opts wire.Options, file, sourceID string) ([]wire.Object, error) {
	opts = opts.Resolved(ctx)
	if !wire.ValidTemplatePath(file) || !parameterFileType(file) {
		return nil, wire.RuleArgumentError("不支持的服务参数文件")
	}
	bucket := opts.VersionSourceBucket
	if opts.VersionSourceDir != "" {
		bucket = ""
	}
	body, _, err := artifact.OpenProjectFileFrom(ctx, opts, bucket, file, sourceID)
	if err != nil {
		return nil, wire.RuleArgumentError("服务参数文件不可读")
	}
	defer body.Close()
	b, err := io.ReadAll(io.LimitReader(body, preparation.BookLimit+1))
	if err != nil || len(b) > preparation.BookLimit {
		return nil, wire.RuleArgumentError("服务参数文件读取失败或超过工作簿容量")
	}
	var rows []wire.Object
	if strings.EqualFold(path.Ext(file), ".xlsx") {
		rows, err = serviceParameterBookRows(bytes.NewReader(b))
		if err != nil {
			return nil, wire.RuleArgumentError("服务参数工作簿格式无效")
		}
	} else {
		if err = json.Unmarshal(b, &rows); err != nil {
			return nil, wire.RuleArgumentError("服务参数 JSON 须为数组")
		}
		for _, v := range rows {
			if v == nil {
				continue
			}
			name := v["name"]
			if trimServiceParameterImport(wire.Str(name)) == "" {
				name = v["key"]
			}
			v["keyName"] = name
			v["keyValue"] = v["value"]
		}
	}
	return uniqueServiceParameterRows(rows), nil
}

func StoreFileParameters(base wire.Service, tx *sql.Tx, r *http.Request, rows []wire.Object) ([]wire.Object, error) {
	s := service{Service: base}
	changes := []wire.Object{}
	_, problem, err := s.saveParametersChanged(tx, r, "service", rows, trimServiceParameterImport, &changes)
	if err != nil {
		return nil, err
	}
	if problem != "" {
		return nil, wire.RuleArgumentError(problem)
	}
	return changes, nil
}

func ParameterStage(tx *sql.Tx, ctx context.Context, id string) (wire.Object, wire.Object, error) {
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT coalesce(deploy_preparation,'{}') FROM legacy_deploy_progress WHERE id=$1 FOR UPDATE", id).Scan(&raw)
	if err != nil {
		return nil, nil, err
	}
	return decodeParameterStage(raw)
}

func decodeParameterStage(raw string) (wire.Object, wire.Object, error) {
	prep := wire.Object{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &prep); err != nil || prep == nil {
			return nil, nil, wire.RuleArgumentError("交付准备记录格式无效")
		}
	}
	stage := wire.AsObject(prep["6"])
	if stage == nil {
		stage = wire.Object{}
		prep["6"] = stage
	}
	return prep, stage, nil
}

func WriteParameterStage(tx *sql.Tx, ctx context.Context, project, user string, prep wire.Object) error {
	_, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_progress SET deploy_preparation=$2,last_updated_by=$3,last_updated_time=clock_timestamp() WHERE id=$1`, project, wire.Document(prep), user)
	return err
}

func queueParameterFiles(tx *sql.Tx, r *http.Request, opts wire.Options, files []wire.Object) (wire.Result, error) {
	ctx := r.Context()
	opts = opts.Resolved(ctx)
	project := r.URL.Query().Get("projectId")
	user := wire.Actor(r)
	scope := opts.ParameterImport
	if !scope.Bound() || user == "" {
		return wire.Bad("缺少导入环境或操作者"), nil
	}
	allowed, err := scope.Authorize(ctx, tx, user, true)
	if err != nil || !allowed {
		return wire.Bad("当前账号没有服务参数导入权限"), err
	}
	if err = preparation.Lock(ctx, tx, "service-project/"+project); err != nil {
		return wire.Result{}, err
	}
	var version string
	err = tx.QueryRowContext(ctx, "SELECT version FROM legacy_deploy_project WHERE id=$1 FOR SHARE", project).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Bad("交付工程不存在"), nil
	}
	if err != nil {
		return wire.Result{}, err
	}
	prep, stage, err := ParameterStage(tx, ctx, project)
	if err != nil {
		return wire.Result{}, err
	}
	list, _ := stage["serviceParameterList"].([]any)
	byFile := map[string]wire.Object{}
	for _, v := range list {
		item := wire.AsObject(v)
		if item != nil {
			byFile[wire.Str(item["filePath"])] = item
		}
	}
	if list == nil {
		list = []any{}
	}
	keys := make([]string, len(files))
	for i, input := range files {
		f, e := NormalizeParameterFile(version, wire.Str(input["filePath"]))
		if e != nil {
			return wire.Bad(e.Error()), nil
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
			item = wire.Object{"filePath": f, "status": "noImport"}
			byFile[f] = item
			list = append(list, item)
			stageChanged = true
		}
		status := wire.Str(input["status"])
		if status != "" && !strings.EqualFold(status, "noImport") {
			continue
		}
		res, e := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`service_parameter_import_work(project,file_path,version,actor,environment,application,source_binding)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(project,file_path) DO NOTHING`, project, f, version, user, scope.Environment, scope.Application, binding)
		if e != nil {
			return wire.Result{}, e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return wire.Result{}, e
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
		stage["serviceParameterUpdate"] = []wire.Object{}
		stageChanged = true
	}
	if stageChanged {
		if err = WriteParameterStage(tx, ctx, project, user, prep); err != nil {
			return wire.Result{}, err
		}
	}
	return wire.Success(fmt.Sprintf("成功导入%d个文件", count)), nil
}
