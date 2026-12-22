package artifact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/objectstore"
	"hiops/internal/outbound"
	hiopsstore "hiops/internal/store"
)

const RepositorySchema = `CREATE TABLE ops_obsconfig_t(
 id text PRIMARY KEY,name text NOT NULL UNIQUE,host text NOT NULL,access_keyid bytea NOT NULL,secret_accesskey bytea NOT NULL,
 cache_path text NOT NULL,created_by text NOT NULL,created_date timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE ops_project_category_t (
 projectcode text PRIMARY KEY,name text NOT NULL UNIQUE,description text,image_repo text,image_orga text,status text,
 source_bucket text,target_bucket text,` + hiopsstore.BootstrapSourceStore + ` text REFERENCES ops_obsconfig_t(id),` + hiopsstore.BootstrapTargetStore + ` text REFERENCES ops_obsconfig_t(id),
 ruleset_family text NOT NULL DEFAULT 'foundation' CHECK(ruleset_family='foundation'),rulesetid text,
 created_by text,created_date timestamptz NOT NULL DEFAULT now(),
 FOREIGN KEY(ruleset_family,rulesetid) REFERENCES ` + hiopsstore.BootstrapTablePrefix + `path_ruleset(family,id)
);`

// RepositorySignatureBackfillSchema normalizes empty historical object-store
// signature_version values to explicit 'v2' and sets 'v2' as the column default (P3-05 audit 5.4 #1).
const RepositorySignatureBackfillSchema = `
UPDATE ops_obsconfig_t SET signature_version = 'v2' WHERE coalesce(trim(signature_version), '') = '';
ALTER TABLE ops_obsconfig_t ALTER COLUMN signature_version SET DEFAULT 'v2';
`

const storeProjection = `jsonb_build_object('id',id,'name',name,'host',host,'accessKeyId','********','secretAccesskey','********','cachePath',cache_path,'createdBy',created_by,'createdDate',(extract(epoch from created_date)*1000)::bigint)`
const storeProjectionProtocol = `jsonb_build_object('id',id,'name',name,'host',host,'accessKeyId','********','secretAccesskey','********','cachePath',cache_path,'signatureVersion',coalesce(nullif(trim(signature_version),''),'v2'),'region',coalesce(region,''),'createdBy',created_by,'createdDate',(extract(epoch from created_date)*1000)::bigint)`

var (
	repoName       = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	repoRegionExpr = regexp.MustCompile(`^[a-z0-9-]{0,64}$`)
)

