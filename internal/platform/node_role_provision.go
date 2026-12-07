package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"liveops/internal/nodeprovision"
	"liveops/internal/noderoleevidence"
)

func roleDirectoryTable(role string) string {
	switch role {
	case "agent":
		return "ap_agent_t"
	case "master":
		return "ap_master_t"
	case "router":
		return "ap_router_t"
	}
	return ""
}

func readRoleConfig(ctx context.Context, tx *sql.Tx, app, role string, id int) (nodeprovision.RoleConfig, string, string, error) {
	cfg := nodeprovision.RoleConfig{Role: role, Application: app, Directory: id}
	var name, architecture string
	var first, second int
	query := "SELECT coalesce(host_name,''),coalesce(host_ip,''),coalesce(host_arch_type,''),coalesce(parent_id,-1),coalesce(tcp_port,0),coalesce(http_port,0) FROM ap_router_t WHERE app_id=$1 AND id=$2 FOR SHARE"
	if role == "master" {
		query = "SELECT coalesce(host_name,''),coalesce(host_ip,''),coalesce(host_arch_type,''),coalesce(router_id,0),coalesce(pub_port,0),coalesce(rep_port,0) FROM ap_master_t WHERE app_id=$1 AND id=$2 FOR SHARE"
	}
	err := tx.QueryRowContext(ctx, query, app, id).Scan(&name, &cfg.Address, &architecture, &cfg.Parent, &first, &second)
	if err != nil {
		return cfg, name, architecture, err
	}
	cfg.Ports = []int{first}
	if role == "master" || second != 0 {
		cfg.Ports = append(cfg.Ports, second)
	}
	if cfg.Parent > 0 {
		var address string
		var port int
		err = tx.QueryRowContext(ctx, "SELECT coalesce(host_ip,''),coalesce(tcp_port,0) FROM ap_router_t WHERE app_id=$1 AND id=$2 FOR SHARE",
			app, cfg.Parent).Scan(&address, &port)
		if err == nil && net.ParseIP(address) != nil && port > 0 && port <= 65535 {
			cfg.ParentAddress = net.JoinHostPort(address, strconv.Itoa(port))
		}
	}
	return cfg, name, architecture, err
}

func (s *Server) roleEnvironmentSQL(ctx context.Context, tx *sql.Tx, project string, fn func() error) error {
	root := s.platformServer()
	if root.legacyProject() == project {
		return fn()
	}
	var namespace string
	if err := tx.QueryRowContext(ctx, "SELECT namespace FROM liveops_environment_storage WHERE environment_id=$1", project).Scan(&namespace); err != nil {
		return err
	}
	return withEnvironmentTables(ctx, tx, namespace, fn)
}

