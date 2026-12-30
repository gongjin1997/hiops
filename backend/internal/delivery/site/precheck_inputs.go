package site

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/version"
	"hiops/internal/environment"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// PrecheckInputDigestForTest computes a deterministic SHA-256 digest of all inputs that affect
// precheck validity for (envID, versionID) (B15 #1):
//   - versionID
//   - sorted service bindings, resource specifications and relevant certificate states
//   - environment and selected service parameter values (decrypted secrets included)
//   - deployment targets and checked nodes’ identities, registration and lifecycle state
//   - Kubernetes cluster integration revision
func (s *Service) PrecheckInputDigestForTest(ctx context.Context, envID, versionID string) (string, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	input, _, err := s.computePrecheckInputDigest(ctx, tx, envID, versionID, PrecheckScope{}, nil)
	return input, err
}

// Internal only. Never attach plain parameters to the public SitePlanView.
type precheckPlan struct {
	services     []version.ServiceSpec
	definitions  []version.ParamDefinition
	targets      map[string]DeploymentTarget
	conflicts    []portConflict
	version      *version.SitePlanVersion
	serviceNames []string
	sourceDigest string
	connections  []version.ConnectionSpec
	bindings     []ServiceBinding
	params       map[string]string
	certificates []configcenter.Certificate
	containers   []string
	databases    map[string]dbconn.Connection
}

type manifestCheck struct {
	active  int
	pending int
}

type precheckInputs struct {
	plan       precheckPlan
	scope      PrecheckScope
	hosts      precheckHosts
	cluster    environment.ResolvedK8sCluster
	configured bool
	clusterErr error
	manifests  map[string]manifestCheck
	digest     string
}

// 生成报告和执行前复核共用同一范围。只被范围外服务引用的连接不参与本次预检。
// 没有关联到任何服务的连接属于整个产品，整版和局部部署都要检查。
func (p *precheckPlan) selectInputs(v *version.SitePlanVersion, scope []string) {
	names := servicesIn(scope)
	p.certificates = slices.DeleteFunc(p.certificates, func(c configcenter.Certificate) bool { return c.ServiceName != "" && !names.includes(c.ServiceName) })
	for _, target := range p.targets {
		slices.Sort(target.Hosts)
	}
	p.conflicts = portConflicts(p.targets, p.bindings)
	required := make(map[string]bool)
	for _, svc := range v.Services {
		selected := names.includes(svc.Name)
		if svc.Connection != "" {
			required[svc.Connection] = required[svc.Connection] || selected
		}
		if !selected {
			continue
		}
		p.services = append(p.services, svc)
		if k := p.targets[svc.Name].Kind; k == "container" || k == "dual" {
			p.containers = append(p.containers, svc.Name)
		}
	}
	slices.Sort(p.containers)
	for _, conn := range v.Connections {
		if use, bound := required[conn.Name]; !bound || use {
			p.connections = append(p.connections, conn)
		}
	}
	selected := selectParameters(v.Parameters, p.targets, names)
	p.definitions = selected.definitions
	p.params = selected.resolve(p.params)
}

// Capture all inputs to the report and its digest before any network call.
// Later edits invalidate this report instead of borrowing its probe result.
func (s *Service) readPrecheckInputs(ctx context.Context, envID, projectID string, pv version.ProductVersion) (precheckInputs, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return precheckInputs{}, err
	}
	defer tx.Rollback()

	var in precheckInputs
	if projectID != "" {
		in.scope, err = projectPrecheckScope(ctx, tx, envID, projectID, pv.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return precheckInputs{}, httpx.Rejection("工程与预检版本不匹配，请核对工程目标或回滚计划")
		}
		if err != nil {
			return precheckInputs{}, err
		}
	}
	v := &version.SitePlanVersion{Product: pv.Product, Services: pv.Services, Parameters: pv.Parameters, Connections: pv.Connections}
	in.plan, err = s.readPrecheckPlanTx(ctx, tx, envID, pv.ID, v, in.scope, nil)
	if err != nil {
		return precheckInputs{}, err
	}
	in.hosts, err = reportPrecheckHosts(ctx, tx, envID, in.plan.targets)
	if err != nil {
		return precheckInputs{}, fmt.Errorf("查询环境节点失败: %w", err)
	}
	if len(in.plan.containers) > 0 {
		in.cluster, in.configured, in.clusterErr = environment.ResolveK8sCluster(ctx, tx, s.CredentialKey, envID)
	}
	in.plan.databases, err = dbconn.LookupNames(ctx, tx, s.CredentialKey, envID, registeredNames(in.plan.connections))
	if err != nil {
		return precheckInputs{}, dbconn.ErrUnavailable
	}
	in.digest, in.manifests, err = precheckDigest(ctx, tx, envID, pv.ID, in.plan, in.scope.Services, in.hosts)
	if err != nil {
		return precheckInputs{}, fmt.Errorf("计算预检输入摘要失败: %w", err)
	}
	return in, nil
}

