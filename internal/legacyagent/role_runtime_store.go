package legacyagent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

// RoleRuntimeSchema keeps transport handoffs and replay guards in the same
// environment schema as their original-format operation log rows.
const RoleRuntimeSchema = `CREATE TABLE liveops_role_runtime (
 log_id integer PRIMARY KEY REFERENCES ap_operate_log_t(id),
 environment_id text NOT NULL, app_id text NOT NULL, actor text NOT NULL,
 role text NOT NULL CHECK (role IN ('agent','master','router')),
 directory_id integer NOT NULL CHECK (directory_id > 0),
 action text NOT NULL CHECK (action IN ('start','stop')),
 request_id text NOT NULL UNIQUE CHECK (request_id ~ '^[0-9a-f]{32}$'),
 request_key text NOT NULL CHECK (request_key ~ '^[0-9a-f]{64}$'),
 binding_sha256 text NOT NULL CHECK (binding_sha256 ~ '^[0-9a-f]{64}$'),
 directory_sha256 text NOT NULL CHECK (directory_sha256 ~ '^[0-9a-f]{64}$'),
 directory_state smallint,
 outcome text NOT NULL CHECK (outcome IN ('dispatched','success','fail','unknown')),
 due timestamptz NOT NULL,
 reviewed_at timestamptz,
 reviewed_by text,
 review_state text CHECK (review_state IN ('active','inactive')),
 review_note text CHECK (octet_length(review_note) BETWEEN 1 AND 4096),
 review_log_id integer UNIQUE REFERENCES ap_operate_log_t(id),
 UNIQUE(environment_id,app_id,actor,request_key),
 CHECK (num_nonnulls(reviewed_at,reviewed_by,review_state,review_note,review_log_id)=0 OR
  (outcome='unknown' AND num_nonnulls(reviewed_at,reviewed_by,review_state,review_note,review_log_id)=5))
);
CREATE UNIQUE INDEX liveops_role_runtime_open ON liveops_role_runtime(environment_id,app_id,role,directory_id)
 WHERE outcome='dispatched' OR (outcome='unknown' AND reviewed_at IS NULL);`

// RoleRuntimeMaintenanceSchema widens liveops_role_runtime so original site
// install, upgrade, and uninstall handoffs share the same replay and review fences.
const RoleRuntimeMaintenanceSchema = `ALTER TABLE liveops_role_runtime
 DROP CONSTRAINT liveops_role_runtime_action_check,
 ADD CONSTRAINT liveops_role_runtime_action_check CHECK (action IN ('start','stop','install','upgrade','uninstall'));`

const siteRoleTimeout = 100 * time.Second

var siteRoleKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type siteRoleRejection string

func (e siteRoleRejection) Error() string { return string(e) }

type siteRoleOperation struct {
	environment, app, actor, action string
	target                          RoleRuntimeTarget
	requestID, requestKey, binding  string
	logID                           int
	outcome                         string
	conflict                        bool
	review                          *SiteRoleReview
}

type siteRoleDirectory struct {
	name, ip, version, revision, created string
	state                                sql.NullInt16
	parentID, routerID                   int
	tcpPort, pubPort, repPort            int
}

type siteRoleTopology struct {
	target, parent, router siteRoleDirectory
}

