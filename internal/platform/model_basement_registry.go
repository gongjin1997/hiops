package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/nodeprovision"
)

type basementRegistration struct {
	node, name, address, environment, credential string
	arch, directoryName, parentName, parentHost  string
	cfg                                          nodeprovision.RoleConfig
}

func (r basementRegistration) binding(o legacyappmodel.ModelBasementOrder, version, digest string) string {
	topology, _ := json.Marshal(r.cfg)
	config, _ := json.Marshal(o.Config)
	return tokenDigest(strings.Join([]string{o.Project, o.App, o.Role, r.node, r.name, r.address, r.environment,
		r.credential, r.arch, r.directoryName, r.parentName, r.parentHost, string(topology), string(config), version, digest}, "\x00"))
}

func (s *Server) basementRegistration(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder,
	t legacyappmodel.ModelBasementTarget) (basementRegistration, error) {
	var r basementRegistration
	addr, err := netip.ParseAddr(t.Address)
	if err != nil || addr.Zone() != "" || addr.IsUnspecified() || addr.IsMulticast() || !nodeprovision.ValidRole(o.Role) {
		return r, legacyappmodel.IACInstallRejection("受管角色、节点名称或地址无效")
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,address,environment,token_hash FROM nodes WHERE project_id=$1
 AND disabled_at IS NULL AND (($2<>'' AND name=$2) OR address=$3)
 ORDER BY id LIMIT 2 FOR SHARE`, o.Project, t.Name, addr.Unmap().String())
	if err != nil {
		return r, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return r, err
		}
		return r, legacyappmodel.IACInstallRejection("当前环境未登记此受管节点")
	}
	if err := rows.Scan(&r.node, &r.name, &r.address, &r.environment, &r.credential); err != nil {
		return r, err
	}
	if r.name == "" || r.address != addr.Unmap().String() || (t.Name != "" && r.name != t.Name) ||
		(t.NodeID != "" && t.NodeID != r.node) || r.credential == "" || rows.Next() {
		return r, legacyappmodel.IACInstallRejection("受管节点名称、地址或身份不唯一")
	}
	if err := rows.Close(); err != nil {
		return r, err
	}
	err = s.roleEnvironmentSQL(ctx, tx, o.Project, func() error {
		return r.readDirectory(ctx, tx, o)
	})
	if err != nil {
		return r, err
	}
	return r, r.checkConfig(o)
}

func (r *basementRegistration) readDirectory(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder) error {
	if o.Role == "agent" && o.Config.ArchType == "" {
		return nil
	}
	table := roleDirectoryTable(o.Role)
	if o.Role == "agent" {
		table = "ap_agent_t"
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,coalesce(name,''),coalesce(host_name,''),coalesce(host_ip,''),coalesce(host_arch_type,'')
 FROM `+table+` WHERE app_id=$1 AND (host_name=$2 OR host_ip=$3) ORDER BY id LIMIT 2 FOR SHARE`, o.App, r.name, r.address)
	if err != nil {
		return err
	}
	defer rows.Close()
	const unbound = legacyappmodel.IACInstallRejection("角色与本应用节点目录的登记不匹配")
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return unbound
	}
	var row int
	var name, address string
	if err := rows.Scan(&row, &r.directoryName, &name, &address, &r.arch); err != nil {
		return err
	}
	if name != r.name || address != r.address || rows.Next() {
		return unbound
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if o.Role == "agent" {
		return nil
	}
	r.cfg, name, r.arch, err = readRoleConfig(ctx, tx, o.App, o.Role, row)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!nodeprovision.ValidRoleConfig(r.cfg) || name != r.name || r.cfg.Address != r.address) {
		return unbound
	}
	if err != nil || r.cfg.Parent <= 0 {
		return err
	}
	err = tx.QueryRowContext(ctx, `SELECT coalesce(name,''),coalesce(host_name,'') FROM ap_router_t
 WHERE app_id=$1 AND id=$2 FOR SHARE`, o.App, r.cfg.Parent).Scan(&r.parentName, &r.parentHost)
	if errors.Is(err, sql.ErrNoRows) {
		return unbound
	}
	return err
}