func objectStoreRepoProtocolEnabled(ctx context.Context, db RepositoryReader) bool {
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name='delivery_object_stores' AND column_name='signature_version'
)`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func normalizeRepoSignatureVersion(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "v2", httpx.LegacyStoreType:
		return "v2", nil
	case "v4", "s3v4", "sigv4", "minio":
		return "v4", nil
	default:
		return "", wire.RuleArgumentError("对象存储签名版本仅支持 v4(S3 SigV4) 或 v2(SigV2)")
	}
}

func RegisterRepositories(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	s.FoundationRoute(mux, wrap, "POST", "obsconfig/query", true, s.queryStorage)
	for _, op := range []string{"save", "update", "delete"} {
		s.FoundationRoute(mux, wrap, "POST", "obsconfig/"+op, false, func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
			return s.writeStorage(tx, r, in, opts, op)
		})
	}
	s.FoundationRoute(mux, wrap, "GET", "project/category-query", true, s.queryCategories)
	for _, op := range []string{"save", "update", "delete"} {
		s.FoundationRoute(mux, wrap, "POST", "project/category-"+op, false, func(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
			return s.writeCategory(tx, r, in, op)
		})
	}
}

func (s service) queryStorage(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	proj := storeProjection
	if objectStoreRepoProtocolEnabled(r.Context(), tx) {
		proj = storeProjectionProtocol
	}
	return wire.FoundationList(tx, r, in, proj, "FROM delivery_object_stores", "created_date,id",
		[]wire.PreparationField{
			{Column: "id", Key: "id"}, {Column: "name", Key: "name"}, {Column: "host", Key: "host"},
			{Column: "created_by", Key: "createdBy"}, {Column: "cache_path", Key: "cachePath"},
		}, true)
}

func normalizeStorageHostWithProtocol(host, sigVersion string) (string, error) {
	// Installed configs can contain a DNS name. New local stores can also use
	// an explicit port. Credentials are for this one endpoint and never follow redirects.
	if !strings.Contains(host, "://") {
		host = "https://" + host
	}
	u, err := url.Parse(host)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", wire.RuleArgumentError("对象存储地址无效")
	}
	ip := net.ParseIP(u.Hostname())
	loopback := strings.EqualFold(u.Hostname(), "localhost") || (ip != nil && ip.IsLoopback())
	lanMinioHTTP := sigVersion == "v4" && u.Scheme == "http" && ip != nil && ip.IsPrivate()
	if u.Scheme != "https" && !(loopback && u.Scheme == "http") && !lanMinioHTTP {
		return "", wire.RuleArgumentError("对象存储连接需要HTTPS")
	}
	return u.Scheme + "://" + u.Host, nil
}

func (s service) writeStorage(tx *sql.Tx, r *http.Request, in wire.Object, opts wire.Options, op string) (wire.Object, error) {
	ctx := r.Context()
	id := wire.Str(in["id"])
	var err error
	if op == "delete" {
		if id == "" {
			return nil, wire.RuleArgumentError("缺少对象存储编号")
		}
		res, e := tx.ExecContext(ctx, "DELETE FROM delivery_object_stores WHERE id=$1", id)
		if e != nil {
			return nil, e
		}
		n, e := res.RowsAffected()
		if n == 0 {
			return nil, sql.ErrNoRows
		}
		return wire.Object{"msg": httpx.LegacyDeleteStoreSuccessMsg}, e
	}
	name, host := wire.Str(in["name"]), wire.Str(in["host"])
	reqPath, err := parseRequestedCachePath(in, op)
	if err != nil {
		return nil, err
	}
	if op == "save" && reqPath != "" {
		return nil, wire.RuleArgumentError(errManualCachePathCreate)
	}
	if !ruleChinese.MatchString(name) {
		return nil, wire.RuleArgumentError("对象存储名称无效")
	}
	sigVersion, err := normalizeRepoSignatureVersion(wire.Str(in["signatureVersion"]))
	if err != nil {
		return nil, err
	}
	region := strings.TrimSpace(wire.Str(in["region"]))
	if !repoRegionExpr.MatchString(region) {
		return nil, wire.RuleArgumentError("对象存储区域格式无效")
	}
	normalizedEndpoint, err := normalizeStorageHostWithProtocol(host, sigVersion)
	if err != nil {
		return nil, err
	}
	if err := outbound.CheckPurposeURLForSave(ctx, nil, outbound.Purpose{Name: "object-store", PlatformPurpose: "object_store"}, normalizedEndpoint); err != nil {
		return nil, wire.RuleArgumentError("对象存储地址未通过安全校验：" + err.Error())
	}
	var oldHost, oldCachePath string
	var access, secret []byte
	if op == "update" {
		err = tx.QueryRowContext(ctx, "SELECT host,cache_path,access_keyid,secret_accesskey FROM delivery_object_stores WHERE id=$1 FOR UPDATE", id).Scan(&oldHost, &oldCachePath, &access, &secret)
	} else {
		id, err = (artifactRules{family: "foundation"}).newID()
	}
	if err != nil {
		return nil, err
	}
	var path string
	if op == "update" {
		oldTrimmed := strings.TrimSpace(oldCachePath)
		if reqPath != "" && (oldTrimmed == "" || reqPath != oldTrimmed) {
			return nil, wire.RuleArgumentError(errManualCachePathUpdate)
		}
		if oldTrimmed != "" {
			// Preserve existing stored path so legacy registrations keep their
			// configured location without moving or deleting existing files.
			path = oldCachePath
		} else {
			path, err = DeriveObjectStoreCachePath(opts, s.ProjectID, id)
			if err != nil {
				return nil, err
			}
		}
	} else {
		path, err = DeriveObjectStoreCachePath(opts, s.ProjectID, id)
		if err != nil {
			return nil, err
		}
	}
	hostChanged := false
	if op == "update" {
		oldNorm, oldErr := normalizeStorageHostWithProtocol(oldHost, sigVersion)
		if oldErr != nil {
			oldNorm = strings.TrimRight(strings.TrimSpace(oldHost), "/")
		}
		hostChanged = strings.TrimRight(oldNorm, "/") != strings.TrimRight(normalizedEndpoint, "/")
	}
	for _, f := range []struct {
		name  string
		value *[]byte
	}{{"accessKeyId", &access}, {"secretAccesskey", &secret}} {
		value := wire.Str(in[f.name])
		if op == "update" && (value == wire.MaskedStorageKey || value == "") {
			if hostChanged {
				return nil, wire.RuleArgumentError("修改对象存储地址后必须重新填写访问凭据")
			}
			continue
		}
		if value == "" || value == wire.MaskedStorageKey || len(value) > 512 {
			return nil, wire.RuleArgumentError("对象存储访问凭据无效")
		}
		*f.value, err = keyring.SealCredential(opts.CredentialKey, id+"/"+f.name, value)
		if err != nil {
			return nil, wire.RuleArgumentError(err.Error())
		}
	}
	var raw json.RawMessage
	if objectStoreRepoProtocolEnabled(ctx, tx) {
		if op == "update" {
			err = tx.QueryRowContext(ctx, `UPDATE delivery_object_stores SET name=$2,host=$3,cache_path=$4,access_keyid=$5,secret_accesskey=$6,signature_version=$7,region=$8 WHERE id=$1 RETURNING `+storeProjectionProtocol, id, name, host, path, access, secret, sigVersion, region).Scan(&raw)
		} else {
			err = tx.QueryRowContext(ctx, `INSERT INTO delivery_object_stores(id,name,host,cache_path,access_keyid,secret_accesskey,created_by,signature_version,region) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING `+storeProjectionProtocol, id, name, host, path, access, secret, wire.Actor(r), sigVersion, region).Scan(&raw)
		}
	} else {
		if op == "update" {
			err = tx.QueryRowContext(ctx, `UPDATE delivery_object_stores SET name=$2,host=$3,cache_path=$4,access_keyid=$5,secret_accesskey=$6 WHERE id=$1 RETURNING `+storeProjection, id, name, host, path, access, secret).Scan(&raw)
		} else {
			err = tx.QueryRowContext(ctx, `INSERT INTO delivery_object_stores(id,name,host,cache_path,access_keyid,secret_accesskey,created_by) VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING `+storeProjection, id, name, host, path, access, secret, wire.Actor(r)).Scan(&raw)
		}
	}
	return wire.Object{"data": raw}, err
}

type StoredRepository struct {
	Store objectstore.ObjectStore
	Cache string
}

type RepositoryReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func LoadRepository(ctx context.Context, db RepositoryReader, key, id string) (StoredRepository, error) {
	var config StoredRepository
	var host, sigVer, region string
	var access, secret []byte
	var err error
	if objectStoreRepoProtocolEnabled(ctx, db) {
		err = db.QueryRowContext(ctx, "SELECT host,access_keyid,secret_accesskey,cache_path,coalesce(signature_version,''),coalesce(region,'') FROM delivery_object_stores WHERE id=$1", id).Scan(&host, &access, &secret, &config.Cache, &sigVer, &region)
	} else {
		err = db.QueryRowContext(ctx, "SELECT host,access_keyid,secret_accesskey,cache_path FROM delivery_object_stores WHERE id=$1", id).Scan(&host, &access, &secret, &config.Cache)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return config, wire.RuleArgumentError("对象存储配置不存在")
	}
	if err != nil {
		return config, err
	}
	if strings.TrimSpace(sigVer) == "" {
		sigVer = "v2"
	}
	config.Store.SignatureVersion = sigVer
	config.Store.Region = region
	config.Store.Endpoint, err = normalizeStorageHostWithProtocol(host, sigVer)
	if err != nil {
		return config, err
	}
	config.Store.AccessKey, err = keyring.OpenCredential(key, id+"/accessKeyId", access)
	if err != nil {
		return config, err
	}
	config.Store.SecretKey, err = keyring.OpenCredential(key, id+"/secretAccesskey", secret)
	return config, err
}

func InheritObjectStoreProtocol(dst *objectstore.ObjectStore, base objectstore.ObjectStore) {
	if dst.SignatureVersion == "" {
		dst.SignatureVersion = base.SignatureVersion
	}
	if dst.Region == "" {
		dst.Region = base.Region
	}
}

const categoryData = `jsonb_strip_nulls(jsonb_build_object('projectcode',c.projectcode,'name',c.name,'description',c.description,
 'imageRepo',c.image_repo,'imageOrga',c.image_orga,'status',c.status,'sourceBucket',c.source_bucket,'targetBucket',c.target_bucket,'` + httpx.LegacyFieldSourceStore + `',c.source_store,
 '` + httpx.LegacyFieldTargetStore + `',c.target_store,'rulesetid',c.rulesetid,'createdBy',c.created_by,'createdDate',(extract(epoch from c.created_date)*1000)::bigint,
 '` + httpx.LegacyFieldSourceStoreName + `',src.name,'` + httpx.LegacyFieldTargetStoreName + `',dst.name,'rulesetName',rules.name))`
const categorySource = `FROM delivery_project_categories c LEFT JOIN delivery_object_stores src ON src.id=c.source_store
 LEFT JOIN delivery_object_stores dst ON dst.id=c.target_store LEFT JOIN delivery_artifact_rulesets rules ON rules.id=c.rulesetid`

func (s service) queryCategories(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Object, error) {
	return wire.FoundationList(tx, r, in, categoryData, categorySource, "c.created_date DESC,c.projectcode", []wire.PreparationField{
		{Column: "c.projectcode", Key: "projectcode"}, {Column: "c.name", Key: "name"},
		{Column: "c.description", Key: "description"}, {Column: "c.image_repo", Key: "imageRepo"},
		{Column: "c.image_orga", Key: "imageOrga"}, {Column: "c.status", Key: "status"},
		{Column: "c.created_by", Key: "createdBy"}, {Column: "c.source_bucket", Key: "sourceBucket"},
		{Column: "c.target_bucket", Key: "targetBucket"},
		{Column: "c.source_store", Key: httpx.LegacyFieldSourceStore},
		{Column: "c.target_store", Key: httpx.LegacyFieldTargetStore},
		{Column: "c.rulesetid", Key: "rulesetid"},
	}, false)
}

func (s service) writeCategory(tx *sql.Tx, r *http.Request, in wire.Object, op string) (wire.Object, error) {
	ctx := r.Context()
	id := wire.Str(in["projectcode"])
	var err error
	if op == "delete" {
		if id == "" {
			return nil, wire.RuleArgumentError("缺少分类编号")
		}
		row, e := tx.ExecContext(ctx, "DELETE FROM delivery_project_categories WHERE projectcode=$1", id)
		if e != nil {
			return nil, e
		}
		n, e := row.RowsAffected()
		if n == 0 {
			return nil, sql.ErrNoRows
		}
		return wire.Object{"msg": "delete project category success"}, e
	}
	if !ruleChinese.MatchString(wire.Str(in["name"])) {
		return nil, wire.RuleArgumentError("制品分类名称无效")
	}
	for _, key := range []string{"imageRepo", "imageOrga", "sourceBucket", "targetBucket", httpx.LegacyFieldSourceStore, httpx.LegacyFieldTargetStore, "rulesetid"} {
		if !repoName.MatchString(wire.Str(in[key])) {
			return nil, wire.RuleArgumentError("制品分类字段无效：" + key)
		}
	}
	var query string
	if op == "update" {
		query = `UPDATE delivery_project_categories SET name=$2,description=$3,image_repo=$4,image_orga=$5,status=$6,source_bucket=$7,target_bucket=$8,source_store=$9,target_store=$10,rulesetid=$11 WHERE projectcode=$1`
	} else {
		id, err = (artifactRules{family: "foundation"}).newID()
		if err != nil {
			return nil, err
		}
		query = `INSERT INTO delivery_project_categories(projectcode,name,description,image_repo,image_orga,status,source_bucket,target_bucket,source_store,target_store,rulesetid,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`
	}
	args := []any{id, wire.Str(in["name"]), in["description"], in["imageRepo"], in["imageOrga"], in["status"], in["sourceBucket"], in["targetBucket"], in[httpx.LegacyFieldSourceStore], in[httpx.LegacyFieldTargetStore], in["rulesetid"]}
	if op == "save" {
		args = append(args, wire.Actor(r))
	}
	if _, err = tx.ExecContext(ctx, query, args...); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	err = tx.QueryRowContext(ctx, "SELECT "+categoryData+" "+categorySource+" WHERE c.projectcode=$1", id).Scan(&raw)
	return wire.Object{"data": raw}, err
}
