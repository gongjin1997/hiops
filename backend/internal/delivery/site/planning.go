package site

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

type groupResolver func(ctx context.Context, tx *sql.Tx, envID string, ids []string, protect bool) (map[string][]string, error)

// Options configures the Site Planning, Precheck, and Live Inventory service (P5-17).
type Options struct {
	ProposeManifests func(ctx context.Context, tx *sql.Tx, versions *version.Service, env, product, versionID string, services []string, actor string) (map[string]int, error)
	ProjectScope     func(context.Context, *sql.Tx, string, PlanSelection, bool) (ProjectScope, error)
	DB               *sql.DB
	CredentialKey    string
	VersionService   *version.Service
	PrecheckMaxAge   time.Duration
	Routes           *httpx.RouteRegistry

	ProjectAuth httpx.ProjectAuth
	// GroupHosts 只展开当前部署规划用到的动态分组。
	GroupHosts groupResolver
}

// Service owns environment deployment planning, prechecks, and live inventory ledger.
type Service struct {
	Options
}

// NewService creates a Site Service instance.
func NewService(opts Options) *Service { return &Service{Options: opts} }

// Plans are edited one field at a time. Reject invalid submitted values as a
// batch and report other problems for the operator and the deployment gate.
func validateParamValues(defs []version.ParamDefinition, values map[string]string, submittedIdx map[string]int) ([]string, error) {
	var pending []string
	var fe httpx.FieldErrors
	addErr := func(lookupKey, msg string) {
		if idx, ok := submittedIdx[lookupKey]; ok {
			fe.Add(fmt.Sprintf("parameters[%d].value", idx), msg)
			return
		}
		pending = append(pending, msg)
	}
	for _, d := range defs {
		k := paramLookupKey(d.Scope, d.Service, d.Key)
		name := "环境参数 " + d.Key
		if d.Scope == "service" {
			name = d.Service + " 的服务参数 " + d.Key
		}
		val, _ := parameterValue(values[k], d)
		if d.Required && strings.TrimSpace(val) == "" {
			addErr(k, "缺少"+name)
		} else if issue := d.ValueIssue(val); issue != "" {
			addErr(k, name+" "+issue)
		}
	}
	return pending, fe.Err()
}

func paramLookupKey(scope, service, key string) string {
	if scope != "service" {
		scope = "environment"
		service = ""
	}
	return scope + "|" + strings.TrimSpace(service) + "|" + strings.TrimSpace(key)
}

func sensitiveSiteKeys(pv *version.SitePlanVersion) map[string]bool {
	var keys map[string]bool
	if pv != nil {
		keys = make(map[string]bool)
		for _, d := range pv.Parameters {
			if d.IsSensitive() {
				keys[paramLookupKey(d.Scope, d.Service, d.Key)] = true
			}
		}
	}
	return keys
}

const sealedParamPrefix = "sealed:"

// Only parameter reads carry this type. Driver and decryption errors may contain
// values, so keep the cause for errors.Is/As without exposing its text.
type paramReadError struct{ cause error }

func (e *paramReadError) Error() string {
	return "无法读取或解密现场参数，请检查参数配置和凭据密钥"
}

func (e *paramReadError) Unwrap() error { return e.cause }

// ParamSecretOwner distinguishes environment and service values with the same key.
func ParamSecretOwner(env, product, scope, service, key string) string {
	b, _ := json.Marshal([]string{"site-parameter", env, product, scope, service, key})
	return string(b)
}

func sealParameter(credKey, owner, plain string) (string, error) {
	if strings.TrimSpace(credKey) == "" {
		return "", httpx.Rejection("保存敏感参数需要配置凭据密钥")
	}
	sealed, err := keyring.SealCredential(credKey, owner, plain)
	if err != nil {
		return "", err
	}
	return sealedParamPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func openParameter(credKey, owner, encoded string) (string, error) {
	body, ok := strings.CutPrefix(encoded, sealedParamPrefix)
	if !ok || body == "" || strings.TrimSpace(credKey) == "" {
		return "", errors.New("参数密文或凭据密钥无效")
	}
	data, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return "", errors.New("参数密文格式无效")
	}
	return keyring.OpenCredential(credKey, owner, data)
}

