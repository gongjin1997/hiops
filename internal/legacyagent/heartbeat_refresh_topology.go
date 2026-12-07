package legacyagent

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

const AgentTopologySchema = `CREATE TABLE relay_node_agent_topology (
 project_id text NOT NULL, node_id text NOT NULL, app_id text NOT NULL,
 node_name text NOT NULL, node_address text NOT NULL, node_environment text NOT NULL, node_token_hash text NOT NULL,
 master_id integer NOT NULL CHECK(master_id>0), router_id integer NOT NULL CHECK(router_id>0),
 master_node text NOT NULL, router_node text NOT NULL,
 applied_directory_id integer, applied_master_id integer, applied_router_id integer,
 actor text NOT NULL REFERENCES users(id), updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(project_id,node_id,app_id),
 FOREIGN KEY(project_id,node_id) REFERENCES nodes(project_id,id),
 FOREIGN KEY(project_id,master_node) REFERENCES nodes(project_id,id),
 FOREIGN KEY(project_id,router_node) REFERENCES nodes(project_id,id),
 CHECK ((applied_directory_id IS NULL AND applied_master_id IS NULL AND applied_router_id IS NULL)
 OR (applied_directory_id IS NOT NULL AND applied_master_id IS NOT NULL AND applied_router_id IS NOT NULL))
);
CREATE INDEX relay_node_agent_topology_master ON relay_node_agent_topology(project_id,master_node);
CREATE INDEX relay_node_agent_topology_router ON relay_node_agent_topology(project_id,router_node);
CREATE INDEX relay_node_agent_topology_actor ON relay_node_agent_topology(actor);`

var ErrAgentTopologyParent = errors.New("请选择当前部署目标中已有受管运行回执的主节点及路由")

type AgentTopologyMaster struct {
	MasterID   int    `json:"masterId"`
	RouterID   int    `json:"routerId"`
	Name       string `json:"name"`
	HostName   string `json:"hostName"`
	HostIP     string `json:"hostIp"`
	RouterName string `json:"routerName"`

	masterNode, routerNode, environment string
}

type AgentTopologyView struct {
	NodeID            string                `json:"nodeId"`
	Environment       string                `json:"environment"`
	MasterID          *int                  `json:"masterId"`
	RouterID          *int                  `json:"routerId"`
	Status            string                `json:"status"`
	Masters           []AgentTopologyMaster `json:"masters"`
	DirectoryMasterID string                `json:"directoryMasterId"`
	DirectoryRouterID string                `json:"directoryRouterId"`
}

type managedAgentNode struct{ name, address, environment, credential string }

const pendingHeartbeatJob = `(q.status IN ('queued','leased') OR
 (q.status='unknown' AND q.action IN ('start','stop') AND q.lease_until>=statement_timestamp()))`

func managedAgentMasters(ctx context.Context, tx *sql.Tx, project, scope, environment string) ([]AgentTopologyMaster, error) {
	// The role observation verifies the boot and current receipt from the
	// parent. The joins pin both authorized directory entries and node IDs.
	rows, err := tx.QueryContext(ctx, `WITH obs(id,state,version,parent) AS (`+observedRoleDirectory(masters.name)+`)
 SELECT m.id,r.id,coalesce(nullif(m.name,''),m.host_name),m.host_name,m.host_ip,coalesce(nullif(r.name,''),r.host_name),n.id,pn.id,n.environment
 FROM obs JOIN ap_master_t m ON m.id=obs.id AND m.app_id=$1 AND obs.state=0 AND obs.parent=m.router_id
 JOIN relay_node_role_active a ON a.project_id=$2 AND a.app_id=$1 AND a.directory_id=m.id AND a.role='master'
 JOIN nodes n ON n.id=a.node_id AND n.project_id=a.project_id AND n.name=m.host_name AND n.address=m.host_ip AND n.disabled_at IS NULL
 JOIN ap_router_t r ON r.id=m.router_id AND r.app_id=m.app_id
 JOIN relay_node_role_active p ON p.project_id=$2 AND p.app_id=$1 AND p.directory_id=r.id AND p.role='router'
 JOIN nodes pn ON pn.id=p.node_id AND pn.project_id=p.project_id AND pn.name=r.host_name AND pn.address=r.host_ip
  AND pn.disabled_at IS NULL AND pn.environment=n.environment
 WHERE ($4='' OR n.environment=$4) AND a.config->'ports'=jsonb_build_array(m.pub_port,m.rep_port)
 AND a.config->>'role'='master' AND a.config->>'application'=$1 AND a.config->>'directoryId'=m.id::text
 AND p.config->>'role'='router' AND p.config->>'application'=$1 AND p.config->>'directoryId'=r.id::text
 AND (p.config->'ports'->>0)=r.tcp_port::text AND p.config->>'parentId'=coalesce(r.parent_id,-1)::text
 AND EXISTS(SELECT 1 FROM relay_node_agent_boot_observations b WHERE b.project_id=$2 AND b.node_id=pn.id AND b.role='router'
  AND b.digest=p.digest AND b.token_hash=pn.token_hash AND p.observed_at>=b.observed_at AND `+latestDirectoryRoleBoot("b")+`)
 AND EXISTS (SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=$2 AND q.node_id=n.id AND q.role='master'
  AND q.status='succeeded' AND q.action IN ('install','upgrade') AND q.digest=a.digest AND q.role_config=a.config AND q.node_token_hash=n.token_hash
  AND q.node_name=n.name AND q.node_address=n.address AND q.node_environment=n.environment)
 AND EXISTS (SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=$2 AND q.node_id=pn.id AND q.role='router'
  AND q.status='succeeded' AND q.action IN ('install','upgrade') AND q.digest=p.digest AND q.role_config=p.config AND q.node_token_hash=pn.token_hash
  AND q.node_name=pn.name AND q.node_address=pn.address AND q.node_environment=pn.environment)
 AND NOT EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=$2 AND `+pendingHeartbeatJob+`
  AND ((q.node_id=n.id AND q.role='master') OR (q.node_id=pn.id AND q.role='router')))
 ORDER BY m.id FOR SHARE OF m,r`, scope, project, "master", environment)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	options := []AgentTopologyMaster{}
	for rows.Next() {
		var m AgentTopologyMaster
		if err := rows.Scan(&m.MasterID, &m.RouterID, &m.Name, &m.HostName, &m.HostIP, &m.RouterName, &m.masterNode, &m.routerNode, &m.environment); err != nil {
			return nil, err
		}
		options = append(options, m)
	}
	return options, rows.Err()
}

