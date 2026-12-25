package site

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"
	"time"

	"hiops/internal/agentproto"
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

// ComputePrecheckInputDigest computes a deterministic SHA-256 digest of all inputs that affect
// precheck validity for (envID, versionID) (B15 #1):
//   - versionID
//   - sorted service bindings, resource specifications and relevant certificate states
//   - all environment & service parameter values (decrypted secrets included)
//   - involved node IDs & lifecycle state
//   - Kubernetes cluster integration revision
func (s *Service) ComputePrecheckInputDigest(ctx context.Context, envID, versionID string) (string, error) {
	return s.computePrecheckInputDigest(ctx, envID, versionID, nil)
}

// computePrecheckInputDigest adds the checked service scope (D-05). An empty
// scope covers the whole version.
func (s *Service) computePrecheckInputDigest(ctx context.Context, envID, versionID string, scope []string) (string, error) {
	if s.VersionService == nil {
		return "", errors.New("未挂载产品版本服务")
	}
	pv, err := s.VersionService.GetVersion(ctx, versionID)
	if err != nil {
		return "", err
	}
	plan, err := s.GetSitePlan(ctx, envID, pv.Product, versionID)
	if err != nil {
		return "", err
	}
	return s.precheckDigest(ctx, envID, pv, plan, scope)
}

