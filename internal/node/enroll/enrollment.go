package enroll

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"strings"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/openapi"

	"hiops/internal/agentproto"

	"hiops/internal/httpx"

	auditpkg "hiops/internal/audit"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/release"
	"hiops/internal/store"
)

const enrollmentPath = "/environments/{project}/node-enrollments"

var enrollmentHostName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,252}$`)

// NodeEnrollmentRequest is the request payload for POST
// /environments/{project}/node-enrollments (P5-24 G01/G05).
type NodeEnrollmentRequest struct {
	Name              string `json:"name" label:"主机名" desc:"待接入节点的主机名，须以字母或数字开头" required:"true" minLength:"1" maxLength:"253" pattern:"^[A-Za-z0-9][A-Za-z0-9_.-]{0,252}$"`
	Address           string `json:"address" label:"主机 IP 地址" desc:"待接入节点的确切 IPv4 或 IPv6 地址" required:"true"`
	Environment       string `json:"environment" label:"部署目标" desc:"目标部署目标标识；当前环境仅有唯一非受保护部署目标时可省略" maxLength:"80"`
	Arch              string `json:"arch,omitempty" label:"主机 CPU 架构" desc:"amd64 即 x86_64，arm64 即 aarch64；省略时用平台自带的主程序" enum:"amd64,arm64"`
	NodeID            string `json:"nodeId,omitempty" label:"已有节点编号" desc:"重新签发已有节点接入票据时指定" maxLength:"128"`
	ReplaceCredential bool   `json:"replaceCredential,omitempty" label:"更换节点凭据" desc:"接入已登记节点时明确确认更换节点凭据"`
}

type nodeEnrollmentInput = NodeEnrollmentRequest

type enrollmentNode struct {
	id, name, address, environment, version, credential string
	disabled, retired, seen                             bool
}

type enrollmentBinding struct {
	project, actor, actorVersion, membershipVersion string
	projectRevision, targetRevision                 int
	app, asset, nodeVersion, nodeID, nodeEnv        string
}

func (s *Service) RegisterEnrollment(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: enrollmentPath, Response: agentproto.EnrollRecord{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "node", Summary: "签发节点首次接入票据", Request: NodeEnrollmentRequest{}}, s.createNodeEnrollment)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: enrollmentPath, Response: struct {
		Items []agentproto.EnrollRecord `json:"items"`
	}{}, Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "node", Summary: "查询节点首次接入票据列表"}, s.listNodeEnrollments)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: enrollmentPath + "/{id}", Response: agentproto.EnrollRecord{}, Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "node", Summary: "查询节点首次接入票据详情"}, s.getNodeEnrollment)
	s.registerDeclared(m, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: enrollmentPath + "/{id}/revoke", Response: agentproto.EnrollRecord{}, Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "node", Summary: "撤销节点首次接入票据"}, s.revokeNodeEnrollment)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: enrollmentPath + "/agent", Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "node", Summary: "下载节点首次接入的 hiops-agent 程序"}, s.downloadEnrollmentAgent)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: enrollmentPath + "/agent/builds", Response: AgentBuildList{}, Permission: perm.PermNodeAgentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "node", OperationID: "listEnrollmentAgentBuilds", Summary: "查询可下载的 hiops-agent 程序和 CPU 架构"}, s.listEnrollmentAgents)
	s.handleAgentRoute(m, "POST", agentproto.EnrollClaimPath, s.claimNodeEnrollment)
	s.handleAgentRoute(m, "POST", agentproto.EnrollObservePath, s.observeNodeEnrollment)
}

// ValidateNodeEnrollmentRequest validates POST /node-enrollments form fields (P5-24 G05).
func ValidateNodeEnrollmentRequest(in NodeEnrollmentRequest) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	name := strings.TrimSpace(in.Name)
	address := strings.TrimSpace(in.Address)
	env := strings.TrimSpace(in.Environment)
	if !enrollmentHostName.MatchString(name) {
		fe.Add("name", "请提供有效的主机名")
	}
	if _, ok := enrollmentIP(address); !ok {
		fe.Add("address", "请提供确切的主机 IP 地址")
	}
	if env != "" && !release.ValidReleaseEnvironment(env) {
		fe.Add("environment", "部署目标格式无效")
	}
	if !validEnrollmentArchitecture(in.Arch) {
		fe.Add("arch", "CPU 架构仅支持 amd64 或 arm64")
	}
	if in.NodeID != "" && !release.ValidReleaseText(in.NodeID, 128) {
		fe.Add("nodeId", "已有节点编号格式无效")
	}
	if in.ReplaceCredential && in.NodeID == "" {
		fe.Add("nodeId", "更换节点凭据时必须指定已有节点编号")
	}
	return &fe
}

func (s *Service) createNodeEnrollment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Project(w, r, "admin")
	if !ok {
		return
	}
	var input NodeEnrollmentRequest
	if !httpx.DecodeLimit(w, r, &input, 4<<10) {
		return
	}
	if fe := ValidateNodeEnrollmentRequest(input); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	record, err := s.issueNodeEnrollment(r, actor.ID, input, "")
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, record)
}

func enrollmentIP(value string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(value)
	if err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || ip.Unmap() == netip.MustParseAddr("255.255.255.255") {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

func sameEnrollmentIP(first, second string) bool {
	a, okA := enrollmentIP(first)
	b, okB := enrollmentIP(second)
	return okA && okB && a == b
}

func (s *Service) issueNodeEnrollment(r *http.Request, actor string, input nodeEnrollmentInput, cmdbApp string) (agentproto.EnrollRecord, error) {
	input.Name, input.Address, input.Environment = strings.TrimSpace(input.Name), strings.TrimSpace(input.Address), strings.TrimSpace(input.Environment)
	ip, validIP := enrollmentIP(input.Address)
	var fe httpx.FieldErrors
	if !enrollmentHostName.MatchString(input.Name) {
		fe.Add("name", "请提供确切的主机名")
	}
	if !validIP {
		fe.Add("address", "请提供有效的主机 IP 地址")
	}
	if (input.NodeID != "" && !release.ValidReleaseText(input.NodeID, 128)) || (input.ReplaceCredential && input.NodeID == "") {
		fe.Add("nodeId", "请提供有效的节点编号")
	}
	if input.Environment != "" && !release.ValidReleaseEnvironment(input.Environment) {
		fe.Add("environment", "请选择有效的部署目标")
	}
	if fe.Any() {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{
			Status:  http.StatusUnprocessableEntity,
			Code:    httpx.ErrCodeValidationFailed,
			Message: "请提供确切的主机名、主机 IP 和有效的部署目标",
			Details: map[string]any{"fields": fe.List()},
		}
	}
	if cmdbApp == "" {
		input.Address = ip.String()
	}
	build, err := s.enrollmentAgentBuild(input.Arch)
	if errors.Is(err, errEnrollmentArchitecture) {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 422, Message: "当前安装没有这种 CPU 架构的 hiops-agent"}
	}
	if err != nil {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 503, Message: "首次接入的可信 hiops-agent 发行文件不可用"}
	}
	token, err := release.RandomReleaseLease()
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	defer tx.Rollback()
	binding := enrollmentBinding{project: r.PathValue("project"), actor: actor, app: cmdbApp}
	if _, _, err = iam.LockLocalSession(r, tx, actor, false); err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if err = store.LockReleaseProject(ctx, tx, binding.project); err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if err = readEnrollmentAuthority(ctx, tx, &binding); err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if cmdbApp != "" {
		if err = s.withEnrollmentAsset(ctx, tx, &binding, input.Name, input.Address, false); err != nil {
			return agentproto.EnrollRecord{}, err
		}
	}
	nodes, err := matchingEnrollmentNodes(ctx, tx, binding.project, input.Name, input.Address)
	if err == nil && input.NodeID == "" {
		nodes, err = releaseRetiredNames(ctx, tx, nodes)
	}
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if len(nodes) > 1 {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 409, Message: "当前环境内主机名或 IP 匹配多个节点"}
	}
	var node enrollmentNode
	if len(nodes) == 1 {
		node = nodes[0]
		if node.name != input.Name || !sameEnrollmentIP(node.address, input.Address) ||
			(input.NodeID != "" && node.id != input.NodeID) || node.disabled || node.retired || node.seen {
			return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 409, Message: "主机身份冲突，或节点已纳管、停用或存在历史心跳"}
		}
		if input.Environment != "" && input.Environment != node.environment {
			return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 409, Message: "节点的部署目标已登记为其他值"}
		}
		input.Environment = node.environment
		input.Address = node.address
		if err = reissueEnrollmentNode(ctx, tx, binding, node, input); err != nil {
			return agentproto.EnrollRecord{}, err
		}
	} else if input.NodeID != "" {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 404, Message: "当前环境中不存在匹配此主机的节点"}
	}
	input.Environment, binding.projectRevision, binding.targetRevision, err =
		resolveEnrollmentEnvironment(ctx, tx, binding.project, input.Environment)
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if node.id == "" {
		node.id = store.UID()
		// The normal node API compares a SHA-256 digest. An empty stored value
		// cannot authenticate, including when the submitted bearer is empty.
		err = tx.QueryRowContext(ctx, `INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,host_asset_id)
 VALUES($1,$2,$3,$4,$5,'',$6) RETURNING xmin::text`, node.id, binding.project, input.Name, input.Address, input.Environment, binding.asset).Scan(&node.version)
		if release.CatalogConflict(err) {
			return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 409, Message: "当前部署目标已登记同名节点"}
		}
		if err != nil {
			return agentproto.EnrollRecord{}, err
		}
	}
	binding.nodeVersion = node.version
	record := agentproto.EnrollRecord{ID: store.UID(), NodeID: node.id, Name: input.Name, Address: input.Address,
		Environment: input.Environment, Status: "issued", Token: token}
	err = tx.QueryRowContext(ctx, `INSERT INTO node_enrollments
 (id,project_id,node_id,actor,actor_version,membership_version,project_revision,target_revision,node_version,
 node_name,node_address,node_environment,cmdb_app,cmdb_asset,token_hash,agent_sha256)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16) RETURNING expires_at`, record.ID, binding.project, record.NodeID, binding.actor, binding.actorVersion, binding.membershipVersion,
		binding.projectRevision, binding.targetRevision, binding.nodeVersion, record.Name, record.Address,
		record.Environment, binding.app, binding.asset, store.TokenDigest(token), build.SHA256).Scan(&record.ExpiresAt)
	if err == nil {
		err = auditpkg.Record(ctx, tx, binding.project, actor, "node.enrollment.issue", record.ID)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	return record, nil
}

func readEnrollmentAuthority(ctx context.Context, tx *sql.Tx, binding *enrollmentBinding) error {
	err := tx.QueryRowContext(ctx, `SELECT u.xmin::text, CASE
 WHEN u.is_admin THEN 'platform:' || u.xmin::text
 ELSE m.project_id || ':' || m.level || ':' || m.xmin::text
 END
 FROM iam_users u
 LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id AND m.level='manage'
 WHERE u.id=$2 AND `+iam.ActiveLocalAccount+` AND (u.is_admin OR m.user_id IS NOT NULL)
 FOR SHARE OF u`, binding.project, binding.actor).
		Scan(&binding.actorVersion, &binding.membershipVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return &httpx.ReleaseError{Status: 403, Message: "签发账号已失去环境管理员权限"}
	}
	if err != nil {
		return err
	}
	var bindings, enabled int
	err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE enabled)
 FROM (SELECT enabled FROM iam_policy_env_bindings WHERE env=$1 FOR SHARE) b`, binding.project).Scan(&bindings, &enabled)
	if err == nil && bindings > 0 && enabled == 0 {
		return &httpx.ReleaseError{Status: 403, Message: "当前环境已暂停"}
	}
	return err
}