// AgentTopology links an explicitly selected Master to an already registered
// node and its current credential. Legacy directory writes happen on refresh.
func AgentTopology(ctx context.Context, tx *sql.Tx, project, scope, node, actor string, master int, remove bool) (AgentTopologyView, error) {
	view := AgentTopologyView{NodeID: node, Status: "unbound"}
	var n managedAgentNode
	err := tx.QueryRowContext(ctx, `SELECT n.name,n.address,n.environment,
 CASE WHEN n.disabled_at IS NULL AND NOT EXISTS (SELECT 1 FROM nodes other WHERE other.project_id=n.project_id AND other.id<>n.id
 AND other.disabled_at IS NULL AND (lower(other.name)=lower(n.name) OR other.address=n.address)) THEN n.token_hash ELSE '' END
 FROM nodes n WHERE n.project_id=$1 AND n.id=$2 FOR SHARE`, project, node).Scan(&n.name, &n.address, &n.environment, &n.credential)
	if err != nil {
		return view, err
	}
	view.Environment = n.environment
	view.Masters, err = managedAgentMasters(ctx, tx, project, scope, n.environment)
	if err != nil {
		return view, err
	}
	if master > 0 {
		var selected AgentTopologyMaster
		for _, candidate := range view.Masters {
			if candidate.MasterID == master {
				selected = candidate
				break
			}
		}
		if selected.MasterID == 0 || n.credential == "" || !validManagedHeartbeatHost(n.name, n.address) {
			return view, ErrAgentTopologyParent
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO relay_node_agent_topology(project_id,node_id,app_id,node_name,node_address,node_environment,
 node_token_hash,master_id,router_id,master_node,router_node,actor) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
 ON CONFLICT(project_id,node_id,app_id) DO UPDATE SET node_name=excluded.node_name,node_address=excluded.node_address,
 node_environment=excluded.node_environment,node_token_hash=excluded.node_token_hash,master_id=excluded.master_id,
 router_id=excluded.router_id,master_node=excluded.master_node,router_node=excluded.router_node,actor=excluded.actor,updated_at=clock_timestamp()`,
			project, node, scope, n.name, n.address, n.environment, n.credential, master, selected.RouterID, selected.masterNode, selected.routerNode, actor)
	} else if remove {
		// Clear only the exact links last projected by this explicit binding.
		_, err = tx.ExecContext(ctx, `WITH removed AS (DELETE FROM relay_node_agent_topology WHERE project_id=$1 AND node_id=$2 AND app_id=$3
 RETURNING app_id,node_name,node_address,applied_directory_id,applied_master_id,applied_router_id)
 UPDATE ap_agent_t d SET master_id=NULL,router_id=NULL,last_updated_by=$4,last_updated_date=clock_timestamp()
 FROM removed t WHERE d.app_id=t.app_id AND d.id=t.applied_directory_id AND d.host_name=t.node_name AND d.host_ip=t.node_address
 AND d.master_id=t.applied_master_id::text AND d.router_id=t.applied_router_id::text`, project, node, scope, actor)
	}
	if err != nil {
		return view, err
	}
	var selected AgentTopologyMaster
	var current bool
	err = tx.QueryRowContext(ctx, `SELECT master_id,router_id,master_node,router_node,
 node_name=$4 AND node_address=$5 AND node_environment=$6 AND node_token_hash=$7 AND $7<>''
 FROM relay_node_agent_topology WHERE project_id=$1 AND node_id=$2 AND app_id=$3`, project, node, scope, n.name, n.address, n.environment, n.credential).
		Scan(&selected.MasterID, &selected.RouterID, &selected.masterNode, &selected.routerNode, &current)
	if err == nil {
		view.MasterID, view.RouterID = &selected.MasterID, &selected.RouterID
		view.Status = "unavailable"
		if current && selectedMaster(view.Masters, n.environment, selected.MasterID, selected.RouterID, selected.masterNode, selected.routerNode) {
			view.Status = "bound"
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return view, err
	}
	err = tx.QueryRowContext(ctx, `SELECT max(coalesce(master_id,'')),max(coalesce(router_id,'')) FROM ap_agent_t
 WHERE app_id=$1 AND host_name=$2 AND host_ip=$3 HAVING count(*)=1`, scope, n.name, n.address).
		Scan(&view.DirectoryMasterID, &view.DirectoryRouterID)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return view, err
}

func selectedMaster(options []AgentTopologyMaster, environment string, master, router int, masterNode, routerNode string) bool {
	for _, option := range options {
		if option.MasterID == master && option.RouterID == router && option.masterNode == masterNode && option.routerNode == routerNode && option.environment == environment {
			return true
		}
	}
	return false
}

func managedParentIDs(master, router int) (string, string) {
	return strconv.Itoa(master), strconv.Itoa(router)
}
