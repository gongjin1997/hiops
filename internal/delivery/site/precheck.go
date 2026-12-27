package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
	"hiops/internal/store"

	"github.com/lib/pq"
)

const defaultPrecheckMaxAge = 24 * time.Hour

// IsWaivablePrecheckCategory reports whether a failed precheck category is allowed to be waived (B15 #4).
// certificate_expiry, connectivity_db, port_check and node_online may be waived (D-05: one
// offline node must not hold a whole delivery); all other categories return 422.
func IsWaivablePrecheckCategory(category string) bool {
	switch strings.TrimSpace(category) {
	case "certificate_expiry", "connectivity_db", "port_check", "node_online":
		return true
	default:
		return false
	}
}

// EffectivePrecheckMaxAge is shared by the release gate and read-only overview.
func (s *Service) EffectivePrecheckMaxAge() time.Duration {
	if s.PrecheckMaxAge > 0 {
		return s.PrecheckMaxAge
	}
	return defaultPrecheckMaxAge
}

// RunProjectPrecheck checks only the services that projectID deploys from
// versionID (D-05). Without a project, or when the project deploys nothing
// from this version, the whole version is checked as before.
func (s *Service) RunProjectPrecheck(ctx context.Context, envID, versionID, projectID, actorID, actorName, actorType string) (PrecheckRun, error) {
	if s.VersionService == nil {
		return PrecheckRun{}, httpx.Rejection("未挂载产品版本服务")
	}
	pv, err := s.VersionService.GetVersionForEnv(ctx, envID, versionID)
	if err != nil {
		return PrecheckRun{}, fmt.Errorf("产品版本不存在: %w", err)
	}
	projectID = strings.TrimSpace(projectID)
	in, err := s.readPrecheckInputs(ctx, envID, projectID, pv)
	if err != nil {
		return PrecheckRun{}, err
	}
	plan, scope, targets := in.plan, in.scope, in.hosts
	inScope := func(svc string) bool { return len(scope) == 0 || slices.Contains(scope, svc) }

	runID := store.UID()
	now := time.Now().UTC()
	var items []PrecheckItem
	addItem := func(cat, host, svc, name, status, msg string, details any) {
		var raw []byte
		if details != nil {
			raw, _ = json.Marshal(details)
		}
		if len(raw) == 0 {
			raw = []byte("{}")
		}
		items = append(items, PrecheckItem{
			ID:          store.UID(),
			RunID:       runID,
			Category:    cat,
			TargetHost:  host,
			ServiceName: svc,
			CheckName:   name,
			Status:      status,
			Message:     msg,
			Details:     raw,
			CheckedAt:   now,
		})
	}

	// 1. Parameter completeness & type check.
	if problems := ValidateParamValues(pv.Parameters, plan.params); len(problems) > 0 {
		addItem("params_valid", "", "", "参数定义与取值校验", PrecheckFailed,
			strings.Join(problems, "；"), map[string]any{"errors": problems})
	} else {
		addItem("params_valid", "", "", "参数定义与取值校验", PrecheckPassed, "全部必填参数已填写且类型符合版本定义", nil)
	}

	// 2. Deploy mode check (B02 第 1 步, non-waivable; Z5 removed legacy version script approval check):
	// every service must have a concrete deploy mechanism or deployMode="none".
	deployModeFailed := 0
	for _, sv := range in.services {
		if derr := version.ValidateServiceDeployability(sv, pv.Scripts); derr != nil {
			deployModeFailed++
			addItem("deploy_mode", "", sv.Name, "部署方式检查", PrecheckFailed, derr.Error(), map[string]any{
				"deployMode": sv.DeployMode,
				"waivable":   false,
			})
		}
	}
	if deployModeFailed == 0 {
		addItem("deploy_mode", "", "", "部署方式检查", PrecheckPassed, "版本内全部服务均具备可执行部署方式或已声明无需部署", nil)
	}

	// 3. Collect unique hosts from service bindings and inspect live node_agents state per host,
	// plus verify platform-controlled K8s cluster integration when container services are present (P5-19).
	if in.hasContainers {
		cluster, ok, kerr := in.cluster, in.configured, in.clusterErr
		if kerr != nil {
			addItem("k8s_cluster", "", "", "Kubernetes 集群集成检查", PrecheckFailed, "读取 Kubernetes 集群配置失败: "+kerr.Error(), nil)
		} else if !ok {
			addItem("k8s_cluster", "", "", "Kubernetes 集群集成检查", PrecheckFailed, "产品版本包含容器服务，但当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）", nil)
		} else if perr := environment.ProbeK8sCluster(ctx, cluster); perr != nil {
			addItem("k8s_cluster", "", "", "Kubernetes 集群连通性检查", PrecheckFailed, "Kubernetes API Server 不可连通: "+perr.Error(), map[string]any{"apiServer": cluster.APIServer, "namespace": cluster.Namespace})
		} else {
			addItem("k8s_cluster", "", "", "Kubernetes 集群连通性检查", PrecheckPassed, fmt.Sprintf("Kubernetes 集群直连探活通过（命名空间 %s）", cluster.Namespace), map[string]any{"apiServer": cluster.APIServer, "namespace": cluster.Namespace})
		}

		// P5-20 #4: Every container service MUST have an active environment manifest revision (non-waivable).
		for _, sv := range in.services {
			if !containerService(sv) {
				continue
			}
			check := in.manifests[sv.Name]
			activeRev, pendingCnt := check.active, check.pending
			// D-12: a pending proposal is a warning while an adopted revision exists.
			if activeRev == 0 {
				msg := fmt.Sprintf("容器服务 %s 尚未在当前环境建立已采用的容器清单修订", sv.Name)
				if pendingCnt > 0 {
					msg += fmt.Sprintf("，请先在配置文件中采用 %d 条待确认提议中的一条", pendingCnt)
				}
				addItem("k8s_manifest", "", sv.Name, "容器清单修订检查", PrecheckFailed, msg,
					map[string]any{"pendingCount": pendingCnt, "waivable": false})
			} else if pendingCnt > 0 {
				addItem("k8s_manifest", "", sv.Name, "容器清单修订检查", PrecheckWarning,
					fmt.Sprintf("容器服务 %s 已采用容器清单修订 R%d，另有 %d 条待确认的修订提议，部署仍按已采用的修订", sv.Name, activeRev, pendingCnt),
					map[string]any{"activeRevision": activeRev, "pendingCount": pendingCnt})
			} else {
				addItem("k8s_manifest", "", sv.Name, "容器清单修订检查", PrecheckPassed,
					fmt.Sprintf("容器服务 %s 已采用容器清单修订 R%d", sv.Name, activeRev),
					map[string]any{"activeRevision": activeRev})
			}
		}
	}

	portOwners := map[string]string{} // host:port -> serviceName
	for _, b := range plan.bindings {
		if b.DynamicGroupID != "" && len(b.GroupHosts) == 0 && inScope(b.ServiceName) {
			reason := "没有匹配到在用的主机"
			if b.GroupMissing {
				reason = "已被删除"
			}
			addItem("planning_hosts", "", b.ServiceName, "部署规划主机检查", PrecheckFailed,
				fmt.Sprintf("服务 %s 选的动态分组%s，请在部署参数里改选", b.ServiceName, reason), nil)
		}
		for _, host := range b.TargetHosts() {
			if b.Port > 0 {
				pk := fmt.Sprintf("%s:%d", host, b.Port)
				// A clash with a service outside the scope still blocks this one.
				if prev, dup := portOwners[pk]; dup && prev != b.ServiceName && (inScope(prev) || inScope(b.ServiceName)) {
					addItem("port_check", host, b.ServiceName, "端口冲突检查", PrecheckFailed,
						fmt.Sprintf("主机 %s 端口 %d 同时被 %s 与 %s 规划占用", host, b.Port, prev, b.ServiceName), nil)
				} else {
					portOwners[pk] = b.ServiceName
				}
			}
		}
	}
	if in.hasHosts && len(targets.names) == 0 {
		addItem("planning_hosts", "", "", "部署规划主机检查", PrecheckFailed, "尚未为该产品的任何主机服务规划目标主机", nil)
	}

	targets.check(addItem)

	// 4. Database connectivity check: probe manifest-declared connections (B15 #3),
	// with legacy DB_JDBC_URL/DB_USERNAME/DB_PASSWORD compatibility and warning when undeclared.
	plainParams := plan.params
	lookupConnParam := func(connName, key string) string {
		key = strings.TrimSpace(key)
		if key == "" {
			return ""
		}
		if v := plainParams[paramLookupKey("environment", "", key)]; strings.TrimSpace(v) != "" {
			return v
		}
		for _, sv := range in.services {
			if strings.TrimSpace(sv.Connection) == connName || connName == "" {
				if v := plainParams[paramLookupKey("service", sv.Name, key)]; strings.TrimSpace(v) != "" {
					return v
				}
			}
		}
		return ""
	}
	hasDBService := false
	for _, sv := range in.services {
		if strings.TrimSpace(sv.SQLFile) != "" {
			hasDBService = true
			break
		}
	}
	// Remember which revisions we actually tested. Never sign off an edit
	// made between a successful ping and construction of the final digest.
	var probed []dbconn.Connection
	if len(pv.Connections) > 0 {
		for _, conn := range pv.Connections {
			if name := conn.RegisteredName(); name != "" {
				label := fmt.Sprintf("数据库连接检查（%s）", name)
				details := map[string]any{"connection": name}
				c, lookupErr := dbconn.Lookup(ctx, s.DB, s.CredentialKey, envID, "", name)
				switch {
				case errors.Is(lookupErr, sql.ErrNoRows):
					addItem("database_registration", "", "", label, PrecheckFailed, fmt.Sprintf("本环境未登记数据库连接「%s」", name), details)
				case lookupErr != nil:
					return PrecheckRun{}, dbconn.ErrUnavailable
				case c.Ping(ctx) != nil:
					addItem("connectivity_db", "", "", label, PrecheckFailed, "已登记的数据库连接测试失败", details)
				default:
					probed = append(probed, dbconn.Connection{ID: c.ID, Name: c.Name, Revision: c.Revision})
					addItem("connectivity_db", "", "", label, PrecheckPassed, "已登记的数据库连接测试通过", details)
				}
				continue
			}
			jdbcURL := strings.TrimSpace(lookupConnParam(conn.Name, conn.URLParam))
			if jdbcURL == "" {
				addItem("connectivity_db", "", "", fmt.Sprintf("数据库连接检查（%s）", conn.Name), PrecheckFailed,
					fmt.Sprintf("连接 %s 缺少参数 %s", conn.Name, conn.URLParam), map[string]any{"connection": conn.Name, "urlParam": conn.URLParam})
				continue
			}
			dbUser := strings.TrimSpace(lookupConnParam(conn.Name, conn.UserParam))
			dbPass := lookupConnParam(conn.Name, conn.PasswordParam)
			if err := probePostgresConnectivity(ctx, jdbcURL, dbUser, dbPass); err != nil {
				addItem("connectivity_db", "", "", fmt.Sprintf("数据库连接检查（%s）", conn.Name), PrecheckFailed,
					fmt.Sprintf("数据库 %s 不可连通，请核对连接参数和网络", conn.Name), map[string]any{"connection": conn.Name})
			} else {
				addItem("connectivity_db", "", "", fmt.Sprintf("数据库连接检查（%s）", conn.Name), PrecheckPassed,
					fmt.Sprintf("数据库 %s（PostgreSQL）连通性校验通过", conn.Name), map[string]any{"connection": conn.Name})
			}
		}
	} else {
		if hasDBService {
			addItem("connectivity_db", "", "", "数据库连接声明检查", PrecheckWarning, "版本未声明数据库连接", nil)
		}
		if jdbcURL := strings.TrimSpace(plainParams[paramLookupKey("environment", "", "DB_JDBC_URL")]); jdbcURL != "" {
			dbUser := strings.TrimSpace(plainParams[paramLookupKey("environment", "", "DB_USERNAME")])
			dbPass := plainParams[paramLookupKey("environment", "", "DB_PASSWORD")]
			if err := probePostgresConnectivity(ctx, jdbcURL, dbUser, dbPass); err != nil {
				addItem("connectivity_db", "", "", "目标数据库连通性检查", PrecheckFailed, "目标数据库不可连通，请核对连接参数和网络", nil)
			} else {
				addItem("connectivity_db", "", "", "目标数据库连通性检查", PrecheckPassed, "目标 PostgreSQL 数据库连通性校验通过", nil)
			}
		}
	}

	// 5. Certificate expiry warning/failure check.
	for _, cert := range plan.certificates {
		details := map[string]any{"certificateId": cert.ID, "expiresAt": cert.ExpiresAt.UTC(), "updatedAt": cert.UpdatedAt.UTC(), "expiryStatus": cert.ExpiryStatus}
		switch cert.ExpiryStatus {
		case "expired":
			addItem("certificate_expiry", "", cert.ServiceName, "证书有效期检查", PrecheckFailed,
				fmt.Sprintf("证书 %s 已于 %s 过期", cert.Name, cert.ExpiresAt.Format(time.RFC3339)), details)
		case "expiring_soon":
			addItem("certificate_expiry", "", cert.ServiceName, "证书有效期检查", PrecheckWarning,
				fmt.Sprintf("证书 %s 将在 %d 天内到期", cert.Name, cert.DaysRemaining), details)
		case "ok":
			addItem("certificate_expiry", "", cert.ServiceName, "证书有效期检查", PrecheckPassed,
				fmt.Sprintf("证书 %s 有效期至 %s", cert.Name, cert.ExpiresAt.Format(time.RFC3339)), details)
		}
	}

	for _, c := range probed {
		var unchanged bool
		err := s.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM env_database_connections WHERE env_id=$1 AND id=$2 AND revision=$3)", envID, c.ID, c.Revision).Scan(&unchanged)
		if err != nil {
			return PrecheckRun{}, err
		}
		if !unchanged {
			return PrecheckRun{}, httpx.Rejection("数据库连接已更新，请重新执行部署前检查")
		}
	}
	// Compute summary counters & gate satisfaction.
	run := PrecheckRun{
		ID:          runID,
		EnvID:       envID,
		Product:     pv.Product,
		VersionID:   versionID,
		InputDigest: in.digest,
		ProjectID:   projectID,
		Services:    scope,
		Actor:       actorID,
		CreatedAt:   now,
		Items:       items,
	}
	recomputePrecheckRun(&run)

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return PrecheckRun{}, err
	}
	defer tx.Rollback()

	scopeJSON, _ := json.Marshal(scopeOrEmpty(run.Services))
	if err := requireSiteWrite(tx.ExecContext(ctx, `INSERT INTO delivery_precheck_runs(
 id, env_id, product, version_id, input_digest, status, gate_satisfied, passed_count, warning_count, failed_count, waived_count, actor, created_at,
 project_id, services
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		run.ID, run.EnvID, run.Product, run.VersionID, run.InputDigest, run.Status, run.GateSatisfied,
		run.PassedCount, run.WarningCount, run.FailedCount, run.WaivedCount, run.Actor, run.CreatedAt,
		run.ProjectID, scopeJSON,
	)); err != nil {
		return PrecheckRun{}, err
	}
	if err := insertPrecheckItems(ctx, tx, run); err != nil {
		return PrecheckRun{}, err
	}
	if err := recordSiteAudit(ctx, tx, envID, actorID, actorName, actorType, "site.precheck.run", run.ID, map[string]any{
		"versionId":     versionID,
		"projectId":     projectID,
		"services":      scopeOrEmpty(scope),
		"status":        run.Status,
		"gateSatisfied": run.GateSatisfied,
		"failedCount":   run.FailedCount,
	}); err != nil {
		return PrecheckRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return PrecheckRun{}, err
	}
	return run, nil
}

// Stream the complete observation in one COPY. The final result includes
// the number persisted, even if a trigger suppressed just one host.
func insertPrecheckItems(ctx context.Context, tx *sql.Tx, run PrecheckRun) error {
	stmt, err := tx.PrepareContext(ctx, pq.CopyIn("delivery_precheck_items",
		"id", "run_id", "category", "target_host", "service_name", "check_name", "status", "message", "details", "checked_at"))
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, it := range run.Items {
		if _, err := stmt.ExecContext(ctx, it.ID, run.ID, it.Category, it.TargetHost, it.ServiceName, it.CheckName,
			it.Status, it.Message, string(it.Details), it.CheckedAt); err != nil {
			return err
		}
	}
	result, err := stmt.ExecContext(ctx)
	return requireSiteWrites(result, err, len(run.Items))
}

func recomputePrecheckRun(run *PrecheckRun) {
	run.PassedCount, run.WarningCount, run.FailedCount, run.WaivedCount = 0, 0, 0, 0
	for _, it := range run.Items {
		switch it.Status {
		case PrecheckPassed:
			run.PassedCount++
		case PrecheckWarning:
			run.WarningCount++
		case PrecheckFailed:
			run.FailedCount++
		case PrecheckWaived:
			run.WaivedCount++
		}
	}
	if run.FailedCount > 0 {
		run.Status = PrecheckFailed
		run.GateSatisfied = false
	} else if run.WaivedCount > 0 {
		run.Status = PrecheckWaived
		run.GateSatisfied = true
	} else {
		run.Status = PrecheckPassed
		run.GateSatisfied = true
	}
}

// WaivePrecheckItem waives one failed precheck item with an optional rationale and recomputes the gate.
func (s *Service) WaivePrecheckItem(ctx context.Context, envID, runID, itemID, reason, actorID, actorName, actorType string) (PrecheckRun, error) {
	// The reason is optional, like every other waive: an empty one is recorded as the default.
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "操作员豁免"
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return PrecheckRun{}, err
	}
	defer tx.Rollback()

	var ownerEnv string
	if err := tx.QueryRowContext(ctx, `SELECT env_id FROM delivery_precheck_runs WHERE id=$1 FOR UPDATE`, runID).Scan(&ownerEnv); err != nil {
		return PrecheckRun{}, err
	}
	if ownerEnv != envID {
		return PrecheckRun{}, sql.ErrNoRows
	}
	var itemCategory string
	if err := tx.QueryRowContext(ctx, `SELECT category FROM delivery_precheck_items WHERE id=$1 AND run_id=$2 AND status='failed'`, itemID, runID).Scan(&itemCategory); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PrecheckRun{}, httpx.Rejection("未找到可豁免的失败预检项")
		}
		return PrecheckRun{}, err
	}
	if !IsWaivablePrecheckCategory(itemCategory) {
		return PrecheckRun{}, httpx.Rejection("该项不能豁免")
	}
	res, err := tx.ExecContext(ctx, `UPDATE delivery_precheck_items SET status='waived', waived_by=$3, waive_reason=$4, waived_at=now()
 WHERE id=$1 AND run_id=$2 AND status='failed'`, itemID, runID, actorID, reason)
	if err != nil {
		return PrecheckRun{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return PrecheckRun{}, err
	}
	if n != 1 {
		return PrecheckRun{}, httpx.Rejection("未找到可豁免的失败预检项")
	}
	run, err := readPrecheckRun(ctx, tx, tx.QueryRowContext(ctx, precheckSelect+" WHERE id=$1", runID), false)
	if err != nil {
		return PrecheckRun{}, err
	}
	recomputePrecheckRun(&run)
	if err := requireSiteWrite(tx.ExecContext(ctx, `UPDATE delivery_precheck_runs
 SET status=$2, gate_satisfied=$3, passed_count=$4, warning_count=$5, failed_count=$6, waived_count=$7
 WHERE id=$1`, run.ID, run.Status, run.GateSatisfied, run.PassedCount, run.WarningCount, run.FailedCount, run.WaivedCount)); err != nil {
		return PrecheckRun{}, err
	}
	if err := recordSiteAudit(ctx, tx, envID, actorID, actorName, actorType, "site.precheck.waive", runID, map[string]any{
		"itemId": itemID,
		"reason": reason,
	}); err != nil {
		return PrecheckRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return PrecheckRun{}, err
	}
	return run, nil
}

// GetLatestPrecheck returns the most recent PrecheckRun for (envID, versionID).
func (s *Service) GetLatestPrecheck(ctx context.Context, envID, versionID string) (PrecheckRun, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PrecheckRun{}, err
	}
	defer tx.Rollback()
	row := tx.QueryRowContext(ctx, precheckSelect+`
 WHERE env_id=$1 AND ($2='' OR version_id=$2) ORDER BY created_at DESC,id DESC LIMIT 1`, envID, versionID)
	return readPrecheckRun(ctx, tx, row, false)
}

// projectPrecheckServices lists the services that projectID deploys from
// versionID, sorted (D-05). Skipped and check-only items need no precheck.
func projectPrecheckServices(ctx context.Context, q siteQueryer, envID, projectID, versionID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT service_name FROM delivery_v2_plan_items
 WHERE env_id=$1 AND project_id=$2 AND to_version_id=$3 AND action NOT IN ('skip','check') ORDER BY service_name`,
		envID, projectID, versionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func scopeOrEmpty(scope []string) []string {
	if scope == nil {
		return []string{}
	}
	return scope
}

// GetLatestProjectPrecheck returns the newest run for (envID, versionID) that
// covers the services projectID deploys: a run for this project or for the
// whole version. Without a project it behaves like GetLatestPrecheck.
func (s *Service) GetLatestProjectPrecheck(ctx context.Context, envID, versionID, projectID string) (PrecheckRun, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return s.GetLatestPrecheck(ctx, envID, versionID)
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PrecheckRun{}, err
	}
	defer tx.Rollback()
	need, err := projectPrecheckServices(ctx, tx, envID, projectID, versionID)
	if err != nil {
		return PrecheckRun{}, err
	}
	return coveringPrecheckTx(ctx, tx, envID, versionID, need, false)
}

// [] covers the whole version. It is the only acceptable scope for a
// whole-version check. A narrower, unrelated run does not supersede it.
func coveringPrecheckTx(ctx context.Context, tx *sql.Tx, envID, versionID string, need []string, gate bool) (PrecheckRun, error) {
	scope, _ := json.Marshal(scopeOrEmpty(need))
	row := tx.QueryRowContext(ctx, precheckSelect+`
 WHERE env_id=$1 AND version_id=$2
 AND (services='[]'::jsonb OR ($3::jsonb<>'[]'::jsonb AND services @> $3::jsonb))
 ORDER BY created_at DESC,id DESC LIMIT 1`, envID, versionID, scope)
	return readPrecheckRun(ctx, tx, row, gate)
}

// CheckServicesPrecheckGate accepts the newest run that checked at least the
// given services (D-05): a delivery that touches two services is not held by
// an offline host of a third. Empty services means the whole version.
func (s *Service) CheckServicesPrecheckGate(ctx context.Context, envID, versionID string, services []string) (bool, []httpx.GateViolation) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return false, []httpx.GateViolation{{Gate: "precheck", Code: "PRECHECK_ERROR", Message: "读取部署前预检结果失败，请检查预检记录"}}
	}
	defer tx.Rollback()
	approved, issues := s.ApprovedPrecheckParams(ctx, tx, envID, versionID, services)
	return approved != "" && len(issues) == 0, issues
}

