package delivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/wire"
	hiopsstore "hiops/internal/store"
)

var kittingID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var kittingVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,31}$`)

func (s service) registerKitting(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	s.foundationRoute(m, wrap, "POST", "project/structure", false, func(tx *sql.Tx, r *http.Request, in object) (object, error) {
		return structureKitting(tx, r, in, opts)
	})
	mountExact(m, wrap, "POST", ruleModel+"manage/resolve", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		in, err := legacyInputs(r)
		if err != nil {
			wire.Write(w, r, kittingBad("齐套解析请求无效"))
			return
		}
		data, err := s.resolveModelKitting(r, in, opts)
		if err != nil {
			var argument ruleArgumentError
			if errors.As(err, &argument) {
				wire.Write(w, r, kittingBad(argument.Error()))
			} else {
				wire.Write(w, r, dbError())
			}
			return
		}
		wire.Write(w, r, success(data))
	})
}

func structureKitting(tx *sql.Tx, r *http.Request, in object, opts Options) (object, error) {
	opts.Storage = opts.Storage.WithTx(tx)
	ctx := r.Context()
	code, version, importType := str(in["projectcode"]), str(in["version"]), str(in["importType"])
	if !kittingID.MatchString(code) || !kittingVersion.MatchString(version) || importType == "" {
		return nil, ruleArgumentError("工程分类、版本与导入类型不能为空或无效")
	}
	var origin, bucket, ruleset string
	var ruleProjectBytes []byte
	err := tx.QueryRowContext(ctx, `SELECT coalesce(`+hiopsstore.LegacyColSourceStore+`,''),coalesce(source_bucket,''),coalesce(rulesetid,'')
  ,jsonb_build_object('projectcode',projectcode,'name',name,'description',description,'`+httpx.LegacyFieldSourceStore+`',`+hiopsstore.LegacyColSourceStore+`,'sourceBucket',source_bucket,
 '`+httpx.LegacyFieldTargetStore+`',`+hiopsstore.LegacyColTargetStore+`,'targetBucket',target_bucket,'imageRepo',image_repo,'imageOrga',image_orga,'rulesetid',rulesetid,'status',status)
 FROM ops_project_category_t WHERE projectcode=$1`, code).Scan(&origin, &bucket, &ruleset, &ruleProjectBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ruleArgumentError("The project Category does not exist")
	}
	if err != nil {
		return nil, err
	}
	if len(str(in["description"])) > 1024 || len(str(in["byname"])) > 512 {
		return nil, ruleArgumentError("工程说明或备注超出上限")
	}
	prefix := strings.Trim(str(in["pathPrefix"]), "/")
	if prefix != "" && !validTemplatePath(prefix) {
		return nil, ruleArgumentError("工程路径前缀无效")
	}
	source := modelKittingSource(opts)
	source.verifyDigests = importType == httpx.LegacyStoreType
	manifest := kittingManifest{content: in}
	if importType == httpx.LegacyStoreType || origin != "" && kittingNeedsRestore(in) {
		repo, err := loadRepository(ctx, tx, opts.CredentialKey, origin)
		if err != nil {
			return nil, err
		}
		inheritObjectStoreProtocol(&repo.store, opts.Storage)
		if bucket == "" {
			return nil, ruleArgumentError("工程分类未登记源存储桶")
		}
		source = &kittingSource{
			verifyDigests: importType == httpx.LegacyStoreType,
			open: func(ctx context.Context, key string) (body io.ReadCloser, size int64, err error) {
				return repo.store.OpenObject(ctx, bucket, key)
			},
		}
	}
	if importType == httpx.LegacyStoreType {
		manifest, err = source.readManifest(ctx, str(in[httpx.LegacyFieldJSONPathOnStore]))
		if err != nil {
			return nil, err
		}
		// An explicit category prefix describes the original Foundation
		// package layout. Retain unprefixed Go registrations already staged
		// alongside an uploaded manifest in a nonstandard directory.
		if prefix != "" {
			name := str(manifest.content["name"])
			if !validTemplatePath(name) || strings.Contains(name, "/") {
				return nil, ruleArgumentError("制品工程名称无效")
			}
			manifest.key = path.Join(prefix, version, name, path.Base(manifest.key))
		}
	} else {
		key, name := str(in["jsonName"]), str(in["name"])
		if !validKittingJSONKey(key) || !validTemplatePath(name) || strings.Contains(name, "/") {
			return nil, ruleArgumentError("原始 JSON 清单或工程目录名称无效")
		}
		manifest.key = path.Join(prefix, version, name, key)
	}
	catalog, err := buildKittingCatalog(ctx, source, manifest, "", nil, kittingParseContract{family: "foundation", version: version})
	if err != nil {
		return nil, err
	}
	name := str(manifest.content["name"])
	if name == "" || len(name) > 256 {
		return nil, ruleArgumentError("制品工程名称无效")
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
	meta := object{
		"origid": manifest.content["id"], "projectcode": code, "name": name, "version": version,
		"byname": version + "(" + name + suffix + ")", "description": manifest.content["description"],
		"status": firstKittingValue(manifest.content, "kitting_type", "Type"), "createdBy": actor(r),
		"createdDate": time.Now().UnixMilli(), "pathPrefix": prefix, "targetBucket": in["targetBucket"],
		"operateType": kittingOperateType(manifest.content), "origVersion": firstKittingValue(manifest.content, "origVersion", "version"),
		"importType": importType, httpx.LegacyFieldJSONPathOnStore: in[httpx.LegacyFieldJSONPathOnStore], "kittingKind": catalog.kind,
	}
	var ruleProject object
	if err = json.Unmarshal(ruleProjectBytes, &ruleProject); err != nil {
		return nil, err
	}
	registered, err := opts.environmentRegistry(ctx, tx)
	if err != nil {
		return nil, err
	}
	target := registered.Target
	base, namespace := str(ruleProject["imageRepo"]), str(ruleProject["imageOrga"])
	if base == "" && namespace == "" {
		for k, v := range registered.RuleValues() {
			ruleProject[k] = v
		}
	} else {
		target = RegistryTarget{URL: base, Namespace: namespace}
	}
	pinKittingRegistry(meta, target)
	if err = applyKittingRules(ctx, tx, "foundation", ruleset, ruleProject, meta, catalog.items); err != nil {
		return nil, err
	}
	var id string
	if err := tx.QueryRowContext(ctx, "INSERT INTO "+hiopsstore.LegacyTablePrefix+"package_versions(metadata) VALUES($1) RETURNING id", document(meta)).Scan(&id); err != nil {
		return nil, err
	}
	return object{"id": id, "count": len(catalog.items)}, insertKittingItems(ctx, tx, id, catalog.items)
}

func insertKittingItems(ctx context.Context, tx *sql.Tx, versionID string, items []object) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO `+hiopsstore.LegacyTablePrefix+`package_items(version_id,metadata,sequence_no)
 SELECT $1,item,sequence_no FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY source(item,sequence_no)`, versionID, document(items))
	return err
}