func resourceRevision(replicas int, spec map[string]string) string {
	if spec == nil {
		spec = map[string]string{}
	}
	raw, _ := json.Marshal(struct {
		Replicas int               `json:"replicas"`
		Spec     map[string]string `json:"spec"`
	}{replicas, spec})
	return string(raw)
}

var ErrPlanSnapshot = errors.New("无法读取本工程的参数快照，请核对工程执行记录")
var errBindingChanged = errors.New("服务规划已变更")
var errPlanScope = errors.New("请填写产品标识或选择目标产品版本")
var errPlanVersionMissing = errors.New("未找到当前环境可用的产品版本")

// SaveSitePlan validates and persists service->host bindings and typed parameter values for an environment.
func (s *Service) SaveSitePlan(ctx context.Context, envID string, req SavePlanRequest, actorID, actorName, actorType string) (SitePlanView, error) {
	req.Product = strings.TrimSpace(req.Product)
	req.VersionID = strings.TrimSpace(req.VersionID)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SitePlanView{}, err
	}
	defer tx.Rollback()

	selection := PlanSelection{Product: req.Product, VersionID: req.VersionID, ProjectID: strings.TrimSpace(req.ProjectID)}
	if err := s.loadPlanScope(ctx, tx, envID, &selection, true); err != nil {
		return SitePlanView{}, err
	}
	var fe httpx.FieldErrors
	var pv *version.SitePlanVersion
	if req.VersionID != "" {
		loaded, err := version.SitePlanVersionTx(ctx, tx, req.VersionID, true)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				fe.Add("versionId", "指定的产品版本不存在")
			} else {
				return SitePlanView{}, fmt.Errorf("指定的产品版本不存在: %w", err)
			}
		} else {
			pv = &loaded
			if req.Product == "" {
				req.Product = loaded.Product
			} else if req.Product != loaded.Product {
				fe.Add("versionId", "所选版本与产品不匹配")
			}
		}
	}
	if req.Product == "" && !fe.Any() {
		fe.Add("product", errPlanScope.Error())
	}
	selection.Product = req.Product
	if req.Foundation != nil && !fe.Any() {
		if err = s.adoptFoundation(ctx, tx, envID, selection, pv, &req); err != nil {
			return SitePlanView{}, err
		}
	}
	submitted := normalizePlanInputs(envID, &req, pv, &fe)
	if !fe.Any() {
		selection.checkWrite(req, pv, &fe)
	}
	if fe.Any() {
		return SitePlanView{}, fe.Err()
	}

	if err := s.writePlanInputsTx(ctx, tx, envID, req, pv, actorID, actorName); err != nil {
		return SitePlanView{}, err
	}
	view, err := s.readSitePlanTx(ctx, tx, envID, selection, pv, submitted)
	if err != nil {
		return SitePlanView{}, err
	}
	if pv != nil && s.ProposeManifests != nil {
		var containers []string
		for _, b := range req.Bindings {
			if b.TargetKind == "container" {
				containers = append(containers, b.ServiceName)
			}
		}
		if len(containers) != 0 {
			if _, err := s.ProposeManifests(ctx, tx, s.VersionService, envID, req.Product, req.VersionID, containers, actorID); err != nil {
				return SitePlanView{}, fmt.Errorf("准备现场容器清单失败: %w", err)
			}
		}
	}
	if err := recordSiteAudit(ctx, tx, envID, actorID, actorName, actorType, "site.plan.save", req.Product, map[string]any{
		"product":   req.Product,
		"versionId": req.VersionID,
		"bindings":  len(req.Bindings), "databases": len(req.Databases),
		"params": len(req.Parameters),
	}); err != nil {
		return SitePlanView{}, err
	}
	if err := tx.Commit(); err != nil {
		return SitePlanView{}, err
	}
	if pv != nil {
		s.fillSuggestions(ctx, &view)
	}
	return view, nil
}

