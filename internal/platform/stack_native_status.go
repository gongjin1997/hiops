package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"unicode"

	"hiops/internal/deploy"
	"hiops/internal/agentproto"
)

const stackStatusFingerprint = "stack-status-v1/"
const stackStatusTimeout = 45

type StackStatusRegistration struct {
	Environment string `json:"environment"`
	App         string `json:"appId"`
	Node        string `json:"nodeId"`
	Host        string `json:"hostName"`
	Address     string `json:"address"`
	Port        int    `json:"port"`
	Rule        string `json:"processRule"`
	ID          string `json:"id"`
}

func ParseStackStatusRegistrations(raw string) ([]StackStatusRegistration, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	bad := errors.New("堆栈状态检查登记无效")
	if len(raw) > 1<<20 {
		return nil, bad
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var rules []StackStatusRegistration
	if decoder.Decode(&rules) != nil || decoder.Decode(new(any)) != io.EOF || rules == nil || len(rules) > 512 {
		return nil, bad
	}
	type locator struct{ env, app, host, address, selector string }
	type service struct{ env, app, node, id string }
	seen := make(map[locator]bool, len(rules))
	services := make(map[service]bool, len(rules))
	for _, rule := range rules {
		addr, err := netip.ParseAddr(rule.Address)
		l := locator{rule.Environment, rule.App, rule.Host, rule.Address, rule.selector()}
		n := service{rule.Environment, rule.App, rule.Node, rule.ID}
		if err != nil || addr.Zone() != "" || addr.String() != rule.Address || rule.Port < 1 || rule.Port > 65535 ||
			!agentproto.ValidStackStatusID(rule.Environment) || !agentproto.ValidStackStatusID(rule.App) ||
			!agentproto.ValidStackStatusID(rule.Host) || !agentproto.ValidStackStatusID(rule.Node) ||
			!agentproto.ValidStackStatusID(rule.ID) || strings.TrimSpace(rule.Rule) == "" || len(rule.Rule) > 255 ||
			strings.ContainsFunc(rule.Rule, unicode.IsControl) || seen[l] || services[n] {
			return nil, bad
		}
		seen[l], services[n] = true, true
	}
	return rules, nil
}

func (rule StackStatusRegistration) selector() string {
	return agentproto.StackStatusSelector(strconv.Itoa(rule.Port), rule.Rule)
}

func (s *Server) stackStatusBackend() deploy.StackStatusBackend {
	return deploy.StackStatusBackend{Queue: s.queueStackStatus, State: s.readStackStatus}
}

func (s *Server) stackStatusRegistration(env string, req deploy.StackStatusRequest) (StackStatusRegistration, bool) {
	selector := agentproto.StackStatusSelector(req.Port, req.Rule)
	for _, rule := range s.platformServer().options.StackStatusRules {
		if rule.Environment == env && rule.App == req.App && rule.Host == req.Host &&
			rule.Address == req.Address && rule.selector() == selector {
			return rule, true
		}
	}
	return StackStatusRegistration{}, false
}

func (s *Server) queueStackStatus(ctx context.Context, tx *sql.Tx, req deploy.StackStatusRequest) error {
	env := s.legacyProject()
	rule, ok := s.stackStatusRegistration(env, req)
	if !ok || req.App != s.legacyAppID() {
		return deploy.IACScriptRejection("本环境未登记此节点、端口与进程规则的状态检查")
	}
	allowed, err := s.authorizeIACRoute(ctx, tx, req.Actor, deploy.StackStatusDeployPath)
	if err != nil {
		return err
	}
	if !allowed {
		return deploy.IACScriptRejection("当前账号无权执行本环境的堆栈状态检查")
	}
	var node, zone string
	err = tx.QueryRowContext(ctx, `SELECT id,environment FROM nodes WHERE project_id=$1 AND id=$2 AND name=$3
 AND address=$4 AND disabled_at IS NULL FOR SHARE`, env, rule.Node, rule.Host, rule.Address).Scan(&node, &zone)
	if errors.Is(err, sql.ErrNoRows) {
		return deploy.IACScriptRejection("堆栈状态检查节点未登记或已变更")
	}
	if err != nil {
		return err
	}
	var busy bool
	fp := stackStatusFingerprint + req.Stack
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_basic_jobs j JOIN liveops_basic_targets t ON t.job=j.job
 WHERE j.fingerprint=$1 AND j.deadline>clock_timestamp() AND t.status IN ('queued','running'))`, fp).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return deploy.IACScriptRejection("当前堆栈状态仍在检查")
	}
	plan := deploy.IACAgentBatch{ID: req.ID, Environment: env, App: req.App, Actor: req.Actor, Timeout: stackStatusTimeout,
		Hosts: []string{req.Host}, Nodes: map[string]deploy.IACNode{req.Host: {Address: req.Address}}}
	work := agentproto.OperationWork{Timeout: plan.Timeout, StackStatus: &agentproto.StackStatusWork{
		EnvironmentID: env, ServiceID: rule.ID, Selector: rule.selector(),
	}}
	_, err = queueIACBasicJob(ctx, tx, plan, work, "runscript", "堆栈状态检查", "固定只读堆栈状态检查已登记", fp)
	var invalid *releaseError
	if errors.As(err, &invalid) && invalid.status == http.StatusUnprocessableEntity {
		return deploy.IACScriptRejection(invalid.message)
	}
	if err != nil {
		return err
	}
	var exact bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_basic_targets WHERE job=$1 AND node_id=$2 AND environment=$3)`,
		req.ID, node, zone).Scan(&exact)
	if err == nil && !exact {
		return deploy.IACScriptRejection("堆栈状态检查节点身份已变更")
	}
	return err
}