func matchingEnrollmentNodes(ctx context.Context, tx *sql.Tx, project, name, address string) ([]enrollmentNode, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,''),environment,xmin::text,token_hash,
 n.disabled_at IS NOT NULL,`+hostref.NodeRetired("n")+`,n.last_seen IS NOT NULL FROM node_agents n
 WHERE n.project_id=$1 AND (lower(n.name)=lower($2) OR n.address=$3 OR strpos(n.address,':')>0)
 ORDER BY id FOR NO KEY UPDATE`, project, name, address)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nodes []enrollmentNode
	for rows.Next() {
		var node enrollmentNode
		if err := rows.Scan(&node.id, &node.name, &node.address, &node.environment, &node.version,
			&node.credential, &node.disabled, &node.retired, &node.seen); err != nil {
			return nil, err
		}
		if strings.EqualFold(node.name, name) || sameEnrollmentIP(node.address, address) {
			nodes = append(nodes, node)
		}
	}
	return nodes, rows.Err()
}

// releaseRetiredNames 把退役节点占着的名称和地址让给新机器：退役节点改名、清掉地址并停用，
// 它的记录和历史还在。返回剩下的节点。
func releaseRetiredNames(ctx context.Context, tx *sql.Tx, nodes []enrollmentNode) ([]enrollmentNode, error) {
	kept := nodes[:0]
	for _, node := range nodes {
		if !node.retired {
			kept = append(kept, node)
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE node_agents SET name=name||'~'||left(id,8),address='',disabled_at=coalesce(disabled_at,now()) WHERE id=$1`, node.id); err != nil {
			return nil, err
		}
	}
	return kept, nil
}