// RedactedParamEntry captures a parameter snapshot entry with secrets redacted as "已设置".
type RedactedParamEntry struct {
	SnapshotID  string `json:"snapshotId,omitempty" label:"所属参数快照编号"`
	VersionID   string `json:"versionId,omitempty" label:"仅该版本生效的参数所属版本编号"`
	TargetKind  string `json:"targetKind,omitempty" enum:"host,container" label:"仅该部署方式生效"`
	Scope       string `json:"scope" label:"作用域"`
	ServiceName string `json:"serviceName,omitempty" label:"服务名称"`
	Key         string `json:"key" label:"参数名"`
	Value       string `json:"value" label:"参数值"`
	Sensitive   bool   `json:"sensitive" label:"是否敏感"`
}

// 只展开当前服务的参数。来源摘要只在受理期间比较同批现场输入，
// 跨版本回滚也能核对同一批保存值，不需要读出其他服务的敏感值。
func (s *Service) readParametersTx(ctx context.Context, tx *sql.Tx, envID, product string, scope serviceScope, visit func(ParamValueView, string, string, error) error) (string, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var p ParamValueView
		var value string
		if err := rows.Scan(&p.Scope, &p.Service, &p.Key, &value, &p.Sensitive, &p.UpdatedAt, &p.FoundationStackID, &p.FoundationName, &p.FoundationHost, &p.foundationNodeChanged); err != nil {
			return err
		}
		if err := enc.Encode([]any{p.Scope, p.Service, p.Key, p.Sensitive, value}); err != nil {
			return err
		}
		if !scope.includes(p.Service) {
			return nil
		}
		p.HasValue = value != ""
		var problem error
		if p.Sensitive && p.HasValue {
			value, problem = openParameter(s.CredentialKey, ParamSecretOwner(envID, product, p.Scope, p.Service, p.Key), value)
		}
		return visit(p, paramLookupKey(p.Scope, p.Service, p.Key), value, problem)
	}, `SELECT p.scope,p.service_name,p.param_key,p.value_text,p.sensitive,p.updated_at,
 coalesce(p.foundation_stack_id,''),coalesce(d.name,''),CASE WHEN f.local_only THEN coalesce(d.parameters->>'software.host','') ELSE '' END,
 CASE WHEN f.local_only THEN NOT EXISTS (
    SELECT 1 FROM node_agents n WHERE n.environment_id=a.environment_id AND n.id=a.node_id
    AND n.name=d.parameters->>'software.host' AND n.retired_at IS NULL AND n.disabled_at IS NULL
 ) ELSE false END
 FROM delivery_site_param_values p LEFT JOIN deploy_stacks d ON d.environment_id=p.environment_id AND d.id=p.foundation_stack_id
 LEFT JOIN deploy_foundations f ON f.environment_id=d.environment_id AND f.template_id=d.template_id
 LEFT JOIN deploy_foundation_instances a ON a.environment_id=p.environment_id AND a.id=p.foundation_instance_id
 WHERE p.environment_id=$1 AND p.product=$2 ORDER BY p.scope,p.service_name,p.param_key`, envID, product)
	if err != nil {
		return "", &paramReadError{err}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Service) parameterInputsTx(ctx context.Context, tx *sql.Tx, envID, product string, scope serviceScope, display bool) (FrozenParameters, error) {
	f := FrozenParameters{Plain: map[string]string{}}
	if display {
		f.Entries = []RedactedParamEntry{}
	}
	var err error
	f.SourceDigest, err = s.readParametersTx(ctx, tx, envID, product, scope, func(p ParamValueView, key, value string, problem error) error {
		if problem != nil {
			return problem
		}
		f.Plain[key] = value
		if p.FoundationHost != "" {
			f.local = append(f.local, p)
		}
		if display {
			if p.Sensitive {
				value = "已设置"
			}
			f.Entries = append(f.Entries, RedactedParamEntry{Scope: p.Scope, ServiceName: p.Service, Key: p.Key, Value: value, Sensitive: p.Sensitive})
		}
		return nil
	})
	if err != nil {
		return FrozenParameters{}, err
	}
	return f, nil
}

