package legacyagent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"

	"liveops/internal/nodeprovision"
)

func (s Service) refreshManagedHeartbeat(r *http.Request, target table, kind string, useRuntime bool) (doc, error) {
	if s.scanLock == nil {
		var registered bool
		err := s.db.QueryRowContext(r.Context(), `SELECT to_regclass('nodes') IS NOT NULL
 AND to_regclass('relay_node_role_active') IS NOT NULL AND to_regclass('relay_node_agent_installs') IS NOT NULL`).Scan(&registered)
		if err != nil {
			return nil, err
		}
		if !registered {
			// Older directory-only registrations have no role receipt tables.
			// An exactly matched Router there has no evidence of a running role.
			if s.nativeRole == nil && kind == "router" {
				out, matched, err := s.scanRegisteredNodes(r, target, kind, "refresh")
				if err != nil || matched {
					return out, err
				}
			}
			return fail(providerUnavailable), nil
		}
	}
	skipped, err := s.applyManagedHeartbeat(r, target, kind, useRuntime)
	if err != nil {
		return nil, err
	}
	if useRuntime {
		result, err := s.refreshFromHeartbeatProvider(r, target, kind)
		if err != nil || result["code"] != "200" || skipped == 0 {
			return result, err
		}
	}
	if skipped > 0 {
		return fail(fmt.Sprintf("已刷新可确认的受管目录，仍有 %d 个节点的身份或拓扑待核对", skipped)), nil
	}
	if kind == "router" {
		return message("同步路由数据成功"), nil
	}
	return message("刷新节点列表成功"), nil
}