// A project review already read these values on the same snapshot. A
// standalone check reads them here, after selecting its version.
func (s *Service) readPrecheckPlanTx(ctx context.Context, tx *sql.Tx, envID, versionID string, v *version.SitePlanVersion, sel PrecheckScope, prior *precheckPlan) (precheckPlan, error) {
	product, scope := v.Product, sel.Services
	var plan precheckPlan
	var err error
	if prior != nil {
		plan = *prior
	} else {
		plan.bindings, err = s.loadSiteBindingsTx(ctx, tx, envID, product, nil)
		if err != nil {
			return precheckPlan{}, err
		}
	}
	// 部分服务有时由整版预检覆盖，重算摘要须使用那次预检的真实范围。
	if prior == nil || !slices.Equal(scope, plan.serviceNames) {
		inputs, err := s.parameterInputsTx(ctx, tx, envID, product, servicesIn(scope), false)
		if err != nil {
			return precheckPlan{}, err
		}
		plan.params, plan.sourceDigest = inputs.Plain, inputs.SourceDigest
	}

	plan.certificates, err = configcenter.ListCertificates(ctx, tx, envID)
	if err != nil {
		return precheckPlan{}, err
	}
	plan.targets = resolvedTargets(v.Services, plan.bindings, servicesIn(scope))
	if sel.RollbackProject != "" {
		if err := plan.applyRollbackTargets(ctx, tx, envID, sel.RollbackProject, versionID); err != nil {
			return precheckPlan{}, err
		}
	}
	plan.selectInputs(v, scope)
	return plan, nil
}

// 回滚按目标版本检查计划里的实例。现场可能已为下一次部署改选其他方式。
// 双模式服务的旧主机和容器可以同时在用，必须同时检查两种方式和各自的参数。
func (p *precheckPlan) applyRollbackTargets(ctx context.Context, tx *sql.Tx, env, project, versionID string) error {
	actual := map[string]DeploymentTarget{}
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var name, key, kind string
		var replicas int
		var spec []byte
		if err := row.Scan(&name, &kind, &key, &replicas, &spec); err != nil {
			return err
		}
		t, ok := actual[name]
		if !ok {
			t.Kind, t.Replicas = kind, replicas
			if err := json.Unmarshal(spec, &t.Spec); err != nil {
				return err
			}
		} else if t.Kind != kind {
			t.Kind = "dual"
		}
		if kind == "host" {
			t.Hosts = append(t.Hosts, key)
		}
		actual[name] = t
		return nil
	}, `SELECT service_name,target_kind,target_key,replicas,spec FROM delivery_v2_plan_items
 WHERE environment_id=$1 AND project_id=$2 AND to_version_id=$3 AND action='rollback' AND target_kind IN ('host','container')
 ORDER BY seq`, env, project, versionID)
	if err != nil {
		return err
	}
	maps.Copy(p.targets, actual)
	return nil
}

// All reads use the caller's connection. A waiting workflow must see
// changes to the group members, not just the saved group ID.
func (s *Service) computePrecheckInputDigest(ctx context.Context, tx *sql.Tx, envID, versionID string, scope PrecheckScope, prior *precheckPlan) (string, string, error) {
	if s.VersionService == nil {
		return "", "", errors.New("未挂载产品版本服务")
	}
	var v *version.SitePlanVersion
	if prior != nil {
		v = prior.version
	}
	if v == nil {
		loaded, err := version.SitePlanVersionTx(ctx, tx, versionID, false)
		if err != nil {
			return "", "", err
		}
		v = &loaded
	}
	plan, err := s.readPrecheckPlanTx(ctx, tx, envID, versionID, v, scope, prior)
	if err != nil {
		return "", "", err
	}
	hosts, err := readPrecheckHosts(ctx, tx, envID, plan.targets)
	if err != nil {
		return "", "", err
	}
	plan.databases, err = databaseRevisions(ctx, tx, envID, registeredNames(plan.connections), false)
	if err != nil {
		return "", "", err
	}
	input, _, err := precheckDigest(ctx, tx, envID, versionID, plan, scope.Services, hosts)
	if err != nil {
		return "", "", err
	}
	return input, plan.sourceDigest, nil
}