// ApprovedPrecheckParams matches the parameter digest, latest covering
// precheck and all current inputs on the caller's connection.
func (s *Service) ApprovedPrecheckParams(ctx context.Context, tx *sql.Tx, envID, versionID string, services []string) (string, []httpx.GateViolation) {
	run, err := coveringPrecheckTx(ctx, tx, envID, versionID, services, true)
	if errors.Is(err, sql.ErrNoRows) {
		return "", []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "PRECHECK_REQUIRED",
			Message: "尚未执行当前版本的部署前预检，不能开始部署",
		}}
	}
	if err != nil {
		return "", []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "PRECHECK_ERROR",
			Message: "读取部署前预检结果失败，请检查预检记录",
		}}
	}
	// B15 #1: Check precheck expiration (default 24h, configurable via delivery.precheck_max_age).
	if maxAge := s.EffectivePrecheckMaxAge(); time.Since(run.CreatedAt) > maxAge {
		return "", []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "precheck_expired",
			Message: fmt.Sprintf("预检结果已超过有效期（%s），请重新预检", maxAge),
		}}
	}
	// B15 #1: Verify precheck input_digest matches current version/plan/params/nodes/cluster state.
	// Fail closed if the current digest cannot be computed.
	curDigest, paramDigest, derr := s.computePrecheckInputDigest(ctx, tx, envID, versionID, run.Services)
	if perr, ok := errors.AsType[*paramReadError](derr); ok {
		return "", []httpx.GateViolation{{
			Gate:    "params",
			Code:    "params_unavailable",
			Message: perr.Error(),
		}}
	}
	if derr != nil || curDigest == "" {
		return "", []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "PRECHECK_DIGEST_ERROR",
			Message: "无法计算预检输入摘要，禁止开始执行",
		}}
	}
	if strings.TrimSpace(run.InputDigest) != curDigest {
		return "", []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "precheck_stale",
			Message: "预检后部署规划或参数有变化，请重新预检",
		}}
	}
	if !run.GateSatisfied {
		var violations []httpx.GateViolation
		for _, it := range run.Items {
			if it.Status == PrecheckFailed {
				message := it.Message
				// Older prechecks may contain raw parameter or driver diagnostics.
				if it.Category == "params_valid" || it.Category == "connectivity_db" {
					message = it.CheckName + "未通过，请检查现场参数"
				}
				violations = append(violations, httpx.GateViolation{
					Gate:    "precheck",
					Code:    strings.ToUpper(it.Category),
					Message: message,
					Target:  it.TargetHost,
				})
			}
		}
		if len(violations) == 0 {
			violations = append(violations, httpx.GateViolation{
				Gate:    "precheck",
				Code:    "PRECHECK_FAILED",
				Message: "部署前预检未通过，不能开始部署",
			})
		}
		return "", violations
	}
	return paramDigest, nil
}