// Use the same planning and certificate snapshot for checks and for the
// stored digest. A later edit must invalidate, not bless, an older result.
func (s *Service) precheckDigest(ctx context.Context, envID string, pv version.ProductVersion, plan SitePlanView, scope []string) (string, error) {
	versionID := pv.ID
	plainParams, _, err := s.LoadPlainParamValues(ctx, envID, pv.Product)
	if err != nil {
		return "", err
	}

	h := sha256.New()
	_, _ = h.Write([]byte("ver:" + strings.TrimSpace(versionID) + "\n"))
	if len(scope) > 0 {
		_, _ = h.Write([]byte("scope:" + strings.Join(scope, ",") + "\n"))
	}

	// Sorted bindings (service, hosts, port, replicas) + involved host set
	bindings := append([]ServiceBinding(nil), plan.Bindings...)
	sort.Slice(bindings, func(i, j int) bool { return bindings[i].ServiceName < bindings[j].ServiceName })
	hostSet := map[string]bool{}
	for _, b := range bindings {
		hosts := b.TargetHosts()
		for _, host := range hosts {
			hostSet[host] = true
		}
		slices.Sort(hosts)
		_, _ = fmt.Fprintf(h, "bind:%s|hosts=%s|port=%d|replicas=%d\n", b.ServiceName, strings.Join(hosts, ","), b.Port, b.Replicas)
	}

	// JSON keeps extension keys unambiguous and map ordering deterministic.
	// Exclude countdowns and timestamps: a repeated save is not a new input.
	enc := json.NewEncoder(h)
	for _, b := range bindings {
		if len(b.Spec) > 0 && (len(scope) == 0 || slices.Contains(scope, b.ServiceName)) {
			if err := enc.Encode([]any{"resources", b.ServiceName, b.Spec}); err != nil {
				return "", err
			}
		}
	}
	for _, c := range plan.Certificates {
		if c.ServiceName != "" && len(scope) > 0 && !slices.Contains(scope, c.ServiceName) {
			continue
		}
		if err := enc.Encode([]any{"cert", c.ID, c.Name, c.ServiceName, c.Subject, c.ExpiresAt.UTC(), c.ExpiryStatus}); err != nil {
			return "", err
		}
	}

	// Sorted parameter values (plaintext including secrets)
	paramKeys := make([]string, 0, len(plainParams))
	for k := range plainParams {
		paramKeys = append(paramKeys, k)
	}
	sort.Strings(paramKeys)
	for _, k := range paramKeys {
		_, _ = fmt.Fprintf(h, "param:%s=%s\n", k, plainParams[k])
	}

	// Involved node IDs & active state
	if len(hostSet) > 0 {
		nodeRows, qerr := s.DB.QueryContext(ctx, `SELECT id, name, coalesce(environment,''), disabled_at IS NOT NULL, retired_at IS NOT NULL
FROM node_agents WHERE project_id=$1 ORDER BY name, id`, envID)
		if qerr != nil {
			return "", qerr
		}
		for nodeRows.Next() {
			var nid, name, nenv string
			var disabled, retired bool
			if serr := nodeRows.Scan(&nid, &name, &nenv, &disabled, &retired); serr != nil {
				nodeRows.Close()
				return "", serr
			}
			if hostSet[name] {
				_, _ = fmt.Fprintf(h, "node:%s|id=%s|env=%s|dis=%t|ret=%t\n", name, nid, nenv, disabled, retired)
			}
		}
		if rerr := nodeRows.Err(); rerr != nil {
			nodeRows.Close()
			return "", rerr
		}
		nodeRows.Close()
	}

	// Only referenced registrations affect a gate. Tests update last_test
	// without changing the revision or invalidating an otherwise fresh check.
	for _, conn := range pv.Connections {
		if name := conn.RegisteredName(); name != "" {
			var id string
			var rev int64
			err := s.DB.QueryRowContext(ctx, "SELECT id,revision FROM env_database_connections WHERE env_id=$1 AND name=$2", envID, name).Scan(&id, &rev)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", err
			}
			_, _ = fmt.Fprintf(h, "database:%q|%s|%d\n", name, id, rev)
		}
	}
	// K8s cluster integration revision (environment scope only per Decision D1 / P5-20 #4).
	// Hash enabled/config/credentials only — never timestamps — so TestConnection does not invalidate prechecks (B15).
	kRows, kerr := s.DB.QueryContext(ctx, `SELECT scope, enabled, coalesce(config::text,'{}'), secret_enc
FROM env_integrations
WHERE kind='k8s_cluster' AND scope IN ($1, $2)
ORDER BY scope`, envID, "env:"+envID)
	if kerr != nil {
		return "", kerr
	}
	for kRows.Next() {
		var scope, cfgText string
		var enabled bool
		var secretEnc []byte
		if serr := kRows.Scan(&scope, &enabled, &cfgText, &secretEnc); serr != nil {
			kRows.Close()
			return "", serr
		}
		secSum := sha256.Sum256(secretEnc)
		_, _ = fmt.Fprintf(h, "k8s:%s|en=%t|cfg=%s|sec=%x\n", scope, enabled, cfgText, secSum[:])
	}
	if rerr := kRows.Err(); rerr != nil {
		kRows.Close()
		return "", rerr
	}
	kRows.Close()

	// Container manifest revisions (active / pending proposals) affect precheck validity (P5-20 #4)
	mRows, err := s.DB.QueryContext(ctx, `SELECT service_name, revision, status, content_sha256
FROM delivery_k8s_manifest_revisions
WHERE env_id=$1 AND status IN ('active','pending')
ORDER BY service_name, revision`, envID)
	if err != nil {
		return "", err
	}
	defer mRows.Close()
	for mRows.Next() {
		var svcName, st, sha string
		var rev int
		if err := mRows.Scan(&svcName, &rev, &st, &sha); err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "k8s_manifest:%s|rev=%d|st=%s|sha=%s\n", svcName, rev, st, sha)
	}
	if err := mRows.Err(); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// RunPrecheck executes per-host and environment pre-deployment checks against live platform state
// (node online & version, exec channel, OS/disk/clock, port conflicts, DB/store connectivity,
// version script approval readiness, and parameter completeness) (问题 41 / P5-17).
func (s *Service) RunPrecheck(ctx context.Context, envID, versionID, actorID, actorName, actorType string) (PrecheckRun, error) {
	return s.RunProjectPrecheck(ctx, envID, versionID, "", actorID, actorName, actorType)
}