// Use the same planning and certificate snapshot for checks and for the
// stored digest. A later edit must invalidate, not bless, an older result.
func precheckDigest(ctx context.Context, q siteQueryer, envID, versionID string, plan precheckPlan, scope []string, targets precheckHosts) (string, map[string]manifestCheck, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	if len(scope) == 0 {
		scope = nil
	}
	if err := enc.Encode([]any{"version", strings.TrimSpace(versionID), scope}); err != nil {
		return "", nil, err
	}

	for _, c := range plan.certificates {
		if err := enc.Encode([]any{"cert", c.ID, c.Name, c.ServiceName, c.Subject, c.ExpiresAt.UTC(), c.ExpiryStatus}); err != nil {
			return "", nil, err
		}
	}

	if err := enc.Encode([]any{plan.targets, plan.conflicts, plan.params}); err != nil {
		return "", nil, err
	}

	// Hash exactly the identities that were checked. A second query here
	// could approve a replacement that appeared during a slow connection test.
	for _, name := range targets.names {
		for _, n := range targets.nodes[name] {
			_, _ = fmt.Fprintf(h, "node:%q|id=%q|dis=%t|ret=%t|registered=%t\n", name, n.id, n.disabled, n.retired, n.registered)
		}
	}

	// Only referenced registrations affect a gate. Tests update last_test
	// without changing the revision or invalidating an otherwise fresh check.
	for _, conn := range plan.connections {
		if name := conn.RegisteredName(); name != "" {
			c := plan.databases[name]
			_, _ = fmt.Fprintf(h, "database:%q|%s|%d\n", name, c.ID, c.Revision)
		} else {
			_, _ = fmt.Fprintf(h, "database-params:%q|%q|%q|%q\n", conn.Name, conn.URLParam, conn.UserParam, conn.PasswordParam)
		}
	}
	// 主机和数据库任务不连接集群，也不依赖其他服务的容器清单。
	if len(plan.containers) == 0 {
		return hex.EncodeToString(h.Sum(nil)), nil, nil
	}
	// 只认实际执行使用的环境编号。测试连接的结果与时间戳不参与比对。
	var enabled bool
	var config string
	var secret []byte
	err := q.QueryRowContext(ctx, `SELECT enabled,config::text,secret_enc FROM env_integrations
 WHERE kind='k8s_cluster' AND scope=$1`, envID).Scan(&enabled, &config, &secret)
	if err == nil {
		if err = enc.Encode([]any{"k8s", enabled, config, sha256.Sum256(secret)}); err != nil {
			return "", nil, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", nil, err
	}

	// 报告和摘要用同一批清单修订，避免采用新版本后两者不一致。
	manifests := make(map[string]manifestCheck)
	err = store.EachRow(ctx, q, func(rows *sql.Rows) error {
		var svcName, st, sha string
		var rev int
		if err := rows.Scan(&svcName, &rev, &st, &sha); err != nil {
			return err
		}
		check := manifests[svcName]
		if st == "active" {
			check.active = rev
		} else {
			check.pending++
		}
		manifests[svcName] = check
		_, _ = fmt.Fprintf(h, "k8s_manifest:%s|rev=%d|st=%s|sha=%s\n", svcName, rev, st, sha)
		return nil
	}, `SELECT service_name, revision, status, content_sha256
FROM delivery_k8s_manifest_revisions
WHERE environment_id=$1 AND service_name=ANY($2) AND status IN ('active','pending')
ORDER BY service_name, revision`, envID, pq.Array(plan.containers))
	if err != nil {
		return "", nil, err
	}

	return hex.EncodeToString(h.Sum(nil)), manifests, nil
}

func registeredNames(connections []version.ConnectionSpec) []string {
	var names []string
	for _, conn := range connections {
		if name := conn.RegisteredName(); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// Gate reads need only identities and revisions. On report persistence,
// recheck and lock the referenced registrations in a deterministic order.
func databaseRevisions(ctx context.Context, tx *sql.Tx, envID string, names []string, lock bool) (map[string]dbconn.Connection, error) {
	if len(names) == 0 {
		return nil, nil
	}
	query := `SELECT name,id,revision FROM env_database_connections WHERE environment_id=$1 AND name=ANY($2::text[])`
	if lock {
		query += " ORDER BY id FOR SHARE"
	}
	refs := make(map[string]dbconn.Connection, len(names))
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var c dbconn.Connection
		if err := rows.Scan(&c.Name, &c.ID, &c.Revision); err != nil {
			return err
		}
		refs[c.Name] = c
		return nil
	}, query, envID, pq.Array(names))
	return refs, err
}

func lockPrecheckConnections(ctx context.Context, tx *sql.Tx, envID string, connections []version.ConnectionSpec, checked map[string]dbconn.Connection) error {
	current, err := databaseRevisions(ctx, tx, envID, registeredNames(connections), true)
	if err != nil {
		return err
	}
	if !maps.EqualFunc(checked, current, func(a, b dbconn.Connection) bool {
		return a.ID == b.ID && a.Revision == b.Revision
	}) {
		return httpx.Rejection("数据库连接已更新，请重新执行部署前检查")
	}
	return nil
}
