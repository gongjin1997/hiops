package salt

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	auditpkg "hiops/internal/audit"
	cmdbhost "hiops/internal/cmdb/host"
	"hiops/internal/keyring"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

const MasterConfigPath = httpx.LegacyPrefix + "/system/api/saltMasterConfig"
const MasterConfigSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `master_configs(
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,endpoint text NOT NULL,address inet NOT NULL,username text NOT NULL,secret bytea NOT NULL,
 properties jsonb NOT NULL CHECK(jsonb_typeof(properties)='object'),state text NOT NULL DEFAULT 'fail',running text NOT NULL DEFAULT 'fail',
 revision bigint NOT NULL DEFAULT 1,creator text NOT NULL,updater text NOT NULL,created timestamptz NOT NULL DEFAULT now(),updated timestamptz NOT NULL DEFAULT now(),
 UNIQUE(endpoint,address));
CREATE INDEX ` + store.BootstrapTablePrefix + `master_address ON ` + store.BootstrapTablePrefix + `master_configs(address);`
const masterProjection = `properties||jsonb_build_object('id',id,'masterApi',endpoint,'masterIp',host(address),'username',username,'password','********','status',state,
 'runningStatus',running,'createdBy',creator,'lastUpdatedBy',updater,'createdDate',created,'lastUpdatedDate',updated)`

var masterUser = regexp.MustCompile(`^[A-Za-z0-9_-]{6,30}$`)

type saltService struct {
	db        *sql.DB
	authorize httpx.PortalAuthorize
	configKey string
}

func RegisterSalt(mux *http.ServeMux, db *sql.DB, authorize httpx.PortalAuthorize, configKey string) {
	s := saltService{db: db, authorize: authorize, configKey: configKey}
	s.registerMasters(mux)
	s.registerSaltBindings(mux)
	s.registerSaltFileRules(mux)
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
		return "该主控或规则记录已存在"
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "对应数据不存在"
	}
	if errors.Is(err, keyring.ErrCredentialKey) {
		return "配置密钥无效"
	}
	return "配置操作失败"
}

func configAudit(ctx context.Context, tx *sql.Tx, r *http.Request, v httpx.PortalViewer, action, target string) error {
	return auditpkg.Record(ctx, tx, r.PathValue("project"), v.ID, "system.config."+action, target)
}

type masterProbe struct {
	id, revision               int64
	endpoint, ip, user, module string
	v1                         bool
	secret                     []byte
}