func reissueEnrollmentNode(ctx context.Context, tx *sql.Tx, binding enrollmentBinding, node enrollmentNode, in nodeEnrollmentInput) error {
	_, err := tx.ExecContext(ctx, `UPDATE node_enrollments SET status='expired',credential_hash=NULL
 WHERE node_id=$1 AND status IN ('issued','claimed') AND expires_at<=clock_timestamp()`, node.id)
	if err != nil {
		return err
	}
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_enrollments
 WHERE node_id=$1 AND status IN ('issued','claimed'))`, node.id).Scan(&active)
	if err != nil {
		return err
	}
	if active {
		return &httpx.ReleaseError{Status: 409, Message: "节点仍有生效的接入票据，请等待到期或撤销后再签发"}
	}
	if node.credential == "" {
		var previousApp, previousAsset string
		err = tx.QueryRowContext(ctx, `SELECT cmdb_app,cmdb_asset FROM node_enrollments
 WHERE node_id=$1 ORDER BY created_at DESC,id LIMIT 1`, node.id).Scan(&previousApp, &previousAsset)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (previousApp != binding.app || previousAsset != binding.asset) {
			return &httpx.ReleaseError{Status: 409, Message: "请从原资产所属入口为此节点重新签发"}
		}
		return err
	}
	if binding.app != "" || in.NodeID != node.id || !in.ReplaceCredential {
		return &httpx.ReleaseError{Status: 409, Message: "接入已登记节点需要指定 nodeId 并明确同意更换节点凭据"}
	}
	return ensureEnrollmentNodeIdle(ctx, tx, binding.project, node)
}

func ensureEnrollmentNodeIdle(ctx context.Context, tx *sql.Tx, project string, node enrollmentNode) error {
	var blocked bool
	err := tx.QueryRowContext(ctx, `SELECT
 EXISTS (SELECT 1 FROM release_tasks WHERE node_id=$1 AND status IN ('queued','running'))
 OR EXISTS (SELECT 1 FROM node_service_operations WHERE node_id=$1 AND status IN ('queued','leased'))
 OR EXISTS (SELECT 1 FROM node_agent_installs WHERE node_id=$1 AND status IN ('queued','leased'))
 OR EXISTS (SELECT 1 FROM node_agent_candidates WHERE node_id=$1 AND token_hash=$2)
 OR EXISTS (SELECT 1 FROM node_agent_boot_observations WHERE node_id=$1)`, node.id, node.credential).Scan(&blocked)
	if err != nil {
		return err
	}
	if !blocked {
		err = store.WithEnvironmentTablesIfScoped(ctx, tx, project, func() error {
			var hasBasic bool
			if err := tx.QueryRowContext(ctx, `SELECT to_regclass('ops_basic_targets') IS NOT NULL`).Scan(&hasBasic); err != nil || !hasBasic {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ops_basic_targets WHERE node_id=$1 AND status IN ('queued','running'))`, node.id).Scan(&blocked)
		})
		if err != nil {
			return err
		}
	}
	if blocked {
		return &httpx.ReleaseError{Status: 409, Message: "节点已有安装、任务、运行证据或停用资产"}
	}
	return nil
}

