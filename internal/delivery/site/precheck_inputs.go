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
	"sort"
	"strings"

	"hiops/internal/delivery/version"
	"hiops/internal/environment"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"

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
	certificates []SiteCertificate
	databases    map[string]dbconn.Connection
}

type manifestCheck struct {
	active  int
	pending int
}

type precheckInputs struct {
	plan                    precheckPlan
	scope                   []string
	services                []version.ServiceSpec
	hasContainers, hasHosts bool
	hosts                   precheckHosts
	cluster                 environment.ResolvedK8sCluster
	configured              bool
	clusterErr              error
	manifests               map[string]manifestCheck
	digest                  string
}

func containerService(sv version.ServiceSpec) bool {
	return sv.DeployMode != "none" && (sv.DeployMode == "container" || sv.ContainerManifest != "")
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
	in.plan, err = s.readPrecheckPlanTx(ctx, tx, envID, pv.Product, nil)
	if err != nil {
		return precheckInputs{}, err
	}
	in.plan.params = ResolveParamDefaults(in.plan.params, pv.Parameters)
	if projectID != "" {
		in.scope, err = projectPrecheckServices(ctx, tx, envID, projectID, pv.ID)
		if err != nil {
			return precheckInputs{}, err
		}
	}
	in.services = pv.Services
	if len(in.scope) > 0 {
		in.services = slices.DeleteFunc(slices.Clone(pv.Services), func(sv version.ServiceSpec) bool {
			return !slices.Contains(in.scope, sv.Name)
		})
		in.plan.certificates = slices.DeleteFunc(in.plan.certificates, func(c SiteCertificate) bool {
			return c.ServiceName != "" && !slices.Contains(in.scope, c.ServiceName)
		})
	}
	for _, sv := range in.services {
		if containerService(sv) {
			in.hasContainers = true
		} else if sv.DeployMode != "none" && sv.SQLFile == "" {
			in.hasHosts = true
		}
	}
	in.hosts, err = reportPrecheckHosts(ctx, tx, envID, in.plan.bindings, in.scope)
	if err != nil {
		return precheckInputs{}, fmt.Errorf("查询环境节点失败: %w", err)
	}
	if in.hasContainers {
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
	bindings, err := s.loadSiteBindingsTx(ctx, tx, envID, product)
	if err != nil {
		return precheckPlan{}, err
	}
	if params == nil {
		params, err = s.LoadPlainParamValuesTx(ctx, tx, envID, product)
		if err != nil {
			return precheckPlan{}, err
		}
	}
	certs, err := listCertificates(ctx, tx, envID)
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
	plan.params = ResolveParamDefaults(plan.params, v.Defaults)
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
	plainParams := plan.params

	h := sha256.New()
	_, _ = h.Write([]byte("ver:" + strings.TrimSpace(versionID) + "\n"))
	if len(scope) > 0 {
		_, _ = h.Write([]byte("scope:" + strings.Join(scope, ",") + "\n"))
	}

	// Other services still participate in port conflicts. Only the services
	// checked by this run contribute deployment targets and node state.
	bindings := append([]ServiceBinding(nil), plan.bindings...)
	sort.Slice(bindings, func(i, j int) bool { return bindings[i].ServiceName < bindings[j].ServiceName })
	for _, b := range bindings {
		hosts := b.TargetHosts()
		slices.Sort(hosts)
		if target, checked := targets.environments[b.ServiceName]; checked && len(hosts) > 0 {
			_, _ = fmt.Fprintf(h, "target:%q|env=%q\n", b.ServiceName, target)
		}
		_, _ = fmt.Fprintf(h, "bind:%s|hosts=%s|port=%d|replicas=%d\n", b.ServiceName, strings.Join(hosts, ","), b.Port, b.Replicas)
	}

	// JSON keeps extension keys unambiguous and map ordering deterministic.
	// Exclude countdowns and timestamps: a repeated save is not a new input.
	enc := json.NewEncoder(h)
	for _, b := range bindings {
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

	// Sorted parameter values (plaintext including secrets)
	paramKeys := make([]string, 0, len(plainParams))
	for k := range plainParams {
		paramKeys = append(paramKeys, k)
	}
	sort.Strings(paramKeys)
	for _, k := range paramKeys {
		_, _ = fmt.Fprintf(h, "param:%s=%s\n", k, plainParams[k])
	}

	// Hash exactly the identities that were checked. A second query here
	// could approve a replacement that appeared during a slow connection test.
	for _, name := range targets.names {
		for _, n := range targets.nodes[name] {
			_, _ = fmt.Fprintf(h, "node:%q|id=%q|env=%q|dis=%t|ret=%t|registered=%t\n", name, n.id, n.environment, n.disabled, n.retired, n.registered)
		}
	}

	// Only referenced registrations affect a gate. Tests update last_test
	// without changing the revision or invalidating an otherwise fresh check.
	for _, conn := range connections {
		if name := conn.RegisteredName(); name != "" {
			c := plan.databases[name]
			_, _ = fmt.Fprintf(h, "database:%q|%s|%d\n", name, c.ID, c.Revision)
		} else {
			// An older probe checked just one environment-level connection.
			// Require the named parameter mapping to have been checked per service.
			_, _ = fmt.Fprintf(h, "database-params:%q|%q|%q|%q\n", conn.Name, conn.URLParam, conn.UserParam, conn.PasswordParam)
		}
	}
	// K8s cluster integration revision (environment scope only per Decision D1 / P5-20 #4).
	// Hash enabled/config/credentials only — never timestamps — so TestConnection does not invalidate prechecks (B15).
	kRows, kerr := q.QueryContext(ctx, `SELECT scope, enabled, coalesce(config::text,'{}'), secret_enc
FROM env_integrations
WHERE kind='k8s_cluster' AND scope IN ($1, $2)
ORDER BY scope`, envID, "env:"+envID)
	if kerr != nil {
		return "", nil, kerr
	}
	for kRows.Next() {
		var scope, cfgText string
		var enabled bool
		var secretEnc []byte
		if serr := kRows.Scan(&scope, &enabled, &cfgText, &secretEnc); serr != nil {
			kRows.Close()
			return "", nil, serr
		}
		secSum := sha256.Sum256(secretEnc)
		_, _ = fmt.Fprintf(h, "k8s:%s|en=%t|cfg=%s|sec=%x\n", scope, enabled, cfgText, secSum[:])
	}
	if rerr := kRows.Err(); rerr != nil {
		kRows.Close()
		return "", nil, rerr
	}
	kRows.Close()

	// Container manifest revisions (active / pending proposals) affect precheck validity (P5-20 #4)
	mRows, err := q.QueryContext(ctx, `SELECT service_name, revision, status, content_sha256
FROM delivery_k8s_manifest_revisions
WHERE env_id=$1 AND status IN ('active','pending')
ORDER BY service_name, revision`, envID)
	if err != nil {
		return "", nil, err
	}
	defer mRows.Close()
	// Report the revisions read by the digest itself. A second round of
	// lookups can observe a different adoption and costs two queries per service.
	manifests := make(map[string]manifestCheck)
	for mRows.Next() {
		var svcName, st, sha string
		var rev int
		if err := mRows.Scan(&svcName, &rev, &st, &sha); err != nil {
			return "", nil, err
		}
		check := manifests[svcName]
		if st == "active" {
			check.active = rev
		} else {
			check.pending++
		}
		manifests[svcName] = check
		_, _ = fmt.Fprintf(h, "k8s_manifest:%s|rev=%d|st=%s|sha=%s\n", svcName, rev, st, sha)
	}
	if err := mRows.Err(); err != nil {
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
	query := `SELECT name,id,revision FROM env_database_connections WHERE env_id=$1 AND name=ANY($2::text[])`
	if lock {
		query += " ORDER BY id FOR SHARE"
	}
	rows, err := tx.QueryContext(ctx, query, envID, pq.Array(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := make(map[string]dbconn.Connection, len(names))
	for rows.Next() {
		var c dbconn.Connection
		if err := rows.Scan(&c.Name, &c.ID, &c.Revision); err != nil {
			return nil, err
		}
		refs[c.Name] = c
	}
	return refs, rows.Err()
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
