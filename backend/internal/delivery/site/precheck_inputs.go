package site

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/configcenter"
	"maps"
	"slices"
	"sort"
	"strings"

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
//   - all environment & service parameter values (decrypted secrets included)
//   - deployment targets and checked nodes’ identities, registration and lifecycle state
//   - Kubernetes cluster integration revision
func (s *Service) PrecheckInputDigestForTest(ctx context.Context, envID, versionID string) (string, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	input, _, err := s.computePrecheckInputDigest(ctx, tx, envID, versionID, nil, nil)
	return input, err
}

// Internal only. Never attach plain parameters to the public SitePlanView.
type precheckPlan struct {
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
	plan        precheckPlan
	scope       []string
	services    []version.ServiceSpec
	definitions []version.ParamDefinition
	hasHosts    bool
	hosts       precheckHosts
	cluster     environment.ResolvedK8sCluster
	configured  bool
	clusterErr  error
	manifests   map[string]manifestCheck
	digest      string
}

// 生成报告与受理复核共用目标选择。历史版本留下的主机绑定不应触发当前容器服务的主机检查。
func (p *precheckPlan) selectTargets(modes map[string]string, scope []string) bool {
	binding := map[string]*ServiceBinding{}
	for i := range p.bindings {
		binding[p.bindings[i].ServiceName] = &p.bindings[i]
	}
	hosts := false
	for name, mode := range modes {
		svc := version.ServiceSpec{DeployMode: mode}
		kind := svc.TargetKind("")
		if b := binding[name]; b != nil {
			kind = svc.TargetKind(b.TargetKind)
			b.TargetKind = kind
			if kind != "host" {
				b.Hosts, b.GroupHosts, b.DynamicGroupID, b.Port = nil, nil, "", 0
			}
		}
		if len(scope) != 0 && !slices.Contains(scope, name) {
			continue
		}
		switch kind {
		case "host":
			hosts = true
		case "container":
			p.containers = append(p.containers, name)
		}
	}
	slices.Sort(p.containers)
	return hosts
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
		in.scope, err = projectPrecheckServices(ctx, tx, envID, projectID, pv.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return precheckInputs{}, httpx.Rejection("工程与预检版本不匹配，请核对工程目标或回滚计划")
		}
		if err != nil {
			return precheckInputs{}, err
		}
	}
	in.plan, err = s.readPrecheckPlanTx(ctx, tx, envID, pv.Product, nil)
	if err != nil {
		return precheckInputs{}, err
	}
	in.services = pv.Services
	if len(in.scope) > 0 {
		in.services = slices.DeleteFunc(slices.Clone(pv.Services), func(sv version.ServiceSpec) bool {
			return !slices.Contains(in.scope, sv.Name)
		})
		in.plan.certificates = slices.DeleteFunc(in.plan.certificates, func(c configcenter.Certificate) bool {
			return c.ServiceName != "" && !slices.Contains(in.scope, c.ServiceName)
		})
	}
	modes := make(map[string]string, len(pv.Services))
	for _, sv := range pv.Services {
		modes[sv.Name] = sv.DeployMode
	}
	in.hasHosts = in.plan.selectTargets(modes, in.scope)
	selected := selectParameters(pv.Parameters, in.plan.bindings, in.scope)
	in.definitions = selected.definitions
	in.plan.params = selected.resolve(in.plan.params)
	in.hosts, err = reportPrecheckHosts(ctx, tx, envID, in.plan.bindings, in.scope)
	if err != nil {
		return precheckInputs{}, fmt.Errorf("查询环境节点失败: %w", err)
	}
	if len(in.plan.containers) > 0 {
		in.cluster, in.configured, in.clusterErr = environment.ResolveK8sCluster(ctx, tx, s.CredentialKey, envID)
	}
	in.plan.databases, err = dbconn.LookupNames(ctx, tx, s.CredentialKey, envID, registeredNames(pv.Connections))
	if err != nil {
		return precheckInputs{}, dbconn.ErrUnavailable
	}
	in.digest, in.manifests, err = precheckDigest(ctx, tx, envID, pv.ID, pv.Connections, in.plan, in.scope, in.hosts)
	if err != nil {
		return precheckInputs{}, fmt.Errorf("计算预检输入摘要失败: %w", err)
	}
	return in, nil
}