func (s Service) siteRoleLifecycle(r *http.Request, role, action string, id int) (doc, bool, error) {
	p := s.heartbeats
	environment, appID := r.PathValue("project"), app(r)
	if !p.Matches(environment, appID) || !validSiteRoleAction(action) || p.siteRoleActionKey(action) == "" {
		return nil, false, nil
	}
	target, ok := p.siteRoles[siteRoleID{role, id}]
	if !ok {
		return nil, false, nil
	}
	op := siteRoleOperation{environment: environment, app: appID, actor: actor(r), target: target, action: action}
	op.binding = p.siteRoleBinding(action, target)
	if !heartbeatHeader(op.actor) {
		return fail("缺少已验证的节点运维操作者"), true, nil
	}
	headers := r.Header.Values("Idempotency-Key")
	if len(headers) > 0 {
		if len(headers) != 1 || !siteRoleKey.MatchString(headers[0]) {
			return fail("无效的节点运维请求标识"), true, nil
		}
		op.requestKey = siteRoleHash("explicit:" + headers[0])
	}
	before, password, dispatch, err := s.claimSiteRole(r.Context(), &op)
	if err != nil {
		var rejection siteRoleRejection
		if errors.As(err, &rejection) {
			return fail(rejection.Error()), true, nil
		}
		return nil, true, err
	}
	if !dispatch {
		return op.response(), true, nil
	}
	// Persist the handoff before the remote mutation. A canceled caller can
	// leave an unknown result, so no request context automatically retries it.
	ctx, cancel := context.WithTimeout(r.Context(), siteRoleTimeout)
	outcome := p.performSiteRole(ctx, op.actor, target.Role, target.HostName, action, siteRoleBody(target, before, action, password))
	cancel()
	persist, stop := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer stop()
	if err := s.finishSiteRole(persist, &op, before, outcome); err != nil {
		// The handoff remains durable. An expired handoff becomes unknown on
		// the next authorized site request and never sends another operation.
		op.outcome = "unknown"
	} else if op.outcome == "success" && target.Role == "agent" && action == "install" {
		if binding, configured := p.AgentReportBinding(op.environment, op.app); configured {
			reportCtx, reportCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
			receipt := p.reportNewAgent(reportCtx, op.environment, op.app, binding, op.actor, heartbeatHost{Name: target.HostName, IP: target.HostIP})
			_, _ = s.db.ExecContext(reportCtx, `INSERT INTO ap_operate_log_t(app_id,target_type,target_id,operate_type,operate_result,operate_log,host_ip,host_name,plugin_name,created_by,created_date)
 VALUES($1,'agent',$2,'reportHost',$3,$4,$5,$6,'base_agent',$7,clock_timestamp())`,
				op.app, target.DirectoryID, string(receipt.Outcome), op.requestID, target.HostIP, target.HostName, op.actor)
			reportCancel()
		}
	}
	return op.response(), true, nil
}

func (p *HeartbeatProvider) siteRoleBinding(action string, target RoleRuntimeTarget) string {
	key := p.siteRoleActionKey(action)
	data, _ := json.Marshal(struct {
		Endpoint, Key string
		Target        RoleRuntimeTarget
	}{p.config.URL, key, target})
	return siteRoleHash(string(data))
}

func (t siteRoleTopology) fingerprint() string {
	type identity struct {
		Name, IP, Version, Created string
		ParentID, RouterID         int
	}
	binding := func(row siteRoleDirectory) identity {
		return identity{row.name, row.ip, row.version, row.created, row.parentID, row.routerID}
	}
	data, _ := json.Marshal([3]identity{binding(t.target), binding(t.parent), binding(t.router)})
	return siteRoleHash(string(data))
}

func (t siteRoleTopology) fingerprintForAction(action string) string {
	if action == "start" || action == "stop" {
		return t.fingerprint()
	}
	type identity struct {
		Name, IP, Version, Created string
		ParentID, RouterID         int
		TCPPort, PubPort, RepPort  int
	}
	binding := func(row siteRoleDirectory) identity {
		return identity{row.name, row.ip, row.version, row.created, row.parentID, row.routerID, row.tcpPort, row.pubPort, row.repPort}
	}
	data, _ := json.Marshal([3]identity{binding(t.target), binding(t.parent), binding(t.router)})
	return siteRoleHash(string(data))
}

func siteRoleHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func loadSiteRoleReplay(ctx context.Context, tx *sql.Tx, op *siteRoleOperation) (bool, error) {
	var role, action, binding string
	var id int
	var review siteRoleReviewRow
	err := tx.QueryRowContext(ctx, `SELECT request_id,outcome,role,action,directory_id,binding_sha256,
 reviewed_by,review_state,review_note,reviewed_at FROM liveops_role_runtime
 WHERE environment_id=$1 AND app_id=$2 AND actor=$3 AND request_key=$4`,
		op.environment, op.app, op.actor, op.requestKey).Scan(&op.requestID, &op.outcome, &role, &action, &id, &binding,
		&review.actor, &review.state, &review.note, &review.time)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if role != op.target.Role || action != op.action || id != op.target.DirectoryID || binding != op.binding {
		return false, siteRoleRejection("请求标识已绑定到另一项节点运维操作")
	}
	op.review = review.value()
	return true, nil
}

