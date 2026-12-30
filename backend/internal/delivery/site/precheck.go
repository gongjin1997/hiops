package site

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/delivery/version"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/store"

	"github.com/lib/pq"
)

const defaultPrecheckMaxAge = 24 * time.Hour

func canWaivePrecheck(category, status string) bool {
	if status != PrecheckFailed {
		return false
	}
	switch category {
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

// 只预检工程从指定版本部署的服务。整版请求及目标已选、尚无部署项的工程按整版检查。
func (s *Service) RunProjectPrecheck(ctx context.Context, envID, versionID, projectID, actorID, actorName, actorType string) (PrecheckRun, error) {
	if s.VersionService == nil {
		return PrecheckRun{}, httpx.Rejection("未挂载产品版本服务")
	}
	pv, err := s.VersionService.GetReadyVersion(ctx, versionID)
	if err != nil {
		return PrecheckRun{}, fmt.Errorf("产品版本不存在: %w", err)
	}
	projectID = strings.TrimSpace(projectID)
	in, err := s.readPrecheckInputs(ctx, envID, projectID, pv)
	if err != nil {
		return PrecheckRun{}, err
	}
	plan, scope, targets := in.plan, in.scope, in.hosts
	inScope := servicesIn(scope).includes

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
			Waivable:    canWaivePrecheck(cat, status),
			Message:     msg,
			Details:     raw,
			CheckedAt:   now,
		})
	}

	// 1. Parameter completeness & type check.
	if problems, _ := validateParamValues(plan.definitions, plan.params, nil); len(problems) > 0 {
		addItem("params_valid", "", "", "参数定义与取值校验", PrecheckFailed,
			strings.Join(problems, "；"), map[string]any{"errors": problems})
	} else {
		addItem("params_valid", "", "", "参数定义与取值校验", PrecheckPassed, "全部必填参数已填写且类型符合版本定义", nil)
	}

	deployModeFailed := 0
	for _, sv := range plan.services {
		if derr := sv.CheckDeployment(pv.ScriptForPlan(sv.Name, "install") != nil); derr != nil {
			deployModeFailed++
			addItem("deploy_mode", "", sv.Name, "部署方式检查", PrecheckFailed, derr.Error(), map[string]any{
				"deployMode": sv.DeployMode,
			})
		}
	}
	if deployModeFailed == 0 {
		addItem("deploy_mode", "", "", "部署方式检查", PrecheckPassed, "所选服务均具备可执行部署方式或已声明无需部署", nil)
	}

	// 3. Collect unique hosts from service bindings and inspect live node_agents state per host,
	// plus verify platform-controlled K8s cluster integration when container services are present (P5-19).
	if len(plan.containers) > 0 {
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
		for _, name := range plan.containers {
			check := in.manifests[name]
			activeRev, pendingCnt := check.active, check.pending
			// D-12: a pending proposal is a warning while an adopted revision exists.
			if activeRev == 0 {
				msg := fmt.Sprintf("容器服务 %s 尚未在当前环境建立已采用的容器清单修订", name)
				if pendingCnt > 0 {
					msg += fmt.Sprintf("，请先在配置文件中采用 %d 条待确认提议中的一条", pendingCnt)
				}
				addItem("k8s_manifest", "", name, "容器清单修订检查", PrecheckFailed, msg,
					map[string]any{"pendingCount": pendingCnt})
			} else if pendingCnt > 0 {
				addItem("k8s_manifest", "", name, "容器清单修订检查", PrecheckWarning,
					fmt.Sprintf("容器服务 %s 已采用容器清单修订 R%d，另有 %d 条待确认的修订提议，部署仍按已采用的修订", name, activeRev, pendingCnt),
					map[string]any{"activeRevision": activeRev, "pendingCount": pendingCnt})
			} else {
				addItem("k8s_manifest", "", name, "容器清单修订检查", PrecheckPassed,
					fmt.Sprintf("容器服务 %s 已采用容器清单修订 R%d", name, activeRev),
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
	if plan.hasHosts && len(targets.names) == 0 {
		addItem("planning_hosts", "", "", "部署规划主机检查", PrecheckFailed, "尚未为该产品的任何主机服务规划目标主机", nil)
	}

	targets.check(addItem)

	// 4. Check database connections for the exact service inputs.
	in.checkDatabases(ctx, pv, addItem)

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

	if err := lockPrecheckConnections(ctx, tx, envID, plan.connections, plan.databases); err != nil {
		return PrecheckRun{}, err
	}
	scopeJSON, _ := json.Marshal(store.TextList(run.Services))
	if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO delivery_precheck_runs(
 id, environment_id, product, version_id, input_digest, status, gate_satisfied, passed_count, warning_count, failed_count, waived_count, actor, created_at,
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
		"services":      store.TextList(scope),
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

func insertPrecheckItems(ctx context.Context, tx *sql.Tx, run PrecheckRun) error {
	return store.CopyRows(ctx, tx, "delivery_precheck_items", []string{
		"id", "run_id", "category", "target_host", "service_name", "check_name", "status", "message", "details", "checked_at",
	}, run.Items, func(_ int, it PrecheckItem) ([]any, error) {
		return []any{it.ID, run.ID, it.Category, it.TargetHost, it.ServiceName, it.CheckName, it.Status, it.Message, string(it.Details), it.CheckedAt}, nil
	})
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
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "操作员豁免"
	}
	if strings.ContainsRune(reason, 0) || utf8.RuneCountInString(reason) > 500 {
		return PrecheckRun{}, httpx.Rejection("豁免理由不能包含空字符或超过 500 个字符")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return PrecheckRun{}, err
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, precheckSelect+" WHERE id=$1 AND environment_id=$2 FOR UPDATE", runID, envID)
	run, err := readPrecheckRun(ctx, tx, row, false)
	if err != nil {
		return PrecheckRun{}, err
	}
	idx := slices.IndexFunc(run.Items, func(it PrecheckItem) bool { return it.ID == itemID })
	if idx < 0 || run.Items[idx].Status != PrecheckFailed {
		return PrecheckRun{}, httpx.Rejection("未找到可豁免的失败预检项")
	}
	item := &run.Items[idx]
	if !item.Waivable {
		return PrecheckRun{}, httpx.Rejection("该项不能豁免")
	}
	err = tx.QueryRowContext(ctx, `UPDATE delivery_precheck_items SET status='waived',waived_by=$3,waive_reason=$4,waived_at=clock_timestamp()
 WHERE id=$1 AND run_id=$2 AND status='failed' RETURNING waived_at`, itemID, runID, actorID, reason).Scan(&item.WaivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PrecheckRun{}, httpx.Rejection("未找到可豁免的失败预检项")
	}
	if err != nil {
		return PrecheckRun{}, err
	}
	item.Status, item.Waivable = PrecheckWaived, false
	item.WaivedBy, item.WaiveReason = actorID, reason
	recomputePrecheckRun(&run)
	if err := store.RequireOne(tx.ExecContext(ctx, `UPDATE delivery_precheck_runs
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

// 先匹配工程和版本，再取服务范围。没有匹配行与合法的空范围（整版）含义不同。
// 自动回滚没有固定目标，只能选计划中实际回滚到的版本。
func projectPrecheckServices(ctx context.Context, q siteQueryer, envID, projectID, versionID string) ([]string, error) {
	var services pq.StringArray
	err := q.QueryRowContext(ctx, `SELECT coalesce((
  SELECT array_agg(DISTINCT service_name ORDER BY service_name) FROM delivery_v2_plan_items
  WHERE environment_id=$1 AND project_id=p.id AND to_version_id=$3 AND action NOT IN ('skip','check')
 ),CASE WHEN p.scenario='rollback' THEN '{}'::text[] ELSE p.selected_services END)
 FROM delivery_v2_projects p JOIN delivery_product_versions v ON v.id=$3 AND v.product=p.product
 WHERE p.environment_id=$1 AND p.id=$2 AND (p.target_version_id=$3 OR
  (p.scenario='rollback' AND p.target_version_id='' AND EXISTS (
    SELECT FROM delivery_v2_plan_items
    WHERE environment_id=$1 AND project_id=p.id AND to_version_id=$3 AND action='rollback'
  )))`, envID, projectID, versionID).Scan(&services)
	return services, err
}

// A project needs the latest precheck covering all of its deployed services.
// The overview can also select the latest run independently of a project.
func (s *Service) GetLatestProjectPrecheck(ctx context.Context, envID, versionID, projectID string) (PrecheckRun, error) {
	projectID = strings.TrimSpace(projectID)
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PrecheckRun{}, err
	}
	defer tx.Rollback()
	if projectID == "" {
		row := tx.QueryRowContext(ctx, precheckSelect+`
 WHERE environment_id=$1 AND ($2='' OR version_id=$2) ORDER BY created_at DESC,id DESC LIMIT 1`, envID, versionID)
		return readPrecheckRun(ctx, tx, row, false)
	}
	need, err := projectPrecheckServices(ctx, tx, envID, projectID, versionID)
	if err != nil {
		return PrecheckRun{}, err
	}
	return coveringPrecheckTx(ctx, tx, envID, versionID, need, false)
}

// [] covers the whole version. It is the only acceptable scope for a
// whole-version check. A narrower, unrelated run does not supersede it.
func coveringPrecheckTx(ctx context.Context, tx *sql.Tx, envID, versionID string, need []string, gate bool) (PrecheckRun, error) {
	scope, _ := json.Marshal(store.TextList(need))
	row := tx.QueryRowContext(ctx, precheckSelect+`
 WHERE environment_id=$1 AND version_id=$2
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
	return s.approvedPrecheckParams(ctx, tx, envID, versionID, services, nil)
}

// ProjectTargets 比较的是生成计划的完整服务范围。预检可只包含实际需要执行的服务。
type ProjectTargets struct {
	Selected []string
	Revision string
}

// ReviewProjectInputs checks the two independent preparation steps on
// one snapshot. Optional form suggestions never affect project readiness.
func (s *Service) ReviewProjectInputs(ctx context.Context, tx *sql.Tx, envID, product, versionID string, services []string, targets ProjectTargets) (bool, string, []httpx.GateViolation) {
	v, err := version.SitePlanVersionTx(ctx, tx, versionID, false)
	if err != nil || v.Product != product {
		return false, "", []httpx.GateViolation{{Gate: "precheck", Code: "PRECHECK_DIGEST_ERROR", Message: "无法核实工程目标版本，请重新规划"}}
	}
	names := servicesIn(services)
	inputs, err := s.parameterInputsTx(ctx, tx, envID, product, names, false)
	if err != nil {
		return false, "", []httpx.GateViolation{{Gate: "params", Code: "params_unavailable", Message: err.Error()}}
	}
	bindings, err := s.loadSiteBindingsTx(ctx, tx, envID, product, nil)
	if err != nil {
		return false, "", []httpx.GateViolation{{Gate: "params", Code: "params_unavailable", Message: "暂时无法读取服务的部署目标"}}
	}
	active := selectParameters(v.Parameters, bindings, names)
	problems, _ := validateParamValues(active.definitions, inputs.Plain, nil)
	if targets.Revision != "" && PlanningRevision(v.Services, bindings, targets.Selected) != targets.Revision {
		return len(problems) == 0, "", []httpx.GateViolation{{Gate: "plan", Code: "plan_stale", Message: "部署目标、端口或规格已变化，请重新生成计划"}}
	}
	digest, issues := s.approvedPrecheckParams(ctx, tx, envID, versionID, services, &precheckPlan{version: &v, bindings: bindings, params: inputs.Plain, sourceDigest: inputs.SourceDigest, serviceNames: services})
	return len(problems) == 0, digest, issues
}

func (s *Service) approvedPrecheckParams(ctx context.Context, tx *sql.Tx, envID, versionID string, services []string, prior *precheckPlan) (string, []httpx.GateViolation) {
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
	curDigest, paramDigest, derr := s.computePrecheckInputDigest(ctx, tx, envID, versionID, run.Services, prior)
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
				// Keep driver and parameter diagnostics out of gate messages.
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

const precheckSelect = `SELECT id, environment_id, product, version_id, coalesce(input_digest,''), status, gate_satisfied, passed_count, warning_count, failed_count, waived_count, actor, created_at,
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
	run.Items, err = store.Rows(ctx, tx, func(rows *sql.Rows, it *PrecheckItem) error {
		if err := rows.Scan(&it.ID, &it.RunID, &it.Category, &it.TargetHost, &it.ServiceName, &it.CheckName, &it.Status, &it.Message, &it.Details, &it.WaivedBy, &it.WaiveReason, &it.WaivedAt, &it.CheckedAt); err != nil {
			return err
		}
		it.Waivable = canWaivePrecheck(it.Category, it.Status)
		return nil
	}, `SELECT id, run_id, category, target_host, service_name, check_name, status, message, details, waived_by, waive_reason, waived_at, checked_at
FROM delivery_precheck_items WHERE run_id=$1 AND (NOT $2 OR status='failed') ORDER BY checked_at,id`, run.ID, gate)
	if err != nil {
		return PrecheckRun{}, err
	}
	return run, nil
}