func (s *Server) allowStackStatus(ctx context.Context, tx *sql.Tx, a basicNodeIdentity, job, fp string, work *agentproto.StackStatusWork) (bool, error) {
	stack, ok := strings.CutPrefix(fp, stackStatusFingerprint)
	if !ok || !agentproto.ValidStackStatusID(stack) || work == nil || !work.Valid() || work.EnvironmentID != a.project {
		return false, nil
	}
	req, err := deploy.ReadStackStatusTarget(ctx, tx, a.app, stack)
	if errors.Is(err, sql.ErrNoRows) || deploy.IsStackStatusRejection(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rule, ok := s.stackStatusRegistration(a.project, req)
	if !ok || req.PendingID != job || rule.Node != a.id || rule.Host != a.name || rule.Address != a.address ||
		rule.ID != work.ServiceID || rule.selector() != work.Selector {
		return false, nil
	}
	var owner string
	err = tx.QueryRowContext(ctx, `SELECT j.requester FROM liveops_basic_jobs j JOIN ops_job_t o ON o.job_oid=j.job
 WHERE j.job=$1 AND j.fingerprint=$2 AND o.appid=$3 AND j.deadline>clock_timestamp()`, job, fp, a.app).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	scope := s
	if a.project != s.legacyProject() {
		scope = &Server{options: s.environmentOptions(a.project), legacyRoot: s.platformServer()}
	}
	return scope.authorizeIACRoute(ctx, tx, owner, deploy.StackStatusDeployPath)
}

func (s *Server) readStackStatus(ctx context.Context, tx *sql.Tx, id, app string) (string, error) {
	var state string
	var receipt []byte
	var expired, timely bool
	var service agentproto.StackStatusWork
	err := tx.QueryRowContext(ctx, `SELECT t.status,t.receipt,j.deadline<=clock_timestamp(),coalesce(t.finished_at<=j.deadline,false),
 j.parameters#>>'{stackStatus,environmentId}',j.parameters#>>'{stackStatus,serviceId}',j.parameters#>>'{stackStatus,selector}'
 FROM liveops_basic_targets t JOIN liveops_basic_jobs j ON j.job=t.job JOIN ops_job_t o ON o.job_oid=j.job
 WHERE j.job=$1 AND o.appid=$2 AND starts_with(j.fingerprint,$3)`, id, app, stackStatusFingerprint).
		Scan(&state, &receipt, &expired, &timely, &service.EnvironmentID, &service.ServiceID, &service.Selector)
	if errors.Is(err, sql.ErrNoRows) {
		return agentproto.StackUnknown, nil
	}
	if err != nil {
		return "", err
	}
	if state == "queued" || state == "running" {
		if expired {
			return "timeout", nil
		}
		return "", nil
	}
	var result agentproto.OperationResult
	if !timely || service.EnvironmentID != s.legacyProject() || !service.Valid() ||
		json.Unmarshal(receipt, &result) != nil || !result.StackStatus.ValidFor(&service, result.Success) {
		return agentproto.StackUnknown, nil
	}
	return result.StackStatus.State, nil
}

func readStackStatusWork(ctx context.Context, tx *sql.Tx, job string, meta *agentproto.StackStatusWork) (bool, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT parameters->'stackStatus' FROM liveops_basic_jobs
 WHERE job=$1 AND starts_with(fingerprint,$2)`, job, stackStatusFingerprint).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, meta)
	}
	return err == nil, err
}

// Claim/report take the node and basic job first. Do not wait on a catalog
// admission that may already hold this lock and be waiting on that node.
func tryStackStatusWriteLock(ctx context.Context, tx *sql.Tx) (bool, error) {
	var locked bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':liveops-appmodel',0))").Scan(&locked)
	return locked, err
}

func readStackStatusReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err == nil {
		var fields, status map[string]json.RawMessage
		fields, err = iacReceiptFields(raw, "success", "message", "stackStatus")
		if err == nil && len(fields) == 3 && (string(fields["success"]) == "true" || string(fields["success"]) == "false") &&
			string(fields["message"]) == "\"\"" {
			status, err = iacReceiptFields(fields["stackStatus"], "serviceId", "selector", "state")
			if err == nil && len(status) == 3 && iacJSONString(status["serviceId"]) && iacJSONString(status["selector"]) &&
				iacJSONString(status["state"]) && json.Unmarshal(raw, out) == nil {
				return true
			}
		}
	}
	fail(w, http.StatusBadRequest, "堆栈状态回执字段重复、缺失或无效")
	return false
}
