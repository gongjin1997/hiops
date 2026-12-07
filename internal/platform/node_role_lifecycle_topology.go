package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"liveops/internal/nodeprovision"
	"liveops/internal/noderoleevidence"
)

const roleDirectoryNullState = -32769

type roleLifecycleDirectory struct {
	name, address, architecture string
	state, master, router, port int
	directory                   int
	role                        string
	config                      *nodeprovision.RoleConfig
}

type roleLifecycleParent struct {
	Config       nodeprovision.RoleConfig `json:"config"`
	Node         string                   `json:"nodeId"`
	Name         string                   `json:"name"`
	Environment  string                   `json:"environment"`
	Credential   string                   `json:"credentialHash"`
	Installation string                   `json:"installationId"`
}

type roleLifecycleBinding struct {
	Application  string                `json:"application"`
	Directory    int                   `json:"directoryId"`
	State        int                   `json:"state"`
	Architecture string                `json:"architecture,omitempty"`
	AgentPort    int                   `json:"agentPort,omitempty"`
	Installation string                `json:"installationId"`
	Parents      []roleLifecycleParent `json:"parents,omitempty"`
}

type roleLifecycleTarget struct {
	node    nodeRoleProvisionIdentity
	row     roleLifecycleDirectory
	spec    nodeprovision.Candidate
	binding roleLifecycleBinding
}

