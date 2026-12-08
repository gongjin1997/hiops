package delivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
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

const versionDTO = "(metadata || jsonb_build_object('id',id))"
const itemDTO = "((metadata - '_middleImageCopy') || jsonb_build_object('id',id,'projectid',version_id))"

var versionKeys = append(strings.Fields("origid projectcode name byname version description status createdBy createdDate pathPrefix targetBucket operateType origVersion importType"), httpx.LegacyFieldJSONPathOnStore)
var itemKeys = strings.Fields("origpackid type tagInfo checksumSha256 checksumMd5 pathType origdirectory origpath currpath pathname version isorigpackexist iscurrpackexist ismidpackexist packcate schematar serviceName name taskid iszippack fullname mediumpath createdDate ruleVariable serialNumber log signatureFilepath imageType baseImageRepoUrl")

func packageMetadata(input object, keys []string) object {
	out := object{}
	for _, k := range keys {
		v := input[k]
		if v == nil || str(v) == "" {
			continue
		}
		if k == "createdDate" {
			out[k] = v
			continue
		}
		out[k] = str(v)
	}
	return out
}

func (s service) registerPackages(m *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	for _, op := range []struct {
		method, path string
		read         bool
		fn           foundationAction
	}{
		{"POST", "importdbjson", false, s.importPackage}, {"GET", "query", true, s.listPackageVersions},
		{"POST", "package-version", true, s.categoryVersions}, {"POST", "package-json", true, s.packageJSON},
		{"POST", "items-query", true, s.listPackageItems}, {"POST", "update", false, s.updatePackageVersion}, {"POST", "delete", false, s.deletePackageVersion},
	} {
		s.foundationRoute(m, wrap, op.method, "project/"+op.path, op.read, op.fn)
	}
	mount(m, wrap, ruleModel+"pacakge", []route{{"GET", "/query", false, s.modelPackages}, {"GET", "/statistatus", false, s.packageStatistics}, {"GET", "/checkstatus", false, s.packageStatistics}}, s, opts.Storage)
	registerPackageDefinitions(m, wrap, opts)
}
func (s service) importPackage(tx *sql.Tx, r *http.Request, in object) (object, error) {
	ctx := r.Context()
	list, ok := in["data"].([]any)
	if !ok {
		return nil, ruleArgumentError("json中data数据不存在！")
	}
	version := asObject(in["version"])
	if version == nil {
		return nil, ruleArgumentError("缺少版本记录")
	}
	meta := packageMetadata(version, versionKeys)
	if actor(r) != "" {
		meta["createdBy"] = actor(r)
	}
	if meta["createdDate"] == nil {
		meta["createdDate"] = time.Now().UnixMilli()
	}
	var id string
	if err := tx.QueryRowContext(ctx, "INSERT INTO "+store.LegacyTablePrefix+"package_versions(metadata) VALUES($1) RETURNING id", document(meta)).Scan(&id); err != nil {
		return nil, err
	}
	items := make([]object, 0, len(list))
	for _, item := range list {
		input := asObject(item)
		if input == nil {
			return nil, ruleArgumentError("制品条目格式错误")
		}
		row := packageMetadata(input, itemKeys)
		if str(row["type"]) == "docker-image" {
			if mid := str(row["mediumpath"]); mid != "" {
				row["origpath"] = mid
			}
		} else if curr := str(row["currpath"]); curr != "" {
			row["origpath"] = curr
		} else {
			delete(row, "origpath")
		}
		items = append(items, row)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`package_items(version_id,metadata,sequence_no)
 SELECT $1,item,position FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY v(item,position)`, id, document(items))
	return object{"id": id, "msg": "success！"}, err
}
func (s service) listPackageVersions(tx *sql.Tx, r *http.Request, in object) (object, error) {
	return queryPackageVersions(tx, r.Context(), in, true)
}
func queryPackageVersions(tx *sql.Tx, ctx context.Context, in object, paged bool) (object, error) {
	filters := packageMetadata(in, versionKeys)
	from := `FROM ` + store.LegacyTablePrefix + `package_versions WHERE metadata @> $1::jsonb AND ($2='' OR id=$2)`
	return packagePage(ctx, tx, in, versionDTO, from, "created DESC,id", []any{document(filters), str(in["id"])}, paged)
}
func (s service) categoryVersions(tx *sql.Tx, r *http.Request, in object) (object, error) {
	params := object{}
	if name := str(in["name"]); name != "" {
		categories, err := s.queryCategories(tx, r, in)
		if err != nil {
			return nil, err
		}
		rows := categories["data"].([]json.RawMessage)
		if len(rows) == 0 {
			return nil, ruleArgumentError("项目不存在！")
		}
		var cat object
		if err = json.Unmarshal(rows[0], &cat); err != nil {
			return nil, err
		}
		params["projectcode"] = cat["projectcode"]
	}
	return queryPackageVersions(tx, r.Context(), params, false)
}
func (s service) packageJSON(tx *sql.Tx, r *http.Request, in object) (object, error) {
	name, version := str(in["name"]), str(in["version"])
	var tags []string
	switch raw := in["tagInfos"].(type) {
	case []any:
		tags = []string{}
		for _, v := range raw {
			tags = append(tags, str(v))
		}
	case string:
		if raw != "" && json.Unmarshal([]byte(raw), &tags) != nil {
			return nil, ruleArgumentError("tagInfos 格式错误")
		}
	case nil:
	default:
		return nil, ruleArgumentError("tagInfos 格式错误")
	}
	params := object{}
	if name != "" || version != "" || tags != nil {
		var id string
		err := tx.QueryRowContext(r.Context(), `SELECT id FROM `+store.LegacyTablePrefix+`package_versions WHERE ($1='' OR metadata->>'name'=$1) AND ($2='' OR metadata->>'version'=$2) ORDER BY created DESC,id LIMIT 1`, name, version).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ruleArgumentError("项目版本不存在！")
		}
		if err != nil {
			return nil, err
		}
		params["projectid"] = id
	}
	return queryPackageItems(tx, r.Context(), params, tags, false, false)
}
func (s service) listPackageItems(tx *sql.Tx, r *http.Request, in object) (object, error) {
	return queryPackageItems(tx, r.Context(), in, nil, true, false)
}
func queryPackageItems(tx *sql.Tx, ctx context.Context, in object, tags []string, paged, model bool) (object, error) {
	selector := packageMetadata(in, itemKeys)
	if c := str(selector["packcate"]); c != "" {
		selector["packcate"] = strings.TrimSpace(c)
	}
	tagsJSON := "null"
	if tags != nil {
		tagsJSON = document(tags)
	}
	project := str(in["projectid"])
	if project == "" {
		project = str(in["projectId"])
	}
	from := `FROM ` + store.LegacyTablePrefix + `package_items WHERE metadata @> $1::jsonb AND ($2='' OR id=$2) AND ($3='' OR version_id=$3)
 AND ($4='' OR concat(metadata->>'origpath',',',metadata->>'currpath') ~ $4)
 AND ($5::jsonb='null'::jsonb OR $5::jsonb ? (metadata->>'packcate'))`
	order := "metadata->>'serialNumber' DESC NULLS LAST,sequence_no DESC,id"
	fields := itemDTO
	if model {
		order = "id DESC"
	}
	return packagePage(ctx, tx, in, fields, from, order, []any{document(selector), str(in["id"]), project, str(in["fileName"]), tagsJSON}, paged)
}
func packagePage(ctx context.Context, tx *sql.Tx, in object, fields, from, order string, args []any, paged bool) (object, error) {
	query := "SELECT " + fields + " " + from + " ORDER BY " + order
	out := object{}
	if paged {
		var total int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) "+from, args...).Scan(&total); err != nil {
			return nil, err
		}
		page, _ := strconv.ParseInt(str(in["pageNum"]), 10, 32)
		size, _ := strconv.ParseInt(str(in["pageSize"]), 10, 32)
		if page < 1 {
			page = 1
		}
		if size < 1 {
			size = 15
		}
		query += " LIMIT $" + strconv.Itoa(len(args)+1) + " OFFSET $" + strconv.Itoa(len(args)+2)
		args = append(args, size, (page-1)*size)
		out["pageInfo"] = object{"pageNum": page, "pageSize": size, "total": total, "totalPage": (total + size - 1) / size}
	}
	rows, err := foundationRows(ctx, tx, query, args...)
	out["data"] = rows
	return out, err
}
func (s service) updatePackageVersion(tx *sql.Tx, r *http.Request, in object) (object, error) {
	ctx := r.Context()
	id := str(in["id"])
	ver := str(in["version"])
	if id == "" || len(ver) > 32 || ver == "" || !packageFileVersion.MatchString(ver) || utf8.RuneCountInString(str(in["description"])) > 256 || utf8.RuneCountInString(str(in["byname"])) > 128 {
		return nil, ruleArgumentError("版本编号、版本号或说明无效")
	}
	var prior string
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(metadata->>'pathPrefix','') FROM "+store.LegacyTablePrefix+"package_versions WHERE id=$1 FOR UPDATE", id).Scan(&prior); err != nil {
		return nil, err
	}
	meta := packageMetadata(in, versionKeys)
	if v, present := in["pathPrefix"]; present {
		prefix := strings.Trim(str(v), "/")
		if len(prefix) > 512 || prefix != "" && (!validTemplatePath(prefix) || path.Clean(prefix) != prefix) {
			return nil, ruleArgumentError("路径前缀无效")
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
				return nil, ruleArgumentError("此版本正在处理制品，完成后可修改路径")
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
	_, err := tx.ExecContext(ctx, "UPDATE "+store.LegacyTablePrefix+"package_versions SET metadata=metadata||$2::jsonb WHERE id=$1", id, document(meta))
	return object{"id": id}, err
}
func (s service) deletePackageVersion(tx *sql.Tx, r *http.Request, in object) (object, error) {
	id := str(in["id"])
	if id == "" {
		return nil, ruleArgumentError("项目版本id不能为空！")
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
		return nil, ruleArgumentError("此版本正在处理制品，完成后可删除")
	}
	_, err = tx.ExecContext(r.Context(), "DELETE FROM "+store.LegacyTablePrefix+"package_versions WHERE id=$1", id)
	return object{"id": id, "msg": "delete sucess."}, err
}
func (s service) modelPackages(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	in := object{}
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			in[k] = v[0]
		}
	}
	for _, k := range []string{"pageNum", "pageSize"} {
		val, err := strconv.ParseInt(str(in[k]), 10, 32)
		if err != nil || val <= 0 {
			return bad("分页参数无效"), nil
		}
	}
	res, err := queryPackageItems(tx, r.Context(), in, nil, true, true)
	if err != nil {
		return dbError(), err
	}
	page := res["pageInfo"].(object)
	page["list"] = res["data"]
	return success(page), nil
}
func (s service) packageStatistics(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	field := "iscurrpackexist"
	if strings.HasSuffix(r.URL.Path, "/checkstatus") {
		field = "isorigpackexist"
	}
	rows, err := foundationRows(r.Context(), tx, `SELECT jsonb_build_object('total',count(*),'unexist',count(*) FILTER(WHERE state='0'),'exist',count(*) FILTER(WHERE state='1'),
 'moving',count(*) FILTER(WHERE state='2'),'waiting',count(*) FILTER(WHERE state='3'),'uncheck',count(*) FILTER(WHERE state NOT IN ('0','1','2','3')),
 'noPackcate',count(*) FILTER(WHERE cat='-1')) FROM (SELECT coalesce(metadata->>$2,'') AS state,metadata->>'packcate' cat FROM `+store.LegacyTablePrefix+`package_items WHERE ($1='' OR version_id=$1)) items`, r.URL.Query().Get("projectId"), field)
	if err != nil {
		return dbError(), err
	}
	return success(rows[0]), nil
}
