package delivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"hiops/internal/objectstore"
	hiopsstore "hiops/internal/store"
)

const RepositorySchema = `CREATE TABLE ops_obsconfig_t(
 id text PRIMARY KEY,name text NOT NULL UNIQUE,host text NOT NULL,access_keyid bytea NOT NULL,secret_accesskey bytea NOT NULL,
 cache_path text NOT NULL,created_by text NOT NULL,created_date timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE ops_project_category_t (
 projectcode text PRIMARY KEY,name text NOT NULL UNIQUE,description text,image_repo text,image_orga text,status text,
 source_bucket text,target_bucket text,` + hiopsstore.LegacyColSourceStore + ` text REFERENCES ops_obsconfig_t(id),` + hiopsstore.LegacyColTargetStore + ` text REFERENCES ops_obsconfig_t(id),
 ruleset_family text NOT NULL DEFAULT 'foundation' CHECK(ruleset_family='foundation'),rulesetid text,
 created_by text,created_date timestamptz NOT NULL DEFAULT now(),
 FOREIGN KEY(ruleset_family,rulesetid) REFERENCES ` + hiopsstore.LegacyTablePrefix + `path_ruleset(family,id)
);`
const maskedStorageKey = "********"
const storeProjection = `jsonb_build_object('id',id,'name',name,'host',host,'accessKeyId','********','secretAccesskey','********','cachePath',cache_path,'createdBy',created_by,'createdDate',(extract(epoch from created_date)*1000)::bigint)`
const storeProjectionProtocol = `jsonb_build_object('id',id,'name',name,'host',host,'accessKeyId','********','secretAccesskey','********','cachePath',cache_path,'signatureVersion',coalesce(signature_version,''),'region',coalesce(region,''),'createdBy',created_by,'createdDate',(extract(epoch from created_date)*1000)::bigint)`

var (
	repoName       = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	repoRegionExpr = regexp.MustCompile(`^[a-z0-9-]{0,64}$`)
)

