package platform

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
)

func (s *Server) iacInstallMinionBackend() legacyappmodel.IACInstallMinionBackend {
	return legacyappmodel.IACInstallMinionBackend{
		Admit: s.admitIACInstallMinion, Observe: s.observeIACInstallMinion,
		AuthorizeModel: s.authorizeModelIACInstall, AdmitModel: s.admitModelIACInstall, ExpireModel: expireQueuedIACInstall,
		Basement: s.modelBasementBackend(),
	}
}

func (s *Server) iacInstallApp(project string) string {
	if project == s.platformServer().legacyProject() {
		return s.platformServer().legacyAppID()
	}
	return project
}

func validModelIACInstallAction(action string) bool {
	switch action {
	case legacyappmodel.DeployPrefix + "/deployApp", legacyappmodel.GroupPrefix + "/deploy", legacyappmodel.IACJobPrefix + "/template/deploy":
		return true
	}
	destination, ok := strings.CutPrefix(action, engineeringAPI+"/start/")
	if !ok {
		return false
	}
	stage, kind, ok := strings.Cut(destination, "/")
	return ok && (stage == "deploy" || stage == "start" || stage == "test") && (kind == "single" || kind == "batch")
}

func (s *Server) authorizeModelIACInstall(ctx context.Context, tx *sql.Tx, project, app, actor, originAction string) (bool, error) {
	if project != s.legacyProject() || app != s.legacyAppID() || !validModelIACInstallAction(originAction) {
		return false, nil
	}
	order := legacyappmodel.IACInstallOrder{Project: project, App: app, Actor: actor, Action: originAction}
	// This precheck can precede acquisition of the catalog and release locks.
	// The actual handoff repeats it under both locks.
	return s.authorizeIACInstallActor(ctx, tx, order, false)
}

func (s *Server) authorizeIACInstallActor(ctx context.Context, tx *sql.Tx, order legacyappmodel.IACInstallOrder, stable bool) (bool, error) {
	if order.Project == "" || order.App != s.iacInstallApp(order.Project) || order.Actor == "" {
		return false, nil
	}
	routes := []businessRoute{{http.MethodPost, legacyappmodel.IACJobPrefix + "/create"}}
	if order.Action != "" {
		if !validModelIACInstallAction(order.Action) {
			return false, nil
		}
		routes = append(routes, businessRoute{http.MethodPost, order.Action})
	}
	query := `SELECT m.role FROM memberships m JOIN users u ON u.id=m.user_id
 WHERE m.project_id=$1 AND m.user_id=$2 AND m.role='admin' AND ` + activeLocalAccount + `
 AND NOT EXISTS(SELECT 1 FROM liveops_environment_bindings WHERE env=$1 AND NOT enabled)`
	if stable {
		query += " FOR SHARE OF m,u"
	}
	var role string
	err := tx.QueryRowContext(ctx, query, order.Project, order.Actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = allowDeploy(ctx, tx, order.Project, order.App, order.Actor); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) && denied.status == http.StatusForbidden {
			return false, nil
		}
		return false, err
	}
	return evaluateBusinessPolicy(ctx, tx, order.Project, role, order.Actor, routes, true)
}

func (s *Server) admitIACInstallMinion(r *http.Request, tx *sql.Tx, order legacyappmodel.IACInstallOrder,
	targets []legacyappmodel.IACInstallTarget) (legacyappmodel.IACInstallBinding, error) {
	ctx := r.Context()
	var binding legacyappmodel.IACInstallBinding
	if hasIACInstallModelOrigin(order) || order.Project != s.legacyProject() || order.App != s.legacyAppID() || r.Header.Get("LiveOps-Role") != "admin" {
		return binding, installMinionDenied
	}
	if err := legacycmdb.LockIACInstallCatalog(ctx, tx, order.App); err != nil {
		return binding, err
	}
	if err := lockReleaseProject(ctx, tx, order.Project); err != nil {
		return binding, err
	}
	if _, err := riskProjectSession(r, tx, order.Actor, order.Project, "admin"); err != nil {
		var denied *releaseError
		if errors.As(err, &denied) {
			return binding, installMinionDenied
		}
		return binding, err
	}
	return s.queueIACInstallMinion(ctx, tx, order, targets)
}

func (s *Server) admitModelIACInstall(ctx context.Context, tx *sql.Tx, order legacyappmodel.IACInstallOrder,
	targets []legacyappmodel.IACInstallTarget) (legacyappmodel.IACInstallBinding, error) {
	var binding legacyappmodel.IACInstallBinding
	if order.Project != s.legacyProject() || order.App != s.legacyAppID() ||
		!validModelIACInstallAction(order.Action) || order.ModelJob == "" || order.ModelTask == "" {
		return binding, installMinionDenied
	}
	if err := legacycmdb.LockIACInstallCatalog(ctx, tx, order.App); err != nil {
		return binding, err
	}
	if err := lockReleaseProject(ctx, tx, order.Project); err != nil {
		return binding, err
	}
	return s.queueIACInstallMinion(ctx, tx, order, targets)
}

