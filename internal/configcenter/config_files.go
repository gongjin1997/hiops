package configcenter

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

const MaxAppConfigBytes = 4 << 20

const ConfigPrefix = httpx.LegacyPrefix + "/system/api/appcfg/"
const SecretPath = httpx.LegacyPrefix + "/system/api/usermanager/set_api_secret"
const CreditPath = httpx.LegacyPrefix + "/system/api/credit"
const ConfigSchema = `CREATE TABLE ` + store.LegacyTablePrefix + `config_file(id text PRIMARY KEY,appid text NOT NULL,group_name text NOT NULL,file_name text NOT NULL,description text,current_version integer NOT NULL,created_by text,updated_by text,created_at timestamptz NOT NULL DEFAULT now(),updated_at timestamptz NOT NULL DEFAULT now(),UNIQUE(appid,group_name,file_name));
CREATE TABLE ` + store.LegacyTablePrefix + `config_revision(file_id text NOT NULL REFERENCES ` + store.LegacyTablePrefix + `config_file(id) ON DELETE CASCADE,revision integer NOT NULL,contents bytea NOT NULL,created_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(file_id,revision));
CREATE INDEX ` + store.LegacyTablePrefix + `config_file_app ON ` + store.LegacyTablePrefix + `config_file(appid,created_at DESC,id);
CREATE TABLE ` + store.LegacyTablePrefix + `config_client(user_id text PRIMARY KEY,api_secret bytea NOT NULL);
CREATE TABLE ` + store.LegacyTablePrefix + `config_credit(digest text PRIMARY KEY,user_id text NOT NULL REFERENCES ` + store.LegacyTablePrefix + `config_client(user_id) ON DELETE CASCADE,appid text NOT NULL,group_name text NOT NULL,expires_at timestamptz NOT NULL);
CREATE INDEX ` + store.LegacyTablePrefix + `config_credit_expiry ON ` + store.LegacyTablePrefix + `config_credit(expires_at);`

type systemConfigService struct {
	db        *sql.DB
	authorize httpx.PortalAuthorize
	configKey string
}

func RegisterSystemConfig(mux *http.ServeMux, db *sql.DB, authorize httpx.PortalAuthorize, configKey string) {
	s := systemConfigService{db: db, authorize: authorize, configKey: configKey}
	s.registerConfigFiles(mux)
	for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
		mux.HandleFunc(method+" "+DictionaryPath, s.dictionary)
	}
}

type configError string

func (e configError) Error() string { return string(e) }
func configMsg(err error) string {
	var problem configError
	if errors.As(err, &problem) {
		return string(problem)
	}
	var pg *pq.Error
	if errors.As(err, &pg) && pg.Code == "23505" {
		return "该组已存在同名配置文件"
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "对应数据不存在"
	}
	if errors.Is(err, objectstore.ErrCredentialKey) {
		return "配置密钥无效"
	}
	return "配置操作失败"
}
func configRandom(n int) (string, error) {
	raw := make([]byte, n)
	_, err := rand.Read(raw)
	return hex.EncodeToString(raw), err
}
func digest(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])
}
func (s systemConfigService) registerConfigFiles(mux *http.ServeMux) {
	for _, op := range []struct {
		method, path string
		admin        bool
		fn           func(*sql.Tx, *http.Request, httpx.PortalViewer, httpx.JSONMap) (any, error)
	}{
		{"GET", ConfigPrefix + "queryAppConfig", true, s.queryConfigFiles}, {"POST", ConfigPrefix + "manAppConfig", true, s.saveConfigFile},
		{"POST", ConfigPrefix + "delAppConfig", true, s.deleteConfigFiles}, {"POST", SecretPath, false, s.rotateClientSecret},
		{"POST", CreditPath, false, s.issueConfigCredit}, {"POST", ConfigPrefix + "fetchConfig", false, s.fetchConfig},
	} {
		mux.HandleFunc(op.method+" "+op.path, func(w http.ResponseWriter, r *http.Request) {
			v, ok := s.authorize(w, r, false)
			if !ok {
				return
			}
			if (op.admin && v.Role != "admin") || (!op.admin && v.Role == "viewer") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(403)
				_ = json.NewEncoder(w).Encode(httpx.SystemFailure("需要相应环境的配置权限"))
				return
			}
			in := httpx.JSONMap{}
			if r.Method == "POST" {
				d := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxAppConfigBytes))
				if err := d.Decode(&in); err != nil {
					httpx.SystemResult(w, httpx.JSONMap{"code": "201", "status": "1001", "message": "请求体格式无效"}, nil)
					return
				}
			}
			read := op.method == "GET"
			opts := &sql.TxOptions{ReadOnly: read}
			if read {
				opts.Isolation = sql.LevelRepeatableRead
			}
			tx, err := s.db.BeginTx(r.Context(), opts)
			var out any
			if err == nil {
				defer tx.Rollback()
				out, err = op.fn(tx, r, v, in)
				if err == nil {
					err = tx.Commit()
				}
			}
			if err != nil {
				httpx.SystemResult(w, httpx.JSONMap{"code": "201", "status": "1001", "message": configMsg(err)}, nil)
				return
			}
			if op.path == ConfigPrefix+"fetchConfig" {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				_, _ = w.Write([]byte(out.(string)))
				return
			}
			httpx.SystemResult(w, out, nil)
		})
	}
}

