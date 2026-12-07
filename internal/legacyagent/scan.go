package legacyagent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/lib/pq"
)

const maxScanTargets = 10000

type scanTarget struct {
	id                        int
	name, address, revision   string
	local, ambiguous, pending bool
}

type scanCatalog struct {
	nodes, installs, roles, siteActions bool
}

type scanScope struct {
	project, app, actor, kind string
	table                     table
}

func scanIDs(value any) ([]int32, bool) {
	if value == nil {
		return nil, true
	}
	items, ok := value.([]any)
	if !ok || len(items) > maxScanTargets {
		return nil, false
	}
	ids := make([]int32, 0, len(items))
	for _, item := range items {
		id, err := strconv.ParseInt(txt(item), 10, 32)
		if err != nil {
			return nil, false
		}
		ids = append(ids, int32(id))
	}
	return ids, true
}

func scanMessage(kind string, complete bool) string {
	label := map[string]string{"agent": "节点", "master": "主节点", "router": "路由"}[kind]
	if complete {
		return "扫描" + label + "状态完成！"
	}
	return "扫描" + label + "状态失败!"
}

func (s Service) scanNodeStates(r *http.Request, target table, kind string, in doc) (doc, error) {
	scope := scanScope{r.PathValue("project"), app(r), actor(r), kind, target}
	ids, ok := scanIDs(in[kind+"Ids"])
	if !ok || scope.project == "" || scope.app == "" {
		return fail(scanMessage(kind, false)), nil
	}
	ctx := r.Context()
	applied, unknown, site, err := s.scanDirectories(ctx, scope, ids, nil)
	if errors.Is(err, errScanLimit) {
		return fail("本应用目录节点数超过单次扫描上限"), nil
	}
	if err != nil {
		return nil, err
	}
	var siteFailed bool
	if s.heartbeats.Matches(scope.project, scope.app) && s.heartbeats.scanOperation(kind) != "" &&
		(len(site) != 0 || kind == "agent" && applied == 0 && unknown == 0) {
		readCtx, cancel := context.WithTimeout(ctx, 75*time.Second)
		var observed map[int]int
		observed, siteFailed, err = s.observeSiteScan(readCtx, scope, site)
		cancel()
		if err != nil {
			return nil, err
		}
		if len(observed) != 0 {
			var written int
			written, _, _, err = s.scanDirectories(ctx, scope, nil, &siteScanWrite{site, observed})
			if err != nil {
				return nil, err
			}
			applied += written
			unknown += len(site) - written
		} else {
			unknown += len(site)
		}
	} else {
		unknown += len(site)
	}
	complete := unknown == 0 && !siteFailed
	messageText, result := scanMessage(kind, complete), "completed"
	if !complete {
		result = "partial"
		if applied == 0 {
			result = "unknown"
		}
		if unknown != 0 {
			messageText += fmt.Sprintf(" 已核对 %d 个目录项，另有 %d 个目录项的身份、维护状态或观测结果待核对", applied, unknown)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,operate_type,operate_result,operate_log,created_by,created_date)
 VALUES($1,$2,'scan',$3,$4,$5,clock_timestamp())`, scope.app, kind, result, messageText, scope.actor); err != nil {
		return nil, err
	}
	if !complete {
		return fail(messageText), nil
	}
	return message(messageText), nil
}

var errScanLimit = errors.New("too many scan directories")

type siteScanWrite struct {
	targets []scanTarget
	states  map[int]int
}

func (s Service) scanDirectories(ctx context.Context, scope scanScope, ids []int32, siteWrite *siteScanWrite) (int, int, []scanTarget, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, nil, err
	}
	defer tx.Rollback()
	// This is also the lock taken by native and original Runtime lifecycle
	// claims. No Runtime network request runs inside this transaction.
	if s.scanLock != nil {
		err = s.scanLock(ctx, tx, scope.project)
	} else {
		_, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "liveops:release:project:"+scope.project)
	}
	if err != nil {
		return 0, 0, nil, err
	}
	// Directory imports and topology refresh can affect eligibility without
	// locking a selected row, for example by adding a duplicate hostname.
	if _, err = tx.ExecContext(ctx, "LOCK TABLE "+scope.table.name+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return 0, 0, nil, err
	}
	if scope.kind == "master" {
		if _, err = tx.ExecContext(ctx, "LOCK TABLE ap_router_t IN SHARE MODE"); err != nil {
			return 0, 0, nil, err
		}
	}
	if siteWrite != nil {
		for id := range siteWrite.states {
			ids = append(ids, int32(id))
		}
	}
	directories, catalog, err := readScanTargets(ctx, tx, scope, ids)
	if err != nil {
		return 0, 0, nil, err
	}
	write := make(map[int]int)
	var site []scanTarget
	unknown := 0
	if siteWrite == nil {
		var local []int32
		for _, d := range directories {
			switch {
			case d.pending || d.ambiguous:
				unknown++
			case d.local:
				local = append(local, int32(d.id))
			case validSiteRoleHost(d.name):
				site = append(site, d)
			default:
				unknown++
			}
		}
		write, err = scanLocalStates(ctx, tx, scope, catalog, local)
		if err != nil {
			return 0, 0, nil, err
		}
		unknown += len(local) - len(write)
	} else {
		before := make(map[int]scanTarget, len(siteWrite.targets))
		for _, d := range siteWrite.targets {
			before[d.id] = d
		}
		for _, d := range directories {
			if state, ok := siteWrite.states[d.id]; ok && before[d.id] == d && !d.local && !d.pending && !d.ambiguous {
				write[d.id] = state
			}
		}
	}
	applied, err := updateScanStates(ctx, tx, scope, directories, write)
	if err != nil {
		return 0, 0, nil, err
	}
	return applied, unknown, site, tx.Commit()
}

type scanQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readScanTargets(ctx context.Context, db scanQuerier, scope scanScope, ids []int32) ([]scanTarget, scanCatalog, error) {
	var catalog scanCatalog
	err := db.QueryRowContext(ctx, `SELECT to_regclass('nodes') IS NOT NULL,
 to_regclass('relay_node_agent_installs') IS NOT NULL,
 to_regclass('relay_node_role_active') IS NOT NULL, to_regclass('liveops_role_runtime') IS NOT NULL`).
		Scan(&catalog.nodes, &catalog.installs, &catalog.roles, &catalog.siteActions)
	if err != nil {
		return nil, catalog, err
	}
	match, exact, pending, detached := "false", "false", "false", "false"
	if catalog.nodes {
		match = `EXISTS(SELECT 1 FROM nodes n WHERE n.project_id=$2 AND
 ((d.host_name<>'' AND n.name=d.host_name) OR (d.host_ip<>'' AND n.address=d.host_ip)))`
		exact = `(SELECT count(*)=1 AND bool_and(COALESCE(n.name=d.host_name AND n.address=d.host_ip AND d.host_name<>'' AND d.host_ip<>'',false))
 FROM nodes n WHERE n.project_id=$2 AND ((d.host_name<>'' AND n.name=d.host_name) OR (d.host_ip<>'' AND n.address=d.host_ip)))`
	}
	if catalog.installs {
		bound := `((q.lifecycle_binding->>'application'=d.app_id AND q.lifecycle_binding->>'directoryId'=d.id::text)
  OR (q.role_config->>'application'=d.app_id AND q.role_config->>'directoryId'=d.id::text))`
		node := `(q.node_name=d.host_name AND q.node_address=d.host_ip AND d.host_name<>'' AND d.host_ip<>'')`
		pending = `EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=$2 AND q.role=$3 AND
 (q.status IN ('queued','leased') OR (q.status='unknown' AND q.action IN ('start','stop') AND q.lease_until>=statement_timestamp()))
 AND (` + bound + ` OR (q.role='agent' AND q.action IN ('install','upgrade','uninstall') AND ` + node + `)))`
		detached = `EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=$2 AND q.role=$3 AND ` + bound + `)`
	}
	if catalog.roles {
		detached += ` OR EXISTS(SELECT 1 FROM relay_node_role_active a WHERE a.project_id=$2 AND a.app_id=d.app_id AND a.role=$3 AND a.directory_id=d.id)`
	}
	if catalog.siteActions {
		pending += ` OR EXISTS(SELECT 1 FROM liveops_role_runtime o WHERE o.environment_id=$2 AND o.app_id=d.app_id AND o.role=$3 AND o.directory_id=d.id
 AND (o.outcome='dispatched' OR (o.outcome='unknown' AND o.reviewed_at IS NULL)))`
	}
	rows, err := db.QueryContext(ctx, `SELECT d.id,coalesce(d.host_name,''),coalesce(d.host_ip,''),d.xmin::text,
 `+exact+`, ((`+match+` OR `+detached+`) AND NOT (`+exact+`)) OR EXISTS(SELECT 1 FROM `+scope.table.name+` other
 WHERE other.app_id=d.app_id AND other.id<>d.id
 AND ((d.host_name<>'' AND other.host_name=d.host_name) OR (d.host_ip<>'' AND other.host_ip=d.host_ip))),
 (`+pending+`)
 FROM `+scope.table.name+` d WHERE d.app_id=$1 AND $2<>'' AND $3<>'' AND ($4::integer[] IS NULL OR d.id=ANY($4))
 ORDER BY d.id DESC LIMIT 10001`, scope.app, scope.project, scope.kind, nullableScanIDs(ids))
	if err != nil {
		return nil, catalog, err
	}
	defer rows.Close()
	var targets []scanTarget
	for rows.Next() {
		var d scanTarget
		if err := rows.Scan(&d.id, &d.name, &d.address, &d.revision, &d.local, &d.ambiguous, &d.pending); err != nil {
			return nil, catalog, err
		}
		targets = append(targets, d)
	}
	if len(targets) > maxScanTargets {
		return nil, catalog, errScanLimit
	}
	return targets, catalog, rows.Err()
}

func nullableScanIDs(ids []int32) any {
	if len(ids) == 0 {
		return nil
	}
	return pq.Array(ids)
}

func updateScanStates(ctx context.Context, tx *sql.Tx, scope scanScope, directories []scanTarget, states map[int]int) (int, error) {
	if len(states) == 0 {
		return 0, nil
	}
	ids, values := make([]int32, 0, len(states)), make([]int32, 0, len(states))
	revisions := make([]string, 0, len(states))
	for _, d := range directories {
		if state, ok := states[d.id]; ok {
			ids = append(ids, int32(d.id))
			values = append(values, int32(state))
			revisions = append(revisions, d.revision)
		}
	}
	result, err := tx.ExecContext(ctx, "UPDATE "+scope.table.name+` d SET state=v.state
 FROM unnest($2::integer[],$3::integer[],$4::text[]) AS v(id,state,revision)
 WHERE d.app_id=$1 AND d.id=v.id AND d.xmin::text=v.revision`,
		scope.app, pq.Array(ids), pq.Array(values), pq.Array(revisions))
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	return int(count), err
}

func (s Service) observeSiteScan(ctx context.Context, scope scanScope, directories []scanTarget) (map[int]int, bool, error) {
	states := make(map[int]int)
	byID := make(map[int]scanTarget, len(directories))
	ids := make([]int32, 0, len(directories))
	for _, d := range directories {
		byID[d.id] = d
		ids = append(ids, int32(d.id))
	}
	if len(ids) == 0 {
		result := s.heartbeats.scanSiteAgents(ctx, scope.actor, []string{})
		return states, result.failed, nil
	}
	if scope.kind == "agent" {
		current, _, err := readScanTargets(ctx, s.db, scope, ids)
		if err != nil {
			return nil, false, err
		}
		names := make([]string, 0, len(current))
		for _, d := range current {
			if byID[d.id] == d {
				names = append(names, d.name)
			}
		}
		if len(names) == 0 {
			return states, true, nil
		}
		result := s.heartbeats.scanSiteAgents(ctx, scope.actor, names)
		for _, d := range current {
			if state, ok := result.states[d.name]; ok && byID[d.id] == d {
				states[d.id] = state
			}
		}
		return states, result.failed, nil
	}
	for _, d := range directories {
		if ctx.Err() != nil {
			break
		}
		// Revalidate each per-host request immediately before dispatch.
		current, _, err := readScanTargets(ctx, s.db, scope, []int32{int32(d.id)})
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			return nil, false, err
		}
		if len(current) == 1 && current[0] == d {
			if state, ok := s.heartbeats.scanSiteRole(ctx, scope.kind, scope.actor, d.name); ok {
				states[d.id] = state
			}
		}
	}
	return states, false, nil
}