func (s *Server) queueIACInstallMinion(ctx context.Context, tx *sql.Tx, order legacyappmodel.IACInstallOrder,
	targets []legacyappmodel.IACInstallTarget) (legacyappmodel.IACInstallBinding, error) {
	var binding legacyappmodel.IACInstallBinding
	allowed, err := s.authorizeIACInstallActor(ctx, tx, order, true)
	if err != nil {
		return binding, err
	}
	if !allowed {
		return binding, installMinionDenied
	}
	master, err := iacInstallMaster(ctx, tx, order.MasterIP)
	if err != nil {
		return binding, err
	}
	if master == "" {
		return binding, legacyappmodel.IACInstallRejection("masterIp 须对应当前环境唯一登记的主控地址")
	}
	binding.Master, binding.Assets = master, make(map[string]string, len(targets))
	for _, target := range targets {
		if !validIACInstallOrigin(order, target.ID) {
			return binding, installMinionDenied
		}
		node, err := iacInstallNode(ctx, tx, order.Project, target)
		if err != nil {
			return binding, err
		}
		if node == "" {
			return binding, legacyappmodel.IACInstallRejection("主机名称和地址须对应同一已登记受管节点")
		}
		binding.Assets[target.ID], err = legacycmdb.IACInstallAsset(ctx, tx, order.App, target.Name, target.Address)
		if legacycmdb.IsBusinessError(err) {
			return binding, legacyappmodel.IACInstallRejection("本应用主机名称、地址冲突或无法登记")
		}
		if err != nil {
			return binding, err
		}
		if _, err := s.queueNodeProvisionTx(ctx, tx, order.Project, order.Actor, node, "install", "", target.ID); err != nil {
			var rejected *releaseError
			if errors.As(err, &rejected) {
				return binding, legacyappmodel.IACInstallRejection(rejected.message)
			}
			return binding, err
		}
	}
	return binding, nil
}

const installMinionDenied = legacyappmodel.IACInstallRejection("只有本环境应用的有效管理员可创建节点安装")

func iacInstallMaster(ctx context.Context, tx *sql.Tx, address string) (string, error) {
	if address == "" {
		return "", nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,revision FROM liveops_master_configs
 WHERE address=$1::inet ORDER BY id LIMIT 2 FOR SHARE`, address)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", rows.Err()
	}
	var id, revision int64
	if err := rows.Scan(&id, &revision); err != nil {
		return "", err
	}
	if rows.Next() {
		return "", nil
	}
	return strconv.FormatInt(id, 10) + "/" + strconv.FormatInt(revision, 10), rows.Err()
}

func iacInstallNode(ctx context.Context, tx *sql.Tx, project string, target legacyappmodel.IACInstallTarget) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,name,address,token_hash FROM nodes WHERE project_id=$1 AND disabled_at IS NULL
 AND (name=$2 OR address=$3) ORDER BY id LIMIT 2 FOR SHARE`, project, target.Name, target.Address)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", rows.Err()
	}
	var id, name, address, token string
	if err := rows.Scan(&id, &name, &address, &token); err != nil {
		return "", err
	}
	if name != target.Name || address != target.Address || token == "" || rows.Next() {
		return "", rows.Err()
	}
	return id, rows.Err()
}

func isIACInstallProvision(id string) bool {
	return strings.HasPrefix(id, legacyappmodel.IACInstallMinionIDPrefix) || strings.HasPrefix(id, legacyappmodel.ModelInstallIDPrefix)
}

func hasIACInstallModelOrigin(order legacyappmodel.IACInstallOrder) bool {
	return order.Action != "" || order.ModelJob != "" || order.ModelTask != ""
}

func validIACInstallOrigin(order legacyappmodel.IACInstallOrder, target string) bool {
	if strings.HasPrefix(target, legacyappmodel.ModelInstallIDPrefix) {
		return len(target) > len(legacyappmodel.ModelInstallIDPrefix) && validModelIACInstallAction(order.Action) &&
			order.ModelJob != "" && order.ModelTask != ""
	}
	return strings.HasPrefix(target, legacyappmodel.IACInstallMinionIDPrefix) &&
		len(target) > len(legacyappmodel.IACInstallMinionIDPrefix) && !hasIACInstallModelOrigin(order)
}