func (s saltService) registerMasters(m *http.ServeMux) {
	for _, op := range []struct{ method, path string }{{"POST", "/search"}, {"POST", "/saveSaltMaster"}, {"POST", "/scanMaster"}, {"PUT", "/edit"}, {"DELETE", ""}} {
		m.HandleFunc(op.method+" "+MasterConfigPath+op.path, func(w http.ResponseWriter, r *http.Request) {
			v, ok := s.authorize(w, r, false)
			if !ok {
				return
			}
			if v.Role != "admin" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			in := httpx.JSONMap{}
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
			dec.UseNumber()
			if err := dec.Decode(&in); err != nil || in == nil {
				http.Error(w, "配置请求无效", 400)
				return
			}
			out, err := s.masterOperation(r, v, in, op.path)
			if err != nil {
				out = httpx.JSONMap{"code": "201", "status": "1001", "message": configMsg(err)}
			}
			httpx.SystemResult(w, out, nil)
		})
	}
}
func masterText(in httpx.JSONMap, key string) string {
	if v := in[key]; v != nil {
		return strings.TrimSpace(fmt.Sprint(v))
	}
	return ""
}
func masterEndpoint(value string) (string, error) {
	if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	u, e := url.Parse(value)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", configError("服务地址无效")
	}
	if strings.Contains(u.Path, "..") || strings.ContainsAny(u.Path, "\\\r\n") {
		return "", configError("服务地址无效")
	}
	if p := u.Port(); p != "" {
		port, e := strconv.Atoi(p)
		if e != nil || port < 1 || port > 65535 {
			return "", configError("服务端口无效")
		}
	}
	return strings.TrimSuffix(u.String(), "/"), nil
}
func masterPredicates(in httpx.JSONMap) (string, []any, error) {
	conditions := []string{"true"}
	var args []any
	for _, f := range []struct{ k, col string }{{"id", "id::text"}, {"masterIp", "host(address)"}, {"status", "state"}, {"enterprise", "properties->>'enterprise'"}, {"securityArea", "properties->>'securityArea'"}} {
		if v := masterText(in, f.k); v != "" {
			args = append(args, v)
			conditions = append(conditions, f.col+"=$"+strconv.Itoa(len(args)))
		}
	}
	if raw := in["ids"]; raw != nil {
		var list []string
		switch v := raw.(type) {
		case []any:
			for _, n := range v {
				list = append(list, fmt.Sprint(n))
			}
		case string:
			if strings.TrimSpace(v) != "" {
				list = strings.Split(v, ",")
			}
		default:
			return "", nil, configError("主节点编号无效")
		}
		if list != nil {
			ids := []int64{}
			for _, s := range list {
				n, e := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
				if e != nil || n < 1 {
					return "", nil, configError("主节点编号无效")
				}
				ids = append(ids, n)
			}
			args = append(args, pq.Array(ids))
			conditions = append(conditions, "id=ANY($"+strconv.Itoa(len(args))+")")
		}
	}
	return " FROM node_salt_masters WHERE " + strings.Join(conditions, " AND "), args, nil
}
func (s saltService) masterOperation(r *http.Request, v httpx.PortalViewer, in httpx.JSONMap, op string) (httpx.JSONMap, error) {
	if op == "/search" || op == "/scanMaster" {
		source, args, err := masterPredicates(in)
		if err != nil {
			return nil, err
		}
		if op == "/scanMaster" || masterText(in, "withoutScan") == "" || masterText(in, "withoutScan") == "0" {
			if err = s.probeMasters(r.Context(), v.Environment, source, args); err != nil {
				return nil, err
			}
		}
		if op == "/scanMaster" {
			return httpx.SystemOK("ok", nil), nil
		}
		page := httpx.SystemPaging{Number: 1, Size: 10}
		for _, item := range []struct {
			k string
			p *int64
		}{{"pageNum", &page.Number}, {"pageSize", &page.Size}} {
			if v := masterText(in, item.k); v != "" {
				n, e := strconv.ParseInt(v, 10, 32)
				if e != nil || n < 1 {
					return nil, configError("分页参数无效")
				}
				*item.p = n
			}
		}
		return httpx.SystemList(r.Context(), s.db, page, masterProjection, source, "id DESC", args...)
	}
	tx, e := s.db.BeginTx(r.Context(), nil)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	id := int64(httpx.IntVal(in["id"]))
	var out httpx.JSONMap
	if op == "" {
		if err := DeleteMasterTx(r.Context(), tx, id, v.ID); errors.Is(err, sql.ErrNoRows) {
			return nil, configError("删除对象不存在")
		} else if err != nil {
			return nil, err
		}
		out = httpx.SystemOK("删除成功", nil)
		out["id"] = id
	} else {
		var info json.RawMessage
		id, info, e = s.saveMaster(r, tx, v, in, id, op == "/edit")
		if e != nil {
			return nil, e
		}
		out = httpx.SystemOK("Success", info)
	}
	if e = configAudit(r.Context(), tx, r, v, "master."+r.Method, strconv.FormatInt(id, 10)); e != nil {
		return nil, e
	}
	return out, tx.Commit()
}
func (s saltService) saveMaster(r *http.Request, tx *sql.Tx, v httpx.PortalViewer, in httpx.JSONMap, id int64, edit bool) (int64, json.RawMessage, error) {
	ctx := r.Context()
	var oldAPI, oldIP, oldUser string
	var secret, raw []byte
	props := httpx.JSONMap{"authmodule": "pam"}
	state := "fail"
	if edit {
		err := tx.QueryRowContext(ctx, "SELECT endpoint,host(address),username,secret,properties,state FROM node_salt_masters WHERE id=$1 FOR UPDATE", id).Scan(&oldAPI, &oldIP, &oldUser, &secret, &raw, &state)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil, configError("主节点不存在")
		}
		if err != nil {
			return 0, nil, err
		}
		if err = json.Unmarshal(raw, &props); err != nil {
			return 0, nil, err
		}
	} else {
		if err := tx.QueryRowContext(ctx, "SELECT nextval(pg_get_serial_sequence('node_salt_masters','id'))").Scan(&id); err != nil {
			return 0, nil, err
		}
	}
	ip, api, user := masterText(in, "masterIp"), masterText(in, "masterApi"), masterText(in, "username")
	if ip == "" {
		ip = oldIP
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.IsUnspecified() || addr.IsMulticast() {
		return 0, nil, configError("主节点地址无效")
	}
	ip = addr.String()
	if api == "" {
		api = oldAPI
	}
	api, err = masterEndpoint(api)
	if err != nil {
		return 0, nil, err
	}
	if user == "" {
		user = oldUser
		if user == "" {
			user = "salt_api"
		}
	}
	if !masterUser.MatchString(user) {
		return 0, nil, configError("用户名须为6至30位英文、数字、下划线或短横线")
	}
	pass, _ := in["password"].(string)
	if pass != "" && pass != "********" {
		n := utf8.RuneCountInString(pass)
		if n < 6 || n > 30 {
			return 0, nil, configError("密码长度应该在6-30")
		}
		secret, err = keyring.SealCredential(s.configKey, keyring.SaltMasterOwner(v.Environment, id, ip, false), pass)
		if err != nil {
			return 0, nil, configError("需要安装实例凭据密钥")
		}
		delete(props, "source")
	} else if !edit || oldIP != ip || oldAPI != api || oldUser != user {
		return 0, nil, configError("登记或更换连接身份时需要提供密码")
	}
	for _, k := range []string{"authmodule", "filePath", "scriptPath", "masterFilePath", "sendFileUrl", "description", "enterprise", "securityArea", "minionScript"} {
		if val, ok := in[k]; ok {
			text, valid := val.(string)
			if !valid || utf8.RuneCountInString(text) > 2048 {
				return 0, nil, configError("配置字段格式或长度无效")
			}
			props[k] = text
		}
	}
	if masterText(props, "sendFileUrl") == "" || (edit && in["sendFileUrl"] == nil && masterText(props, "sendFileUrl") == oldAPI+httpx.LegacyPrefix+"/opsFile/api/fileManager/upLoadFile") {
		props["sendFileUrl"] = api + httpx.LegacyPrefix + "/opsFile/api/fileManager/upLoadFile"
	}
	encoded, e := json.Marshal(props)
	if e != nil {
		return 0, nil, e
	}
	var record json.RawMessage
	if edit {
		if oldIP != ip || oldAPI != api || oldUser != user || (pass != "" && pass != "********") {
			state = "fail"
		}
		e = tx.QueryRowContext(ctx, `UPDATE node_salt_masters SET endpoint=$2,address=$3,username=$4,secret=$5,properties=$6,state=$7,running=$7,revision=revision+1,updater=$8,updated=now() WHERE id=$1 RETURNING `+masterProjection, id, api, ip, user, secret, encoded, state, v.ID).Scan(&record)
	} else {
		e = tx.QueryRowContext(ctx, `INSERT INTO node_salt_masters(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE VALUES($1,$2,$3,$4,$5,$6,$7,$7) RETURNING `+masterProjection, id, api, ip, user, secret, encoded, v.ID).Scan(&record)
	}
	return id, record, e
}

