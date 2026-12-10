package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	hiopsstore "hiops/internal/store"
)

var KittingID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var KittingVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,31}$`)

type service struct {
	wire.Service
}

func Register(m *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	s.FoundationRoute(m, wrap, "POST", "project/structure", false, func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
		return structureKitting(tx, r, in, opts)
	})
	wire.MountExact(m, wrap, "POST", wire.RuleModelPrefix+"manage/resolve", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		in, err := wire.LegacyInputs(r)
		if err != nil {
			wire.Write(w, r, KittingBad("齐套解析请求无效"))
			return
		}
		data, err := s.resolveModelKitting(r, in, opts)
		if err != nil {
			var argument wire.RuleArgumentError
			if errors.As(err, &argument) {
				wire.Write(w, r, KittingBad(argument.Error()))
			} else {
				wire.Write(w, r, wire.DBError())
			}
			return
		}
		wire.Write(w, r, wire.Success(data))
	})
}

func structureKitting(tx *sql.Tx, r *http.Request, in wire.Object, opts wire.Options) (wire.Object, error) {
	opts = opts.ResolvedTx(r.Context(), tx)
	opts.Storage = opts.Storage.WithTx(tx)
	ctx := r.Context()
	code, version, importType := wire.Str(in["projectcode"]), wire.Str(in["version"]), wire.Str(in["importType"])
	if !KittingID.MatchString(code) || !KittingVersion.MatchString(version) || importType == "" {
		return nil, wire.RuleArgumentError("工程分类、版本与导入类型不能为空或无效")
	}
	var origin, bucket, ruleset string
	var ruleProjectBytes []byte
	err := tx.QueryRowContext(ctx, `SELECT coalesce(`+hiopsstore.LegacyColSourceStore+`,''),coalesce(source_bucket,''),coalesce(rulesetid,'')
  ,jsonb_build_object('projectcode',projectcode,'name',name,'description',description,'`+httpx.LegacyFieldSourceStore+`',`+hiopsstore.LegacyColSourceStore+`,'sourceBucket',source_bucket,
 '`+httpx.LegacyFieldTargetStore+`',`+hiopsstore.LegacyColTargetStore+`,'targetBucket',target_bucket,'imageRepo',image_repo,'imageOrga',image_orga,'rulesetid',rulesetid,'status',status)
 FROM ops_project_category_t WHERE projectcode=$1`, code).Scan(&origin, &bucket, &ruleset, &ruleProjectBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wire.RuleArgumentError("The project Category does not exist")
	}
	if err != nil {
		return nil, err
	}
	if len(wire.Str(in["description"])) > 1024 || len(wire.Str(in["byname"])) > 512 {
		return nil, wire.RuleArgumentError("工程说明或备注超出上限")
	}
	prefix := strings.Trim(wire.Str(in["pathPrefix"]), "/")
	if prefix != "" && !wire.ValidTemplatePath(prefix) {
		return nil, wire.RuleArgumentError("工程路径前缀无效")
	}
	source := ModelKittingSource(opts)
	source.verifyDigests = importType == httpx.LegacyStoreType
	manifest := KittingManifest{Content: in}
	if importType == httpx.LegacyStoreType || origin != "" && kittingNeedsRestore(in) {
		repo, err := artifact.LoadRepository(ctx, tx, opts.CredentialKey, origin)
		if err != nil {
			return nil, err
		}
		artifact.InheritObjectStoreProtocol(&repo.Store, opts.Storage)
		if bucket == "" {
			return nil, wire.RuleArgumentError("工程分类未登记源存储桶")
		}
		source = &KittingSource{
			verifyDigests: importType == httpx.LegacyStoreType,
			open: func(ctx context.Context, key string) (body io.ReadCloser, size int64, err error) {
				return repo.Store.OpenObject(ctx, bucket, key)
			},
		}
	}
	if importType == httpx.LegacyStoreType {
		manifest, err = source.ReadManifest(ctx, wire.Str(in[httpx.LegacyFieldJSONPathOnStore]))
		if err != nil {
			return nil, err
		}
		// An explicit category prefix describes the original Foundation
		// package layout. Retain unprefixed Go registrations already staged
		// alongside an uploaded manifest in a nonstandard directory.
		if prefix != "" {
			name := wire.Str(manifest.Content["name"])
			if !wire.ValidTemplatePath(name) || strings.Contains(name, "/") {
				return nil, wire.RuleArgumentError("制品工程名称无效")
			}
			manifest.Key = path.Join(prefix, version, name, path.Base(manifest.Key))
		}
	} else {
		key, name := wire.Str(in["jsonName"]), wire.Str(in["name"])
		if !validKittingJSONKey(key) || !wire.ValidTemplatePath(name) || strings.Contains(name, "/") {
			return nil, wire.RuleArgumentError("原始 JSON 清单或工程目录名称无效")
		}
		manifest.Key = path.Join(prefix, version, name, key)
	}
	parsed, err := BuildKittingCatalog(ctx, source, manifest, "", nil, ParseContract{Family: "foundation", Version: version})
	if err != nil {
		return nil, err
	}
	name := wire.Str(manifest.Content["name"])
	if name == "" || len(name) > 256 {
		return nil, wire.RuleArgumentError("制品工程名称无效")
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,7102294))", code+"/"+version+"/"+name); err != nil {
		return nil, err
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM `+hiopsstore.LegacyTablePrefix+`package_versions WHERE metadata->>'projectcode'=$1
 AND metadata->>'version'=$2 AND metadata->>'name'=$3`, code, version, name).Scan(&count); err != nil {
		return nil, err
	}
	suffix := ""
	if count > 0 {
		suffix = strconv.Itoa(count)
	}
	meta := wire.Object{
		"origid": manifest.Content["id"], "projectcode": code, "name": name, "version": version,
		"byname": version + "(" + name + suffix + ")", "description": manifest.Content["description"],
		"status": FirstKittingValue(manifest.Content, "kitting_type", "Type"), "createdBy": wire.Actor(r),
		"createdDate": time.Now().UnixMilli(), "pathPrefix": prefix, "targetBucket": in["targetBucket"],
		"operateType": KittingOperateType(manifest.Content), "origVersion": FirstKittingValue(manifest.Content, "origVersion", "version"),
		"importType": importType, httpx.LegacyFieldJSONPathOnStore: in[httpx.LegacyFieldJSONPathOnStore], "kittingKind": parsed.Kind,
	}
	var ruleProject wire.Object
	if err = json.Unmarshal(ruleProjectBytes, &ruleProject); err != nil {
		return nil, err
	}
	registered, err := opts.EnvironmentRegistry(ctx, tx)
	if err != nil {
		return nil, err
	}
	target := registered.Target
	base, namespace := wire.Str(ruleProject["imageRepo"]), wire.Str(ruleProject["imageOrga"])
	if base == "" && namespace == "" {
		for k, v := range registered.RuleValues() {
			ruleProject[k] = v
		}
	} else {
		target = wire.RegistryTarget{URL: base, Namespace: namespace}
	}
	wire.PinKittingRegistry(meta, target)
	if err = ApplyKittingRules(ctx, tx, "foundation", ruleset, ruleProject, meta, parsed.Items); err != nil {
		return nil, err
	}
	var id string
	if err := tx.QueryRowContext(ctx, "INSERT INTO "+hiopsstore.LegacyTablePrefix+"package_versions(metadata) VALUES($1) RETURNING id", wire.Document(meta)).Scan(&id); err != nil {
		return nil, err
	}
	return wire.Object{"id": id, "count": len(parsed.Items)}, insertKittingItems(ctx, tx, id, parsed.Items)
}

