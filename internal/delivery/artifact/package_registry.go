package artifact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const PackageSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `package_versions(
 id text PRIMARY KEY DEFAULT replace(gen_random_uuid()::text,'-',''), metadata jsonb NOT NULL CHECK(jsonb_typeof(metadata)='object'),
 created timestamptz NOT NULL DEFAULT now());
CREATE INDEX ` + store.LegacyTablePrefix + `package_version_key ON ` + store.LegacyTablePrefix + `package_versions((metadata->>'name'),(metadata->>'version'),created DESC);
CREATE INDEX ` + store.LegacyTablePrefix + `package_version_category ON ` + store.LegacyTablePrefix + `package_versions((metadata->>'projectcode'),created DESC);
CREATE TABLE ` + store.LegacyTablePrefix + `package_items(
 id text PRIMARY KEY DEFAULT replace(gen_random_uuid()::text,'-',''), version_id text NOT NULL REFERENCES ` + store.LegacyTablePrefix + `package_versions(id) ON DELETE CASCADE,
 metadata jsonb NOT NULL CHECK(jsonb_typeof(metadata)='object'), sequence_no bigint NOT NULL);
CREATE INDEX ` + store.LegacyTablePrefix + `package_items_version ON ` + store.LegacyTablePrefix + `package_items(version_id,sequence_no DESC);`

// PackageWorkSchema defines the package worker queue table referenced by both
// package registry guards and kitting work processors.
const PackageWorkSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `package_work (
 item text NOT NULL REFERENCES ` + store.LegacyTablePrefix + `package_items(id) ON DELETE CASCADE,
 field text NOT NULL CHECK(field IN ('isorigpackexist','iscurrpackexist','ismidpackexist')),
 kind text NOT NULL CHECK(kind IN ('check','copy')), source_path text NOT NULL,target_path text NOT NULL DEFAULT '',
 created timestamptz NOT NULL DEFAULT now(), claim text, expires timestamptz, PRIMARY KEY(item,field));
CREATE INDEX ` + store.LegacyTablePrefix + `package_work_ready ON ` + store.LegacyTablePrefix + `package_work(created,item);`

const versionDTO = "(metadata || jsonb_build_object('id',id))"
const itemDTO = "((metadata - '_middleImageCopy') || jsonb_build_object('id',id,'projectid',version_id))"

var versionKeys = append(strings.Fields("origid projectcode name byname version description status createdBy createdDate pathPrefix targetBucket operateType origVersion importType"), httpx.LegacyFieldJSONPathOnStore)
var itemKeys = strings.Fields("origpackid type tagInfo checksumSha256 checksumMd5 pathType origdirectory origpath currpath pathname version isorigpackexist iscurrpackexist ismidpackexist packcate schematar serviceName name taskid iszippack fullname mediumpath createdDate ruleVariable serialNumber log signatureFilepath imageType baseImageRepoUrl")

func packageMetadata(input wire.Object, keys []string) wire.Object {
	out := wire.Object{}
	for _, k := range keys {
		v := input[k]
		if v == nil || wire.Str(v) == "" {
			continue
		}
		if k == "createdDate" {
			out[k] = v
			continue
		}
		out[k] = wire.Str(v)
	}
	return out
}

func RegisterPackages(m *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	for _, op := range []struct {
		method, path string
		read         bool
		fn           wire.FoundationAction
	}{
		{"POST", "importdbjson", false, s.importPackage}, {"GET", "query", true, s.listPackageVersions},
		{"POST", "package-version", true, s.categoryVersions}, {"POST", "package-json", true, s.packageJSON},
		{"POST", "items-query", true, s.listPackageItems}, {"POST", "update", false, s.updatePackageVersion}, {"POST", "delete", false, s.deletePackageVersion},
	} {
		s.FoundationRoute(m, wrap, op.method, "project/"+op.path, op.read, op.fn)
	}
	wire.Mount(m, wrap, wire.RuleModelPrefix+"pacakge", []wire.Route{
		{Method: "GET", Suffix: "/query", Body: false, Invoke: s.modelPackages},
		{Method: "GET", Suffix: "/statistatus", Body: false, Invoke: s.packageStatistics},
		{Method: "GET", Suffix: "/checkstatus", Body: false, Invoke: s.packageStatistics},
	}, base, opts.Storage)
	registerPackageDefinitions(m, wrap, opts)
}