func lockSiteRole(ctx context.Context, tx *sql.Tx, op *siteRoleOperation) error {
	// Match the native release lock before checking central ownership.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
		"liveops:release:project:"+op.environment); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('liveops-role-runtime'),
 hashtext(json_build_array(current_schema(),$1::text,$2::text)::text))`, op.environment, op.app)
	return err
}

func (s Service) claimSiteRole(ctx context.Context, op *siteRoleOperation) (siteRoleTopology, string, bool, error) {
	var before siteRoleTopology
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return before, "", false, err
	}
	defer tx.Rollback()
	if err := lockSiteRole(ctx, tx, op); err != nil {
		return before, "", false, err
	}
	if err := noNativeSiteRoleTarget(ctx, tx, op); err != nil {
		return before, "", false, err
	}
	if err := expireSiteRoleOperations(ctx, tx, op.environment, op.app, "", op.target.Role, op.target.DirectoryID); err != nil {
		return before, "", false, err
	}
	if op.requestKey != "" {
		found, err := loadSiteRoleReplay(ctx, tx, op)
		if err != nil {
			return before, "", false, err
		}
		if found {
			return before, "", false, tx.Commit()
		}
	}
	var originalAction string
	err = tx.QueryRowContext(ctx, `SELECT request_id,outcome,action FROM liveops_role_runtime
 WHERE environment_id=$1 AND app_id=$2 AND role=$3 AND directory_id=$4
 AND (outcome='dispatched' OR (outcome='unknown' AND reviewed_at IS NULL))`,
		op.environment, op.app, op.target.Role, op.target.DirectoryID).
		Scan(&op.requestID, &op.outcome, &originalAction)
	if err == nil {
		op.conflict = originalAction != op.action
		op.action = originalAction
		return before, "", false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return before, "", false, err
	}
	before, err = readSiteRoleTopology(ctx, tx, op, true)
	if err != nil {
		return before, "", false, err
	}
	if op.requestKey == "" {
		// Old callers need no extra header. An explicit fresh key allows a
		// deliberate retry after a definitive failure on unchanged input.
		op.requestKey = siteRoleHash("implicit:" + op.action + ":" + op.binding + ":" + before.target.revision)
		found, err := loadSiteRoleReplay(ctx, tx, op)
		if err != nil {
			return before, "", false, err
		}
		if found {
			return before, "", false, tx.Commit()
		}
	}
	var password string
	if op.action == "start" || op.action == "install" {
		password, err = siteRolePassword(op.target.PasswordFile)
		if err != nil {
			return before, "", false, siteRoleRejection(err.Error())
		}
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return before, "", false, err
	}
	op.requestID, op.outcome = hex.EncodeToString(nonce[:]), "dispatched"
	err = tx.QueryRowContext(ctx, `WITH entry AS (
 INSERT INTO ap_operate_log_t(app_id,target_type,target_id,operate_type,operate_result,operate_log,host_ip,host_name,plugin_name,created_by,created_date)
 VALUES($1,$2,$3,$4,'dispatched',$5,$6,$7,'base_'||$2,$8,clock_timestamp()) RETURNING id
 )
 INSERT INTO liveops_role_runtime(log_id,environment_id,app_id,actor,role,directory_id,action,request_id,request_key,binding_sha256,directory_sha256,directory_state,outcome,due)
 SELECT id,$9,$1,$8,$2,$3,$4,$5,$10,$11,$12,$13,'dispatched',clock_timestamp()+interval '110 seconds' FROM entry RETURNING log_id`,
		op.app, op.target.Role, op.target.DirectoryID, op.action, op.requestID, op.target.HostIP, op.target.HostName,
		op.actor, op.environment, op.requestKey, op.binding, before.fingerprintForAction(op.action), before.target.state).Scan(&op.logID)
	if err != nil {
		return before, "", false, err
	}
	return before, password, true, tx.Commit()
}

func noNativeSiteRoleTarget(ctx context.Context, tx *sql.Tx, op *siteRoleOperation) error {
	var registry, history bool
	err := tx.QueryRowContext(ctx, `SELECT to_regclass('nodes') IS NOT NULL,
 to_regclass('relay_node_agent_installs') IS NOT NULL`).Scan(&registry, &history)
	if err != nil {
		return err
	}
	var tracked bool
	target := op.target
	if registry {
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE project_id=$1
 AND (lower(name)=lower($2) OR address=$3))`, op.environment, target.HostName, target.HostIP).Scan(&tracked)
		if err != nil {
			return err
		}
	}
	if history && !tracked {
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_installs WHERE project_id=$1 AND role=$2 AND (
 lower(node_name)=lower($3) OR node_address=$4 OR
 (role_config->>'application'=$5 AND role_config->>'directoryId'=$6) OR
 (lifecycle_binding->>'application'=$5 AND lifecycle_binding->>'directoryId'=$6)))`,
			op.environment, target.Role, target.HostName, target.HostIP, op.app, strconv.Itoa(target.DirectoryID)).Scan(&tracked)
		if err != nil {
			return err
		}
	}
	if tracked {
		return siteRoleRejection("当前角色关联本地受管节点，旧站点不能执行操作")
	}
	return nil
}

func readSiteRoleTopology(ctx context.Context, tx *sql.Tx, op *siteRoleOperation, enforceAction bool) (siteRoleTopology, error) {
	var topology siteRoleTopology
	target := op.target
	var err error
	topology.target, err = readSiteRoleDirectory(ctx, tx, op.app, target.Role, target.DirectoryID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (topology.target.name != target.HostName ||
		topology.target.ip != target.HostIP || topology.target.parentID != target.ParentID) {
		return topology, siteRoleRejection("当前目录与站点批准的角色主机或父级不一致")
	}
	if err != nil {
		return topology, err
	}
	state := topology.target.state
	if enforceAction {
		switch op.action {
		case "start":
			if state.Valid && state.Int16 == 0 {
				return topology, siteRoleRejection("运行状态正常，无需启动")
			}
		case "stop":
			if !state.Valid || state.Int16 == 1 {
				return topology, siteRoleRejection("运行状态异常，无需停止")
			}
		case "install":
			if target.Role != "agent" && state.Valid && state.Int16 == 0 {
				return topology, siteRoleRejection("运行状态正常，无需安装")
			}
		case "uninstall":
			if target.Role == "router" && (!state.Valid || state.Int16 == 1) {
				return topology, siteRoleRejection("路由运行状态异常，无法卸载")
			}
		}
	}
	if op.action == "start" && target.Role == "router" && target.ParentID == -1 {
		return topology, siteRoleRejection("节点平台无法启动根路由")
	}
	if op.action == "install" && target.Role == "router" && target.ParentID == -1 {
		return topology, siteRoleRejection("节点平台无法安装根路由")
	}
	if op.action == "install" {
		switch target.Role {
		case "agent", "router":
			if topology.target.tcpPort < 1 || topology.target.tcpPort > 65535 {
				return topology, siteRoleRejection("角色目录端口配置无效")
			}
		case "master":
			if topology.target.pubPort < 1 || topology.target.pubPort > 65535 || topology.target.repPort < 1 || topology.target.repPort > 65535 {
				return topology, siteRoleRejection("角色目录端口配置无效")
			}
		}
	}
	if enforceAction && (op.action == "stop" || op.action == "uninstall") && target.Role != "agent" {
		if err := checkSiteRoleOccupancy(ctx, tx, op); err != nil {
			return topology, err
		}
	}
	if ((op.action == "stop" || op.action == "uninstall" || op.action == "upgrade") && target.Role != "master") ||
		(op.action == "install" && target.Role != "agent") {
		if err := uniqueSiteRoleHost(ctx, tx, op.app, target.Role, target.HostName, target.DirectoryID); err != nil {
			return topology, err
		}
	}
	if target.Role == "router" && (op.action == "stop" || op.action == "uninstall" || op.action == "upgrade") {
		// Original Router stop, uninstall, and upgrade only invoke the target.
		return topology, nil
	}
	parentRole := "router"
	if target.Role == "agent" {
		parentRole = "master"
	}
	requireParentRunning := false
	if enforceAction {
		switch op.action {
		case "start", "stop":
			requireParentRunning = target.Role != "router"
		case "install":
			requireParentRunning = true
		case "uninstall":
			requireParentRunning = target.Role == "master"
		}
	}
	topology.parent, err = readSiteRoleParent(ctx, tx, op, parentRole, target.ParentID, requireParentRunning, enforceAction)
	if err != nil {
		return topology, err
	}
	if topology.parent.name != target.ParentHostName {
		return topology, siteRoleRejection("当前父级主机与站点许可不一致")
	}
	if op.action == "install" && target.Role == "agent" {
		if topology.parent.ip == "" || topology.parent.repPort < 1 || topology.parent.repPort > 65535 {
			return topology, siteRoleRejection("角色所属父级端口配置无效")
		}
	}
	if op.action == "start" || op.action == "install" || target.Role == "master" {
		if err := uniqueSiteRoleHost(ctx, tx, op.app, parentRole, target.ParentHostName, target.ParentID); err != nil {
			return topology, err
		}
	}
	if target.Role == "master" && (op.action == "stop" || op.action == "uninstall" || op.action == "upgrade") {
		var ambiguous bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ap_master_t WHERE app_id=$1 AND router_id=$2 AND id<>$3)`,
			op.app, target.ParentID, target.DirectoryID).Scan(&ambiguous)
		if err != nil {
			return topology, err
		}
		if ambiguous {
			return topology, siteRoleRejection("所属路由存在多个主节点，站点维护目标不唯一")
		}
	}
	if target.Role == "agent" && (topology.target.routerID > 0 || op.action != "uninstall") {
		requireRouterRunning := enforceAction && (op.action == "start" || op.action == "stop")
		topology.router, err = readSiteRoleParent(ctx, tx, op, "router", topology.target.routerID, requireRouterRunning, enforceAction)
		if err != nil {
			return topology, err
		}
		if op.action == "upgrade" {
			if !validSiteRoleHost(topology.router.name) {
				return topology, siteRoleRejection("角色所属路由主机名称无效")
			}
			if err := uniqueSiteRoleHost(ctx, tx, op.app, "router", topology.router.name, topology.target.routerID); err != nil {
				return topology, err
			}
		}
	}
	return topology, nil
}