func (s Service) applyManagedHeartbeat(r *http.Request, target table, kind string, useRuntime bool) (int, error) {
	ctx, project, scope := r.Context(), r.PathValue("project"), app(r)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if s.scanLock != nil {
		if err := s.scanLock(ctx, tx, project); err != nil {
			return 0, err
		}
	}
	if err := lockHeartbeatRefresh(ctx, tx, scope); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "LOCK TABLE "+target.name+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return 0, err
	}
	var applied, skipped int
	var added []int
	if kind == "router" {
		applied, skipped, err = applyManagedRouters(r, tx)
		if err == nil && !useRuntime {
			var offline int
			offline, err = markUnobservedRegisteredRouters(r, tx)
			applied += offline
		}
	} else {
		applied, skipped, added, err = applyManagedAgents(r, tx, useRuntime)
	}
	if err != nil {
		return 0, err
	}
	if !useRuntime {
		var total int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+target.name+" WHERE app_id=$1", scope).Scan(&total); err != nil {
			return 0, err
		}
		skipped += total - applied
	}
	status := "completed"
	if skipped > 0 {
		status = "partial"
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,operate_type,operate_result,operate_log,created_by,created_date)
 VALUES($1,$2,'refresh',$3,$4,$5,clock_timestamp()) RETURNING id`, scope, kind, status, heartbeatDiscovery, actor(r)).Scan(&id)
	if err != nil {
		return 0, err
	}
	if len(added) > 0 {
		if err := queueNewAgentReports(r, tx, id, localCMDBReportBinding, added); err != nil {
			return 0, err
		}
	}
	return skipped, tx.Commit()
}

func markUnobservedRegisteredRouters(r *http.Request, tx *sql.Tx) (int, error) {
	var count int
	// An ordinary Agent heartbeat only identifies the host. Router state
	// can be online through a pinned role installation and its own receipts.
	err := tx.QueryRowContext(r.Context(), `WITH known AS (
 SELECT d.id,EXISTS (SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=n.project_id AND q.node_id=n.id
 AND q.role='router' AND q.node_token_hash=n.token_hash AND `+pendingHeartbeatJob+`
 AND ((q.role_config->>'application'=$1 AND q.role_config->>'directoryId'=d.id::text)
 OR (q.lifecycle_binding->>'application'=$1 AND q.lifecycle_binding->>'directoryId'=d.id::text))) pending
 FROM ap_router_t d JOIN nodes n ON n.project_id=$2 AND n.name=d.host_name AND n.address=d.host_ip AND n.address<>''
 WHERE d.app_id=$1 AND NOT EXISTS (SELECT 1 FROM relay_node_role_active a WHERE a.project_id=n.project_id AND a.app_id=$1
 AND a.role='router' AND a.directory_id=d.id)
 AND NOT EXISTS (SELECT 1 FROM nodes other WHERE other.project_id=n.project_id AND other.id<>n.id AND other.disabled_at IS NULL
 AND (lower(other.name)=lower(n.name) OR other.address=n.address))
 AND NOT EXISTS (SELECT 1 FROM ap_router_t other WHERE other.app_id=$1 AND other.id<>d.id
 AND (lower(other.host_name)=lower(d.host_name) OR other.host_ip=d.host_ip)) FOR SHARE OF n
 ), mark AS (UPDATE ap_router_t d SET state=1,last_updated_by=$3,last_updated_date=clock_timestamp()
 FROM known WHERE d.id=known.id AND d.state=0 AND NOT known.pending)
 SELECT count(DISTINCT id) FROM known`, app(r), r.PathValue("project"), actor(r)).Scan(&count)
	return count, err
}

func validManagedHeartbeatHost(name, address string) bool {
	ip, err := netip.ParseAddr(address)
	return err == nil && ip.Zone() == "" && !ip.IsMulticast() && !ip.IsUnspecified() && len(name) <= 64 && hostNamePattern.MatchString(name)
}

type managedAgentHeartbeat struct {
	node, name, address, environment, version string
	directory, master, router                 sql.NullInt32
	masterNode, routerNode                    string
	online, pending, collision, bound         bool
}

func readManagedAgents(ctx context.Context, tx *sql.Tx, project, scope string, useRuntime bool) ([]managedAgentHeartbeat, error) {
	rows, err := tx.QueryContext(ctx, `SELECT n.id,n.name,n.address,n.environment,coalesce(release.version,CASE WHEN latest.action IS NULL THEN candidate.version END,''),
 d.id,t.master_id,t.router_id,coalesce(t.master_node,''),coalesce(t.router_node,''),
 coalesce(n.disabled_at IS NULL AND n.last_seen>=statement_timestamp()-interval '2 minutes'
 AND (latest.action IS NULL OR latest.action NOT IN ('stop','uninstall'))
 AND (boot.digest IS NULL AND latest.action IS NULL OR boot.token_hash=n.token_hash
 AND (latest.action IS NULL OR (latest.observed_digest=boot.digest AND boot.observed_at>=latest.claimed_at))),false),
 EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.node_id=n.id AND q.project_id=n.project_id AND q.role='agent'
  AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address AND q.node_token_hash=n.token_hash
  AND (q.action NOT IN ('start','stop') OR (q.lifecycle_binding->>'application'=$1 AND q.lifecycle_binding->>'directoryId'=d.id::text)) AND `+pendingHeartbeatJob+`),
 EXISTS(SELECT 1 FROM nodes other WHERE other.project_id=n.project_id AND other.id<>n.id AND other.disabled_at IS NULL
  AND (lower(other.name)=lower(n.name) OR other.address=n.address))
 OR EXISTS(SELECT 1 FROM ap_agent_t x WHERE (lower(x.host_name)=lower(n.name) OR (x.app_id=$1 AND x.host_ip=n.address))
  AND (d.id IS NULL OR x.id<>d.id)),
 coalesce(t.node_name=n.name AND t.node_address=n.address AND t.node_environment=n.environment AND t.node_token_hash=n.token_hash,false)
 FROM nodes n
 LEFT JOIN LATERAL (SELECT a.id FROM ap_agent_t a WHERE a.app_id=$1 AND a.host_name=n.name AND a.host_ip=n.address ORDER BY a.id LIMIT 1) d ON true
 LEFT JOIN relay_node_agent_topology t ON t.project_id=n.project_id AND t.app_id=$1 AND t.node_id=n.id
 LEFT JOIN LATERAL (
 SELECT q.action,q.observed_digest,q.claimed_at,q.node_token_hash FROM relay_node_agent_installs q WHERE q.node_id=n.id AND q.project_id=n.project_id
  AND q.role='agent' AND q.status IN ('succeeded','rolled_back') AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address
  AND (q.action NOT IN ('start','stop') OR (q.lifecycle_binding->>'application'=$1 AND q.lifecycle_binding->>'directoryId'=d.id::text))
 ORDER BY q.finished_at DESC NULLS LAST,q.id DESC LIMIT 1) latest ON true
 LEFT JOIN LATERAL (
 SELECT b.digest,b.token_hash,b.observed_at FROM relay_node_agent_boot_observations b
 WHERE b.node_id=n.id AND b.project_id=n.project_id AND b.role='agent'
 ORDER BY b.observed_at DESC,b.nonce_hash DESC LIMIT 1) boot ON true
 LEFT JOIN LATERAL (
 SELECT q.version FROM relay_node_agent_installs q WHERE q.node_id=n.id AND q.project_id=n.project_id AND q.role='agent'
  AND q.status='succeeded' AND q.action IN ('install','upgrade') AND q.digest=boot.digest AND q.observed_digest=boot.digest
  AND q.node_token_hash=n.token_hash AND boot.token_hash=n.token_hash AND boot.observed_at>=q.claimed_at
  AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address
 ORDER BY q.finished_at DESC NULLS LAST,q.id DESC LIMIT 1) release ON true
 LEFT JOIN LATERAL (
 SELECT c.version FROM relay_node_agent_candidates c WHERE c.project_id=n.project_id AND c.node_id=n.id
  AND c.role='agent' AND c.token_hash=n.token_hash AND boot.token_hash=n.token_hash AND c.digest=boot.digest
 ORDER BY c.received_at DESC,c.version DESC LIMIT 1) candidate ON true
 WHERE n.project_id=$2 AND n.address<>'' AND (t.node_id IS NOT NULL OR latest.node_token_hash=n.token_hash
 OR latest.action='stop' OR candidate.version IS NOT NULL OR d.id IS NOT NULL AND NOT $3)
 ORDER BY n.id LIMIT 10001 FOR SHARE OF n`, scope, project, useRuntime)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []managedAgentHeartbeat
	for rows.Next() {
		var a managedAgentHeartbeat
		err := rows.Scan(&a.node, &a.name, &a.address, &a.environment, &a.version, &a.directory,
			&a.master, &a.router, &a.masterNode, &a.routerNode, &a.online, &a.pending, &a.collision, &a.bound)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if len(out) > 10000 {
		return nil, errHeartbeatInvalid
	}
	return out, rows.Err()
}

func applyManagedAgents(r *http.Request, tx *sql.Tx, useRuntime bool) (int, int, []int, error) {
	ctx, project, scope := r.Context(), r.PathValue("project"), app(r)
	agents, err := readManagedAgents(ctx, tx, project, scope, useRuntime)
	if err != nil {
		return 0, 0, nil, err
	}
	var masters []AgentTopologyMaster
	for _, a := range agents {
		if a.bound {
			masters, err = managedAgentMasters(ctx, tx, project, scope, "")
			if err != nil {
				return 0, 0, nil, err
			}
			break
		}
	}
	applied, skipped := 0, 0
	seen := map[int32]bool{}
	var added []int
	for _, a := range agents {
		if a.directory.Valid && !seen[a.directory.Int32] {
			seen[a.directory.Int32] = true
			applied++
		}
		if a.pending {
			continue
		}
		if a.collision || !validManagedHeartbeatHost(a.name, a.address) {
			skipped++
			continue
		}
		parent := a.bound && selectedMaster(masters, a.environment, int(a.master.Int32), int(a.router.Int32), a.masterNode, a.routerNode)
		if !a.directory.Valid && (!a.online || a.version == "") {
			continue
		}
		if !parent && (a.master.Valid || !a.directory.Valid) {
			skipped++
		}
		id, err := a.apply(r, tx, parent)
		if err != nil {
			return 0, 0, nil, err
		}
		if !a.directory.Valid && id > 0 {
			applied++
			added = append(added, id)
		}
	}
	return applied, skipped, added, nil
}

func (a managedAgentHeartbeat) apply(r *http.Request, tx *sql.Tx, parent bool) (int, error) {
	ctx, scope := r.Context(), app(r)
	id := int(a.directory.Int32)
	var master, router string
	if parent && a.online {
		master, router = managedParentIDs(int(a.master.Int32), int(a.router.Int32))
	}
	if id == 0 {
		if master == "" {
			return 0, nil
		}
		err := tx.QueryRowContext(ctx, `INSERT INTO ap_agent_t(app_id,master_id,router_id,host_name,host_ip,version,state,description,created_by,created_date)
 VALUES($1,$2,$3,$4,$5,$6,0,$7,$8,clock_timestamp()) RETURNING id`, scope, master, router, a.name, a.address, a.version, heartbeatCreatedDescription, actor(r)).Scan(&id)
		if err != nil {
			return 0, err
		}
	} else if a.online {
		_, err := tx.ExecContext(ctx, `UPDATE ap_agent_t SET state=CASE WHEN state IS NULL OR state=1 THEN 0 ELSE state END,
 version=coalesce(nullif($3,''),version),master_id=coalesce(nullif($4,''),master_id),router_id=coalesce(nullif($5,''),router_id),
 last_updated_by=$6,last_updated_date=clock_timestamp() WHERE app_id=$1 AND id=$2
 AND (state IS NULL OR state=1 OR $3<>'' AND version IS DISTINCT FROM $3 OR $4<>'' AND (master_id IS DISTINCT FROM $4 OR router_id IS DISTINCT FROM $5))`,
			scope, id, a.version, master, router, actor(r))
		if err != nil {
			return 0, err
		}
	} else if err := offlineManagedHeartbeat(ctx, tx, agentTable, scope, actor(r), id); err != nil {
		return 0, err
	}
	if master != "" {
		_, err := tx.ExecContext(ctx, `UPDATE relay_node_agent_topology SET applied_directory_id=$4,applied_master_id=master_id,applied_router_id=router_id
 WHERE project_id=$1 AND app_id=$2 AND node_id=$3 AND (applied_directory_id,applied_master_id,applied_router_id) IS DISTINCT FROM ($4,master_id,router_id)`,
			r.PathValue("project"), scope, a.node, id)
		return id, err
	}
	return id, nil
}

type managedRouterHeartbeat struct {
	id                                  int
	name, address, environment, version string
	config                              nodeprovision.RoleConfig
	online, pending, exists, collision  bool
}

func readManagedRouters(ctx context.Context, tx *sql.Tx, project, scope string) ([]managedRouterHeartbeat, error) {
	rows, err := tx.QueryContext(ctx, `WITH authorized_router AS (
 SELECT a.directory_id id,a.app_id,n.name host_name,n.address host_ip FROM relay_node_role_active a
 JOIN nodes n ON a.project_id=n.project_id AND a.node_id=n.id
 WHERE a.project_id=$2 AND a.app_id=$1 AND a.role=$3 AND a.config->>'address'=n.address
 ), obs(id,state,version,parent) AS (`+observedRoleDirectory("authorized_router")+`)
 SELECT a.directory_id,n.name,n.address,n.environment,a.version,a.config,
 obs.state=0 AND EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.node_id=n.id AND q.project_id=n.project_id
  AND q.role=a.role AND q.action IN ('install','upgrade') AND q.status='succeeded' AND q.role_config=a.config
  AND q.digest=a.digest AND q.node_token_hash=n.token_hash AND q.node_name=n.name AND q.node_address=n.address AND q.node_environment=n.environment),
 EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.node_id=n.id AND q.project_id=n.project_id AND q.role=a.role
  AND q.node_token_hash=n.token_hash AND `+pendingHeartbeatJob+`),
 coalesce(d.app_id=$1 AND d.host_name=n.name AND d.host_ip=n.address,false),
 coalesce(d.app_id<>$1 OR d.host_name IS DISTINCT FROM n.name OR d.host_ip IS DISTINCT FROM n.address,false) AND d.id IS NOT NULL
 OR EXISTS(SELECT 1 FROM ap_router_t x WHERE x.id<>a.directory_id AND (lower(x.host_name)=lower(n.name) OR (x.app_id=$1 AND x.host_ip=n.address)))
 OR EXISTS(SELECT 1 FROM nodes other WHERE other.project_id=n.project_id AND other.id<>n.id AND other.disabled_at IS NULL
  AND (lower(other.name)=lower(n.name) OR other.address=n.address))
 FROM obs JOIN relay_node_role_active a ON a.project_id=$2 AND a.app_id=$1 AND a.role=$3 AND a.directory_id=obs.id
 JOIN nodes n ON n.project_id=a.project_id AND n.id=a.node_id
 LEFT JOIN ap_router_t d ON d.id=a.directory_id ORDER BY a.directory_id`, scope, project, "router")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []managedRouterHeartbeat
	for rows.Next() {
		var router managedRouterHeartbeat
		var raw []byte
		if err := rows.Scan(&router.id, &router.name, &router.address, &router.environment, &router.version, &raw,
			&router.online, &router.pending, &router.exists, &router.collision); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &router.config); err != nil || !nodeprovision.ValidRoleConfig(router.config) || router.config.Role != "router" ||
			router.config.Application != scope || router.config.Directory != router.id || router.config.Address != router.address {
			router.collision = true
		}
		out = append(out, router)
	}
	if len(out) > 10000 {
		return nil, errHeartbeatInvalid
	}
	return out, rows.Err()
}

func applyManagedRouters(r *http.Request, tx *sql.Tx) (int, int, error) {
	ctx, project, scope := r.Context(), r.PathValue("project"), app(r)
	observations, err := readManagedRouters(ctx, tx, project, scope)
	if err != nil {
		return 0, 0, err
	}
	byID := make(map[int]managedRouterHeartbeat, len(observations))
	for _, row := range observations {
		byID[row.id] = row
	}
	applied, skipped := 0, 0
	checked, reachable := map[int]bool{}, map[int]bool{}
	var apply func(managedRouterHeartbeat) error
	apply = func(row managedRouterHeartbeat) error {
		id, parent := row.id, row.config.Parent
		if checked[id] {
			return nil
		}
		checked[id] = true
		if row.exists {
			applied++
		}
		if row.pending {
			return nil
		}
		if row.collision || !validManagedHeartbeatHost(row.name, row.address) {
			skipped++
			return nil
		}
		if ancestor, found := byID[parent]; row.online && found && ancestor.environment == row.environment {
			if err := apply(ancestor); err != nil {
				return err
			}
		}
		reachable[id] = row.online && (parent == -1 || reachable[parent] && byID[parent].environment == row.environment)
		if !reachable[id] {
			if row.exists {
				return offlineManagedHeartbeat(ctx, tx, routers, scope, actor(r), id)
			}
			return nil
		}
		if row.exists {
			_, err := tx.ExecContext(ctx, `UPDATE ap_router_t SET state=CASE WHEN state IS NULL OR state=1 THEN 0 ELSE state END,
 version=$3,parent_id=$4,last_updated_by=$5,last_updated_date=clock_timestamp()
 WHERE app_id=$1 AND id=$2 AND (state IS NULL OR state=1 OR version IS DISTINCT FROM $3 OR parent_id IS DISTINCT FROM $4)`,
				scope, id, row.version, parent, actor(r))
			return err
		}
		var httpPort *int
		if len(row.config.Ports) == 2 {
			httpPort = &row.config.Ports[1]
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO ap_router_t(id,app_id,parent_id,name,host_name,host_ip,version,state,tcp_port,http_port,description,created_by,created_date)
 VALUES($1,$2,$3,$4,$4,$5,$6,0,$7,$8,$9,$10,clock_timestamp())`, id, scope, parent, row.name, row.address, row.version,
			row.config.Ports[0], httpPort, heartbeatCreatedDescription, actor(r))
		if err == nil {
			applied++
		}
		return err
	}
	for _, row := range observations {
		if err := apply(row); err != nil {
			return 0, 0, err
		}
	}
	return applied, skipped, nil
}

func offlineManagedHeartbeat(ctx context.Context, tx *sql.Tx, target table, scope, actor string, id int) error {
	_, err := tx.ExecContext(ctx, "UPDATE "+target.name+" SET state=1,last_updated_by=$3,last_updated_date=clock_timestamp() WHERE app_id=$1 AND id=$2 AND state=0", scope, id, actor)
	return err
}
