package trackone

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/delivery/kitting"
	"hiops/internal/recordformat"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
)

func RegisterKittingServicePush(m *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	wire.MountExact(m, wrap, "POST", wire.RuleModelPrefix+"manage/service/push", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		in, err := wire.LegacyInputs(r)
		if err != nil {
			wire.Write(w, r, catalog.KittingBad("工程制品推送请求无效"))
			return
		}
		out, err := s.pushProductKitting(r, in, opts)
		if err != nil {
			var argument wire.RuleArgumentError
			if errors.As(err, &argument) {
				out = catalog.KittingBad(argument.Error())
			} else {
				out = wire.DBError()
			}
		}
		wire.Write(w, r, out)
	})
}

func (s service) pushProductKitting(r *http.Request, input wire.Object, opts wire.Options) (wire.Result, error) {
	ctx := r.Context()
	name, version := strings.TrimSpace(wire.Str(input["name"])), wire.Str(input["version"])
	if name == "" || utf8.RuneCountInString(name) > 200 || !catalog.KittingVersion.MatchString(version) {
		return wire.Result{}, wire.RuleArgumentError("工程名称或版本号无效")
	}
	filters, err := catalog.KittingFilter(input["serviceFilters"])
	if err != nil {
		return wire.Result{}, err
	}
	candidates, err := artifact.PackageDefinitions(ctx, opts, version)
	if err != nil || len(candidates) == 0 {
		return wire.Result{}, wire.RuleArgumentError("读取制品 JSON 路径失败")
	}
	key := wire.Str(candidates[0]["path"])
	source := catalog.ModelKittingSource(opts)
	manifest, err := source.ReadManifest(ctx, key)
	if err != nil {
		return wire.Result{}, err
	}
	parsed, err := catalog.BuildKittingCatalog(ctx, source, manifest, "", filters)
	if err != nil {
		return wire.Result{}, err
	}
	configs, keys, err := readKittingServiceConfigs(r, opts, version, input["serviceConfigs"])
	if err != nil {
		return wire.Result{}, err
	}

	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return wire.Result{}, err
	}
	defer tx.Rollback()
	projectName := name + "_" + time.Now().Format("20060102150405")
	found, err := ProjectExists(ctx, tx, projectName, "")
	if err != nil {
		return wire.Result{}, err
	}
	if found {
		return wire.Result{}, wire.RuleArgumentError("请求的推送工程已存在")
	}
	id, err := CreateProject(ctx, tx, wire.Object{
		"name": projectName, "version": version, "type": "deploy", "stage": "4",
		"description": "外部服务调用制品推送 API",
	}, wire.Actor(r), nil)
	if err != nil {
		return wire.Result{}, err
	}
	params, _, err := parameter.ParameterStage(tx, ctx, id)
	if err != nil {
		return wire.Result{}, err
	}
	params["2"] = wire.Object{"envConfig": wire.Object{"jsonPath": key, "projectId": id, "version": version}}
	if err = parameter.WriteParameterStage(tx, ctx, id, wire.Actor(r), params); err != nil {
		return wire.Result{}, err
	}
	if len(configs) != 0 {
		if _, err = parameter.StoreFileParameters(s.Service, tx, r, configs); err != nil {
			return wire.Result{}, err
		}
	}
	meta := wire.Object{
		"origid": catalog.FirstKittingValue(manifest.Content, "id"), "version": version, "name": name,
		"byname": version, recordformat.V1().Template.Manifest: key, "kittingKind": parsed.Kind, "createdBy": wire.Actor(r),
		"createdDate": time.Now().UnixMilli(), "operateType": catalog.KittingOperateType(manifest.Content), "projectId": id,
	}
	registry, err := opts.EnvironmentRegistry(ctx, tx)
	if err != nil {
		return wire.Result{}, err
	}
	wire.PinKittingRegistry(meta, registry.Target)
	if err = catalog.ApplyKittingRules(ctx, tx, "model", catalog.DefaultModelKittingRuleset, registry.RuleValues(), meta, parsed.Items); err != nil {
		return wire.Result{}, err
	}
	if err = catalog.StoreResolvedKitting(ctx, tx, id, meta, parsed.Items); err != nil {
		return wire.Result{}, err
	}
	if _, err = kitting.QueueKittingMove(tx, r, opts, id, "", version, "push"); err != nil {
		return wire.Result{}, err
	}
	return wire.Success(wire.Object{"projectId": id, "name": name, "version": version, "jsonPath": key, "serviceFilters": input["serviceFilters"], "serviceConfigs": keys}), tx.Commit()
}

func readKittingServiceConfigs(r *http.Request, opts wire.Options, version string, input any) ([]wire.Object, []string, error) {
	values, ok := input.([]any)
	if input != nil && (!ok || len(values) > 20) {
		return nil, nil, wire.RuleArgumentError("服务参数文件列表无效")
	}
	files := []string{}
	data := []wire.Object{}
	seen := map[string]bool{}
	for _, value := range values {
		key, ok := value.(string)
		if !ok {
			return nil, nil, wire.RuleArgumentError("服务参数文件列表无效")
		}
		if strings.HasPrefix(key, "service_config/") {
			key = version + "/" + key
		}
		file, err := parameter.NormalizeParameterFile(version, key)
		if err != nil {
			return nil, nil, err
		}
		if seen[file] {
			continue
		}
		seen[file] = true
		rows, err := parameter.ReadParameterFile(r.Context(), opts, file)
		if err != nil {
			return nil, nil, err
		}
		if len(data)+len(rows) > 4096 {
			return nil, nil, wire.RuleArgumentError("服务参数记录数超出上限")
		}
		data = append(data, rows...)
		files = append(files, file)
	}
	return data, files, nil
}

func CreateProject(ctx context.Context, tx *sql.Tx, in wire.Object, user string, track wire.Object) (string, error) {
	id, err := wire.NewID()
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO delivery_projects(id,name,version,env_config_path,type,stage,stage_status,status,created_by,created_time,last_updated_by,last_updated_time,description) VALUES($1,$2,$3,$4,$5,$6,$7,'create',$8,clock_timestamp(),$8,clock_timestamp(),$9)`, id, in["name"], in["version"], in["envConfigPath"], in["type"], in["stage"], in["stageStatus"], user, in["description"])
	if err != nil {
		return "", err
	}
	if track == nil {
		track = wire.EmptyObj()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO delivery_project_progresses(id,global_param_from,global_param_to,deploy_preparation,deploy_state,deploy_check,deploy_option_track,operate_history,created_by,created_time,last_updated_by,last_updated_time) VALUES($1,'{}','{}','{}','{}','{}',$2,'[]',$3,clock_timestamp(),$3,clock_timestamp())`, id, wire.Document(track), user)
	return id, err
}

func ProjectExists(ctx context.Context, tx *sql.Tx, name, id string) (bool, error) {
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "legacy-delivery-name/"+name); err != nil {
		return false, err
	}
	var yes bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM delivery_projects WHERE name=$1 AND id<>$2)", name, id).Scan(&yes)
	return yes, err
}
