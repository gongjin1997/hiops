package salt

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lib/pq"

	cmdbhost "hiops/internal/cmdb/host"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const SaltMinionBindingPath = MasterConfigPath + "/minionBindings"

// Rows are local to an environment schema. Each write creates a new grant
// identity so an old ticket cannot follow a change or a revoked/readded row.
const SaltMinionBindingSchema = `CREATE TABLE ` + store.BootstrapTablePrefix + `salt_minion_bindings (
 app_id text NOT NULL, asset_id text NOT NULL, host_name text NOT NULL, host_ip text NOT NULL,
 master_id bigint NOT NULL REFERENCES ` + store.BootstrapTablePrefix + `master_configs(id) ON DELETE CASCADE, minion_id text NOT NULL,
 grant_id uuid NOT NULL DEFAULT gen_random_uuid(), actor text NOT NULL, updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(app_id,asset_id), UNIQUE(app_id,master_id,minion_id), UNIQUE(grant_id));
CREATE INDEX ` + store.BootstrapTablePrefix + `salt_minion_bindings_master ON ` + store.BootstrapTablePrefix + `salt_minion_bindings(master_id);`

const MaxSaltTargets = 32

var saltIdentifier = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
var ErrSaltTargetAmbiguous = errors.New("主机的 Salt 绑定有歧义")

type SaltMaster struct {
	ID, Revision               int64
	endpoint, ip, user, module string
	credential                 []byte
	canonicalV1                bool
}

// NewSaltMaster builds a master binding from its registered fields. Production
// code loads bindings with SaltTargets; this constructor serves callers that
// already hold a registration, such as fixtures that point at a local server.
// credential is the sealed password, as stored in the registration.
func NewSaltMaster(id, revision int64, endpoint, ip, user, module string, credential []byte) SaltMaster {
	return SaltMaster{ID: id, Revision: revision, endpoint: endpoint, ip: ip, user: user, module: module, credential: credential}
}

// ValidMinionID reports whether minionID is an exact allowed Salt Minion identifier.
func ValidMinionID(minionID string) bool {
	return len(minionID) <= 128 && saltIdentifier.MatchString(minionID)
}

// Address returns the registered master IP address.
func (m SaltMaster) Address() string { return m.ip }

type SaltTarget struct {
	AssetID string     `json:"assetId"`
	Name    string     `json:"hostName"`
	IP      string     `json:"hostIp"`
	Minion  string     `json:"minionId"`
	Grant   string     `json:"-"`
	Master  SaltMaster `json:"-"`
}

type saltBindingInput struct {
	AssetID         string  `json:"assetId"`
	MasterID        int64   `json:"masterId"`
	MinionID        string  `json:"minionId"`
	ExpectedVersion *string `json:"expectedVersion,omitempty"`
}

type saltHost struct {
	id, name, ip, pip string
	retired           bool
}

type saltMasterChoice struct {
	ID int64  `json:"masterId"`
	IP string `json:"masterIp"`
}

type saltBindingView struct {
	AssetID        string `json:"assetId"`
	Name           string `json:"hostName"`
	IP             string `json:"hostIp"`
	MasterID       int64  `json:"masterId"`
	MinionID       string `json:"minionId"`
	BindingVersion string `json:"bindingVersion"`
	MasterIP       string `json:"masterIp,omitempty"`
}

const saltBindingColumns = `b.asset_id,b.host_name,b.host_ip,b.master_id,b.minion_id,b.grant_id::text,host(m.address)
 FROM node_salt_minion_bindings b JOIN node_salt_masters m ON m.id=b.master_id`

const saltHostColumns = `id,coalesce(payload->>'host_name',''),coalesce(payload->>'host_innerip',''),coalesce(payload->>'pip',''),
 (coalesce(payload->>'lifecycle_status','')='retired' OR coalesce(payload->>'retired_at','')<>'')`
const saltHostScope = ` FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'appid'=$1`