func (s service) importPackage(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	ctx := r.Context()
	list, ok := in["data"].([]any)
	if !ok {
		return nil, wire.RuleArgumentError("json中data数据不存在！")
	}
	version := wire.AsObject(in["version"])
	if version == nil {
		return nil, wire.RuleArgumentError("缺少版本记录")
	}
	meta := packageMetadata(version, versionKeys)
	if wire.Actor(r) != "" {
		meta["createdBy"] = wire.Actor(r)
	}
	if meta["createdDate"] == nil {
		meta["createdDate"] = time.Now().UnixMilli()
	}
	var id string
	if err := tx.QueryRowContext(ctx, "INSERT INTO "+store.LegacyTablePrefix+"package_versions(metadata) VALUES($1) RETURNING id", wire.Document(meta)).Scan(&id); err != nil {
		return nil, err
	}
	items := make([]wire.Object, 0, len(list))
	for _, item := range list {
		input := wire.AsObject(item)
		if input == nil {
			return nil, wire.RuleArgumentError("制品条目格式错误")
		}
		row := packageMetadata(input, itemKeys)
		if wire.Str(row["type"]) == "docker-image" {
			if mid := wire.Str(row["mediumpath"]); mid != "" {
				row["origpath"] = mid
			}
		} else if curr := wire.Str(row["currpath"]); curr != "" {
			row["origpath"] = curr
		} else {
			delete(row, "origpath")
		}
		items = append(items, row)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`package_items(version_id,metadata,sequence_no)
 SELECT $1,item,position FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY v(item,position)`, id, wire.Document(items))
	return wire.Object{"id": id, "msg": "success！"}, err
}

func (s service) listPackageVersions(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	return queryPackageVersions(tx, r.Context(), in, true)
}

func queryPackageVersions(tx *sql.Tx, ctx context.Context, in wire.Object, paged bool) (wire.Object, error) {
	filters := packageMetadata(in, versionKeys)
	from := `FROM ` + store.LegacyTablePrefix + `package_versions WHERE metadata @> $1::jsonb AND ($2='' OR id=$2)`
	return packagePage(ctx, tx, in, versionDTO, from, "created DESC,id", []any{wire.Document(filters), wire.Str(in["id"])}, paged)
}

func (s service) categoryVersions(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	params := wire.Object{}
	if name := wire.Str(in["name"]); name != "" {
		categories, err := s.queryCategories(tx, r, in)
		if err != nil {
			return nil, err
		}
		rows := categories["data"].([]json.RawMessage)
		if len(rows) == 0 {
			return nil, wire.RuleArgumentError("项目不存在！")
		}
		var cat wire.Object
		if err = json.Unmarshal(rows[0], &cat); err != nil {
			return nil, err
		}
		params["projectcode"] = cat["projectcode"]
	}
	return queryPackageVersions(tx, r.Context(), params, false)
}

func (s service) packageJSON(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	name, version := wire.Str(in["name"]), wire.Str(in["version"])
	var tags []string
	switch raw := in["tagInfos"].(type) {
	case []any:
		tags = []string{}
		for _, v := range raw {
			tags = append(tags, wire.Str(v))
		}
	case string:
		if raw != "" && json.Unmarshal([]byte(raw), &tags) != nil {
			return nil, wire.RuleArgumentError("tagInfos 格式错误")
		}
	case nil:
	default:
		return nil, wire.RuleArgumentError("tagInfos 格式错误")
	}
	params := wire.Object{}
	if name != "" || version != "" || tags != nil {
		var id string
		err := tx.QueryRowContext(r.Context(), `SELECT id FROM `+store.LegacyTablePrefix+`package_versions WHERE ($1='' OR metadata->>'name'=$1) AND ($2='' OR metadata->>'version'=$2) ORDER BY created DESC,id LIMIT 1`, name, version).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wire.RuleArgumentError("项目版本不存在！")
		}
		if err != nil {
			return nil, err
		}
		params["projectid"] = id
	}
	return queryPackageItems(tx, r.Context(), params, tags, false, false)
}