func kittingFilter(raw any) (map[string]bool, error) {
	out := make(map[string]bool)
	list, ok := raw.([]any)
	if raw != nil && (!ok || len(list) > 128) {
		return nil, ruleArgumentError("服务筛选列表无效")
	}
	for _, key := range list {
		name, ok := key.(string)
		if !ok || !kittingID.MatchString(name) {
			return nil, ruleArgumentError("服务筛选标识无效")
		}
		out[name] = true
	}
	return out, nil
}

func (s service) resolveModelKitting(r *http.Request, in object, opts Options) (object, error) {
	ctx := r.Context()
	project, version, key := str(in["projectId"]), str(in["version"]), str(in["jsonPath"])
	if !kittingID.MatchString(project) || !kittingVersion.MatchString(version) || !validKittingJSONKey(key) {
		return nil, ruleArgumentError("工程、版本或齐套清单路径无效")
	}
	if !strings.HasPrefix(key, version+"/") {
		return nil, ruleArgumentError("齐套清单必须属于选中的版本")
	}
	filters, err := kittingFilter(in["serviceFilters"])
	if err != nil {
		return nil, err
	}
	// Compare the rows observed before reading storage with the locked rows at
	// publication. Existing catalogs need no stored revision or backfill.
	var projectRevision, catalogRevision string
	err = s.db.QueryRowContext(ctx, `SELECT p.xmin::text,coalesce(v.xmin::text,'') FROM legacy_deploy_project p
 LEFT JOIN `+hiopsstore.LegacyTablePrefix+`package_versions v ON v.id=p.id WHERE p.id=$1`, project).Scan(&projectRevision, &catalogRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ruleArgumentError("部署工程不存在")
	}
	if err != nil {
		return nil, err
	}
	source := modelKittingSource(opts)
	manifest, err := source.readManifest(ctx, key)
	if err != nil {
		return nil, err
	}
	catalog, err := buildKittingCatalog(ctx, source, manifest, "", filters, kittingParseContract{family: "model", version: version})
	if err != nil {
		return nil, err
	}
	thirdPartyItems, err := parseThirdPartyKitting(ctx, source, project, version)
	if err != nil {
		return nil, err
	}
	if len(thirdPartyItems) > 0 {
		catalog.items = append(catalog.items, thirdPartyItems...)
	}
	tx, err := s.db.BeginTx(ctx, nil)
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
			return nil, ruleArgumentError("当前账号已无此环境的齐套解析权限")
		}
	}
	var currentProjectRevision string
	err = tx.QueryRowContext(ctx, "SELECT xmin::text FROM legacy_deploy_project WHERE id=$1 FOR UPDATE", project).Scan(&currentProjectRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ruleArgumentError("部署工程不存在")
	}
	if err != nil {
		return nil, err
	}
	if currentProjectRevision != projectRevision {
		return nil, ruleArgumentError("部署工程已变化，请重新选择齐套清单")
	}
	meta := object{
		"origid": firstKittingValue(manifest.content, "id"), "name": firstKittingValue(manifest.content, "name", "Name"),
		"description": firstKittingValue(manifest.content, "description", "Description"),
		"origVersion": firstKittingValue(manifest.content, "version", "Version"),
		"status":      str(manifest.content["kitting_type"]),
		"version":     version, "byname": version, "kittingKind": catalog.kind, "createdBy": actor(r),
		"createdDate": time.Now().UnixMilli(), httpx.LegacyFieldJSONPathOnStore: key, "operateType": kittingOperateType(manifest.content), "projectId": project,
	}
	registry, err := opts.environmentRegistry(ctx, tx)
	if err != nil {
		return nil, err
	}
	pinKittingRegistry(meta, registry.Target)
	app := r.Header.Get("appid")
	if app == "" {
		app = r.Header.Get("ops-appid")
	}
	ruleProject, ruleset, err := resolveKittingRuleProject(ctx, tx, opts, registry, app, project, version, key)
	if err != nil {
		return nil, err
	}
	if err = applyKittingRules(ctx, tx, "model", ruleset, ruleProject, meta, catalog.items); err != nil {
		return nil, err
	}
	if err = replaceResolvedKitting(ctx, tx, project, catalogRevision, meta, catalog.items); err != nil {
		return nil, err
	}
	if err = recordThirdPartyItems(ctx, tx, app, actor(r), thirdPartyItems); err != nil {
		return nil, err
	}
	return object{"id": project, "count": len(catalog.items), "type": catalog.kind}, tx.Commit()
}