// The original wire selects some hosts by name alone. A duplicate in the
// authorized directory makes that wire selector unsuitable for a mutation.
func uniqueSiteRoleHost(ctx context.Context, tx *sql.Tx, app, role, host string, id int) error {
	var duplicate bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+siteRoleTable(role)+
		" WHERE app_id=$1 AND lower(host_name)=lower($2) AND id<>$3)", app, host, id).Scan(&duplicate)
	if err == nil && duplicate {
		return siteRoleRejection("站点主机名称在当前目录中不唯一")
	}
	return err
}

func readSiteRoleDirectory(ctx context.Context, tx *sql.Tx, app, role string, id int) (siteRoleDirectory, error) {
	var row siteRoleDirectory
	parent, router, ports := "coalesce(parent_id,0)::text", "'0'", "coalesce(tcp_port,0),0,0"
	switch role {
	case "agent":
		parent, router, ports = "coalesce(master_id,'')", "coalesce(router_id,'')", "coalesce(tcp_port,0),0,0"
	case "master":
		parent, ports = "coalesce(router_id,0)::text", "0,coalesce(pub_port,0),coalesce(rep_port,0)"
	}
	var parentID, routerID string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(host_name,''),coalesce(host_ip,''),coalesce(version,''),state,xmin::text,coalesce(created_date::text,''),`+
		parent+","+router+","+ports+" FROM "+siteRoleTable(role)+" WHERE app_id=$1 AND id=$2 FOR SHARE", app, id).
		Scan(&row.name, &row.ip, &row.version, &row.state, &row.revision, &row.created, &parentID, &routerID, &row.tcpPort, &row.pubPort, &row.repPort)
	row.parentID, _ = strconv.Atoi(parentID)
	row.routerID, _ = strconv.Atoi(routerID)
	return row, err
}

func readSiteRoleParent(ctx context.Context, tx *sql.Tx, op *siteRoleOperation, role string, id int, requireRunning, enforceAction bool) (siteRoleDirectory, error) {
	parent, err := readSiteRoleDirectory(ctx, tx, op.app, role, id)
	if errors.Is(err, sql.ErrNoRows) {
		return parent, siteRoleRejection("角色所属父级为空")
	}
	if err != nil {
		return parent, err
	}
	if requireRunning && (!parent.state.Valid || parent.state.Int16 == 1) {
		return parent, siteRoleRejection("角色所属父级状态异常")
	}
	if !enforceAction {
		return parent, nil
	}
	var uncertain bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_role_runtime WHERE environment_id=$1 AND app_id=$2
 AND role=$3 AND directory_id=$4 AND outcome='unknown' AND reviewed_at IS NULL)`, op.environment, op.app, role, id).Scan(&uncertain)
	if err == nil && uncertain {
		return parent, siteRoleRejection("角色所属父级有结果未确认的站点维护")
	}
	return parent, err
}