func (s *Server) queueLegacyRoleProvision(r *http.Request, role, action, version, architecture string, id int) (string, bool, error) {
	if (role != "master" && role != "router") || !nodeprovision.ValidAction(action) || id < 1 ||
		version != "" && !nodeprovision.ValidVersion(version) || action == "uninstall" && version != "" {
		return "", true, &releaseError{422, "角色任务或发行版本无效"}
	}
	ctx, project, actor, app := r.Context(), r.PathValue("project"), r.Header.Get("userid"), r.Header.Get("ops-appid")
	tx, err := s.agentControlDB().BeginTx(ctx, nil)
	if err != nil {
		return "", true, policyError("无法创建节点角色任务")
	}
	defer tx.Rollback()
	if _, err = riskProjectSession(r, tx, actor, project, "admin"); err != nil {
		return "", true, policyError("节点角色维护需要当前环境管理员")
	}
	if err = lockReleaseProject(ctx, tx, project); err != nil {
		return "", true, policyError("无法锁定角色所属环境")
	}
	managed, err := s.hasManagedRoleDirectory(ctx, tx, project, app, role, id)
	if err != nil {
		return "", true, err
	}
	if !managed {
		return "", false, nil
	}
	var cfg nodeprovision.RoleConfig
	var name, arch string
	err = s.roleEnvironmentSQL(ctx, tx, project, func() error {
		var e error
		cfg, name, arch, e = readRoleConfig(ctx, tx, app, role, id)
		return e
	})
	if err != nil || !nodeprovision.ValidRoleConfig(cfg) || name == "" {
		return "", true, policyError("已登记角色的主机、端口或父路由无效")
	}
	if architecture != "" && arch != "" && !strings.EqualFold(architecture, arch) {
		return "", true, policyError("请求架构与角色目录不一致")
	}
	var node, env, credential string
	err = tx.QueryRowContext(ctx, `SELECT id,environment,token_hash FROM nodes WHERE project_id=$1 AND name=$2
 AND address=$3 AND disabled_at IS NULL AND (SELECT count(*) FROM nodes WHERE project_id=$1 AND name=$2 AND address=$3 AND disabled_at IS NULL)=1
 FOR NO KEY UPDATE`, project, name, cfg.Address).Scan(&node, &env, &credential)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", true, policyError("无法核对当前环境的已登记节点")
	}
	var candidate, digest string
	if action != "uninstall" {
		err = tx.QueryRowContext(ctx, `SELECT version,digest FROM relay_node_agent_candidates
 WHERE node_id=$1 AND project_id=$2 AND role=$3 AND token_hash=$4 AND ($5='' OR version=$5)
 ORDER BY received_at DESC,version DESC LIMIT 1`, node, project, role, credential, version).Scan(&candidate, &digest)
		if err != nil {
			return "", true, policyError("节点尚未登记已批准的对应角色发行包")
		}
	}
	if err = s.expireNodeProvision(ctx, tx, project, node); err != nil {
		return "", true, policyError("无法核对节点维护回执")
	}
	var pending, pendingRole, pendingAction, pendingDigest string
	var pendingDirectory int
	err = tx.QueryRowContext(ctx, `SELECT id,role,action,coalesce(digest,''),coalesce((role_config->>'directoryId')::int,0)
 FROM relay_node_agent_installs WHERE node_id=$1 AND status IN('queued','leased')`, node).
		Scan(&pending, &pendingRole, &pendingAction, &pendingDigest, &pendingDirectory)
	if err == nil {
		if !isBasementProvision(pending) && pendingRole == role && pendingAction == action && pendingDigest == digest && pendingDirectory == id {
			return pending, true, tx.Commit()
		}
		return "", true, policyError("节点已有未结束的维护任务")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", true, policyError("无法读取节点待办任务")
	}
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_role_active WHERE project_id=$1 AND node_id=$2 AND role=$3 AND app_id=$4 AND directory_id=$5)`,
		project, node, role, app, id).Scan(&active)
	if err != nil || active == (action == "install") {
		return "", true, policyError("角色当前安装状态与维护动作不符")
	}
	if err = checkRoleTopology(ctx, tx, project, cfg, action, node); err != nil {
		return "", true, err
	}
	job := uid()
	identity := nodeRoleProvisionIdentity{id: node, name: name, environment: env, credential: credential}
	if err := s.writeRoleProvision(ctx, tx, project, actor, job, action, candidate, digest, identity, cfg); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) {
			return "", true, err
		}
		return "", true, policyError("无法保存角色维护任务")
	}
	return job, true, tx.Commit()
}

type nodeRoleProvisionIdentity struct {
	id, name, environment, credential string
}

func (s *Server) writeRoleProvision(ctx context.Context, tx *sql.Tx, project, actor, job, action, version, digest string,
	node nodeRoleProvisionIdentity, cfg nodeprovision.RoleConfig) error {
	raw, _ := json.Marshal(cfg)
	_, err := tx.ExecContext(ctx, `INSERT INTO relay_node_agent_installs(id,node_id,project_id,actor,node_name,node_address,node_environment,
 node_token_hash,action,version,digest,status,role,role_config) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,nullif($10,''),nullif($11,''),'queued',$12,$13)`,
		job, node.id, project, actor, node.name, cfg.Address, node.environment, node.credential, action, version, digest, cfg.Role, string(raw))
	if err != nil {
		return err
	}
	if err := audit(ctx, tx, project, actor, "node."+cfg.Role+"."+action, node.id); err != nil {
		return err
	}
	return s.roleEnvironmentSQL(ctx, tx, project, func() error {
		_, err := tx.ExecContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,target_id,host_name,host_ip,operate_type,
 operate_result,operate_log,created_by,created_date) VALUES($1,$2,$3,$4,$5,$6,'queued',$7,$8,now())`,
			cfg.Application, cfg.Role, cfg.Directory, node.name, cfg.Address, action, job, actor)
		return err
	})
}