// A project review already read these values on the same snapshot. A
// standalone check reads them here, after selecting its version.
func (s *Service) readPrecheckPlanTx(ctx context.Context, tx *sql.Tx, envID, product string, params map[string]string) (precheckPlan, error) {
	bindings, err := s.loadSiteBindingsTx(ctx, tx, envID, product, nil)
	if err != nil {
		return precheckPlan{}, err
	}
	if params == nil {
		params, err = s.LoadPlainParamValuesTx(ctx, tx, envID, product)
		if err != nil {
			return precheckPlan{}, err
		}
	}
	certs, err := configcenter.ListCertificates(ctx, tx, envID)
	if err != nil {
		return precheckPlan{}, err
	}
	return precheckPlan{bindings: bindings, params: params, certificates: certs}, nil
}

// All reads use the caller's connection. A waiting workflow must see
// changes to the group members, not just the saved group ID.
func (s *Service) computePrecheckInputDigest(ctx context.Context, tx *sql.Tx, envID, versionID string, scope []string, params map[string]string) (string, string, error) {
	if s.VersionService == nil {
		return "", "", errors.New("未挂载产品版本服务")
	}
	v, err := version.PrecheckInputsTx(ctx, tx, versionID)
	if err != nil {
		return "", "", err
	}
	plan, err := s.readPrecheckPlanTx(ctx, tx, envID, v.Product, params)
	if err != nil {
		return "", "", err
	}
	// Several versions can share one project. Compare their common site
	// values at admission, but check each report against its own defaults.
	sourceDigest := computeParamDigest(plan.params)
	plan.selectTargets(v.Modes, scope)
	plan.params = selectParameters(v.Defaults, plan.bindings, scope).resolve(plan.params)
	hosts, err := readPrecheckHosts(ctx, tx, envID, plan.bindings, scope)
	if err != nil {
		return "", "", err
	}
	plan.databases, err = databaseRevisions(ctx, tx, envID, registeredNames(v.Connections), false)
	if err != nil {
		return "", "", err
	}
	input, _, err := precheckDigest(ctx, tx, envID, versionID, v.Connections, plan, scope, hosts)
	if err != nil {
		return "", "", err
	}
	return input, sourceDigest, nil
}

// Use the same planning and certificate snapshot for checks and for the
// stored digest. A later edit must invalidate, not bless, an older result.
func precheckDigest(ctx context.Context, q siteQueryer, envID, versionID string, connections []version.ConnectionSpec, plan precheckPlan, scope []string, targets precheckHosts) (string, map[string]manifestCheck, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	if len(scope) == 0 {
		scope = nil
	}
	if err := enc.Encode([]any{"version", strings.TrimSpace(versionID), scope}); err != nil {
		return "", nil, err
	}

	// Other services still participate in port conflicts. Only the services
	// checked by this run contribute node state.
	bindings := append([]ServiceBinding(nil), plan.bindings...)
	sort.Slice(bindings, func(i, j int) bool { return bindings[i].ServiceName < bindings[j].ServiceName })
	for _, b := range bindings {
		hosts := b.TargetHosts()
		slices.Sort(hosts)
		if err := enc.Encode([]any{"binding", b.ServiceName, b.TargetKind, hosts, b.Port, b.Replicas}); err != nil {
			return "", nil, err
		}
		if len(b.Spec) > 0 && (len(scope) == 0 || slices.Contains(scope, b.ServiceName)) {
			if err := enc.Encode([]any{"resources", b.ServiceName, b.Spec}); err != nil {
				return "", nil, err
			}
		}
	}
	for _, c := range plan.certificates {
		if c.ServiceName != "" && len(scope) > 0 && !slices.Contains(scope, c.ServiceName) {
			continue
		}
		if err := enc.Encode([]any{"cert", c.ID, c.Name, c.ServiceName, c.Subject, c.ExpiresAt.UTC(), c.ExpiryStatus}); err != nil {
			return "", nil, err
		}
	}

	if err := enc.Encode(plan.params); err != nil {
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
	for _, conn := range connections {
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