func (s *Server) hasManagedRoleDirectory(ctx context.Context, tx *sql.Tx, project, app, role string, id int) (bool, error) {
	var name, address string
	err := s.roleEnvironmentSQL(ctx, tx, project, func() error {
		return tx.QueryRowContext(ctx, "SELECT coalesce(host_name,''),coalesce(host_ip,'') FROM "+roleDirectoryTable(role)+
			" WHERE app_id=$1 AND id=$2 FOR SHARE", app, id).Scan(&name, &address)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, policyError("当前应用缺少对应角色目录")
	}
	if err != nil {
		return false, err
	}
	var found bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE project_id=$1
 AND (($2<>'' AND name=$2) OR ($3<>'' AND address=$3)))
 OR EXISTS(SELECT 1 FROM relay_node_role_active WHERE project_id=$1 AND role=$4 AND app_id=$5 AND directory_id=$6)
 OR EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE project_id=$1 AND
 (($2<>'' AND node_name=$2) OR ($3<>'' AND node_address=$3) OR (role=$4 AND
 ((role_config->>'application'=$5 AND role_config->>'directoryId'=$6::text) OR
  (lifecycle_binding->>'application'=$5 AND lifecycle_binding->>'directoryId'=$6::text)))))`,
		project, name, address, role, app, id).Scan(&found)
	return found, err
}

func readLifecycleDirectory(ctx context.Context, tx *sql.Tx, app, role string, id int) (roleLifecycleDirectory, error) {
	d := roleLifecycleDirectory{role: role, directory: id}
	if role == "agent" {
		var master, router string
		err := tx.QueryRowContext(ctx, `SELECT coalesce(host_name,''),coalesce(host_ip,''),coalesce(host_arch_type,''),
 coalesce(state::integer,$3),coalesce(master_id,''),coalesce(router_id,''),coalesce(tcp_port,0)
 FROM ap_agent_t WHERE app_id=$1 AND id=$2 FOR SHARE`, app, id, roleDirectoryNullState).
			Scan(&d.name, &d.address, &d.architecture, &d.state, &master, &router, &d.port)
		if err != nil {
			return d, err
		}
		d.master, _ = strconv.Atoi(strings.TrimSpace(master))
		d.router, _ = strconv.Atoi(strings.TrimSpace(router))
		if d.master <= 0 || d.master > 2147483647 || d.router <= 0 || d.router > 2147483647 {
			return d, policyError("节点须绑定本应用唯一的主节点和路由")
		}
	} else {
		cfg, name, arch, err := readRoleConfig(ctx, tx, app, role, id)
		if err != nil {
			return d, err
		}
		if !nodeprovision.ValidRoleConfig(cfg) {
			return d, policyError("角色目录的地址、端口或父路由无效")
		}
		d.name, d.address, d.architecture, d.router, d.config = name, cfg.Address, arch, cfg.Parent, &cfg
		err = tx.QueryRowContext(ctx, "SELECT coalesce(state::integer,$3) FROM "+roleDirectoryTable(role)+" WHERE app_id=$1 AND id=$2", app, id, roleDirectoryNullState).
			Scan(&d.state)
		if err != nil {
			return d, err
		}
	}
	ip, err := netip.ParseAddr(d.address)
	if d.name == "" || err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
		return d, policyError("角色目录须包含明确的主机名和 IP 地址")
	}
	var duplicate bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+roleDirectoryTable(role)+
		" WHERE app_id=$1 AND id<>$2 AND (host_name=$3 OR host_ip=$4))", app, id, d.name, d.address).Scan(&duplicate)
	if err == nil && duplicate {
		err = policyError("同应用的角色目录主机绑定不唯一")
	}
	return d, err
}

func readLifecycleNode(ctx context.Context, tx *sql.Tx, project string, d roleLifecycleDirectory) (nodeRoleProvisionIdentity, error) {
	n := nodeRoleProvisionIdentity{name: d.name}
	err := tx.QueryRowContext(ctx, `SELECT n.id,n.environment,n.token_hash FROM nodes n WHERE n.project_id=$1
 AND n.name=$2 AND n.address=$3 AND n.disabled_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM nodes other WHERE other.project_id=n.project_id AND other.id<>n.id
 AND other.disabled_at IS NULL AND (other.name=n.name OR other.address=n.address))
 FOR SHARE OF n`, project, d.name, d.address).Scan(&n.id, &n.environment, &n.credential)
	if errors.Is(err, sql.ErrNoRows) {
		err = policyError("角色须匹配当前环境唯一的已登记可用节点")
	}
	return n, err
}

type roleLifecycleRelease struct {
	nodeprovision.Candidate
	installation string
	observed     time.Time
	stopped      bool
}

func readLifecycleRoleRelease(ctx context.Context, tx *sql.Tx, project string, n nodeRoleProvisionIdentity, d roleLifecycleDirectory) (roleLifecycleRelease, error) {
	spec := roleLifecycleRelease{Candidate: nodeprovision.Candidate{Role: d.role}}
	cfg, err := json.Marshal(d.config)
	if err != nil {
		return spec, err
	}
	err = tx.QueryRowContext(ctx, `SELECT a.version,a.digest,a.observed_at,a.stopped_at IS NOT NULL,installed.id
 FROM relay_node_role_active a
 JOIN LATERAL (SELECT q.id FROM relay_node_agent_installs q WHERE q.project_id=a.project_id AND q.node_id=a.node_id
 AND q.role=a.role AND q.status='succeeded' AND q.action IN ('install','upgrade') AND q.version=a.version AND q.digest=a.digest
 AND q.observed_digest=a.digest AND q.role_config=a.config AND q.node_token_hash=$8
 AND q.node_name=$5 AND q.node_address=a.config->>'address' AND q.node_environment=$6
 ORDER BY finished_at DESC NULLS LAST,id DESC LIMIT 1) installed ON true
 WHERE a.project_id=$1 AND a.node_id=$2 AND a.role=$3 AND a.directory_id=$4 AND a.app_id=$7 AND a.config=$9::jsonb
 FOR SHARE OF a`, project, n.id, d.role, d.directory, n.name, n.environment, d.config.Application, n.credential, string(cfg)).
		Scan(&spec.Version, &spec.Digest, &spec.observed, &spec.stopped, &spec.installation)
	return spec, err
}

func readLifecycleAgentRelease(ctx context.Context, tx *sql.Tx, project string, n nodeRoleProvisionIdentity, d roleLifecycleDirectory) (roleLifecycleRelease, error) {
	spec := roleLifecycleRelease{Candidate: nodeprovision.Candidate{Role: "agent"}}
	const sameAgent = `node_id=$1 AND project_id=$2 AND node_token_hash=$3 AND node_environment=$4
 AND node_name=$5 AND node_address=$6 AND role='agent'`
	args := []any{n.id, project, n.credential, n.environment, n.name, d.address}
	var action, status string
	err := tx.QueryRowContext(ctx, `SELECT id,action,status,coalesce(version,''),coalesce(observed_digest,'')
 FROM relay_node_agent_installs WHERE `+sameAgent+` AND action IN ('install','upgrade','uninstall')
 AND status IN ('succeeded','rolled_back') ORDER BY finished_at DESC NULLS LAST,id DESC LIMIT 1`, args...).
		Scan(&spec.installation, &action, &status, &spec.Version, &spec.Digest)
	if err == nil {
		if action == "uninstall" {
			return spec, sql.ErrNoRows
		}
		if status == "rolled_back" {
			err = tx.QueryRowContext(ctx, `SELECT version FROM relay_node_agent_installs WHERE `+sameAgent+`
 AND action IN ('install','upgrade') AND status='succeeded' AND digest=$7 AND observed_digest=$7
 ORDER BY finished_at DESC NULLS LAST,id DESC LIMIT 1`, append(args, spec.Digest)...).Scan(&spec.Version)
		}
		return spec, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return spec, err
	}

	// A locally pre-installed Agent can establish its installed release through
	// a boot under the current node credential and the matching verified release.
	boot, err := latestLifecycleBoot(ctx, tx, project, n, "agent")
	if err != nil {
		return spec, err
	}
	spec.Digest = boot.digest
	err = tx.QueryRowContext(ctx, `SELECT version FROM relay_node_agent_candidates
 WHERE node_id=$1 AND project_id=$2 AND token_hash=$3 AND role='agent' AND digest=$4
 ORDER BY received_at DESC,version DESC LIMIT 1`, n.id, project, n.credential, spec.Digest).Scan(&spec.Version)
	return spec, err
}

type lifecycleBoot struct {
	nonce, digest string
	at            time.Time
}

func latestLifecycleBoot(ctx context.Context, tx *sql.Tx, project string, n nodeRoleProvisionIdentity, role string) (lifecycleBoot, error) {
	var boot lifecycleBoot
	err := tx.QueryRowContext(ctx, `SELECT nonce_hash,digest,observed_at FROM relay_node_agent_boot_observations
 WHERE node_id=$1 AND project_id=$2 AND token_hash=$3 AND role=$4
 ORDER BY observed_at DESC,nonce_hash DESC LIMIT 1`, n.id, project, n.credential, role).
		Scan(&boot.nonce, &boot.digest, &boot.at)
	return boot, err
}

func readLifecycleParent(ctx context.Context, tx *sql.Tx, project string, d roleLifecycleDirectory, child nodeRoleProvisionIdentity, childRole string) (roleLifecycleParent, error) {
	var parent roleLifecycleParent
	n, err := readLifecycleNode(ctx, tx, project, d)
	if err != nil {
		return parent, err
	}
	if (n.id == child.id && d.role == childRole) || n.environment != child.environment || d.state != 0 {
		return parent, policyError("父角色须在同一受管环境并处于健康状态")
	}
	release, err := readLifecycleRoleRelease(ctx, tx, project, n, d)
	if errors.Is(err, sql.ErrNoRows) || err == nil && release.stopped {
		return parent, policyError("父角色缺少当前运行证据")
	}
	if err != nil {
		return parent, err
	}
	boot, err := latestLifecycleBoot(ctx, tx, project, n, d.role)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (boot.digest != release.Digest || release.observed.Before(boot.at)) {
		return parent, policyError("父角色缺少当前启动证据")
	}
	if err != nil {
		return parent, err
	}
	var healthy bool
	if d.role == "router" {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM (`+noderoleevidence.CurrentRouter+`) p
 WHERE p.project_id=$1 AND p.app_id=$2 AND p.directory_id=$3 AND p.node_id=$4 AND p.boot_at=$5)`,
			project, d.config.Application, d.directory, n.id, boot.at).Scan(&healthy)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT $8>=statement_timestamp()-interval '2 minutes' AND EXISTS(
 SELECT 1 FROM relay_node_role_events e JOIN (`+noderoleevidence.CurrentRouter+`) p
 ON p.project_id=e.project_id AND p.node_id=e.parent_node AND p.directory_id=e.parent_directory
 WHERE e.project_id=$1 AND p.app_id=$2 AND e.child_node=$3 AND e.child_role='master' AND e.child_nonce=$4
 AND e.parent_directory=$5 AND p.endpoint=$6 AND e.received_at>=p.boot_at AND e.received_at>=$7
 AND e.received_at>=statement_timestamp()-interval '2 minutes')`,
			project, d.config.Application, n.id, boot.nonce, d.config.Parent, d.config.ParentAddress, boot.at, release.observed).Scan(&healthy)
	}
	if err == nil && !healthy {
		err = policyError("父角色缺少当前健康或父路由回执")
	}
	return roleLifecycleParent{*d.config, n.id, n.name, n.environment, n.credential, release.installation}, err
}

func checkLifecycleChildren(ctx context.Context, tx *sql.Tx, app, role string, id int) error {
	var linked bool
	var err error
	switch role {
	case "master":
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ap_agent_t WHERE app_id=$1
 AND EXISTS(SELECT 1 FROM regexp_split_to_table(master_id,',') m(id) WHERE ltrim(btrim(m.id),'0')=$2))`,
			app, strconv.Itoa(id)).Scan(&linked)
	case "router":
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ap_router_t WHERE app_id=$1 AND parent_id=$2 UNION ALL
 SELECT 1 FROM ap_master_t WHERE app_id=$1 AND router_id=$2)`, app, id).Scan(&linked)
	}
	if err == nil && linked {
		err = policyError("角色目录仍有直属子节点")
	}
	return err
}

func (s *Server) readLifecycleTarget(ctx context.Context, tx *sql.Tx, project, app, role, action string, id int, committing bool) (roleLifecycleTarget, error) {
	var target roleLifecycleTarget
	var parents []roleLifecycleDirectory
	err := s.roleEnvironmentSQL(ctx, tx, project, func() error {
		// The legacy child tables have no foreign key to their parents. Exclude
		// writes to those tables while committing a successful stop.
		if action == "stop" && committing {
			lock := ""
			switch role {
			case "master":
				lock = "LOCK TABLE ap_agent_t IN SHARE MODE"
			case "router":
				lock = "LOCK TABLE ap_router_t,ap_master_t IN SHARE ROW EXCLUSIVE MODE"
			}
			if lock != "" {
				if _, err := tx.ExecContext(ctx, lock); err != nil {
					return err
				}
			}
		}
		d, err := readLifecycleDirectory(ctx, tx, app, role, id)
		if err != nil {
			return err
		}
		target.row = d
		if action == "start" && d.state == 0 || action == "stop" && (d.state == 1 || d.state == roleDirectoryNullState) {
			return policyError("角色运行状态与启停动作不符")
		}
		if role == "router" && action == "start" && d.router < 1 {
			return policyError("原路由操作不允许启动根路由")
		}
		if action == "stop" {
			if err := checkLifecycleChildren(ctx, tx, app, role, id); err != nil {
				return err
			}
		}
		if role != "router" || action == "start" {
			router, err := readLifecycleDirectory(ctx, tx, app, "router", d.router)
			if err != nil {
				return err
			}
			parents = append(parents, router)
		}
		if role == "agent" {
			master, err := readLifecycleDirectory(ctx, tx, app, "master", d.master)
			if err != nil {
				return err
			}
			if master.router != d.router {
				return policyError("节点的主节点和路由目录不一致")
			}
			parents = append(parents, master)
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return target, policyError("当前应用缺少对应角色或父角色目录")
	}
	if err != nil {
		return target, err
	}

	target.node, err = readLifecycleNode(ctx, tx, project, target.row)
	if err != nil {
		return target, err
	}
	var release roleLifecycleRelease
	if role == "agent" {
		release, err = readLifecycleAgentRelease(ctx, tx, project, target.node, target.row)
	} else {
		release, err = readLifecycleRoleRelease(ctx, tx, project, target.node, target.row)
	}
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!nodeprovision.ValidVersion(release.Version) ||
		!nodeprovision.ValidDigest(release.Digest) || action == "stop" && release.stopped) {
		return target, policyError("缺少与当前角色目录及节点绑定的已安装发行")
	}
	if err != nil {
		return target, err
	}
	target.spec = release.Candidate
	target.binding = roleLifecycleBinding{Application: app, Directory: id, State: target.row.state,
		Architecture: target.row.architecture, AgentPort: target.row.port, Installation: release.installation}
	for _, directory := range parents {
		parent, err := readLifecycleParent(ctx, tx, project, directory, target.node, role)
		if err != nil {
			return target, err
		}
		target.binding.Parents = append(target.binding.Parents, parent)
	}
	return target, nil
}