func (s *Service) LoadPlainParamValuesTx(ctx context.Context, tx *sql.Tx, envID, product string, services []string) (map[string]string, error) {
	f, err := s.parameterInputsTx(ctx, tx, envID, product, servicesIn(services), false)
	return f.Plain, err
}

// expandGroups 给选了动态分组的绑定填上分组现在匹配到的主机。
func (s *Service) expandGroups(ctx context.Context, tx *sql.Tx, envID string, bindings []ServiceBinding, submitted map[string]int) error {
	var ids []string
	for _, b := range bindings {
		if b.DynamicGroupID != "" {
			ids = append(ids, b.DynamicGroupID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if s.GroupHosts == nil {
		return errors.New("无法读取动态分组")
	}
	groups, err := s.GroupHosts(ctx, tx, envID, ids, len(submitted) > 0)
	if err != nil {
		return err
	}
	var invalid httpx.FieldErrors
	for i := range bindings {
		if b := &bindings[i]; b.DynamicGroupID != "" {
			hosts, found := groups[b.DynamicGroupID]
			b.GroupHosts, b.GroupMissing = hosts, !found
			if at, changed := submitted[b.ServiceName]; changed && !found {
				invalid.Add(fmt.Sprintf("bindings[%d].dynamicGroupId", at), "动态分组不存在，请重新选择")
			}
		}
	}
	return invalid.Err()
}

type siteQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// LoadPlanningTargets reads inventory and expanded service bindings at one
// point in time. Host planning needs neither the editor's suggestions nor
// its certificates or plaintext parameter values.
func (s *Service) LoadPlanningTargets(ctx context.Context, envID, product string) ([]LiveInventoryEntry, PlanBindings, error) {
	if strings.TrimSpace(product) == "" {
		return nil, PlanBindings{}, errPlanScope
	}
	var live []LiveInventoryEntry
	var bindings PlanBindings
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		live, err = listInventoryInstances(ctx, tx, envID, product, "")
		if err != nil {
			return err
		}
		bindings, err = s.loadSiteBindingsTx(ctx, tx, envID, product, nil)
		return err
	})
	return live, bindings, err
}

func (s *Service) loadSiteBindingsTx(ctx context.Context, tx *sql.Tx, envID, product string, submitted map[string]int) (PlanBindings, error) {
	bindings, err := store.Rows(ctx, tx, func(row *sql.Rows, b *ServiceBinding) error {
		var spec []byte
		if err := row.Scan(&b.ID, &b.ServiceName, pq.Array(&b.Hosts), &b.DynamicGroupID, &b.Replicas, &spec, &b.Port, &b.TargetKind, &b.UpdatedBy, &b.UpdatedAt); err != nil {
			return err
		}
		b.EnvID, b.Product = envID, product
		return json.Unmarshal(spec, &b.Spec)
	}, `SELECT id,service_name,hosts,dynamic_group_id,replicas,spec,port,target_kind,updated_by,updated_at
 FROM delivery_site_service_bindings WHERE environment_id=$1 AND product=$2 ORDER BY service_name`, envID, product)
	if err == nil {
		err = s.expandGroups(ctx, tx, envID, bindings, submitted)
	}
	all := PlanBindings{Services: bindings}
	if err == nil {
		err = all.loadDatabases(ctx, tx, envID, product)
	}
	return all, err
}

// 产品和版本必须指向同一份现场规划，避免混用其他产品的同名服务及参数。
func (s *Service) GetSitePlan(ctx context.Context, envID string, selection PlanSelection) (SitePlanView, error) {
	product, versionID := strings.TrimSpace(selection.Product), strings.TrimSpace(selection.VersionID)
	if product == "" && versionID == "" {
		return SitePlanView{}, errPlanScope
	}
	var pv *version.SitePlanVersion
	var view SitePlanView
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		selection.Product, selection.VersionID = product, versionID
		if err := s.loadPlanScope(ctx, tx, envID, &selection, false); err != nil {
			return err
		}
		// 已交付的工程不依赖版本是否仍可选、当前环境配置或动态分组。
		if snapshot := selection.snapshot; snapshot != nil {
			view = SitePlanView{EnvID: envID, Product: selection.Product, VersionID: versionID, ProjectID: selection.ProjectID, Snapshot: snapshot}
			return nil
		}
		product = selection.Product
		if versionID != "" {
			selected, err := version.SitePlanVersionTx(ctx, tx, versionID, false)
			if errors.Is(err, sql.ErrNoRows) {
				return errPlanVersionMissing
			}
			if err != nil {
				return err
			}
			if product != "" && product != selected.Product {
				return errPlanVersionMissing
			}
			pv, product = &selected, selected.Product
		}
		selection.Product = product
		var err error
		view, err = s.readSitePlanTx(ctx, tx, envID, selection, pv, submittedPlan{})
		if err == nil && selection.ProjectID == "" {
			view.Outdated, err = outdatedServicesTx(ctx, tx, &view)
		}
		return err
	})
	if err != nil {
		return SitePlanView{}, err
	}
	// Optional suggestions need no plan locks or additional connection during the transaction.
	if pv != nil {
		s.fillSuggestions(ctx, &view)
	}
	return view, nil
}