const configMeta = `jsonb_build_object('confId',f.id,'appId',f.appid,'groupName',f.group_name,'fileName',f.file_name,'confDesc',coalesce(f.description,''),'currVersion','V'||f.current_version,
 'currVersionId',(SELECT v.version_id FROM ` + store.LegacyTablePrefix + `config_revision v WHERE v.file_id=f.id AND v.revision=f.current_version LIMIT 1),
 'createdBy',f.created_by,'lastUpdatedBy',f.updated_by,'createdDate',to_char(f.created_at,'YYYY-MM-DD HH24:MI:SS'),'lastUpdatedDate',to_char(f.updated_at,'YYYY-MM-DD HH24:MI:SS'),
 'files',(SELECT jsonb_agg(jsonb_build_object('fileVersion','V'||v.revision,'versionId',v.version_id,'createDate',to_char(v.created_at,'YYYY-MM-DD HH24:MI:SS')) ORDER BY v.revision) FROM ` + store.LegacyTablePrefix + `config_revision v WHERE v.file_id=f.id))`
const configFrom = ` FROM ` + store.LegacyTablePrefix + `config_file f JOIN ` + store.LegacyTablePrefix + `config_revision current ON current.file_id=f.id AND current.revision=f.current_version `

func (s systemConfigService) queryConfigFiles(tx *sql.Tx, r *http.Request, v httpx.PortalViewer, _ httpx.JSONMap) (any, error) {
	pg, ok := httpx.SystemPage(r, false)
	if !ok {
		return nil, configError("分页参数错误")
	}
	q := r.URL.Query()
	filters := map[string]string{"confId": q.Get("confId"), "groupName": q.Get("groupName"), "fileName": q.Get("fileName"), "confDesc": q.Get("confDesc")}
	page, err := ListAppConfigFiles(r.Context(), tx, v.App, s.configKey, filters, pg.Number, pg.Size, true)
	if err != nil {
		return nil, err
	}
	return httpx.SystemOK("", page), nil
}