// DeleteMasterTx locks the registration before taking a snapshot. Binding
// writers hold a shared lock on this row, so no new grant can slip in.
func DeleteMasterTx(ctx context.Context, tx *sql.Tx, masterID int64, actor string) error {
	var id int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM node_salt_masters WHERE id=$1 FOR UPDATE`, masterID).Scan(&id); err != nil {
		return err
	}
	// Unbinding keeps the allowed master list for later reuse. A deleted
	// registration must be removed even from those previously unbound hosts.
	rows, err := tx.QueryContext(ctx, `SELECT h.payload->>'appid', h.id FROM cmdb_instances h
 WHERE h.kind='cmdb_host_t' AND h.payload->>'appid' IS NOT NULL AND (
 h.payload->>'salt_master_id'=$1::bigint::text OR
 $1::bigint::text=ANY(regexp_split_to_array(btrim(coalesce(h.payload->>'pip','')),'\s*,\s*')) OR
 EXISTS (SELECT 1 FROM node_salt_minion_bindings b WHERE b.app_id=h.payload->>'appid' AND b.asset_id=h.id AND b.master_id=$1))
 ORDER BY 1,2 FOR UPDATE OF h`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	type binding struct{ app, asset string }
	var affected []binding
	for rows.Next() {
		var b binding
		if err = rows.Scan(&b.app, &b.asset); err != nil {
			return err
		}
		affected = append(affected, b)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM node_salt_masters WHERE id=$1`, id); err != nil {
		return err
	}
	for _, b := range affected {
		if err = cmdbhost.ClearDeletedSaltMasterTx(ctx, tx, b.app, b.asset, id, actor); err != nil {
			return err
		}
	}
	return nil
}