func (s *Service) readSitePlanTx(ctx context.Context, tx *sql.Tx, envID string, selection PlanSelection, pv *version.SitePlanVersion, submitted submittedPlan) (SitePlanView, error) {
	product, versionID := selection.Product, selection.VersionID
	bindings, err := s.loadSiteBindingsTx(ctx, tx, envID, product, submitted.bindings)
	if err != nil {
		return SitePlanView{}, err
	}
	bindings.Services = slices.DeleteFunc(bindings.Services, func(b ServiceBinding) bool { return !selection.names.includes(b.ServiceName) })
	view := SitePlanView{EnvID: envID, Product: product, VersionID: versionID, ProjectID: selection.ProjectID, Bindings: bindings.Services}

	plainForVal := map[string]string{}
	sensitiveByKey := sensitiveSiteKeys(pv)
	var active planParameters
	if pv != nil {
		targets := resolvedTargets(pv.Services, bindings, selection.names)
		view.Services = selection.servicesFor(pv, targets)
		view.Databases, err = bindings.databasePlan(ctx, tx, envID, databaseNames(pv, selection.names))
		if err != nil {
			return SitePlanView{}, err
		}
		active = selectParameters(pv.Parameters, targets, selection.names)
		view.Definitions = version.PublicParameters(active.definitions)
		for key, idx := range submitted.parameters {
			if active.inactive[key] {
				var fields httpx.FieldErrors
				fields.Add(fmt.Sprintf("parameters[%d].value", idx), "服务部署方式已变化，请刷新后再填写此参数")
				return SitePlanView{}, fields.Err()
			}
		}
	}
	var decryptErrs []string
	view.Parameters = []ParamValueView{}
	_, err = s.readParametersTx(ctx, tx, envID, product, selection.names, func(p ParamValueView, key, value string, problem error) error {
		if active.inactive[key] {
			return nil
		}
		p.Sensitive = p.Sensitive || sensitiveByKey[key]
		if problem != nil {
			if submitted.parameters != nil && pv != nil {
				return problem
			}
			decryptErrs = append(decryptErrs, fmt.Sprintf("敏感参数 %s 无法解密，请检查凭据密钥或重新填写", p.Key))
		} else if pv != nil {
			plainForVal[key] = value
		}
		if !p.Sensitive {
			p.Value = value
		}
		view.Parameters = append(view.Parameters, p)
		return nil
	})
	if err != nil {
		return SitePlanView{}, err
	}

	if pv != nil {
		view.ValidationErrors, err = validateParamValues(active.definitions, plainForVal, submitted.parameters)
		if err != nil {
			return SitePlanView{}, err
		}
	}
	view.ValidationErrors = append(view.ValidationErrors, decryptErrs...)
	if pv != nil {
		view.ValidationErrors = append(view.ValidationErrors, localIssues(view.Definitions, view.Parameters, view.Bindings, resolvedTargets(pv.Services, bindings, selection.names))...)
	}
	return view, nil
}