// ListAppConfigFiles reads a page at the caller's environment snapshot.
// The original stack selector needs metadata; only accounts with the system
// configuration-content grant receive the current decrypted text.
func ListAppConfigFiles(ctx context.Context, tx *sql.Tx, app, key string, filters map[string]string, page, size int64, withText bool) (map[string]any, error) {
	if page < 1 || size < 1 || page > 2147483647 || size > 2147483647 {
		return nil, configError("分页参数错误")
	}
	args := []any{app}
	where := " WHERE f.appid=$1 AND f.file_kind='appcfg'"
	for i, item := range []struct{ column, key string }{{"f.id", "confId"}, {"f.group_name", "groupName"}, {"f.file_name", "fileName"}, {"coalesce(f.description,'')", "confDesc"}} {
		where += " AND position($" + strconv.Itoa(i+2) + " in " + item.column + ")>0"
		args = append(args, filters[item.key])
	}
	var total int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+store.LegacyTablePrefix+"config_file f"+where, args...).Scan(&total); err != nil {
		return nil, err
	}
	bodyColumn := "NULL::bytea, 'sealed'"
	if withText {
		bodyColumn = "current.contents, current.content_encoding"
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+configMeta+",f.id,"+bodyColumn+configFrom+where+" ORDER BY f.created_at DESC,f.group_name,f.id LIMIT $6 OFFSET $7", append(args, size, (page-1)*size)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []httpx.JSONMap{}
	for rows.Next() {
		var raw, content []byte
		var id, encoding string
		if err = rows.Scan(&raw, &id, &content, &encoding); err != nil {
			return nil, err
		}
		var item httpx.JSONMap
		if err = json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		if withText {
			item["currFileText"], err = DecodeConfigRevisionContent(id, encoding, content, key)
			if err != nil {
				return nil, err
			}
		}
		list = append(list, item)
	}
	return httpx.JSONMap{"pageNum": page, "pageSize": size, "total": total, "list": list}, rows.Err()
}

var fileBase = regexp.MustCompile(`^[\p{L}\p{N}_.-]+\.(yaml|yml|properties)$`)