// replaceResolvedKitting replaces the checked parse for this engineering project
// in the same transaction. A running move or a Foundation version keeps ownership.
func replaceResolvedKitting(ctx context.Context, tx *sql.Tx, project, expectedRevision string, meta object, items []object) error {
	var owner, category, revision string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(metadata->>'projectId',''),coalesce(metadata->>'projectcode',''),xmin::text
 FROM `+hiopsstore.LegacyTablePrefix+`package_versions WHERE id=$1 FOR UPDATE`, project).Scan(&owner, &category, &revision)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return err
	}
	if revision != expectedRevision {
		return ruleArgumentError("工程制品目录已变化，请重新解析")
	}
	if missing {
		return storeResolvedKitting(ctx, tx, project, meta, items)
	}
	if category != "" || owner != "" && owner != project {
		return ruleArgumentError("工程版本不属于本部署工程")
	}
	var pending bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+hiopsstore.LegacyTablePrefix+`package_items i
 JOIN `+hiopsstore.LegacyTablePrefix+`package_work w ON w.item=i.id WHERE i.version_id=$1)`, project).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return ruleArgumentError("工程制品正在处理，完成后才能重新解析")
	}
	if _, err = tx.ExecContext(ctx, `UPDATE `+hiopsstore.LegacyTablePrefix+`package_versions SET metadata=$2 WHERE id=$1`, project, document(meta)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM "+hiopsstore.LegacyTablePrefix+"package_items WHERE version_id=$1", project); err != nil {
		return err
	}
	return insertKittingItems(ctx, tx, project, items)
}

func storeResolvedKitting(ctx context.Context, tx *sql.Tx, project string, meta object, items []object) error {
	inserted, err := tx.ExecContext(ctx, "INSERT INTO "+hiopsstore.LegacyTablePrefix+"package_versions(id,metadata) VALUES($1,$2) ON CONFLICT(id) DO NOTHING", project, document(meta))
	if err != nil {
		return err
	}
	count, err := inserted.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ruleArgumentError("部署工程已解析，保留已有制品和执行状态")
	}
	return insertKittingItems(ctx, tx, project, items)
}

func kittingBad(message string) result {
	return result{Code: "201", Message: message}
}