const precheckSelect = `SELECT id, env_id, product, version_id, coalesce(input_digest,''), status, gate_satisfied, passed_count, warning_count, failed_count, waived_count, actor, created_at,
 project_id, services
FROM delivery_precheck_runs`

func readPrecheckRun(ctx context.Context, tx *sql.Tx, row *sql.Row, gate bool) (PrecheckRun, error) {
	var run PrecheckRun
	var scopeRaw []byte
	err := row.Scan(
		&run.ID, &run.EnvID, &run.Product, &run.VersionID, &run.InputDigest, &run.Status, &run.GateSatisfied,
		&run.PassedCount, &run.WarningCount, &run.FailedCount, &run.WaivedCount, &run.Actor, &run.CreatedAt,
		&run.ProjectID, &scopeRaw,
	)
	if err != nil {
		return PrecheckRun{}, err
	}
	if err := json.Unmarshal(scopeRaw, &run.Services); err != nil {
		return PrecheckRun{}, err
	}
	if gate && run.GateSatisfied {
		return run, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, run_id, category, target_host, service_name, check_name, status, message, details, waived_by, waive_reason, waived_at, checked_at
FROM delivery_precheck_items WHERE run_id=$1 ORDER BY checked_at ASC, id ASC`, run.ID)
	if err != nil {
		return PrecheckRun{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var it PrecheckItem
		var raw []byte
		var wAt sql.NullTime
		if err := rows.Scan(&it.ID, &it.RunID, &it.Category, &it.TargetHost, &it.ServiceName, &it.CheckName, &it.Status, &it.Message, &raw, &it.WaivedBy, &it.WaiveReason, &wAt, &it.CheckedAt); err != nil {
			return PrecheckRun{}, err
		}
		it.Details = raw
		if wAt.Valid {
			t := wAt.Time
			it.WaivedAt = &t
		}
		run.Items = append(run.Items, it)
	}
	return run, rows.Err()
}

type precheckDialer struct{ ctx context.Context }

func (d precheckDialer) Dial(network, address string) (net.Conn, error) {
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return d.DialContext(ctx, network, address)
}
func (d precheckDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(d.ctx, timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}
func (d precheckDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if ctx == nil {
		ctx = d.ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dialFn := outbound.DialContext(nil, outbound.Purpose{Name: "site-precheck-db"}, 5*time.Second)
	return dialFn(ctx, network, address)
}

func probePostgresConnectivity(ctx context.Context, rawURL, user, pass string) error {
	dsn, err := sqlstep.TargetDSN(rawURL, user, pass)
	if err != nil {
		return err
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return err
	}
	connector.Dialer(precheckDialer{ctx: ctx})
	db := sql.OpenDB(connector)
	defer db.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return db.PingContext(pingCtx)
}
