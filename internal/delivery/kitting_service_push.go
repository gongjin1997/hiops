package delivery

import (
	"database/sql"
	"errors"
	"hiops/internal/httpx"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/delivery/wire"
)

func (s service) registerKittingServicePush(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mountExact(m, wrap, "POST", ruleModel+"manage/service/push", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		in, err := legacyInputs(r)
		if err != nil {
			wire.Write(w, r, kittingBad("工程制品推送请求无效"))
			return
		}
		out, err := s.pushProductKitting(r, in, opts)
		if err != nil {
			var argument ruleArgumentError
			if errors.As(err, &argument) {
				out = kittingBad(argument.Error())
			} else {
				out = dbError()
			}
		}
		wire.Write(w, r, out)
	})
}

func (s service) pushProductKitting(r *http.Request, input object, opts Options) (result, error) {
	ctx := r.Context()
	name, version := strings.TrimSpace(str(input["name"])), str(input["version"])
	if name == "" || utf8.RuneCountInString(name) > 200 || !kittingVersion.MatchString(version) {
		return result{}, ruleArgumentError("工程名称或版本号无效")
	}
	filters, err := kittingFilter(input["serviceFilters"])
	if err != nil {
		return result{}, err
	}
	candidates, err := packageDefinitions(ctx, opts, version)
	if err != nil || len(candidates) == 0 {
		return result{}, ruleArgumentError("读取制品 JSON 路径失败")
	}
	key := str(candidates[0]["path"])
	source := modelKittingSource(opts)
	manifest, err := source.readManifest(ctx, key)
	if err != nil {
		return result{}, err
	}
	catalog, err := buildKittingCatalog(ctx, source, manifest, "", filters)
	if err != nil {
		return result{}, err
	}
	configs, keys, err := readKittingServiceConfigs(r, opts, version, input["serviceConfigs"])
	if err != nil {
		return result{}, err
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return result{}, err
	}
	defer tx.Rollback()
	projectName := name + "_" + time.Now().Format("20060102150405")
	found, err := duplicate(ctx, tx, projectName, "")
	if err != nil {
		return result{}, err
	}
	if found {
		return result{}, ruleArgumentError("请求的推送工程已存在")
	}
	id, err := newProject(ctx, tx, object{
		"name": projectName, "version": version, "type": "deploy", "stage": "4",
		"description": "外部服务调用制品推送 API",
	}, actor(r), nil)
	if err != nil {
		return result{}, err
	}
	params, _, err := parameterStage(tx, ctx, id)
	if err != nil {
		return result{}, err
	}
	params["2"] = object{"envConfig": object{"jsonPath": key, "projectId": id, "version": version}}
	if err = writeParameterStage(tx, ctx, id, actor(r), params); err != nil {
		return result{}, err
	}
	if len(configs) != 0 {
		if _, err = s.storeFileParameters(tx, r, configs); err != nil {
			return result{}, err
		}
	}
	meta := object{
		"origid": firstKittingValue(manifest.content, "id", "KittingID"), "version": version, "name": name,
		"byname": version, httpx.LegacyFieldJSONPathOnStore: key, "kittingKind": catalog.kind, "createdBy": actor(r),
		"createdDate": time.Now().UnixMilli(), "operateType": kittingOperateType(manifest.content), "projectId": id,
	}
	registry, err := opts.environmentRegistry(ctx, tx)
	if err != nil {
		return result{}, err
	}
	pinKittingRegistry(meta, registry.Target)
	if err = applyKittingRules(ctx, tx, "model", defaultModelKittingRuleset, registry.RuleValues(), meta, catalog.items); err != nil {
		return result{}, err
	}
	if err = storeResolvedKitting(ctx, tx, id, meta, catalog.items); err != nil {
		return result{}, err
	}
	if _, err = queueKittingMove(tx, r, opts, id, "", version, "push"); err != nil {
		return result{}, err
	}
	return success(object{"projectId": id, "name": name, "version": version, "jsonPath": key, "serviceFilters": input["serviceFilters"], "serviceConfigs": keys}), tx.Commit()
}

func readKittingServiceConfigs(r *http.Request, opts Options, version string, input any) ([]object, []string, error) {
	values, ok := input.([]any)
	if input != nil && (!ok || len(values) > 20) {
		return nil, nil, ruleArgumentError("服务参数文件列表无效")
	}
	files := []string{}
	data := []object{}
	seen := map[string]bool{}
	for _, value := range values {
		key, ok := value.(string)
		if !ok {
			return nil, nil, ruleArgumentError("服务参数文件列表无效")
		}
		if strings.HasPrefix(key, "service_config/") {
			key = version + "/" + key
		}
		file, err := normalizeParameterFile(version, key)
		if err != nil {
			return nil, nil, err
		}
		if seen[file] {
			continue
		}
		seen[file] = true
		rows, err := readParameterFile(r.Context(), opts, file)
		if err != nil {
			return nil, nil, err
		}
		if len(data)+len(rows) > 4096 {
			return nil, nil, ruleArgumentError("服务参数记录数超出上限")
		}
		data = append(data, rows...)
		files = append(files, file)
	}
	return data, files, nil
}
