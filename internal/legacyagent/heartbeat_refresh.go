package legacyagent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	heartbeatDiscovery    = "heartbeat-discovery"
	heartbeatReadTimeout  = 75 * time.Second
	heartbeatClaimSeconds = 90
)

func (s Service) refreshFromHeartbeatProvider(r *http.Request, target table, kind string) (doc, error) {
	ctx := r.Context()
	receipt, err := s.claimHeartbeatRefresh(r, kind)
	if err != nil {
		return nil, err
	}
	if receipt == 0 {
		return fail("当前环境已有心跳目录刷新正在进行"), nil
	}
	readCtx, cancel := context.WithTimeout(ctx, heartbeatReadTimeout)
	hosts, err := s.heartbeats.readSnapshot(readCtx, kind, actor(r))
	cancel()
	if err != nil {
		status, summary := "unknown", "管理服务的心跳目录未确认"
		if errors.Is(err, errHeartbeatRejected) {
			status, summary = "rejected", "管理服务拒绝查询心跳目录"
		}
		s.recordHeartbeatFailure(ctx, receipt, app(r), kind, status)
		return fail(summary), nil
	}
	skipped, err := s.applyHeartbeatSnapshot(r, target, kind, receipt, hosts)
	if err != nil {
		s.recordHeartbeatFailure(ctx, receipt, app(r), kind, "unknown")
		if errors.Is(err, errHeartbeatClaimLost) {
			return fail("此心跳目录刷新已过期，请核对较新的刷新结果"), nil
		}
		return nil, err
	}
	if skipped > 0 {
		return fail(fmt.Sprintf("已刷新可确认的心跳目录，仍有 %d 个节点的身份或链路待核对", skipped)), nil
	}
	if kind == "router" {
		return message("同步路由数据成功"), nil
	}
	return message("刷新节点列表成功"), nil
}

const heartbeatDispatched = `operate_type='refresh' AND operate_log='heartbeat-discovery' AND operate_result='dispatched'`

var errHeartbeatClaimLost = errors.New("heartbeat refresh claim expired or superseded")

func lockHeartbeatRefresh(ctx context.Context, tx *sql.Tx, scope string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1),hashtext(json_build_array(current_schema(),$2::text)::text))`, heartbeatDiscovery, scope)
	return err
}

func (s Service) claimHeartbeatRefresh(r *http.Request, kind string) (int64, error) {
	ctx, scope := r.Context(), app(r)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := lockHeartbeatRefresh(ctx, tx, scope); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ap_operate_log_t SET operate_result='unknown' WHERE app_id=$1 AND `+heartbeatDispatched+`
 AND created_date<=clock_timestamp()-make_interval(secs=>$2)`, scope, heartbeatClaimSeconds); err != nil {
		return 0, err
	}
	var receipt int64
	err = tx.QueryRowContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,operate_type,operate_result,operate_log,created_by,created_date)
 SELECT $1,$2,'refresh','dispatched',$3,$4,clock_timestamp()
 WHERE NOT EXISTS (SELECT 1 FROM ap_operate_log_t WHERE app_id=$1 AND `+heartbeatDispatched+`) RETURNING id`,
		scope, kind, heartbeatDiscovery, actor(r)).Scan(&receipt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return receipt, tx.Commit()
}

func (s Service) recordHeartbeatFailure(ctx context.Context, receipt int64, scope, kind, status string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _ = s.db.ExecContext(ctx, `UPDATE ap_operate_log_t SET operate_result=CASE
 WHEN created_date<=clock_timestamp()-make_interval(secs=>$5) THEN 'unknown' ELSE $4 END
 WHERE id=$1 AND app_id=$2 AND target_type=$3 AND `+heartbeatDispatched, receipt, scope, kind, status, heartbeatClaimSeconds)
}

func (s Service) applyHeartbeatSnapshot(r *http.Request, target table, kind string, receipt int64, hosts map[string]heartbeatHost) (int, error) {
	ctx, scope := r.Context(), app(r)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Native receipts take the project lock before touching directory rows.
	// Inspect current installation evidence under that same lock, after the
	// remote request has returned and before locking the directory table.
	if s.scanLock != nil {
		if err := s.scanLock(ctx, tx, r.PathValue("project")); err != nil {
			return 0, err
		}
	}
	if err := lockHeartbeatRefresh(ctx, tx, scope); err != nil {
		return 0, err
	}
	var claimed int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM ap_operate_log_t WHERE id=$1 AND app_id=$2 AND target_type=$3 AND `+heartbeatDispatched+`
 AND created_date>clock_timestamp()-make_interval(secs=>$4) FOR UPDATE`, receipt, scope, kind, heartbeatClaimSeconds).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errHeartbeatClaimLost
	}
	if err != nil {
		return 0, err
	}
	// Directory hostnames have no unique constraint. This lock keeps imports
	// and explicit saves from racing the snapshot's duplicate check.
	if _, err := tx.ExecContext(ctx, "LOCK TABLE "+target.name+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return 0, err
	}
	protected := heartbeatManagedRows{ids: map[int]bool{}, addresses: map[string]bool{}}
	if s.scanLock != nil {
		protected, err = readHeartbeatManagedRows(ctx, tx, r.PathValue("project"), scope, kind, target)
		if err != nil {
			return 0, err
		}
	}
	reportBinding, _ := s.heartbeats.AgentReportBinding(r.PathValue("project"), scope)
	if s.roleAction != nil {
		if err := protected.reserveManagedHosts(ctx, tx, r.PathValue("project"), scope, kind); err != nil {
			return 0, err
		}
		if reportBinding == "" {
			reportBinding = localCMDBReportBinding
		}
	}
	skipped, err := reconcileHeartbeatDirectory(r, tx, kind, target, hosts, receipt, reportBinding, protected)
	if err != nil {
		return 0, err
	}
	status := "completed"
	if skipped > 0 {
		status = "partial"
	}
	if _, err = tx.ExecContext(ctx, `UPDATE ap_operate_log_t SET operate_result=$4 WHERE id=$1 AND app_id=$2 AND target_type=$3 AND `+heartbeatDispatched,
		receipt, scope, kind, status); err != nil {
		return 0, err
	}
	return skipped, tx.Commit()
}