func (r basementRegistration) checkConfig(o legacyappmodel.ModelBasementOrder) error {
	c := o.Config
	if c.ArchType != "" && !strings.EqualFold(c.ArchType, r.arch) {
		return legacyappmodel.IACInstallRejection("发行架构与本应用节点目录不符")
	}
	if c.NginxURL != "" || c.AgentLoginAddr != "" || c.AgentFilePort != 0 ||
		c.MasterEnableEncrypt != nil && *c.MasterEnableEncrypt {
		return legacyappmodel.IACInstallRejection("现有 Go 注册没有对应的本地代理、Agent 登录/文件端口或 Master 加密配置")
	}
	if o.Role == "agent" {
		if c.RouterName != "" || c.RouterLoginAddr != "" || c.LoginParentProtocol != "" || c.ListenParentProtocol != "" ||
			c.RouterMQPort != 0 || c.RouterHTTPPort != 0 || c.MasterPubPort != 0 || c.MasterRepPort != 0 || c.MasterEnableEncrypt != nil {
			return legacyappmodel.IACInstallRejection("当前 Agent 无法核对所请求的角色路由或端口")
		}
		return nil
	}
	const mismatch = legacyappmodel.IACInstallRejection("角色端口、路由名称或父地址和已登记拓扑不符")
	if c.LoginParentProtocol != "" && (c.LoginParentProtocol != "http" || r.cfg.Parent <= 0) ||
		c.ListenParentProtocol != "" && c.ListenParentProtocol != "http" {
		return legacyappmodel.IACInstallRejection("Go 角色只具备登记的 HTTP 父连接和监听语义")
	}
	if c.RouterLoginAddr != "" && (!basementSameEndpoint(c.RouterLoginAddr, r.cfg.ParentAddress) || r.cfg.Parent <= 0) {
		return mismatch
	}
	if o.Role == "master" {
		if c.RouterMQPort != 0 || c.RouterHTTPPort != 0 ||
			c.MasterPubPort != 0 && c.MasterPubPort != r.cfg.Ports[0] ||
			c.MasterRepPort != 0 && c.MasterRepPort != r.cfg.Ports[1] ||
			c.RouterName != "" && c.RouterName != r.parentName && c.RouterName != r.parentHost {
			return mismatch
		}
		return nil
	}
	if c.MasterPubPort != 0 || c.MasterRepPort != 0 || c.MasterEnableEncrypt != nil ||
		c.RouterMQPort != 0 && c.RouterMQPort != r.cfg.Ports[0] ||
		c.RouterHTTPPort != 0 && (len(r.cfg.Ports) != 2 || c.RouterHTTPPort != r.cfg.Ports[1]) ||
		c.RouterName != "" && c.RouterName != r.name && c.RouterName != r.directoryName {
		return mismatch
	}
	return nil
}

func basementSameEndpoint(left, right string) bool {
	normalize := func(endpoint string) string {
		host, port, err := net.SplitHostPort(endpoint)
		ip, addressErr := netip.ParseAddr(host)
		n, portErr := strconv.Atoi(port)
		if err != nil || addressErr != nil || ip.Zone() != "" || portErr != nil || n <= 0 || n > 65535 {
			return ""
		}
		return net.JoinHostPort(ip.Unmap().String(), strconv.Itoa(n))
	}
	a, b := normalize(left), normalize(right)
	return a != "" && a == b
}

func (s *Server) basementAsset(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, r basementRegistration) (string, error) {
	var id string
	err := s.roleEnvironmentSQL(ctx, tx, o.Project, func() error {
		var err error
		id, err = legacycmdb.IACInstallAsset(ctx, tx, o.App, r.name, r.address)
		return err
	})
	if legacycmdb.IsBusinessError(err) {
		return "", legacyappmodel.IACInstallRejection("本应用主机资产冲突或无法登记")
	}
	return id, err
}