func readSaltHost(ctx context.Context, tx *sql.Tx, app, value string, byID bool) (saltHost, error) {
	match := ` AND (payload->>'host_name'=$2 OR payload->>'host_innerip'=$2)`
	if byID {
		match = " AND id=$2"
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+saltHostColumns+saltHostScope+match+" ORDER BY id LIMIT 2 FOR SHARE", app, value)
	if err != nil {
		return saltHost{}, err
	}
	defer rows.Close()
	var host saltHost
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return host, err
		}
		return host, sql.ErrNoRows
	}
	if err = rows.Scan(&host.id, &host.name, &host.ip, &host.pip, &host.retired); err != nil {
		return saltHost{}, err
	}
	if rows.Next() {
		return saltHost{}, ErrSaltTargetAmbiguous
	}
	return host, rows.Err()
}

func (h saltHost) canUse(id int64) bool {
	for value := range strings.SplitSeq(h.pip, ",") {
		if strings.TrimSpace(value) == strconv.FormatInt(id, 10) {
			return true
		}
	}
	return false
}

// usableSaltEndpoint reports whether endpoint is a strict HTTPS Salt master URL
// without userinfo, query parameters, or fragments.
func usableSaltEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == ""
}

func (s saltService) registerSaltBindings(mux *http.ServeMux) {
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		mux.HandleFunc(method+" "+SaltMinionBindingPath, func(w http.ResponseWriter, r *http.Request) {
			viewer, ok := s.authorize(w, r, false)
			if !ok {
				return
			}
			if viewer.Role != "admin" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			out, err := s.saltBindingOperation(w, r, viewer)
			if err != nil {
				out = httpx.JSONMap{"status": "1001", "code": "201", "message": configMsg(err)}
			}
			httpx.SystemResult(w, out, nil)
		})
	}
}

func requireSaltManager(ctx context.Context, tx *sql.Tx, v httpx.PortalViewer) error {
	var isAdmin bool
	var level, role string
	err := tx.QueryRowContext(ctx, `SELECT u.is_admin, coalesce(m.level,''), coalesce(m.role,'')
 FROM iam_users u LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active' FOR SHARE OF u`, v.Environment, v.ID).Scan(&isAdmin, &level, &role)
	isManage := isAdmin || level == "manage" || (level == "" && role == "admin")
	if errors.Is(err, sql.ErrNoRows) || err == nil && !isManage {
		return configError("需要当前环境管理员")
	}
	return err
}