func (s service) listPackageItems(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	return queryPackageItems(tx, r.Context(), in, nil, true, false)
}

func queryPackageItems(tx *sql.Tx, ctx context.Context, in wire.Object, tags []string, paged, model bool) (wire.Object, error) {
	selector := packageMetadata(in, itemKeys)
	if c := wire.Str(selector["packcate"]); c != "" {
		selector["packcate"] = strings.TrimSpace(c)
	}
	tagsJSON := "null"
	if tags != nil {
		tagsJSON = wire.Document(tags)
	}
	project := wire.Str(in["projectid"])
	if project == "" {
		project = wire.Str(in["projectId"])
	}
	from := `FROM ` + store.LegacyTablePrefix + `package_items WHERE metadata @> $1::jsonb AND ($2='' OR id=$2) AND ($3='' OR version_id=$3)
 AND ($4='' OR concat(metadata->>'origpath',',',metadata->>'currpath') ~ $4)
 AND ($5::jsonb='null'::jsonb OR $5::jsonb ? (metadata->>'packcate'))`
	order := "metadata->>'serialNumber' DESC NULLS LAST,sequence_no DESC,id"
	fields := itemDTO
	if model {
		order = "id DESC"
	}
	return packagePage(ctx, tx, in, fields, from, order, []any{wire.Document(selector), wire.Str(in["id"]), project, wire.Str(in["fileName"]), tagsJSON}, paged)
}

func packagePage(ctx context.Context, tx *sql.Tx, in wire.Object, fields, from, order string, args []any, paged bool) (wire.Object, error) {
	query := "SELECT " + fields + " " + from + " ORDER BY " + order
	out := wire.Object{}
	if paged {
		var total int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) "+from, args...).Scan(&total); err != nil {
			return nil, err
		}
		page, _ := strconv.ParseInt(wire.Str(in["pageNum"]), 10, 32)
		size, _ := strconv.ParseInt(wire.Str(in["pageSize"]), 10, 32)
		if page < 1 {
			page = 1
		}
		if size < 1 {
			size = 15
		}
		query += " LIMIT $" + strconv.Itoa(len(args)+1) + " OFFSET $" + strconv.Itoa(len(args)+2)
		args = append(args, size, (page-1)*size)
		out["pageInfo"] = wire.Object{"pageNum": page, "pageSize": size, "total": total, "totalPage": (total + size - 1) / size}
	}
	rows, err := wire.FoundationRows(ctx, tx, query, args...)
	out["data"] = rows
	return out, err
}