func reconcileHeartbeatDirectory(r *http.Request, tx *sql.Tx, kind string, target table, hosts map[string]heartbeatHost, refreshID int64, reportBinding string, protected heartbeatManagedRows) (int, error) {
	ctx, scope := r.Context(), app(r)
	names := make([]string, 0, len(hosts))
	for name := range hosts {
		names = append(names, name)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,app_id,host_name FROM `+target.name+` WHERE host_name=ANY($1)`, pq.Array(names))
	if err != nil {
		return 0, err
	}
	entries, err := readDocs(rows, []field{{"id", "id"}, {"app_id", "appId"}, {"host_name", "hostName"}})
	if err != nil {
		return 0, err
	}
	localIDs, foreignNames := make(map[string][]int), make(map[string]bool)
	for _, row := range entries {
		name := txt(row["hostName"])
		if txt(row["appId"]) == scope {
			localIDs[name] = append(localIDs[name], num(row["id"]))
		} else {
			foreignNames[name] = true
		}
	}
	routes, err := loadHeartbeatRoutes(ctx, tx, scope)
	if err != nil {
		return 0, err
	}
	if kind == "agent" {
		err = routes.loadMasters(ctx, tx, scope)
		if err != nil {
			return 0, err
		}
	}
	// Match the released order: add unseen hostnames first, with an ancestor
	// inserted before its child; then mark absences and refresh existing rows.
	sort.Slice(names, func(i, j int) bool {
		a, b := hosts[names[i]], hosts[names[j]]
		if len(a.RouterChain) != len(b.RouterChain) {
			return len(a.RouterChain) < len(b.RouterChain)
		}
		return names[i] < names[j]
	})
	skipped := 0
	var reportAgents []int
	for _, name := range names {
		if len(localIDs[name]) != 0 {
			continue
		}
		if foreignNames[name] || protected.names[strings.ToLower(name)] || protected.addresses[hosts[name].IP] {
			skipped++
			continue
		}
		id, err := routes.reconcile(r, tx, kind, 0, hosts[name])
		if err != nil {
			return 0, err
		}
		if id == 0 {
			skipped++
			continue
		}
		if kind == "agent" && reportBinding != "" {
			reportAgents = append(reportAgents, id)
		}
	}
	if len(reportAgents) > 0 {
		if err := queueNewAgentReports(r, tx, refreshID, reportBinding, reportAgents); err != nil {
			return 0, err
		}
	}
	protectedIDs := make([]int, 0, len(protected.ids))
	for id := range protected.ids {
		protectedIDs = append(protectedIDs, id)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+target.name+` SET state=1,last_updated_by=$2,last_updated_date=clock_timestamp()
 WHERE app_id=$1 AND state=0 AND (host_name IS NULL OR NOT(host_name=ANY($3))) AND NOT(id=ANY($4))`,
		scope, actor(r), pq.Array(names), pq.Array(protectedIDs)); err != nil {
		return 0, err
	}
	for _, name := range names {
		switch ids := localIDs[name]; len(ids) {
		case 0:
			continue
		case 1:
			if protected.ids[ids[0]] {
				continue
			}
			if protected.names[strings.ToLower(name)] || protected.addresses[hosts[name].IP] {
				break
			}
			applied, err := routes.reconcile(r, tx, kind, ids[0], hosts[name])
			if err != nil {
				return 0, err
			}
			if applied != 0 {
				continue
			}
		}
		skipped++
	}
	return skipped, nil
}

type heartbeatRoutes struct {
	parentByRouter map[int]int
	routersByIP    map[string][]int
	mastersByIP    map[string][]heartbeatMaster
}

type heartbeatMaster struct{ id, router int }

func loadHeartbeatRoutes(ctx context.Context, tx *sql.Tx, scope string) (heartbeatRoutes, error) {
	routes := heartbeatRoutes{parentByRouter: map[int]int{}, routersByIP: map[string][]int{}, mastersByIP: map[string][]heartbeatMaster{}}
	rows, err := tx.QueryContext(ctx, "SELECT id,coalesce(host_ip,''),coalesce(parent_id,0) FROM ap_router_t WHERE app_id=$1 ORDER BY id FOR SHARE", scope)
	if err != nil {
		return routes, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent int
		var ip string
		if err := rows.Scan(&id, &ip, &parent); err != nil {
			return routes, err
		}
		routes.parentByRouter[id] = parent
		routes.routersByIP[ip] = append(routes.routersByIP[ip], id)
	}
	return routes, rows.Err()
}

func (h heartbeatRoutes) loadMasters(ctx context.Context, tx *sql.Tx, scope string) error {
	rows, err := tx.QueryContext(ctx, "SELECT id,host_ip,coalesce(router_id,0) FROM ap_master_t WHERE app_id=$1 AND host_ip IS NOT NULL ORDER BY id FOR SHARE", scope)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var master heartbeatMaster
		var ip string
		if err := rows.Scan(&master.id, &ip, &master.router); err != nil {
			return err
		}
		h.mastersByIP[ip] = append(h.mastersByIP[ip], master)
	}
	return rows.Err()
}

func (h heartbeatRoutes) reconcile(r *http.Request, tx *sql.Tx, kind string, id int, host heartbeatHost) (int, error) {
	if len(host.RouterChain) == 0 {
		return 0, nil
	}
	if kind == "router" {
		return h.reconcileRouter(r, tx, id, host)
	}
	return h.reconcileAgent(r, tx, id, host)
}

const heartbeatCreatedDescription = "由同步数据功能创建"

func (h heartbeatRoutes) reconcileRouter(r *http.Request, tx *sql.Tx, id int, host heartbeatHost) (int, error) {
	ctx, scope := r.Context(), app(r)
	parent := -1
	chain := host.RouterChain
	if len(chain) > 1 {
		ip, _, ok := heartbeatEndpoint(chain[len(chain)-2])
		parents := h.routersByIP[ip]
		if !ok || len(parents) != 1 || !h.validRouterParent(id, parents[0]) {
			return 0, nil
		}
		parent = parents[0]
	} else if id != 0 {
		// A one-hop observation updates the released row's status and version.
		// Only insertion uses the implicit root parent from that observation.
		parent = h.parentByRouter[id]
	}
	if id != 0 {
		_, err := tx.ExecContext(ctx, `UPDATE ap_router_t SET state=CASE WHEN state IS NULL OR state=1 THEN 0 ELSE state END,
 version=coalesce($3,version),parent_id=CASE WHEN $4::int=0 THEN parent_id ELSE $4 END,last_updated_by=$5,last_updated_date=clock_timestamp()
 WHERE app_id=$1 AND id=$2 AND (state IS NULL OR state=1 OR ($3::text IS NOT NULL AND version IS DISTINCT FROM $3)
 OR ($4<>0 AND parent_id IS DISTINCT FROM $4))`, scope, id, host.Version, parent, actor(r))
		if err == nil {
			h.parentByRouter[id] = parent
		}
		return id, err
	}
	_, port, valid := heartbeatEndpoint(chain[len(chain)-1])
	if !heartbeatIPv4(host.IP) || !valid {
		return 0, nil
	}
	err := tx.QueryRowContext(ctx, `INSERT INTO ap_router_t (app_id,parent_id,name,version,host_name,host_ip,state,tcp_port,description,created_by,created_date)
 VALUES($1,$2,$3,$4,$3,$5,0,$6,$7,$8,clock_timestamp()) RETURNING id`, scope, parent, host.Name, host.Version, host.IP, port, heartbeatCreatedDescription, actor(r)).Scan(&id)
	if err != nil {
		return 0, err
	}
	h.parentByRouter[id] = parent
	h.routersByIP[host.IP] = append(h.routersByIP[host.IP], id)
	return id, nil
}

func (h heartbeatRoutes) reconcileAgent(r *http.Request, tx *sql.Tx, id int, host heartbeatHost) (int, error) {
	ctx, scope := r.Context(), app(r)
	ip, _, ok := heartbeatEndpoint(host.RouterChain[len(host.RouterChain)-1])
	masters := h.mastersByIP[ip]
	if !ok || len(masters) != 1 {
		return 0, nil
	}
	master := masters[0]
	if _, owned := h.parentByRouter[master.router]; !owned {
		return 0, nil
	}
	masterID, routerID := strconv.Itoa(master.id), strconv.Itoa(master.router)
	if id != 0 {
		_, err := tx.ExecContext(ctx, `UPDATE ap_agent_t SET state=CASE WHEN state IS NULL OR state=1 THEN 0 ELSE state END,
 version=coalesce($3,version),master_id=$4,router_id=$5,last_updated_by=$6,last_updated_date=clock_timestamp()
 WHERE app_id=$1 AND id=$2 AND (state IS NULL OR state=1 OR ($3::text IS NOT NULL AND version IS DISTINCT FROM $3)
 OR master_id IS DISTINCT FROM $4 OR router_id IS DISTINCT FROM $5)`, scope, id, host.Version, masterID, routerID, actor(r))
		return id, err
	}
	port, err := heartbeatAgentPort(host.AgentFilePort)
	if err != nil || !heartbeatIPv4(host.IP) {
		return 0, nil
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO ap_agent_t(app_id,master_id,router_id,host_name,host_ip,version,state,tcp_port,description,created_by,created_date)
 VALUES($1,$2,$3,$4,$5,$6,0,$7,$8,$9,clock_timestamp()) RETURNING id`, scope, masterID, routerID, host.Name, host.IP, host.Version, port, heartbeatCreatedDescription, actor(r)).Scan(&id)
	return id, err
}

func (h heartbeatRoutes) validRouterParent(child, parent int) bool {
	for hops := 0; hops < 10; hops++ {
		if parent == -1 {
			return true
		}
		if parent == child || parent <= 0 {
			return false
		}
		parent = h.parentByRouter[parent]
	}
	return false
}

func heartbeatEndpoint(raw string) (string, int, bool) {
	ip, value, ok := strings.Cut(raw, ":")
	ip = strings.TrimSpace(ip)
	port, err := strconv.Atoi(value)
	return ip, port, ok && heartbeatIPv4(ip) && err == nil && port > 0 && port <= 65535
}

func heartbeatIPv4(s string) bool {
	ip, err := netip.ParseAddr(s)
	return err == nil && ip.Is4()
}

func heartbeatAgentPort(raw json.RawMessage) (*int, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	value := string(raw)
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 32767 {
		return nil, errHeartbeatInvalid
	}
	return &port, nil
}