func objectStoreRepoProtocolEnabled(ctx context.Context, db repositoryReader) bool {
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name='ops_obsconfig_t' AND column_name='signature_version'
)`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func normalizeRepoSignatureVersion(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "v2", "v4", httpx.LegacyStoreType, "s3v4", "sigv4", "minio":
		switch v {
		case httpx.LegacyStoreType:
			return "v2", nil
		case "s3v4", "sigv4", "minio":
			return "v4", nil
		default:
			return v, nil
		}
	default:
		return "", ruleArgumentError("对象存储签名版本仅支持 v4(S3 SigV4) 或 v2(SigV2)")
	}
}

func (s service) registerRepositories(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	s.foundationRoute(mux, wrap, "POST", "obsconfig/query", true, s.queryStorage)
	for _, op := range []string{"save", "update", "delete"} {
		s.foundationRoute(mux, wrap, "POST", "obsconfig/"+op, false, func(tx *sql.Tx, r *http.Request, in object) (object, error) {
			return s.writeStorage(tx, r, in, opts, op)
		})
	}
	s.foundationRoute(mux, wrap, "GET", "project/category-query", true, s.queryCategories)
	for _, op := range []string{"save", "update", "delete"} {
		s.foundationRoute(mux, wrap, "POST", "project/category-"+op, false, func(tx *sql.Tx, r *http.Request, in object) (object, error) { return s.writeCategory(tx, r, in, op) })
	}
}
func (s service) queryStorage(tx *sql.Tx, r *http.Request, in object) (object, error) {
	proj := storeProjection
	if objectStoreRepoProtocolEnabled(r.Context(), tx) {
		proj = storeProjectionProtocol
	}
	return foundationList(tx, r, in, proj, "FROM ops_obsconfig_t", "created_date,id", []preparationField{{"id", "id"}, {"name", "name"}, {"host", "host"}, {"created_by", "createdBy"}, {"cache_path", "cachePath"}}, true)
}

func normalizeStorageHost(host string) (string, error) {
	return normalizeStorageHostWithProtocol(host, "")
}

func normalizeStorageHostWithProtocol(host, sigVersion string) (string, error) {
	// Installed configs can contain a DNS name. New local stores can also use
	// an explicit port. Credentials are for this one endpoint and never follow redirects.
	if !strings.Contains(host, "://") {
		host = "https://" + host
	}
	u, err := url.Parse(host)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", ruleArgumentError("对象存储地址无效")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := strings.EqualFold(u.Hostname(), "localhost") || (ip != nil && ip.IsLoopback())
	lanMinioHTTP := sigVersion == "v4" && u.Scheme == "http" && ip != nil && ip.IsPrivate()
	if u.Scheme != "https" && !(loopback && u.Scheme == "http") && !lanMinioHTTP {
		return "", ruleArgumentError("对象存储连接需要HTTPS")
	}
	return u.Scheme + "://" + u.Host, nil
}
func (s service) writeStorage(tx *sql.Tx, r *http.Request, in object, opts Options, op string) (object, error) {
	ctx := r.Context()
	id := str(in["id"])
	var err error
	if op == "delete" {
		if id == "" {
			return nil, ruleArgumentError("缺少对象存储编号")
		}
		res, e := tx.ExecContext(ctx, "DELETE FROM ops_obsconfig_t WHERE id=$1", id)
		if e != nil {
			return nil, e
		}
		n, e := res.RowsAffected()
		if n == 0 {
			return nil, sql.ErrNoRows
		}
		return object{"msg": httpx.LegacyDeleteStoreSuccessMsg}, e
	}
	name, host, path := str(in["name"]), str(in["host"]), str(in["cachePath"])
	if !ruleChinese.MatchString(name) {
		return nil, ruleArgumentError("对象存储名称无效")
	}
	sigVersion, err := normalizeRepoSignatureVersion(str(in["signatureVersion"]))
	if err != nil {
		return nil, err
	}
	region := strings.TrimSpace(str(in["region"]))
	if !repoRegionExpr.MatchString(region) {
		return nil, ruleArgumentError("对象存储区域格式无效")
	}
	if _, err = normalizeStorageHostWithProtocol(host, sigVersion); err != nil {
		return nil, err
	}
	if path == "" {
		path = "/srv/salt/image/"
	}
	if utf8.RuneCountInString(path) > 512 {
		return nil, ruleArgumentError("缓存目录过长")
	}
	var access, secret []byte
	if op == "update" {
		err = tx.QueryRowContext(ctx, "SELECT access_keyid,secret_accesskey FROM ops_obsconfig_t WHERE id=$1 FOR UPDATE", id).Scan(&access, &secret)
	} else {
		id, err = (artifactRules{family: "foundation"}).newID()
	}
	if err != nil {
		return nil, err
	}
	for _, f := range []struct {
		name  string
		value *[]byte
	}{{"accessKeyId", &access}, {"secretAccesskey", &secret}} {
		value := str(in[f.name])
		if op == "update" && (value == maskedStorageKey || value == "") {
			continue
		}
		if value == "" || value == maskedStorageKey || len(value) > 512 {
			return nil, ruleArgumentError("对象存储访问凭据无效")
		}
		*f.value, err = objectstore.SealCredential(opts.CredentialKey, id+"/"+f.name, value)
		if err != nil {
			return nil, ruleArgumentError(err.Error())
		}
	}
	var raw json.RawMessage
	if objectStoreRepoProtocolEnabled(ctx, tx) {
		if op == "update" {
			err = tx.QueryRowContext(ctx, `UPDATE ops_obsconfig_t SET name=$2,host=$3,cache_path=$4,access_keyid=$5,secret_accesskey=$6,signature_version=$7,region=$8 WHERE id=$1 RETURNING `+storeProjectionProtocol, id, name, host, path, access, secret, sigVersion, region).Scan(&raw)
		} else {
			err = tx.QueryRowContext(ctx, `INSERT INTO ops_obsconfig_t(id,name,host,cache_path,access_keyid,secret_accesskey,created_by,signature_version,region) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING `+storeProjectionProtocol, id, name, host, path, access, secret, actor(r), sigVersion, region).Scan(&raw)
		}
	} else {
		if op == "update" {
			err = tx.QueryRowContext(ctx, `UPDATE ops_obsconfig_t SET name=$2,host=$3,cache_path=$4,access_keyid=$5,secret_accesskey=$6 WHERE id=$1 RETURNING `+storeProjection, id, name, host, path, access, secret).Scan(&raw)
		} else {
			err = tx.QueryRowContext(ctx, `INSERT INTO ops_obsconfig_t(id,name,host,cache_path,access_keyid,secret_accesskey,created_by) VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING `+storeProjection, id, name, host, path, access, secret, actor(r)).Scan(&raw)
		}
	}
	return object{"data": raw}, err
}

type storedRepository struct {
	store objectstore.ObjectStore
	cache string
}
type repositoryReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadRepository(ctx context.Context, db repositoryReader, key, id string) (storedRepository, error) {
	var config storedRepository
	var host, sigVer, region string
	var access, secret []byte
	var err error
	if objectStoreRepoProtocolEnabled(ctx, db) {
		err = db.QueryRowContext(ctx, "SELECT host,access_keyid,secret_accesskey,cache_path,coalesce(signature_version,''),coalesce(region,'') FROM ops_obsconfig_t WHERE id=$1", id).Scan(&host, &access, &secret, &config.cache, &sigVer, &region)
	} else {
		err = db.QueryRowContext(ctx, "SELECT host,access_keyid,secret_accesskey,cache_path FROM ops_obsconfig_t WHERE id=$1", id).Scan(&host, &access, &secret, &config.cache)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return config, ruleArgumentError("对象存储配置不存在")
	}
	if err != nil {
		return config, err
	}
	config.store.SignatureVersion = sigVer
	config.store.Region = region
	config.store.Endpoint, err = normalizeStorageHostWithProtocol(host, sigVer)
	if err != nil {
		return config, err
	}
	config.store.AccessKey, err = objectstore.OpenCredential(key, id+"/accessKeyId", access)
	if err != nil {
		return config, err
	}
	config.store.SecretKey, err = objectstore.OpenCredential(key, id+"/secretAccesskey", secret)
	return config, err
}

func inheritObjectStoreProtocol(dst *objectstore.ObjectStore, base objectstore.ObjectStore) {
	if dst.SignatureVersion == "" {
		dst.SignatureVersion = base.SignatureVersion
	}
	if dst.Region == "" {
		dst.Region = base.Region
	}
}

const categoryData = `jsonb_strip_nulls(jsonb_build_object('projectcode',c.projectcode,'name',c.name,'description',c.description,
 'imageRepo',c.image_repo,'imageOrga',c.image_orga,'status',c.status,'sourceBucket',c.source_bucket,'targetBucket',c.target_bucket,'` + httpx.LegacyFieldSourceStore + `',c.` + hiopsstore.LegacyColSourceStore + `,
 '` + httpx.LegacyFieldTargetStore + `',c.` + hiopsstore.LegacyColTargetStore + `,'rulesetid',c.rulesetid,'createdBy',c.created_by,'createdDate',(extract(epoch from c.created_date)*1000)::bigint,
 '` + httpx.LegacyFieldSourceStoreName + `',src.name,'` + httpx.LegacyFieldTargetStoreName + `',dst.name,'rulesetName',rules.name))`
const categorySource = `FROM ops_project_category_t c LEFT JOIN ops_obsconfig_t src ON src.id=c.` + hiopsstore.LegacyColSourceStore + `
 LEFT JOIN ops_obsconfig_t dst ON dst.id=c.` + hiopsstore.LegacyColTargetStore + ` LEFT JOIN ` + hiopsstore.LegacyTablePrefix + `path_ruleset rules ON rules.family=c.ruleset_family AND rules.id=c.rulesetid`

func (s service) queryCategories(tx *sql.Tx, r *http.Request, in object) (object, error) {
	return foundationList(tx, r, in, categoryData, categorySource, "c.created_date DESC,c.projectcode", []preparationField{{"c.projectcode", "projectcode"}, {"c.name", "name"}, {"c.description", "description"}, {"c.image_repo", "imageRepo"}, {"c.image_orga", "imageOrga"}, {"c.status", "status"}, {"c.created_by", "createdBy"}, {"c.source_bucket", "sourceBucket"}, {"c.target_bucket", "targetBucket"}, {"c." + hiopsstore.LegacyColSourceStore, httpx.LegacyFieldSourceStore}, {"c." + hiopsstore.LegacyColTargetStore, httpx.LegacyFieldTargetStore}, {"c.rulesetid", "rulesetid"}}, false)
}
func (s service) writeCategory(tx *sql.Tx, r *http.Request, in object, op string) (object, error) {
	ctx := r.Context()
	id := str(in["projectcode"])
	var err error
	if op == "delete" {
		if id == "" {
			return nil, ruleArgumentError("缺少分类编号")
		}
		row, e := tx.ExecContext(ctx, "DELETE FROM ops_project_category_t WHERE projectcode=$1", id)
		if e != nil {
			return nil, e
		}
		n, e := row.RowsAffected()
		if n == 0 {
			return nil, sql.ErrNoRows
		}
		return object{"msg": "delete project category sucess"}, e
	}
	if !ruleChinese.MatchString(str(in["name"])) {
		return nil, ruleArgumentError("制品分类名称无效")
	}
	for _, key := range []string{"imageRepo", "imageOrga", "sourceBucket", "targetBucket", httpx.LegacyFieldSourceStore, httpx.LegacyFieldTargetStore, "rulesetid"} {
		if !repoName.MatchString(str(in[key])) {
			return nil, ruleArgumentError("制品分类字段无效：" + key)
		}
	}
	var query string
	if op == "update" {
		query = `UPDATE ops_project_category_t SET name=$2,description=$3,image_repo=$4,image_orga=$5,status=$6,source_bucket=$7,target_bucket=$8,` + hiopsstore.LegacyColSourceStore + `=$9,` + hiopsstore.LegacyColTargetStore + `=$10,rulesetid=$11 WHERE projectcode=$1`
	} else {
		id, err = (artifactRules{family: "foundation"}).newID()
		if err != nil {
			return nil, err
		}
		query = `INSERT INTO ops_project_category_t(projectcode,name,description,image_repo,image_orga,status,source_bucket,target_bucket,` + hiopsstore.LegacyColSourceStore + `,` + hiopsstore.LegacyColTargetStore + `,rulesetid,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`
	}
	args := []any{id, str(in["name"]), in["description"], in["imageRepo"], in["imageOrga"], in["status"], in["sourceBucket"], in["targetBucket"], in[httpx.LegacyFieldSourceStore], in[httpx.LegacyFieldTargetStore], in["rulesetid"]}
	if op == "save" {
		args = append(args, actor(r))
	}
	if _, err = tx.ExecContext(ctx, query, args...); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	err = tx.QueryRowContext(ctx, "SELECT "+categoryData+" "+categorySource+" WHERE c.projectcode=$1", id).Scan(&raw)
	return object{"data": raw}, err
}