func resolveEnrollmentEnvironment(ctx context.Context, tx *sql.Tx, project, target string) (string, int, int, error) {
	if target == "" {
		err := tx.QueryRowContext(ctx, `WITH deployed AS (
 SELECT DISTINCT n.environment AS slug FROM node_agents n JOIN env_targets e
 ON (e.project_id,e.slug)=(n.project_id,n.environment)
 WHERE n.project_id=$1 AND n.disabled_at IS NULL AND n.token_hash<>''
 ), available AS (
 SELECT slug FROM deployed UNION ALL SELECT slug FROM env_targets WHERE project_id=$1
 AND NOT EXISTS (SELECT 1 FROM deployed)
 )
 SELECT min(a.slug) FROM available a JOIN env_targets e ON (e.project_id,e.slug)=($1,a.slug)
 HAVING count(*)=1 AND NOT bool_or(e.protected OR lower(e.slug)='production')`, project).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			const msg = "请明确选择此主机的部署目标"
			return "", 0, 0, &httpx.ReleaseError{
				Status:  http.StatusUnprocessableEntity,
				Code:    httpx.ErrCodeValidationFailed,
				Message: msg,
				Details: map[string]any{"fields": []httpx.FieldError{{Field: "environment", Message: msg}}},
			}
		}
		if err != nil {
			return "", 0, 0, err
		}
	}
	var projectRevision, targetRevision int
	err := tx.QueryRowContext(ctx, `SELECT p.environment_revision,e.revision FROM env_environments p
 JOIN env_targets e ON e.project_id=p.id AND e.slug=$2 WHERE p.id=$1 FOR SHARE OF p,e`, project, target).Scan(&projectRevision, &targetRevision)
	if errors.Is(err, sql.ErrNoRows) {
		const msg = "部署目标未登记在当前环境"
		return "", 0, 0, &httpx.ReleaseError{
			Status:  http.StatusUnprocessableEntity,
			Code:    httpx.ErrCodeValidationFailed,
			Message: msg,
			Details: map[string]any{"fields": []httpx.FieldError{{Field: "environment", Message: msg}}},
		}
	}
	return target, projectRevision, targetRevision, err
}