// RunProjectPrecheck checks only the services that projectID deploys from
// versionID (D-05). Without a project, or when the project deploys nothing
// from this version, the whole version is checked as before.
func (s *Service) RunProjectPrecheck(ctx context.Context, envID, versionID, projectID, actorID, actorName, actorType string) (PrecheckRun, error) {
	if s.VersionService == nil {
		return PrecheckRun{}, httpx.Rejection("未挂载产品版本服务")
	}
	pv, err := s.VersionService.GetVersion(ctx, versionID)
	if err != nil {
		return PrecheckRun{}, fmt.Errorf("产品版本不存在: %w", err)
	}
	plan, err := s.GetSitePlan(ctx, envID, pv.Product, versionID)
	if err != nil {
		return PrecheckRun{}, err
	}
	var scope []string
	if projectID = strings.TrimSpace(projectID); projectID != "" {
		if scope, err = s.ProjectPrecheckServices(ctx, envID, projectID, versionID); err != nil {
			return PrecheckRun{}, err
		}
	}
	inScope := func(svc string) bool { return len(scope) == 0 || slices.Contains(scope, svc) }
	if len(scope) > 0 {
		pv.Services = slices.DeleteFunc(slices.Clone(pv.Services), func(sv version.ServiceSpec) bool { return !inScope(sv.Name) })
		plan.Certificates = slices.DeleteFunc(slices.Clone(plan.Certificates), func(c SiteCertificate) bool {
			return c.ServiceName != "" && !inScope(c.ServiceName)
		})
	}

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
	if len(plan.ValidationErrors) > 0 {
		addItem("params_valid", "", "", "参数定义与取值校验", PrecheckFailed,
			strings.Join(plan.ValidationErrors, "；"), map[string]any{"errors": plan.ValidationErrors})
	} else {
		addItem("params_valid", "", "", "参数定义与取值校验", PrecheckPassed, "全部必填参数已填写且类型符合版本定义", nil)
	}

	// 2. Deploy mode check (B02 第 1 步, non-waivable; Z5 removed legacy version script approval check):
	// every service must have a concrete deploy mechanism or deployMode="none".
	deployModeFailed := 0
	for _, sv := range pv.Services {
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
	hasContainerServices := false
	hasHostServices := false
	for _, sv := range pv.Services {
		if sv.DeployMode == "none" {
			continue
		}
		if sv.DeployMode == "container" || sv.ContainerManifest != "" {
			hasContainerServices = true
		} else if sv.SQLFile == "" {
			hasHostServices = true
		}
	}
	if hasContainerServices {
		cluster, ok, kerr := environment.ResolveK8sCluster(ctx, s.DB, s.CredentialKey, envID)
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
		for _, sv := range pv.Services {
			if sv.DeployMode == "none" || (sv.DeployMode != "container" && sv.ContainerManifest == "") {
				continue
			}
			var pendingCnt int
			_ = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_k8s_manifest_revisions WHERE env_id=$1 AND service_name=$2 AND status='pending'`, envID, sv.Name).Scan(&pendingCnt)
			var activeRev int
			activeErr := s.DB.QueryRowContext(ctx, `SELECT revision FROM delivery_k8s_manifest_revisions WHERE env_id=$1 AND service_name=$2 AND status='active' LIMIT 1`, envID, sv.Name).Scan(&activeRev)
			// D-12: a pending proposal is a warning while an adopted revision exists.
			if activeErr != nil {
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

	hostServices := map[string][]string{}
	portOwners := map[string]string{} // host:port -> serviceName
	for _, b := range plan.Bindings {
		if b.DynamicGroupID != "" && len(b.GroupHosts) == 0 && inScope(b.ServiceName) {
			reason := "没有匹配到在用的主机"
			if b.GroupMissing {
				reason = "已被删除"
			}
			addItem("planning_hosts", "", b.ServiceName, "部署规划主机检查", PrecheckFailed,
				fmt.Sprintf("服务 %s 选的动态分组%s，请在部署参数里改选", b.ServiceName, reason), nil)
		}
		for _, host := range b.TargetHosts() {
			if inScope(b.ServiceName) {
				hostServices[host] = append(hostServices[host], b.ServiceName)
			}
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
	if hasHostServices && len(hostServices) == 0 {
		addItem("planning_hosts", "", "", "部署规划主机检查", PrecheckFailed, "尚未为该产品的任何主机服务规划目标主机", nil)
	}

	type nodeRow struct {
		id, name, address, env        string
		disabledAt, retiredAt, seenAt sql.NullTime
	}
	nodesByName := map[string]nodeRow{}
	nRows, err := s.DB.QueryContext(ctx, `SELECT id, name, coalesce(address,''), coalesce(environment,''), disabled_at, retired_at, last_seen
FROM node_agents WHERE project_id=$1`, envID)
	if err != nil {
		return PrecheckRun{}, fmt.Errorf("查询环境节点失败: %w", err)
	}
	for nRows.Next() {
		var nr nodeRow
		if err := nRows.Scan(&nr.id, &nr.name, &nr.address, &nr.env, &nr.disabledAt, &nr.retiredAt, &nr.seenAt); err != nil {
			nRows.Close()
			return PrecheckRun{}, fmt.Errorf("读取环境节点失败: %w", err)
		}
		nodesByName[nr.name] = nr
	}
	if err := nRows.Err(); err != nil {
		nRows.Close()
		return PrecheckRun{}, fmt.Errorf("遍历环境节点失败: %w", err)
	}
	nRows.Close()

	for host, svcs := range hostServices {
		svcLabel := strings.Join(svcs, ",")
		nr, ok := nodesByName[host]
		if !ok {
			addItem("node_online", host, svcLabel, "节点在线与执行通道检查", PrecheckFailed, fmt.Sprintf("规划主机 %s 未在当前环境接入 Go Agent，无可用执行通道", host), nil)
			continue
		}
		if nr.disabledAt.Valid || nr.retiredAt.Valid {
			addItem("node_online", host, svcLabel, "节点在线与执行通道检查", PrecheckFailed, fmt.Sprintf("主机 %s 节点已停用或退服", host), nil)
			continue
		}
		if !nr.seenAt.Valid || now.Sub(nr.seenAt.Time) > agentproto.OnlineWindow {
			addItem("node_online", host, svcLabel, "节点在线与执行通道检查", PrecheckFailed, fmt.Sprintf("主机 %s 节点当前离线或心跳超时", host), nil)
		} else {
			addItem("node_online", host, svcLabel, "节点在线与执行通道检查", PrecheckPassed,
				fmt.Sprintf("节点在线且 Go Agent 执行通道已就绪（地址 %s，目标环境 %s）", nr.address, nr.env),
				map[string]any{"nodeId": nr.id, "targetEnvironment": nr.env, "address": nr.address, "channel": "agent"})
		}
	}

	// 4. Database connectivity check: probe manifest-declared connections (B15 #3),
	// with legacy DB_JDBC_URL/DB_USERNAME/DB_PASSWORD compatibility and warning when undeclared.
	plainParams, _, err := s.LoadPlainParamValues(ctx, envID, pv.Product)
	if err != nil {
		return PrecheckRun{}, err
	}
	lookupConnParam := func(connName, key string) string {
		key = strings.TrimSpace(key)
		if key == "" {
			return ""
		}
		if v := plainParams[paramLookupKey("environment", "", key)]; strings.TrimSpace(v) != "" {
			return v
		}
		for _, sv := range pv.Services {
			if strings.TrimSpace(sv.Connection) == connName || connName == "" {
				if v := plainParams[paramLookupKey("service", sv.Name, key)]; strings.TrimSpace(v) != "" {
					return v
				}
			}
		}
		return ""
	}
	hasDBService := false
	for _, sv := range pv.Services {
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
	for _, cert := range plan.Certificates {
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

	inputDigest, err := s.precheckDigest(ctx, envID, pv, plan, scope)
	if err != nil {
		return PrecheckRun{}, fmt.Errorf("计算预检输入摘要失败: %w", err)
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
		InputDigest: inputDigest,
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_precheck_runs(
 id, env_id, product, version_id, input_digest, status, gate_satisfied, passed_count, warning_count, failed_count, waived_count, actor, created_at,
 project_id, services
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		run.ID, run.EnvID, run.Product, run.VersionID, run.InputDigest, run.Status, run.GateSatisfied,
		run.PassedCount, run.WarningCount, run.FailedCount, run.WaivedCount, run.Actor, run.CreatedAt,
		run.ProjectID, scopeJSON,
	); err != nil {
		return PrecheckRun{}, err
	}
	for _, it := range run.Items {
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_precheck_items(
 id, run_id, category, target_host, service_name, check_name, status, message, details, checked_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			it.ID, run.ID, it.Category, it.TargetHost, it.ServiceName, it.CheckName, it.Status, it.Message, it.Details, it.CheckedAt,
		); err != nil {
			return PrecheckRun{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return PrecheckRun{}, err
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "site.precheck.run", run.ID, map[string]any{
		"versionId":     versionID,
		"projectId":     projectID,
		"services":      scopeOrEmpty(scope),
		"status":        run.Status,
		"gateSatisfied": run.GateSatisfied,
		"failedCount":   run.FailedCount,
	})
	return run, nil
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
	n, _ := res.RowsAffected()
	if n == 0 {
		return PrecheckRun{}, httpx.Rejection("未找到可豁免的失败预检项")
	}
	run, err := s.loadPrecheckRunTx(ctx, tx, runID)
	if err != nil {
		return PrecheckRun{}, err
	}
	recomputePrecheckRun(&run)
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_precheck_runs
 SET status=$2, gate_satisfied=$3, passed_count=$4, warning_count=$5, failed_count=$6, waived_count=$7
 WHERE id=$1`, run.ID, run.Status, run.GateSatisfied, run.PassedCount, run.WarningCount, run.FailedCount, run.WaivedCount); err != nil {
		return PrecheckRun{}, err
	}
	if err := tx.Commit(); err != nil {
		return PrecheckRun{}, err
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "site.precheck.waive", runID, map[string]any{
		"itemId": itemID,
		"reason": reason,
	})
	return run, nil
}

// GetLatestPrecheck returns the most recent PrecheckRun for (envID, versionID).
func (s *Service) GetLatestPrecheck(ctx context.Context, envID, versionID string) (PrecheckRun, error) {
	var id string
	err := s.DB.QueryRowContext(ctx, `SELECT id FROM delivery_precheck_runs
 WHERE env_id=$1 AND ($2='' OR version_id=$2) ORDER BY created_at DESC,id DESC LIMIT 1`, envID, versionID).Scan(&id)
	if err != nil {
		return PrecheckRun{}, err
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PrecheckRun{}, err
	}
	defer tx.Rollback()
	return s.loadPrecheckRunTx(ctx, tx, id)
}

// ProjectPrecheckServices lists the services that projectID deploys from
// versionID, sorted (D-05). Skipped and check-only items need no precheck.
func (s *Service) ProjectPrecheckServices(ctx context.Context, envID, projectID, versionID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT service_name FROM delivery_v2_plan_items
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

// coversScope reports whether a run that checked runScope also checked every
// service in need. An empty runScope checked the whole version; an empty need
// asks for the whole version, which only such a run covers.
func coversScope(runScope, need []string) bool {
	if len(runScope) == 0 {
		return true
	}
	if len(need) == 0 {
		return false
	}
	for _, svc := range need {
		if !slices.Contains(runScope, svc) {
			return false
		}
	}
	return true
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
	need, err := s.ProjectPrecheckServices(ctx, envID, projectID, versionID)
	if err != nil {
		return PrecheckRun{}, err
	}
	return s.latestCoveringPrecheck(ctx, envID, versionID, need)
}

func (s *Service) latestCoveringPrecheck(ctx context.Context, envID, versionID string, need []string) (PrecheckRun, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, services FROM delivery_precheck_runs
 WHERE env_id=$1 AND version_id=$2 ORDER BY created_at DESC,id DESC LIMIT 50`, envID, versionID)
	if err != nil {
		return PrecheckRun{}, err
	}
	var id string
	for rows.Next() {
		var runID string
		var raw []byte
		if err := rows.Scan(&runID, &raw); err != nil {
			rows.Close()
			return PrecheckRun{}, err
		}
		var scope []string
		_ = json.Unmarshal(raw, &scope)
		if coversScope(scope, need) {
			id = runID
			break
		}
	}
	if err := rows.Close(); err != nil {
		return PrecheckRun{}, err
	}
	if err := rows.Err(); err != nil {
		return PrecheckRun{}, err
	}
	if id == "" {
		return PrecheckRun{}, sql.ErrNoRows
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PrecheckRun{}, err
	}
	defer tx.Rollback()
	return s.loadPrecheckRunTx(ctx, tx, id)
}

// CheckPrecheckGate evaluates whether envID has a satisfied precheck run for versionID.
func (s *Service) CheckPrecheckGate(ctx context.Context, envID, versionID string) (bool, []httpx.GateViolation) {
	return s.CheckServicesPrecheckGate(ctx, envID, versionID, nil)
}

// CheckServicesPrecheckGate accepts the newest run that checked at least the
// given services (D-05): a delivery that touches two services is not held by
// an offline host of a third. Empty services means the whole version.
func (s *Service) CheckServicesPrecheckGate(ctx context.Context, envID, versionID string, services []string) (bool, []httpx.GateViolation) {
	run, err := s.latestCoveringPrecheck(ctx, envID, versionID, services)
	if errors.Is(err, sql.ErrNoRows) {
		return false, []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "PRECHECK_REQUIRED",
			Message: "尚未执行当前版本的部署前预检，不能开始部署",
		}}
	}
	if err != nil {
		return false, []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "PRECHECK_ERROR",
			Message: "读取部署前预检结果失败，请检查预检记录",
		}}
	}
	// B15 #1: Check precheck expiration (default 24h, configurable via delivery.precheck_max_age).
	if maxAge := s.EffectivePrecheckMaxAge(); time.Since(run.CreatedAt) > maxAge {
		return false, []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "precheck_expired",
			Message: fmt.Sprintf("预检结果已超过有效期（%s），请重新预检", maxAge),
		}}
	}
	// B15 #1: Verify precheck input_digest matches current version/plan/params/nodes/cluster state.
	// Fail closed if the current digest cannot be computed.
	curDigest, derr := s.computePrecheckInputDigest(ctx, envID, versionID, run.Services)
	if perr, ok := errors.AsType[*paramReadError](derr); ok {
		return false, []httpx.GateViolation{{
			Gate:    "params",
			Code:    "params_unavailable",
			Message: perr.Error(),
		}}
	}
	if derr != nil || curDigest == "" {
		return false, []httpx.GateViolation{{
			Gate:    "precheck",
			Code:    "PRECHECK_DIGEST_ERROR",
			Message: "无法计算预检输入摘要，禁止开始执行",
		}}
	}
	if strings.TrimSpace(run.InputDigest) != curDigest {
		return false, []httpx.GateViolation{{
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
		return false, violations
	}
	return true, nil
}

func (s *Service) loadPrecheckRunTx(ctx context.Context, tx *sql.Tx, runID string) (PrecheckRun, error) {
	var run PrecheckRun
	var scopeRaw []byte
	err := tx.QueryRowContext(ctx, `SELECT id, env_id, product, version_id, coalesce(input_digest,''), status, gate_satisfied, passed_count, warning_count, failed_count, waived_count, actor, created_at,
 project_id, services
FROM delivery_precheck_runs WHERE id=$1`, runID).Scan(
		&run.ID, &run.EnvID, &run.Product, &run.VersionID, &run.InputDigest, &run.Status, &run.GateSatisfied,
		&run.PassedCount, &run.WarningCount, &run.FailedCount, &run.WaivedCount, &run.Actor, &run.CreatedAt,
		&run.ProjectID, &scopeRaw,
	)
	if err != nil {
		return PrecheckRun{}, err
	}
	_ = json.Unmarshal(scopeRaw, &run.Services)
	rows, err := tx.QueryContext(ctx, `SELECT id, run_id, category, target_host, service_name, check_name, status, message, details, waived_by, waive_reason, waived_at, checked_at
FROM delivery_precheck_items WHERE run_id=$1 ORDER BY checked_at ASC, id ASC`, runID)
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
	dsn, _, err := sqlstep.TargetDSN(rawURL, user, pass, "")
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