func (s saltService) probeMasters(ctx context.Context, environment string, source string, args []any) error {
	rows, e := s.db.QueryContext(ctx, "SELECT id,revision,endpoint,host(address),username,coalesce(properties->>'authmodule','pam'),coalesce(properties->>'source'='api_v1',false),secret"+source+" ORDER BY id", args...)
	if e != nil {
		return e
	}
	var records []masterProbe
	for rows.Next() {
		var x masterProbe
		if e = rows.Scan(&x.id, &x.revision, &x.endpoint, &x.ip, &x.user, &x.module, &x.v1, &x.secret); e != nil {
			rows.Close()
			return e
		}
		records = append(records, x)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, x := range records {
		if e := ctx.Err(); e != nil {
			return e
		}
		pass, e := keyring.OpenCredential(s.configKey, keyring.SaltMasterOwner(environment, x.id, x.ip, x.v1), x.secret)
		if e != nil || pass == "" {
			return configError("主节点凭据无法读取")
		}
		state := "fail"
		if masterOnline(ctx, x, pass) {
			state = "ok"
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		// An old response must never overwrite a replacement connection's status.
		_, e = s.db.ExecContext(ctx, "UPDATE node_salt_masters SET state=$3,running=$3 WHERE id=$1 AND revision=$2", x.id, x.revision, state)
		if e != nil {
			return e
		}
	}
	return nil
}

func saltMasterClient(endpoint string) *http.Client {
	return outbound.NewClient(nil, outbound.Purpose{
		Name:       "salt-master",
		Registered: []string{endpoint},
	}, 4*time.Second,
		outbound.WithUseLastResponse(),
		outbound.WithIdleConnTimeout(30*time.Second),
		outbound.WithMaxIdleConnsPerHost(2),
	)
}

func masterOnline(ctx context.Context, m masterProbe, password string) bool {
	data, _ := json.Marshal(map[string]string{"username": m.user, "password": password, "eauth": m.module})
	req, e := http.NewRequestWithContext(ctx, "POST", m.endpoint+"/login", bytes.NewReader(data))
	if e != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("requstIp", m.ip)
	res, e := saltMasterClient(m.endpoint).Do(req)
	if e != nil {
		return false
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	return res.StatusCode == 200
}