func (s systemConfigService) saveConfigFile(tx *sql.Tx, r *http.Request, v httpx.PortalViewer, in httpx.JSONMap) (any, error) {
	ctx := r.Context()
	id, group, name, body, version := httpx.StringVal(in["confId"]), strings.TrimSpace(httpx.StringVal(in["groupName"])), httpx.StringVal(in["fileName"]), httpx.StringVal(in["currFileText"]), httpx.StringVal(in["currVersion"])
	if group == "" || utf8.RuneCountInString(group) > 30 || utf8.RuneCountInString(name) > 30 || !fileBase.MatchString(name) {
		return nil, configError("分组或文件名无效，仅支持 properties、yml 和 yaml")
	}
	if _, err := configProperties(name, body); err != nil {
		return nil, configError(err.Error())
	}
	var rev int
	var err error
	next := false
	if id == "" {
		id, err = configRandom(16)
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`config_file(id,appid,project_id,group_name,file_name,file_kind,description,current_version,created_by,updated_by) VALUES($1,$2,$3,$4,$5,'appcfg',$6,0,$7,$7)`, id, v.App, r.PathValue("project"), group, name, in["confDesc"], v.ID)
		if err != nil {
			return nil, err
		}
		next = true
	} else {
		var actual int
		var current []byte
		err = tx.QueryRowContext(ctx, "SELECT f.current_version,current.contents"+configFrom+" WHERE f.id=$1 AND f.appid=$2 FOR UPDATE OF f", id, v.App).Scan(&actual, &current)
		if err != nil {
			return nil, err
		}
		n, e := strconv.Atoi(strings.TrimPrefix(version, "V"))
		if e != nil || n < 0 || version != "V"+strconv.Itoa(n) {
			return nil, configError("无效的配置版本")
		}
		rev = n
		if actual != rev {
			// The released rollback control submits the selected version without
			// file text. An editor submitting new text against an old revision is stale.
			if _, hasText := in["currFileText"]; hasText && in["currFileText"] != nil {
				return nil, configError("配置已被其他操作更新，请刷新后重试")
			}
			var exists bool
			err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+store.LegacyTablePrefix+"config_revision WHERE file_id=$1 AND revision=$2)", id, rev).Scan(&exists)
			if err != nil {
				return nil, err
			}
			if !exists {
				return nil, configError("无效的回退版本")
			}
		} else {
			prior, e := objectstore.OpenCredential(s.configKey, "config/"+id, current)
			if e != nil {
				return nil, e
			}
			if body != prior {
				err = tx.QueryRowContext(ctx, "SELECT max(revision)+1 FROM "+store.LegacyTablePrefix+"config_revision WHERE file_id=$1", id).Scan(&rev)
				if err != nil {
					return nil, err
				}
				next = true
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`config_file SET group_name=$3,file_name=$4,description=$5,current_version=$6,updated_by=$7,updated_at=now() WHERE id=$1 AND appid=$2`, id, v.App, group, name, in["confDesc"], rev, v.ID)
		if err != nil {
			return nil, err
		}
	}
	if next {
		blob, e := objectstore.SealCredential(s.configKey, "config/"+id, body)
		if e != nil {
			return nil, e
		}
		versionID := id + ":v" + strconv.Itoa(rev)
		if _, err = tx.ExecContext(ctx, "INSERT INTO "+store.LegacyTablePrefix+"config_revision(file_id,revision,version_id,contents,content_encoding,created_by) VALUES($1,$2,$3,$4,'sealed',$5)", id, rev, versionID, blob, v.ID); err != nil {
			return nil, err
		}
	}
	var item json.RawMessage
	if err = tx.QueryRowContext(ctx, "SELECT "+configMeta+" FROM "+store.LegacyTablePrefix+"config_file f WHERE f.id=$1", id).Scan(&item); err != nil {
		return nil, err
	}
	return httpx.SystemOK("ok", item), configAudit(ctx, tx, r, v, "save", id)
}
func configAudit(ctx context.Context, tx *sql.Tx, r *http.Request, v httpx.PortalViewer, action, target string) error {
	return audit.Record(ctx, tx, r.PathValue("project"), v.ID, "system.config."+action, target)
}
func (s systemConfigService) deleteConfigFiles(tx *sql.Tx, r *http.Request, v httpx.PortalViewer, in httpx.JSONMap) (any, error) {
	ids := []string{}
	if id := httpx.StringVal(in["confId"]); id != "" {
		ids = append(ids, id)
	}
	if list, ok := in["confIds"].([]any); ok {
		for _, val := range list {
			if id := httpx.StringVal(val); id != "" {
				ids = append(ids, id)
			}
		}
	}
	rows, err := tx.QueryContext(r.Context(), "DELETE FROM "+store.LegacyTablePrefix+"config_file WHERE appid=$1 AND id=ANY($2) RETURNING id", v.App, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	deleted := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		deleted = append(deleted, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(deleted) == 0 {
		return nil, configError("没有找到要删除的数据ID或无删除权限!")
	}
	return httpx.SystemOK("", deleted), configAudit(r.Context(), tx, r, v, "delete", strings.Join(deleted, ","))
}
func (s systemConfigService) rotateClientSecret(tx *sql.Tx, r *http.Request, v httpx.PortalViewer, in httpx.JSONMap) (any, error) {
	user := httpx.StringVal(in["userid"])
	if user != v.ID && user != v.Username {
		return nil, configError("只能配置自己的密钥")
	}
	mode := httpx.StringVal(in["option"])
	if mode != "clear" && mode != "reset" {
		return nil, configError("操作类型不合法")
	}
	ctx := r.Context()
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "config-client:"+v.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.LegacyTablePrefix+"config_client WHERE user_id=$1", v.ID); err != nil {
		return nil, err
	}
	var secret string
	if mode == "reset" {
		var err error
		secret, err = configRandom(32)
		if err != nil {
			return nil, err
		}
		raw, e := objectstore.SealCredential(s.configKey, "config-client/"+v.ID, secret)
		if e != nil {
			return nil, e
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO "+store.LegacyTablePrefix+"config_client(user_id,api_secret) VALUES($1,$2)", v.ID, raw); e != nil {
			return nil, e
		}
	}
	return httpx.SystemOK("ok", secret), configAudit(ctx, tx, r, v, "client."+mode, v.ID)
}
func (s systemConfigService) clientKey(tx *sql.Tx, r *http.Request, v httpx.PortalViewer) (string, error) {
	var raw []byte
	err := tx.QueryRowContext(r.Context(), "SELECT api_secret FROM "+store.LegacyTablePrefix+"config_client WHERE user_id=$1 FOR SHARE", v.ID).Scan(&raw)
	if err != nil {
		return "", configError("请先签发本人的配置读取密钥")
	}
	return objectstore.OpenCredential(s.configKey, "config-client/"+v.ID, raw)
}
func (s systemConfigService) issueConfigCredit(tx *sql.Tx, r *http.Request, v httpx.PortalViewer, in httpx.JSONMap) (any, error) {
	group, auth := httpx.StringVal(in["groupName"]), httpx.StringVal(in["authkey"])
	if group == "" || auth == "" {
		return nil, configError("参数异常")
	}
	key, err := s.clientKey(tx, r, v)
	if err != nil {
		return nil, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(auth)
	if err != nil {
		return nil, configError("配置读取签名无效")
	}
	timestamp, err := objectstore.OpenCredential(key, "credit/"+v.App+"/"+group, raw)
	if err != nil {
		return nil, configError("配置读取签名无效")
	}
	n, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || n < time.Now().Add(-time.Minute).UnixMilli() || n > time.Now().Add(time.Minute).UnixMilli() {
		return nil, configError("配置读取签名已过期")
	}
	token, err := configRandom(24)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(r.Context(), "DELETE FROM "+store.LegacyTablePrefix+"config_credit WHERE expires_at<=now()"); err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(r.Context(), `INSERT INTO `+store.LegacyTablePrefix+`config_credit(digest,user_id,appid,group_name,expires_at) VALUES($1,$2,$3,$4,now()+interval '20 seconds')`, digest(token), v.ID, v.App, group)
	return httpx.SystemOK("获取成功", token), err
}
func (s systemConfigService) fetchConfig(tx *sql.Tx, r *http.Request, v httpx.PortalViewer, in httpx.JSONMap) (any, error) {
	group := httpx.StringVal(in["groupName"])
	key, err := s.clientKey(tx, r, v)
	if err != nil {
		return nil, err
	}
	use, err := tx.ExecContext(r.Context(), `DELETE FROM `+store.LegacyTablePrefix+`config_credit WHERE digest=$1 AND user_id=$2 AND appid=$3 AND group_name=$4 AND expires_at>clock_timestamp()`, digest(r.Header.Get("token")), v.ID, v.App, group)
	if err != nil {
		return nil, err
	}
	n, err := use.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, configError("配置读取令牌已失效")
	}
	rows, err := tx.QueryContext(r.Context(), "SELECT f.id,f.file_name,current.contents,current.content_encoding"+configFrom+" WHERE f.appid=$1 AND f.group_name=$2 AND f.file_kind='appcfg' ORDER BY f.file_name,f.id", v.App, group)
	if err != nil {
		return nil, err
	}
	files := map[string]map[string]string{}
	for rows.Next() {
		var id, name, encoding string
		var raw []byte
		if err = rows.Scan(&id, &name, &raw, &encoding); err != nil {
			rows.Close()
			return nil, err
		}
		value, e := DecodeConfigRevisionContent(id, encoding, raw, s.configKey)
		if e != nil {
			rows.Close()
			return nil, e
		}
		files[name], e = configProperties(name, value)
		if e != nil {
			rows.Close()
			return nil, configError(e.Error())
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	properties := func(name string) map[string]string {
		for _, ext := range []string{".yml", ".yaml", ".properties"} {
			if vals, ok := files[name+ext]; ok {
				return vals
			}
		}
		return nil
	}
	base := properties("application")
	if base == nil {
		return "", nil
	}
	profiles := httpx.StringVal(in["activeEnvs"])
	if profiles == "" {
		profiles = base["spring.profiles.active"]
	}
	for _, profile := range strings.Split(profiles, ",") {
		for k, v := range properties("application-" + strings.TrimSpace(profile)) {
			base[k] = v
		}
	}
	body, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	sealed, err := objectstore.SealCredential(key, "config/"+v.App+"/"+group, string(body))
	return base64.RawURLEncoding.EncodeToString(sealed), err
}