func enrollmentHashEqual(expected, incoming string) bool {
	return len(expected) == 64 && subtle.ConstantTimeCompare([]byte(expected), []byte(incoming)) == 1
}

func enrollmentBearer(r *http.Request) string {
	value := strings.Fields(r.Header.Get("Authorization"))
	if len(value) != 2 || !strings.EqualFold(value[0], "Bearer") || !agentproto.ValidProvisionDigest(value[1]) {
		return ""
	}
	return store.TokenDigest(value[1])
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "node_enrollment", Operations: map[string]openapi.OperationOverride{
		"POST " + enrollmentPath: {SuccessStatus: "201"},
		"GET " + enrollmentPath + "/agent": {QueryParameters: []map[string]any{{"name": "arch", "in": "query", "description": "CPU 架构，省略时下载主程序",
			"schema": map[string]any{"type": "string", "enum": []string{"amd64", "arm64"}}}}, SuccessMediaTypes: []string{"application/octet-stream"}, ResponseHeaders: map[string]any{"X-HiOPS-Agent-SHA256": map[string]any{"description": "节点程序 SHA-256 摘要", "schema": map[string]any{"type": "string"}}}},
		"POST /environments/{project}" + nodeProvisionPath: {SuccessStatus: "202", ResponseTypes: []any{struct {
			Id     string `json:"id"`
			Status string `json:"status"`
		}{}}},
		"GET /environments/{project}" + nodeProvisionPath + "/{id}": {ResponseTypes: []any{struct {
			Action         string `json:"action"`
			Status         string `json:"status"`
			Version        string `json:"version"`
			Sha256         string `json:"sha256"`
			ObservedSha256 string `json:"observedSha256"`
		}{}}},
	}})
}