func insertKittingItems(ctx context.Context, tx *sql.Tx, versionID string, items []wire.Object) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO `+hiopsstore.LegacyTablePrefix+`package_items(version_id,metadata,sequence_no)
 SELECT $1,item,sequence_no FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY source(item,sequence_no)`, versionID, wire.Document(items))
	return err
}

func KittingFilter(raw any) (map[string]bool, error) {
	out := make(map[string]bool)
	list, ok := raw.([]any)
	if raw != nil && (!ok || len(list) > 128) {
		return nil, wire.RuleArgumentError("服务筛选列表无效")
	}
	for _, key := range list {
		name, ok := key.(string)
		if !ok || !KittingID.MatchString(name) {
			return nil, wire.RuleArgumentError("服务筛选标识无效")
		}
		out[name] = true
	}
	return out, nil
}

func (s service) resolveModelKitting(r *http.Request, in wire.Object, opts wire.Options) (wire.Object, error) {
	ctx := r.Context()
	opts = opts.Resolved(ctx)
	project, version, key := wire.Str(in["projectId"]), wire.Str(in["version"]), wire.Str(in["jsonPath"])
	if !KittingID.MatchString(project) || !KittingVersion.MatchString(version) || !validKittingJSONKey(key) {
		return nil, wire.RuleArgumentError("工程、版本或齐套清单路径无效")
	}
	if !strings.HasPrefix(key, version+"/") {
		return nil, wire.RuleArgumentError("齐套清单必须属于选中的版本")
	}
	filters, err := KittingFilter(in["serviceFilters"])
	if err != nil {
		return nil, err
	}
	// Compare the rows observed before reading storage with the locked rows at
	// publication. Existing catalogs need no stored revision or backfill.
	var projectRevision, catalogRevision string
	err = s.DB.QueryRowContext(ctx, `SELECT p.xmin::text,coalesce(v.xmin::text,'') FROM legacy_deploy_project p
 LEFT JOIN `+hiopsstore.LegacyTablePrefix+`package_versions v ON v.id=p.id WHERE p.id=$1`, project).Scan(&projectRevision, &catalogRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wire.RuleArgumentError("部署工程不存在")
	}
	if err != nil {
		return nil, err
	}
	source := ModelKittingSource(opts)
	manifest, err := source.ReadManifest(ctx, key)
	if err != nil {
		return nil, err
	}
	parsed, err := BuildKittingCatalog(ctx, source, manifest, "", filters, ParseContract{Family: "model", Version: version})
	if err != nil {
		return nil, err
	}
	thirdPartyItems, err := parseThirdPartyKitting(ctx, source, project, version)
	if err != nil {
		return nil, err
	}
	if len(thirdPartyItems) > 0 {
		parsed.Items = append(parsed.Items, thirdPartyItems...)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if opts.AuthorizeKittingPublish != nil {
		allowed, err := opts.AuthorizeKittingPublish(r, tx)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, wire.RuleArgumentError("当前账号已无此环境的齐套解析权限")
		}
	}
	var currentProjectRevision string
	err = tx.QueryRowContext(ctx, "SELECT xmin::text FROM legacy_deploy_project WHERE id=$1 FOR UPDATE", project).Scan(&currentProjectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wire.RuleArgumentError("部署工程不存在")
	}
	if err != nil {
		return nil, err
	}
	if currentProjectRevision != projectRevision {
		return nil, wire.RuleArgumentError("部署工程已变化，请重新选择齐套清单")
	}
	meta := wire.Object{
		"origid": FirstKittingValue(manifest.Content, "id"), "name": FirstKittingValue(manifest.Content, "name", "Name"),
		"description": FirstKittingValue(manifest.Content, "description", "Description"),
		"origVersion": FirstKittingValue(manifest.Content, "version", "Version"),
		"status":      wire.Str(manifest.Content["kitting_type"]),
		"version":     version, "byname": version, "kittingKind": parsed.Kind, "createdBy": wire.Actor(r),
		"createdDate": time.Now().UnixMilli(), httpx.LegacyFieldJSONPathOnStore: key, "operateType": KittingOperateType(manifest.Content), "projectId": project,
	}
	registry, err := opts.EnvironmentRegistry(ctx, tx)
	if err != nil {
		return nil, err
	}
	wire.PinKittingRegistry(meta, registry.Target)
	app := r.Header.Get("appid")
	if app == "" {
		app = r.Header.Get("ops-appid")
	}
	ruleProject, ruleset, err := resolveKittingRuleProject(ctx, tx, opts, registry, app, project, version, key)
	if err != nil {
		return nil, err
	}
	if err = ApplyKittingRules(ctx, tx, "model", ruleset, ruleProject, meta, parsed.Items); err != nil {
		return nil, err
	}
	if err = replaceResolvedKitting(ctx, tx, project, catalogRevision, meta, parsed.Items); err != nil {
		return nil, err
	}
	if err = recordThirdPartyItems(ctx, tx, app, wire.Actor(r), thirdPartyItems); err != nil {
		return nil, err
	}
	return wire.Object{"id": project, "count": len(parsed.Items), "type": parsed.Kind}, tx.Commit()
}

// replaceResolvedKitting replaces the checked parse for this engineering project
// in the same transaction. A running move or a Foundation version keeps ownership.
func replaceResolvedKitting(ctx context.Context, tx *sql.Tx, project, expectedRevision string, meta wire.Object, items []wire.Object) error {
	var owner, category, revision string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(metadata->>'projectId',''),coalesce(metadata->>'projectcode',''),xmin::text
 FROM `+hiopsstore.LegacyTablePrefix+`package_versions WHERE id=$1 FOR UPDATE`, project).Scan(&owner, &category, &revision)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return err
	}
	if revision != expectedRevision {
		return wire.RuleArgumentError("工程制品目录已变化，请重新解析")
	}
	if missing {
		return StoreResolvedKitting(ctx, tx, project, meta, items)
	}
	if category != "" || owner != "" && owner != project {
		return wire.RuleArgumentError("工程版本不属于本部署工程")
	}
	var pending bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+hiopsstore.LegacyTablePrefix+`package_items i
 JOIN `+hiopsstore.LegacyTablePrefix+`package_work w ON w.item=i.id WHERE i.version_id=$1)`, project).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return wire.RuleArgumentError("工程制品正在处理，完成后才能重新解析")
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+hiopsstore.LegacyTablePrefix+`package_versions SET metadata=$2 WHERE id=$1`, project, wire.Document(meta)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM "+hiopsstore.LegacyTablePrefix+"package_items WHERE version_id=$1", project); err != nil {
		return err
	}
	return insertKittingItems(ctx, tx, project, items)
}

func StoreResolvedKitting(ctx context.Context, tx *sql.Tx, project string, meta wire.Object, items []wire.Object) error {
	inserted, err := tx.ExecContext(ctx, "INSERT INTO "+hiopsstore.LegacyTablePrefix+"package_versions(id,metadata) VALUES($1,$2) ON CONFLICT(id) DO NOTHING", project, wire.Document(meta))
	if err != nil {
		return err
	}
	count, err := inserted.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return wire.RuleArgumentError("部署工程已解析，保留已有制品和执行状态")
	}
	return insertKittingItems(ctx, tx, project, items)
}

func KittingBad(message string) wire.Result {
	return wire.Result{Code: "201", Message: message}
}