func checkRoleTopology(ctx context.Context, tx *sql.Tx, project string, cfg nodeprovision.RoleConfig, action, node string) error {
	if action != "uninstall" && cfg.Parent > 0 {
		var parent string
		err := tx.QueryRowContext(ctx, `SELECT p.node_id FROM (`+noderoleevidence.CurrentRouter+`) p
 WHERE p.project_id=$1 AND p.app_id=$2 AND p.directory_id=$3 AND p.endpoint=$4`,
			project, cfg.Application, cfg.Parent, cfg.ParentAddress).Scan(&parent)
		if err != nil || (parent == node && cfg.Role == "router") {
			return policyError("需要本环境已就绪的已登记父路由")
		}
	}
	if action == "uninstall" && cfg.Role == "router" {
		var child bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_role_active
 WHERE project_id=$1 AND app_id=$2 AND config->>'parentId'=$3)
 OR EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE project_id=$1 AND role_config->>'application'=$2
 AND role_config->>'parentId'=$3 AND status IN ('queued','leased'))`, project, cfg.Application, strconv.Itoa(cfg.Directory)).Scan(&child)
		if err != nil || child {
			return policyError("仍有主节点或子路由绑定此路由")
		}
	}
	return nil
}

func decodeRoleBinding(raw []byte) (nodeprovision.RoleConfig, error) {
	var cfg nodeprovision.RoleConfig
	if err := json.Unmarshal(raw, &cfg); err != nil || !nodeprovision.ValidRoleConfig(cfg) {
		return cfg, policyError("节点角色拓扑无效")
	}
	return cfg, nil
}

func (s *Server) validateRoleWork(ctx context.Context, tx *sql.Tx, project, node, role, action string, raw []byte) (*nodeprovision.RoleConfig, error) {
	cfg, err := decodeRoleBinding(raw)
	if err != nil || cfg.Role != role {
		return nil, policyError("角色任务载荷无效")
	}
	err = s.roleEnvironmentSQL(ctx, tx, project, func() error {
		current, _, _, e := readRoleConfig(ctx, tx, cfg.Application, role, cfg.Directory)
		if e != nil || !nodeprovision.SameRoleConfig(current, cfg) {
			return policyError("角色目录或父路由发生变化")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &cfg, checkRoleTopology(ctx, tx, project, cfg, action, node)
}

func (s *Server) finishNodeRoleProvision(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, job, role string, in nodeprovision.Result) error {
	var config []byte
	var action, version, actor string
	err := tx.QueryRowContext(ctx, `SELECT role_config,action,coalesce(version,''),actor FROM relay_node_agent_installs q
 WHERE id=$1 AND node_id=$2 AND project_id=$3 AND role=$4 AND status='leased' AND lease_hash=$5 AND lease_until>=clock_timestamp()
 AND q.action IN ('install','upgrade','uninstall') AND `+validProvisionTarget+`
 AND (($6='failed' AND $7='' AND $8='') OR
 ($6='succeeded' AND q.action='uninstall' AND $7='' AND $8='') OR
 (($6='succeeded' AND q.action IN('install','upgrade') AND $7=q.digest OR
  $6='rolled_back' AND q.action='upgrade' AND $7<>q.digest AND EXISTS(SELECT 1 FROM relay_node_role_active a
   WHERE a.node_id=q.node_id AND a.project_id=q.project_id AND a.role=q.role AND a.digest=$7))
 AND EXISTS(SELECT 1 FROM relay_node_agent_boot_observations b WHERE b.node_id=q.node_id AND b.project_id=q.project_id
 AND b.token_hash=q.node_token_hash AND b.role=q.role AND b.nonce_hash=$8 AND b.digest=$7 AND b.observed_at>=q.claimed_at
 AND `+noderoleevidence.LatestChildBoot("b")+`)
 AND (((q.role_config->>'parentId')::integer<1 AND q.role='router') OR EXISTS(SELECT 1 FROM relay_node_role_events e
  JOIN (`+noderoleevidence.CurrentRouter+`) p ON p.project_id=e.project_id AND p.app_id=q.role_config->>'application'
  AND p.node_id=e.parent_node AND p.directory_id=e.parent_directory AND p.endpoint=q.role_config->>'parentAddress'
  WHERE e.project_id=q.project_id AND e.child_node=q.node_id AND e.child_role=q.role AND e.parent_directory=(q.role_config->>'parentId')::integer
  AND e.received_at>=q.claimed_at AND e.received_at>=p.boot_at AND e.child_nonce=$8)))) FOR UPDATE`, job, agent.ID, agent.Project, role, releaseHash([]byte(in.Lease)),
		in.Status, in.Digest, bootObservationKey(in.Nonce)).Scan(&config, &action, &version, &actor)
	if errors.Is(err, sql.ErrNoRows) {
		// An acknowledged result may be retried when the HTTP response is lost.
		var same bool
		if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_installs
 WHERE id=$1 AND node_id=$2 AND project_id=$3 AND role=$4 AND lease_hash=$5 AND status=$6 AND coalesce(observed_digest,'')=$7
 AND action IN ('install','upgrade','uninstall'))`,
			job, agent.ID, agent.Project, role, releaseHash([]byte(in.Lease)), in.Status, in.Digest).Scan(&same); e == nil && same {
			return tx.Commit()
		}
		return &releaseError{409, "角色任务、租约或本地服务回执不匹配"}
	}
	if err != nil {
		return err
	}
	cfg, err := decodeRoleBinding(config)
	if err != nil {
		return err
	}
	if in.Status != "failed" {
		if _, err = s.validateRoleWork(ctx, tx, agent.Project, agent.ID, role, action, config); err != nil {
			return &releaseError{409, "角色目录或拓扑已变化"}
		}
	}
	err = s.recordRoleDirectoryResult(ctx, tx, agent.Project, agent.ID, job, action, in.Status, version, in.Digest, cfg)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE relay_node_agent_installs SET
 status=$2,observed_digest=nullif($3,''),finished_at=clock_timestamp() WHERE id=$1`, job, in.Status, in.Digest); err != nil {
		return err
	}
	if err = audit(ctx, tx, agent.Project, actor, "node."+role+"."+action+"."+in.Status, agent.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) recordRoleDirectoryResult(ctx context.Context, tx *sql.Tx, project, node, job, action, state, version, digest string, cfg nodeprovision.RoleConfig) error {
	if state == "succeeded" {
		var err error
		if action == "uninstall" {
			_, err = tx.ExecContext(ctx, "DELETE FROM relay_node_role_active WHERE node_id=$1 AND project_id=$2 AND role=$3", node, project, cfg.Role)
		} else {
			raw, _ := json.Marshal(cfg)
			_, err = tx.ExecContext(ctx, `INSERT INTO relay_node_role_active(project_id,node_id,role,app_id,directory_id,config,version,digest)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT(project_id,role,directory_id) DO UPDATE SET version=EXCLUDED.version,digest=EXCLUDED.digest,
 observed_at=clock_timestamp(),stopped_at=NULL,config=EXCLUDED.config WHERE relay_node_role_active.node_id=EXCLUDED.node_id`,
				project, node, cfg.Role, cfg.Application, cfg.Directory, string(raw), version, digest)
		}
		if err != nil {
			return err
		}
	}
	if state == "rolled_back" {
		if _, err := tx.ExecContext(ctx, "UPDATE relay_node_role_active SET observed_at=clock_timestamp() WHERE node_id=$1 AND project_id=$2 AND role=$3 AND digest=$4", node, project, cfg.Role, digest); err != nil {
			return err
		}
	}
	return s.roleEnvironmentSQL(ctx, tx, project, func() error {
		if state == "succeeded" {
			code := 0
			if action == "uninstall" {
				code = 1
			}
			_, err := tx.ExecContext(ctx, "UPDATE "+roleDirectoryTable(cfg.Role)+
				" SET state=$3,version=nullif($4,''),last_updated_date=clock_timestamp() WHERE app_id=$1 AND id=$2",
				cfg.Application, cfg.Directory, code, version)
			if err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE ap_operate_log_t SET operate_result=$3,last_updated_date=clock_timestamp()
 WHERE app_id=$1 AND operate_log=$2`, cfg.Application, job, state)
		return err
	})
}