func (s service) updatePackageVersion(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	ctx := r.Context()
	id := wire.Str(in["id"])
	ver := wire.Str(in["version"])
	if id == "" || len(ver) > 32 || ver == "" || !packageFileVersion.MatchString(ver) || utf8.RuneCountInString(wire.Str(in["description"])) > 256 || utf8.RuneCountInString(wire.Str(in["byname"])) > 128 {
		return nil, wire.RuleArgumentError("版本编号、版本号或说明无效")
	}
	var prior string
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(metadata->>'pathPrefix','') FROM "+store.LegacyTablePrefix+"package_versions WHERE id=$1 FOR UPDATE", id).Scan(&prior); err != nil {
		return nil, err
	}
	meta := packageMetadata(in, versionKeys)
	if v, present := in["pathPrefix"]; present {
		prefix := strings.Trim(wire.Str(v), "/")
		if len(prefix) > 512 || prefix != "" && (!wire.ValidTemplatePath(prefix) || path.Clean(prefix) != prefix) {
			return nil, wire.RuleArgumentError("路径前缀无效")
		}
		if prefix != "" {
			prefix += "/"
		}
		meta["pathPrefix"] = prefix
		if prefix != prior {
			// Do not change the source of an artifact that an independent worker is checking or copying.
			var pending bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+store.LegacyTablePrefix+"package_items i JOIN "+store.LegacyTablePrefix+"package_work w ON w.item=i.id WHERE i.version_id=$1)", id).Scan(&pending); err != nil {
				return nil, err
			}
			if pending {
				return nil, wire.RuleArgumentError("此版本正在处理制品，完成后可修改路径")
			}
			_, err := tx.ExecContext(ctx, `WITH revised AS (SELECT id,CASE WHEN starts_with(coalesce(metadata->>'origpath',''),$2::text)
 THEN $3::text||substring(coalesce(metadata->>'origpath','') FROM char_length($2::text)+1) ELSE metadata->>'origpath' END AS new_path FROM `+store.LegacyTablePrefix+`package_items WHERE version_id=$1)
 UPDATE `+store.LegacyTablePrefix+`package_items i SET metadata=jsonb_strip_nulls(i.metadata||jsonb_build_object('origpath',revised.new_path,'isorigpackexist','-1','createdDate',$4::bigint)
 ||CASE WHEN i.metadata->>'packcate'='-1' THEN jsonb_build_object('currpath',revised.new_path,'iscurrpackexist','-1') ELSE '{}'::jsonb END) FROM revised WHERE revised.id=i.id`, id, prior, prefix, time.Now().UnixMilli())
			if err != nil {
				return nil, err
			}
		}
	}
	_, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"package_versions SET metadata=metadata||$2::jsonb WHERE id=$1", id, wire.Document(meta))
	return wire.Object{"id": id}, err
}

func (s service) deletePackageVersion(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	id := wire.Str(in["id"])
	if id == "" {
		return nil, wire.RuleArgumentError("项目版本id不能为空！")
	}
	var locked string
	err := tx.QueryRowContext(r.Context(), "SELECT id FROM "+store.LegacyTablePrefix+"package_versions WHERE id=$1 FOR UPDATE", id).Scan(&locked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var busy bool
	if err = tx.QueryRowContext(r.Context(), "SELECT EXISTS(SELECT 1 FROM "+store.LegacyTablePrefix+"package_items i JOIN "+store.LegacyTablePrefix+"package_work w ON w.item=i.id WHERE i.version_id=$1)", id).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, wire.RuleArgumentError("此版本正在处理制品，完成后可删除")
	}
	_, err = tx.ExecContext(r.Context(), "DELETE FROM "+store.LegacyTablePrefix+"package_versions WHERE id=$1", id)
	return wire.Object{"id": id, "msg": "delete sucess."}, err
}

func (s service) modelPackages(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	in := wire.Object{}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			in[k] = v[0]
		}
	}
	for _, k := range []string{"pageNum", "pageSize"} {
		val, err := strconv.ParseInt(wire.Str(in[k]), 10, 32)
		if err != nil || val <= 0 {
			return wire.Bad("分页参数无效"), nil
		}
	}
	res, err := queryPackageItems(tx, r.Context(), in, nil, true, true)
	if err != nil {
		return wire.DBError(), err
	}
	page := res["pageInfo"].(wire.Object)
	page["list"] = res["data"]
	return wire.Success(page), nil
}

func (s service) packageStatistics(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	field := "iscurrpackexist"
	if strings.HasSuffix(r.URL.Path, "/checkstatus") {
		field = "isorigpackexist"
	}
	rows, err := wire.FoundationRows(r.Context(), tx, `SELECT jsonb_build_object('total',count(*),'unexist',count(*) FILTER(WHERE state='0'),'exist',count(*) FILTER(WHERE state='1'),
 'moving',count(*) FILTER(WHERE state='2'),'waiting',count(*) FILTER(WHERE state='3'),'uncheck',count(*) FILTER(WHERE state NOT IN ('0','1','2','3')),
 'noPackcate',count(*) FILTER(WHERE cat='-1')) FROM (SELECT coalesce(metadata->>$2,'') AS state,metadata->>'packcate' cat FROM `+store.LegacyTablePrefix+`package_items WHERE ($1='' OR version_id=$1)) items`, r.URL.Query().Get("projectId"), field)
	if err != nil {
		return wire.DBError(), err
	}
	return wire.Success(rows[0]), nil
}