func (s saltService) saltBindingOperation(w http.ResponseWriter, r *http.Request, v httpx.PortalViewer) (httpx.JSONMap, error) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = requireSaltManager(ctx, tx, v); err != nil {
		return nil, err
	}
	var out any
	var target string
	if r.Method == http.MethodGet {
		out, err = readSaltBindingView(ctx, tx, v, r.URL.Query().Get("host"))
	} else {
		var in struct {
			saltBindingInput
			Bindings []saltBindingInput `json:"bindings"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
			return nil, configError("主机绑定输入无效")
		}
		if r.Method == http.MethodDelete {
			if in.Bindings != nil || in.AssetID == "" || in.MasterID != 0 || in.MinionID != "" {
				return nil, configError("解除绑定只接受资产编号")
			}
			err = DeleteBindingTx(ctx, tx, v.App, in.AssetID, v.ID, in.ExpectedVersion)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, configError("当前应用没有此 Salt 绑定")
			}
			target = in.AssetID
		} else {
			items := in.Bindings
			if items == nil {
				items = []saltBindingInput{in.saltBindingInput}
			} else if in.AssetID != "" || in.MasterID != 0 || in.MinionID != "" || in.ExpectedVersion != nil {
				return nil, configError("请提交一条绑定或一批绑定")
			}
			if len(items) == 0 || len(items) > MaxSaltTargets {
				return nil, configError("Salt 绑定每次最多 32 条")
			}
			slices.SortFunc(items, func(a, b saltBindingInput) int { return strings.Compare(a.AssetID, b.AssetID) })
			recorded := make([]saltBindingView, 0, len(items))
			for i, item := range items {
				if i > 0 && item.AssetID == items[i-1].AssetID {
					return nil, configError("资产绑定重复")
				}
				view, e := writeSaltBinding(ctx, tx, v, item)
				if e != nil {
					return nil, e
				}
				recorded = append(recorded, view)
			}
			if in.Bindings == nil {
				out = recorded[0]
				target = recorded[0].AssetID
			} else {
				out = httpx.JSONMap{"list": recorded}
				target = strconv.Itoa(len(recorded))
			}
		}
		if err == nil {
			err = configAudit(ctx, tx, r, v, "master.minion."+r.Method, target)
		}
	}
	if err != nil {
		return nil, err
	}
	return httpx.SystemOK("ok", out), tx.Commit()
}

func readSaltBindingView(ctx context.Context, tx *sql.Tx, v httpx.PortalViewer, target string) (httpx.JSONMap, error) {
	app := v.App
	if target == "" {
		rows, err := tx.QueryContext(ctx, "SELECT "+saltBindingColumns+" WHERE b.app_id=$1 ORDER BY b.host_name,b.asset_id", app)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		list := []saltBindingView{}
		for rows.Next() {
			var b saltBindingView
			if err = rows.Scan(&b.AssetID, &b.Name, &b.IP, &b.MasterID, &b.MinionID, &b.BindingVersion, &b.MasterIP); err != nil {
				return nil, err
			}
			list = append(list, b)
		}
		return httpx.JSONMap{"list": list}, rows.Err()
	}
	host, err := readSaltHost(ctx, tx, app, target, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, configError("当前应用未找到此 CMDB 主机")
	}
	if errors.Is(err, ErrSaltTargetAmbiguous) {
		return nil, configError("主机的 Salt 绑定有歧义")
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,host(address),endpoint FROM node_salt_masters
 WHERE id::text=ANY(regexp_split_to_array(btrim($1),'\s*,\s*')) ORDER BY id`, host.pip)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	masters := []saltMasterChoice{}
	for rows.Next() {
		var m saltMasterChoice
		var endpoint string
		if err := rows.Scan(&m.ID, &m.IP, &endpoint); err != nil {
			return nil, err
		}
		if usableSaltEndpoint(endpoint) {
			masters = append(masters, m)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var b saltBindingView
	err = tx.QueryRowContext(ctx, "SELECT "+saltBindingColumns+" WHERE b.app_id=$1 AND b.asset_id=$2", app, host.id).
		Scan(&b.AssetID, &b.Name, &b.IP, &b.MasterID, &b.MinionID, &b.BindingVersion, &b.MasterIP)
	out := httpx.JSONMap{"assetId": host.id, "hostName": host.name, "hostIp": host.ip, "masters": masters}
	reason, e := saltHostConflict(ctx, tx, v, host)
	if e != nil {
		return nil, e
	}
	if reason == "" && len(masters) == 0 {
		reason = "当前资产没有已登记的 HTTPS Salt 主控"
	}
	out["canBind"] = reason == ""
	if reason != "" {
		out["reason"] = reason
	}
	if err == nil {
		out["binding"] = b
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return out, nil
}

// DeleteBindingTx locks the host before its binding, in the same order as
// registration and master deletion. A missing binding rolls back both writes.
func DeleteBindingTx(ctx context.Context, tx *sql.Tx, app, asset, actor string, expected *string) error {
	if err := lockSaltBinding(ctx, tx, app, asset, expected); err != nil {
		return err
	}
	if err := cmdbhost.SyncHostSaltChannelTx(ctx, tx, app, asset, 0, "", actor); err != nil {
		return err
	}
	var id string
	return tx.QueryRowContext(ctx, `DELETE FROM node_salt_minion_bindings WHERE app_id=$1 AND asset_id=$2 RETURNING asset_id`, app, asset).Scan(&id)
}

func writeSaltBinding(ctx context.Context, tx *sql.Tx, v httpx.PortalViewer, in saltBindingInput) (saltBindingView, error) {
	var out saltBindingView
	if in.AssetID == "" || len(in.AssetID) > 128 || in.MasterID < 1 || !ValidMinionID(in.MinionID) {
		return out, configError("需指定当前应用资产、主控和精确 Minion 编号")
	}
	var endpoint string
	err := tx.QueryRowContext(ctx, `SELECT endpoint FROM node_salt_masters WHERE id=$1 FOR SHARE`, in.MasterID).Scan(&endpoint)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !usableSaltEndpoint(endpoint) {
		return out, configError("当前环境未登记该 HTTPS Salt 主控")
	}
	if err != nil {
		return out, err
	}
	if err := lockSaltBinding(ctx, tx, v.App, in.AssetID, in.ExpectedVersion); err != nil {
		return out, err
	}
	h, err := readSaltHost(ctx, tx, v.App, in.AssetID, true)
	if errors.Is(err, sql.ErrNoRows) {
		return out, configError("当前应用未找到此 CMDB 主机")
	}
	if err != nil {
		return out, err
	}
	if h.retired {
		return out, configError("已退役主机不能绑定 Salt Minion")
	}
	ip, ipErr := netip.ParseAddr(h.ip)
	if ipErr != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || !ValidMinionID(h.name) || !h.canUse(in.MasterID) {
		return out, configError("资产身份无效或主控不属于此 CMDB 主机的 pip")
	}
	reason, err := saltHostConflict(ctx, tx, v, h)
	if err != nil {
		return out, err
	}
	if reason != "" {
		return out, configError(reason)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO node_salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 VALUES($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT(app_id,asset_id) DO UPDATE SET host_name=excluded.host_name,host_ip=excluded.host_ip,
 master_id=excluded.master_id,minion_id=excluded.minion_id,grant_id=gen_random_uuid(),actor=excluded.actor,updated_at=clock_timestamp()
 WHERE (node_salt_minion_bindings.host_name,node_salt_minion_bindings.host_ip,node_salt_minion_bindings.master_id,node_salt_minion_bindings.minion_id)
 IS DISTINCT FROM (excluded.host_name,excluded.host_ip,excluded.master_id,excluded.minion_id)`, v.App, h.id, h.name, h.ip, in.MasterID, in.MinionID, v.ID)
	if err != nil {
		var conflict interface{ SQLState() string }
		if errors.As(err, &conflict) && conflict.SQLState() == "23505" {
			return out, configError("此 Minion 已绑定当前应用的另一主机")
		}
		return out, err
	}
	if err = cmdbhost.SyncHostSaltChannelTx(ctx, tx, v.App, h.id, in.MasterID, in.MinionID, v.ID); err != nil {
		return out, err
	}
	err = tx.QueryRowContext(ctx, "SELECT "+saltBindingColumns+" WHERE b.app_id=$1 AND b.asset_id=$2", v.App, h.id).
		Scan(&out.AssetID, &out.Name, &out.IP, &out.MasterID, &out.MinionID, &out.BindingVersion, &out.MasterIP)
	return out, err
}

// ValidateBindingTx verifies the v1 identity against the current CMDB row.
// Unlike the legacy editor, v1 also assigns the selected master to the host.
func ValidateBindingTx(ctx context.Context, tx *sql.Tx, env, app, asset, name, address string, masterID int64) (string, error) {
	var endpoint string
	err := tx.QueryRowContext(ctx, `SELECT endpoint FROM node_salt_masters WHERE id=$1 FOR SHARE`, masterID).Scan(&endpoint)
	if errors.Is(err, sql.ErrNoRows) {
		return "指定的 Salt 主控不存在或已被删除", nil
	}
	if err != nil {
		return "", err
	}
	if !usableSaltEndpoint(endpoint) {
		return "请选择已登记的 HTTPS Salt 主控", nil
	}
	if err = LockSaltAsset(ctx, tx, app, asset); err != nil {
		return "", err
	}
	var h saltHost
	var goNode string
	err = tx.QueryRowContext(ctx, "SELECT "+saltHostColumns+`,coalesce(payload->>'go_node_id','')`+saltHostScope+" AND id=$2 FOR UPDATE", app, asset).Scan(&h.id, &h.name, &h.ip, &h.pip, &h.retired, &goNode)
	if errors.Is(err, sql.ErrNoRows) {
		return "当前环境未找到此主机资产", nil
	}
	if err != nil {
		return "", err
	}
	ip, ipErr := netip.ParseAddr(h.ip)
	if name != h.name || address != h.ip || ipErr != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
		return "主机身份不匹配，请刷新资产后重试", nil
	}
	if goNode != "" {
		return "此主机已由 Go 节点管理", nil
	}
	return saltHostConflict(ctx, tx, httpx.PortalViewer{Environment: env, App: app}, h)
}

// LockSaltAsset serializes short decisions about a managed asset across API
// and worker instances in the same environment.
func LockSaltAsset(ctx context.Context, tx *sql.Tx, app, asset string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(json_build_array(current_schema(),'salt-binding',$1::text,$2::text)::text,0))`, app, asset)
	return err
}

func lockSaltBinding(ctx context.Context, tx *sql.Tx, app, asset string, expected *string) error {
	if err := LockSaltAsset(ctx, tx, app, asset); err != nil {
		return err
	}
	if expected == nil {
		return nil
	}
	var current string
	err := tx.QueryRowContext(ctx, `SELECT grant_id::text FROM node_salt_minion_bindings WHERE app_id=$1 AND asset_id=$2`, app, asset).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if current != *expected {
		return configError("Salt 绑定已变更，请刷新后再试")
	}
	return nil
}

func saltHostConflict(ctx context.Context, tx *sql.Tx, v httpx.PortalViewer, h saltHost) (string, error) {
	if h.retired {
		return "此主机已退役", nil
	}
	var native, duplicate bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_agents WHERE project_id=$1 AND (lower(name)=lower($2) OR address=$3)),
 EXISTS(SELECT 1 FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'appid'=$4 AND id<>$5
 AND (lower(payload->>'host_name')=lower($2) OR payload->>'host_innerip'=$3))`, v.Environment, h.name, h.ip, v.App, h.id).Scan(&native, &duplicate)
	if err != nil {
		return "", err
	}
	if native {
		return "此主机已由 Go 节点管理", nil
	}
	if duplicate {
		return "CMDB 主机身份不唯一", nil
	}
	return "", nil
}

// SaltTargets reads only explicit, current registrations whose CMDB identity
// and pip still agree. An empty selector enumerates the current grants.
func SaltTargets(ctx context.Context, tx *sql.Tx, controlSchema, project, app, target string) ([]SaltTarget, error) {
	rows, err := tx.QueryContext(ctx, `SELECT b.asset_id,b.host_name,b.host_ip,b.minion_id,b.grant_id::text,
 m.id,m.revision,m.endpoint,host(m.address),m.username,coalesce(m.properties->>'authmodule','pam'),
 coalesce(m.properties->>'source'='api_v1',false),m.secret
 FROM node_salt_minion_bindings b
 JOIN cmdb_instances h ON h.kind='cmdb_host_t' AND h.id=b.asset_id AND h.payload->>'appid'=b.app_id
  AND h.payload->>'host_name'=b.host_name AND h.payload->>'host_innerip'=b.host_ip
  AND coalesce(h.payload->>'lifecycle_status','')<>'retired' AND coalesce(h.payload->>'retired_at','')=''
 JOIN node_salt_masters m ON m.id=b.master_id
 WHERE b.app_id=$1 AND ($2='' OR b.host_name=$2 OR b.host_ip=$2)
 AND m.id::text=ANY(regexp_split_to_array(btrim(coalesce(h.payload->>'pip','')),'\s*,\s*'))
 AND lower(left(m.endpoint,8))='https://'
 AND NOT EXISTS(SELECT 1 FROM `+pq.QuoteIdentifier(controlSchema)+`.node_agents n
  WHERE n.project_id=$3 AND (lower(n.name)=lower(b.host_name) OR n.address=b.host_ip))
 AND NOT EXISTS(SELECT 1 FROM cmdb_instances x WHERE x.kind='cmdb_host_t' AND x.payload->>'appid'=b.app_id AND x.id<>b.asset_id
  AND (lower(x.payload->>'host_name')=lower(b.host_name) OR x.payload->>'host_innerip'=b.host_ip))
 ORDER BY b.asset_id LIMIT 33 FOR SHARE OF b,h,m`, app, target, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []SaltTarget
	for rows.Next() {
		var v SaltTarget
		if err = rows.Scan(&v.AssetID, &v.Name, &v.IP, &v.Minion, &v.Grant, &v.Master.ID, &v.Master.Revision, &v.Master.endpoint, &v.Master.ip,
			&v.Master.user, &v.Master.module, &v.Master.canonicalV1, &v.Master.credential); err != nil {
			return nil, err
		}
		if usableSaltEndpoint(v.Master.endpoint) && ValidMinionID(v.Minion) {
			result = append(result, v)
		}
	}
	if target != "" && len(result) > 1 {
		return nil, ErrSaltTargetAmbiguous
	}
	return result, rows.Err()
}

// SaltTargetByAsset reads the explicit, active Salt target registered for a single CMDB host asset.
func SaltTargetByAsset(ctx context.Context, tx *sql.Tx, controlSchema, project, app, assetID string) (SaltTarget, bool, error) {
	if strings.TrimSpace(app) == "" || strings.TrimSpace(assetID) == "" {
		return SaltTarget{}, false, nil
	}
	var v SaltTarget
	err := tx.QueryRowContext(ctx, `SELECT b.asset_id,b.host_name,b.host_ip,b.minion_id,b.grant_id::text,
 m.id,m.revision,m.endpoint,host(m.address),m.username,coalesce(m.properties->>'authmodule','pam'),
 coalesce(m.properties->>'source'='api_v1',false),m.secret
 FROM node_salt_minion_bindings b
 JOIN cmdb_instances h ON h.kind='cmdb_host_t' AND h.id=b.asset_id AND h.payload->>'appid'=b.app_id
  AND h.payload->>'host_name'=b.host_name AND h.payload->>'host_innerip'=b.host_ip
  AND coalesce(h.payload->>'lifecycle_status','')<>'retired' AND coalesce(h.payload->>'retired_at','')=''
 JOIN node_salt_masters m ON m.id=b.master_id
 WHERE b.app_id=$1 AND b.asset_id=$2
 AND m.id::text=ANY(regexp_split_to_array(btrim(coalesce(h.payload->>'pip','')),'\s*,\s*'))
 AND lower(left(m.endpoint,8))='https://'
 AND NOT EXISTS(SELECT 1 FROM `+pq.QuoteIdentifier(controlSchema)+`.node_agents n
  WHERE n.project_id=$3 AND (lower(n.name)=lower(b.host_name) OR n.address=b.host_ip OR n.host_asset_id=h.id OR n.id=h.payload->>'go_node_id'))
 AND NOT EXISTS(SELECT 1 FROM cmdb_instances x WHERE x.kind='cmdb_host_t' AND x.payload->>'appid'=b.app_id AND x.id<>b.asset_id
  AND (lower(x.payload->>'host_name')=lower(b.host_name) OR x.payload->>'host_innerip'=b.host_ip))
 FOR SHARE OF b,h,m`, app, assetID, project).Scan(
		&v.AssetID, &v.Name, &v.IP, &v.Minion, &v.Grant, &v.Master.ID, &v.Master.Revision, &v.Master.endpoint, &v.Master.ip,
		&v.Master.user, &v.Master.module, &v.Master.canonicalV1, &v.Master.credential)
	if errors.Is(err, sql.ErrNoRows) {
		return SaltTarget{}, false, nil
	}
	if err != nil {
		return SaltTarget{}, false, err
	}
	if !usableSaltEndpoint(v.Master.endpoint) || !ValidMinionID(v.Minion) {
		return SaltTarget{}, false, nil
	}
	return v, true, nil
}