func checkSiteRoleOccupancy(ctx context.Context, tx *sql.Tx, op *siteRoleOperation) error {
	var used bool
	if op.target.Role == "master" {
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ap_agent_t WHERE app_id=$1 AND $2=ANY(string_to_array(master_id,',')))`,
			op.app, strconv.Itoa(op.target.DirectoryID)).Scan(&used)
		if err == nil && used {
			return siteRoleRejection("主节点存在子节点数据")
		}
		return err
	}
	var masterAttached bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ap_router_t WHERE app_id=$1 AND parent_id=$2),
 EXISTS(SELECT 1 FROM ap_master_t WHERE app_id=$1 AND router_id=$2)`, op.app, op.target.DirectoryID).
		Scan(&used, &masterAttached)
	if err != nil {
		return err
	}
	if used {
		return siteRoleRejection("路由存在子路由数据")
	}
	if masterAttached {
		return siteRoleRejection("路由存在附属主节点数据")
	}
	return nil
}

func (s Service) finishSiteRole(ctx context.Context, op *siteRoleOperation, before siteRoleTopology, outcome siteRoleOutcome) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockSiteRole(ctx, tx, op); err != nil {
		return err
	}
	var claim string
	err = tx.QueryRowContext(ctx, `SELECT outcome FROM liveops_role_runtime WHERE log_id=$1 AND request_id=$2
 AND environment_id=$3 AND app_id=$4 FOR UPDATE`, op.logID, op.requestID, op.environment, op.app).Scan(&claim)
	if err != nil {
		return err
	}
	if claim != "dispatched" {
		op.outcome = claim
		return tx.Commit()
	}
	if outcome.state == "success" {
		current, err := readSiteRoleTopology(ctx, tx, op, true)
		if err == nil {
			err = noNativeSiteRoleTarget(ctx, tx, op)
		}
		var rejection siteRoleRejection
		if err != nil && !errors.As(err, &rejection) {
			return err
		}
		if err != nil || current != before {
			outcome = siteRoleOutcome{"unknown", providerUncertain}
		} else if op.action != "upgrade" {
			state := 1
			if op.action == "start" || op.action == "install" {
				state = 0
			}
			updated, err := tx.ExecContext(ctx, "UPDATE "+siteRoleTable(op.target.Role)+
				" SET state=$3,last_updated_date=clock_timestamp(),last_updated_by=$4 WHERE app_id=$1 AND id=$2 AND xmin::text=$5",
				op.app, op.target.DirectoryID, state, op.actor, before.target.revision)
			if err != nil {
				return err
			}
			if err := siteRoleOneRow(updated); err != nil {
				return err
			}
		}
	}
	updated, err := tx.ExecContext(ctx, `UPDATE ap_operate_log_t SET operate_result=$3,operate_log=$4,last_updated_date=clock_timestamp(),last_updated_by=$5
 WHERE id=$1 AND app_id=$2 AND target_type=$6 AND target_id=$7 AND operate_type=$8 AND created_by=$5`,
		op.logID, op.app, outcome.state, outcome.log, op.actor, op.target.Role, op.target.DirectoryID, op.action)
	if err != nil {
		return err
	}
	if err := siteRoleOneRow(updated); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE liveops_role_runtime SET outcome=$2 WHERE log_id=$1`, op.logID, outcome.state); err != nil {
		return err
	}
	op.outcome = outcome.state
	return tx.Commit()
}

func siteRoleOneRow(result sql.Result) error {
	num, err := result.RowsAffected()
	if err == nil && num != 1 {
		return errors.New("角色运维记录已变更")
	}
	return err
}

func (op siteRoleOperation) response() doc {
	item := siteRoleStatus(op.requestID, op.target.Role, op.action, op.target.HostName, op.outcome, op.review)
	code := "201"
	switch item.Status {
	case "succeeded":
		code = "200"
	case "leased":
		code = "202"
	}
	if op.conflict {
		code, item.Message = "201", "该目标仍有待确认的"+siteRoleActionLabel(item.Action)+"作业，冲突操作未受理"
	}
	out := lifecycleResult(code, item.Message, item.ID)
	out["status"], out["source"], out["needsReview"] = item.Status, item.Source, item.NeedsReview
	out["action"], out["role"], out["directoryId"] = item.Action, item.Role, op.target.DirectoryID
	if op.conflict {
		out["conflict"] = true
	}
	if item.ID != "" {
		out["statusUrl"] = "/liveops/api/v1/environments/" + url.PathEscape(op.environment) + "/role-lifecycle/" + url.PathEscape(item.ID)
	}
	if item.Review != nil {
		out["review"] = item.Review
	}
	return out
}