var (
	errIACInstallClaimBusy    = errors.New("IaC 节点安装等待应用目录或模型工单")
	errIACInstallClaimExpired = errors.New("IaC 节点安装工单已过截止时间")
)

// The ordinary provision claim owns the project and node locks. Before a
// native IaC lease leaves that transaction, verify its original environment,
// principal, asset and deadline against that environment's business schema.
func (s *Server) authorizeIACInstallClaim(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, id string) (bool, bool, error) {
	var order legacyappmodel.IACInstallOrder
	expected := legacyappmodel.IACInstallTarget{ID: id}
	order.Project, order.App = agent.Project, s.iacInstallApp(agent.Project)
	load := func() error {
		locked, err := legacycmdb.TryLockIACInstallCatalog(ctx, tx, order.App)
		if err != nil {
			return err
		}
		if !locked {
			return errIACInstallClaimBusy
		}
		var deadline string
		err = tx.QueryRowContext(ctx, `SELECT p.payload->>'createdBy',p.payload->>'masterIp',p.payload->>'masterBinding',p.payload->>'deadline',
 c.payload->>'host',c.payload->>'hostIp',c.payload->>'assetId',
 coalesce(p.payload->>'modelAction',''),coalesce(p.payload->>'modelJob',''),coalesce(p.payload->>'modelTask','')
 FROM liveops_deployment_doc c JOIN liveops_deployment_doc p ON p.family='iac_job_t' AND p.id=c.payload->>'parentJobId'
 WHERE c.family='iac_sub_job_t' AND c.id=$1 AND c.payload->>'project'=$2 AND c.payload->>'appid'=$3
 AND c.payload->>'type'='installMinion' AND c.payload->>'status'='running' AND p.payload->>'project'=$2 AND p.payload->>'appid'=$3
 AND p.payload->>'executor'=$4`, id, order.Project, order.App, legacyappmodel.IACInstallMinionExecutor).
			Scan(&order.Actor, &order.MasterIP, &order.MasterBinding, &deadline, &expected.Name, &expected.Address, &expected.AssetID,
				&order.Action, &order.ModelJob, &order.ModelTask)
		if err != nil {
			return err
		}
		order.Deadline, err = time.Parse(time.RFC3339Nano, deadline)
		if err != nil || order.MasterBinding == "" || !validIACInstallOrigin(order, id) {
			return sql.ErrNoRows
		}
		if strings.HasPrefix(id, legacyappmodel.ModelInstallIDPrefix) {
			var expired bool
			if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()>=$1", order.Deadline).Scan(&expired); err != nil {
				return err
			}
			if expired {
				return errIACInstallClaimExpired
			}
			root := s.platformServer()
			provider := root.options.AppDeploy
			if agent.Project != root.legacyProject() {
				provider = root.environmentOptions(agent.Project).AppDeploy
			}
			allowed, busy, err := legacyappmodel.ModelInstallClaimAllowed(ctx, tx, order.App, order.Actor, order.Action, order.ModelJob, order.ModelTask, id, provider)
			if err != nil {
				return err
			}
			if busy {
				return errIACInstallClaimBusy
			}
			if !allowed {
				return sql.ErrNoRows
			}
		}
		master, err := iacInstallMaster(ctx, tx, order.MasterIP)
		if err != nil {
			return err
		}
		if master != order.MasterBinding {
			return sql.ErrNoRows
		}
		asset, err := legacycmdb.IACInstallAsset(ctx, tx, order.App, expected.Name, expected.Address)
		if legacycmdb.IsBusinessError(err) {
			return sql.ErrNoRows
		}
		if err != nil {
			return err
		}
		if asset != expected.AssetID {
			return sql.ErrNoRows
		}
		return nil
	}
	var err error
	if agent.Project == s.legacyProject() {
		err = load()
	} else {
		var namespace string
		err = tx.QueryRowContext(ctx, "SELECT namespace FROM liveops_environment_storage WHERE environment_id=$1", agent.Project).Scan(&namespace)
		if err == nil {
			err = withEnvironmentTables(ctx, tx, namespace, load)
		}
	}
	if errors.Is(err, errIACInstallClaimExpired) {
		return false, true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	var expired, sameWork bool
	err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()>=$2,
 actor=$3 AND project_id=$4 AND node_id=$5 AND role='agent' AND action='install'
 FROM relay_node_agent_installs WHERE id=$1`, id, order.Deadline, order.Actor, agent.Project, agent.ID).Scan(&expired, &sameWork)
	if err != nil || expired || !sameWork {
		return false, expired, err
	}
	permitted, err := s.authorizeIACInstallActor(ctx, tx, order, true)
	if err != nil || !permitted {
		return false, false, err
	}
	node, err := iacInstallNode(ctx, tx, agent.Project, expected)
	return node == agent.ID, false, err
}

func (s *Server) observeIACInstallMinion(ctx context.Context, tx *sql.Tx, order legacyappmodel.IACInstallOrder,
	target legacyappmodel.IACInstallTarget) (string, error) {
	if order.Project != s.legacyProject() || order.App != s.legacyAppID() || !validIACInstallOrigin(order, target.ID) {
		return "invalid_binding", nil
	}
	if err := legacycmdb.LockIACInstallCatalog(ctx, tx, order.App); err != nil {
		return "", err
	}
	if err := lockReleaseProject(ctx, tx, order.Project); err != nil {
		return "", err
	}
	authorized, err := s.authorizeIACInstallActor(ctx, tx, order, true)
	if err != nil {
		return "", err
	}
	if !authorized {
		return "invalid_binding", expireQueuedIACInstall(ctx, tx, order, target)
	}
	master, err := iacInstallMaster(ctx, tx, order.MasterIP)
	if err != nil {
		return "", err
	}
	if master == "" || master != order.MasterBinding {
		return "invalid_binding", expireQueuedIACInstall(ctx, tx, order, target)
	}
	node, err := iacInstallNode(ctx, tx, order.Project, target)
	if err != nil {
		return "", err
	}
	asset, err := legacycmdb.IACInstallAsset(ctx, tx, order.App, target.Name, target.Address)
	if legacycmdb.IsBusinessError(err) {
		return "invalid_binding", expireQueuedIACInstall(ctx, tx, order, target)
	}
	if err != nil {
		return "", err
	}
	if node == "" || asset != target.AssetID {
		return "invalid_binding", expireQueuedIACInstall(ctx, tx, order, target)
	}
	var state string
	var current, expired, healthy bool
	err = tx.QueryRowContext(ctx, `SELECT q.status,`+validProvisionTarget+`,clock_timestamp()>=$4 OR
 (q.status='queued' AND q.created_at<clock_timestamp()-interval '15 minutes') OR
 (q.status='leased' AND q.lease_until<clock_timestamp()), q.status='succeeded'
 AND q.digest=q.observed_digest AND q.finished_at<=$4 AND EXISTS(
 SELECT 1 FROM relay_node_agent_boot_observations b JOIN nodes n ON n.id=b.node_id
 WHERE b.node_id=q.node_id AND b.project_id=q.project_id AND b.token_hash=q.node_token_hash
 AND b.role=q.role AND b.digest=q.digest AND b.observed_at>=q.claimed_at
 AND n.last_seen>=b.observed_at AND n.last_seen<=$4 AND n.last_seen>=clock_timestamp()-interval '2 minutes')
 FROM relay_node_agent_installs q WHERE q.id=$1 AND q.project_id=$2 AND q.actor=$3 AND q.node_id=$5
 AND q.role='agent' AND q.action='install'`, target.ID, order.Project, order.Actor, order.Deadline, node).
		Scan(&state, &current, &expired, &healthy)
	if errors.Is(err, sql.ErrNoRows) {
		return "invalid_binding", expireQueuedIACInstall(ctx, tx, order, target)
	}
	if err != nil {
		return "", err
	}
	switch {
	case !current:
		return "invalid_binding", expireQueuedIACInstall(ctx, tx, order, target)
	case healthy:
		// The model report's pip is the registered master ID. The standalone
		// IaC component retains its original address and existing-asset rules.
		masterRef, fromModel := order.MasterIP, order.ModelJob != ""
		if fromModel {
			masterRef, _, _ = strings.Cut(master, "/")
		}
		err := legacycmdb.ReportIACInstallAsset(ctx, tx, order.App, order.Actor, asset, target.Name, target.Address, masterRef, fromModel)
		if legacycmdb.IsBusinessError(err) {
			return "invalid_binding", nil
		}
		return "minion_reported", err
	case state == "failed" || state == "rolled_back":
		return "failed", nil
	case state == "expired" || expired:
		return "timeout", expireQueuedIACInstall(ctx, tx, order, target)
	case state == "succeeded":
		return "minion_ok", nil
	case state == "leased":
		return "check_minion", nil
	default:
		return "queued", nil
	}
}

func expireQueuedIACInstall(ctx context.Context, tx *sql.Tx, order legacyappmodel.IACInstallOrder, target legacyappmodel.IACInstallTarget) error {
	_, err := tx.ExecContext(ctx, `UPDATE relay_node_agent_installs SET status='expired',finished_at=clock_timestamp()
 WHERE id=$1 AND project_id=$2 AND actor=$3 AND role='agent' AND action='install' AND status='queued'`,
		target.ID, order.Project, order.Actor)
	return err
}
