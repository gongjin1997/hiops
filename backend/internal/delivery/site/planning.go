package site

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"hiops/internal/recordformat"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

type groupResolver func(ctx context.Context, tx *sql.Tx, envID string, ids []string, protect bool) (map[string][]string, error)

// Options configures the Site Planning, Precheck, and Live Inventory service (P5-17).
type Options struct {
	DB             *sql.DB
	CredentialKey  string
	VersionService *version.Service
	PrecheckMaxAge time.Duration
	Routes         *httpx.RouteRegistry

	ProjectAuth httpx.ProjectAuth
	OpenEnvDB   func(ctx context.Context, envID string) (*sql.DB, error)
	// GroupHosts 只展开当前部署规划用到的动态分组。
	GroupHosts groupResolver
}

// Service owns environment deployment planning, prechecks, certificates, and live inventory ledger.
type Service struct {
	Options
	OnSitePlanSaved func(ctx context.Context, envID, product, versionID string, bindings []ServiceBinding, actorID string)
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
		v := strings.TrimSpace(val)
		if v == "" {
			if d.Required {
				addErr(k, "缺少"+name)
			}
			continue
		}
		switch strings.ToLower(strings.TrimSpace(d.Type)) {
		case "int", "integer":
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				addErr(k, name+" 需要填写整数")
			}
		case "bool", "boolean":
			if v != "true" && v != "false" && v != "1" && v != "0" {
				addErr(k, name+" 需要填写 true、false、1 或 0")
			}
		case "jdbc":
			lv := strings.ToLower(v)
			if !strings.HasPrefix(lv, "jdbc:postgresql://") && !strings.HasPrefix(lv, "postgres://") && !strings.HasPrefix(lv, "postgresql://") {
				addErr(k, name+" 需要填写 PostgreSQL 连接串")
			}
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
	submitted := normalizePlanInputs(envID, &req, &fe)
	if fe.Any() {
		return SitePlanView{}, fe.Err()
	}

	if err := s.writePlanInputsTx(ctx, tx, envID, req, pv, actorID, actorName); err != nil {
		return SitePlanView{}, err
	}
	view, err := s.readSitePlanTx(ctx, tx, envID, req.Product, req.VersionID, pv, submitted)
	if err != nil {
		return SitePlanView{}, err
	}
	if err := recordSiteAudit(ctx, tx, envID, actorID, actorName, actorType, "site.plan.save", req.Product, map[string]any{
		"product":   req.Product,
		"versionId": req.VersionID,
		"bindings":  len(req.Bindings),
		"params":    len(req.Parameters),
	}); err != nil {
		return SitePlanView{}, err
	}
	if err := tx.Commit(); err != nil {
		return SitePlanView{}, err
	}
	if s.OnSitePlanSaved != nil {
		s.OnSitePlanSaved(ctx, envID, req.Product, req.VersionID, req.Bindings, actorID)
	}
	if pv != nil {
		view.Suggestions = s.environmentParamSuggestions(ctx, envID, pv.Parameters, view.Parameters)
	}
	return view, nil
}

// RedactedParamEntry captures a parameter snapshot entry with secrets redacted as "已设置".
type RedactedParamEntry struct {
	VersionID   string `json:"versionId,omitempty" label:"仅该版本生效的默认值所属版本编号"`
	Scope       string `json:"scope" label:"作用域"`
	ServiceName string `json:"serviceName,omitempty" label:"服务名称"`
	Key         string `json:"key" label:"参数名"`
	Value       string `json:"value" label:"参数值"`
	Sensitive   bool   `json:"sensitive" label:"是否敏感"`
}

// 规划页可以提示重填。下发、快照和预检必须拒绝读取失败的参数。
func (s *Service) readParametersTx(ctx context.Context, tx *sql.Tx, envID, product string, visit func(ParamValueView, string, string, error) error) error {
	return store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var p ParamValueView
		var value string
		if err := rows.Scan(&p.Scope, &p.Service, &p.Key, &value, &p.Sensitive, &p.UpdatedAt); err != nil {
			return err
		}
		p.HasValue = value != ""
		var problem error
		if p.Sensitive && p.HasValue {
			value, problem = openParameter(s.CredentialKey, ParamSecretOwner(envID, product, p.Scope, p.Service, p.Key), value)
		}
		return visit(p, paramLookupKey(p.Scope, p.Service, p.Key), value, problem)
	}, `SELECT scope,service_name,param_key,value_text,sensitive,updated_at
 FROM delivery_site_param_values WHERE environment_id=$1 AND product=$2 ORDER BY scope,service_name,param_key`, envID, product)
}

func (s *Service) loadPlainParamMapTx(ctx context.Context, tx *sql.Tx, envID, product string, display *[]RedactedParamEntry) (map[string]string, error) {
	values := map[string]string{}
	err := s.readParametersTx(ctx, tx, envID, product, func(p ParamValueView, key, value string, problem error) error {
		if problem != nil {
			return problem
		}
		values[key] = value
		if display != nil {
			if p.Sensitive {
				value = "已设置"
			}
			*display = append(*display, RedactedParamEntry{Scope: p.Scope, ServiceName: p.Service, Key: p.Key, Value: value, Sensitive: p.Sensitive})
		}
		return nil
	})
	if err != nil {
		return nil, &paramReadError{err}
	}
	return values, nil
}

func (s *Service) LoadPlainParamValuesTx(ctx context.Context, tx *sql.Tx, envID, product string) (map[string]string, error) {
	return s.loadPlainParamMapTx(ctx, tx, envID, product, nil)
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
func (s *Service) LoadPlanningTargets(ctx context.Context, envID, product string) ([]LiveInventoryEntry, []ServiceBinding, error) {
	if strings.TrimSpace(product) == "" {
		return nil, nil, errPlanScope
	}
	var live []LiveInventoryEntry
	var bindings []ServiceBinding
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

func (s *Service) loadSiteBindingsTx(ctx context.Context, tx *sql.Tx, envID, product string, submitted map[string]int) ([]ServiceBinding, error) {
	bindings, err := store.Rows(ctx, tx, func(row *sql.Rows, b *ServiceBinding) error {
		var spec []byte
		if err := row.Scan(&b.ID, &b.ServiceName, pq.Array(&b.Hosts), &b.DynamicGroupID, &b.Replicas, &spec, &b.Port, &b.WorkPath, &b.UpdatedBy, &b.UpdatedAt); err != nil {
			return err
		}
		b.EnvID, b.Product = envID, product
		return json.Unmarshal(spec, &b.Spec)
	}, `SELECT id,service_name,hosts,dynamic_group_id,replicas,spec,port,work_path,updated_by,updated_at
 FROM delivery_site_service_bindings WHERE environment_id=$1 AND product=$2 ORDER BY service_name`, envID, product)
	if err == nil {
		err = s.expandGroups(ctx, tx, envID, bindings, submitted)
	}
	return bindings, err
}

// 产品和版本必须指向同一份现场规划，避免混用其他产品的同名服务及参数。
func (s *Service) GetSitePlan(ctx context.Context, envID, product, versionID string) (SitePlanView, error) {
	product, versionID = strings.TrimSpace(product), strings.TrimSpace(versionID)
	if product == "" && versionID == "" {
		return SitePlanView{}, errPlanScope
	}
	var pv *version.SitePlanVersion
	var view SitePlanView
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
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
		var err error
		view, err = s.readSitePlanTx(ctx, tx, envID, product, versionID, pv, submittedPlan{})
		return err
	})
	if err != nil {
		return SitePlanView{}, err
	}
	// Optional suggestions use the environment pool. Release the control
	// connection first, including when both pools are the same.
	if pv != nil {
		view.Suggestions = s.environmentParamSuggestions(ctx, envID, pv.Parameters, view.Parameters)
	}
	return view, nil
}

func (s *Service) readSitePlanTx(ctx context.Context, tx *sql.Tx, envID, product, versionID string, pv *version.SitePlanVersion, submitted submittedPlan) (SitePlanView, error) {
	bindings, err := s.loadSiteBindingsTx(ctx, tx, envID, product, submitted.bindings)
	if err != nil {
		return SitePlanView{}, err
	}
	view := SitePlanView{EnvID: envID, Product: product, VersionID: versionID, Bindings: bindings}

	plainForVal := map[string]string{}
	sensitiveByKey := sensitiveSiteKeys(pv)
	var decryptErrs []string
	view.Parameters = []ParamValueView{}
	err = s.readParametersTx(ctx, tx, envID, product, func(p ParamValueView, key, value string, problem error) error {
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
		return SitePlanView{}, &paramReadError{err}
	}

	if pv != nil {
		view.ValidationErrors, err = validateParamValues(pv.Parameters, plainForVal, submitted.parameters)
		if err != nil {
			return SitePlanView{}, err
		}
	}
	view.ValidationErrors = append(view.ValidationErrors, decryptErrs...)
	return view, nil
}

// UpsertCertificate saves a site certificate and computes its expiry status.
func (s *Service) UpsertCertificate(ctx context.Context, envID string, in UpsertCertificateRequest, actorID, actorName, actorType string) (SiteCertificate, error) {
	var fe httpx.FieldErrors
	in.Name = fe.Name("name", "证书名称", in.Name, 128)
	in.Subject = fe.Line("subject", "证书主题", in.Subject, 256)
	in.ServiceName = fe.Line("serviceName", "关联服务", in.ServiceName, 128)
	if in.ExpiresAt.IsZero() {
		fe.Add("expiresAt", "证书过期时间不能为空")
	}
	if (in.ID == "") != in.UpdatedAt.IsZero() {
		fe.Add("updatedAt", "编辑证书时需要原编号和更新时间")
	}
	if fe.Any() {
		return SiteCertificate{}, fe.ReleaseError()
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SiteCertificate{}, err
	}
	defer tx.Rollback()

	var row *sql.Row
	if in.ID == "" {
		row = tx.QueryRowContext(ctx, `INSERT INTO delivery_site_certificates(id,environment_id,name,service_name,subject,expires_at,updated_by)
            VALUES($1,$2,$3,$4,$5,$6,$7)
            ON CONFLICT(environment_id,name) DO NOTHING RETURNING `+certificateColumns,
			store.UID(), envID, in.Name, in.ServiceName, in.Subject, in.ExpiresAt.UTC(), actorID)
	} else {
		row = tx.QueryRowContext(ctx, `UPDATE delivery_site_certificates SET service_name=$4,subject=$5,expires_at=$6,updated_by=$7,
            updated_at=GREATEST(clock_timestamp(),updated_at+interval '1 microsecond')
            WHERE id=$1 AND environment_id=$2 AND name=$3 AND updated_at=$8 RETURNING `+certificateColumns,
			in.ID, envID, in.Name, in.ServiceName, in.Subject, in.ExpiresAt.UTC(), actorID, in.UpdatedAt)
	}
	saved, err := scanCertificate(row, time.Now().UTC())
	if errors.Is(err, sql.ErrNoRows) {
		if in.ID == "" {
			return SiteCertificate{}, httpx.ReleaseConflict("已有同名证书，请从列表编辑。")
		}
		return SiteCertificate{}, httpx.ReleaseConflict("证书登记信息已变化，请重新打开后编辑。")
	}
	if err != nil {
		return SiteCertificate{}, err
	}
	if err := recordSiteAudit(ctx, tx, envID, actorID, actorName, actorType, "site.certificate.upsert", saved.Name, map[string]any{
		"expiresAt": saved.ExpiresAt.UTC().Format(time.RFC3339),
	}); err != nil {
		return SiteCertificate{}, err
	}
	if err := tx.Commit(); err != nil {
		return SiteCertificate{}, err
	}
	return saved, nil
}

const certificateColumns = "id, environment_id, name, service_name, subject, expires_at, updated_by, updated_at"

func scanCertificate(row interface{ Scan(...any) error }, now time.Time) (SiteCertificate, error) {
	var c SiteCertificate
	if err := row.Scan(&c.ID, &c.EnvID, &c.Name, &c.ServiceName, &c.Subject, &c.ExpiresAt, &c.UpdatedBy, &c.UpdatedAt); err != nil {
		return SiteCertificate{}, err
	}
	remaining := c.ExpiresAt.Sub(now)
	c.DaysRemaining = int(math.Ceil(remaining.Hours() / 24))
	switch {
	case remaining <= 0:
		c.ExpiryStatus = "expired"
	case remaining <= 30*24*time.Hour:
		c.ExpiryStatus = "expiring_soon"
	default:
		c.ExpiryStatus = "ok"
	}
	return c, nil
}

// Use the caller’s connection so expiry checks can share a precheck snapshot.
func listCertificates(ctx context.Context, q siteQueryer, envID string) ([]SiteCertificate, error) {
	now := time.Now().UTC()
	return store.Rows(ctx, q, func(row *sql.Rows, c *SiteCertificate) error {
		var err error
		*c, err = scanCertificate(row, now)
		return err
	}, `SELECT `+certificateColumns+` FROM delivery_site_certificates WHERE environment_id=$1 ORDER BY expires_at ASC,name ASC`, envID)
}

// D-02: environmentParamSuggestions offers values from the parameter page's
// environment and service tabs (the store deploy templates read) for planned
// parameters that have no saved value yet. They only prefill the planning
// form; nothing is saved until the user saves the plan. Sensitive definitions
// and protected values are never suggested, and a failed read only means no
// suggestions.
func (s *Service) environmentParamSuggestions(ctx context.Context, envID string, defs []version.ParamDefinition, params []ParamValueView) []ParamSuggestion {
	if s.OpenEnvDB == nil {
		return nil
	}
	saved := make(map[string]bool, len(params))
	for _, p := range params {
		saved[paramLookupKey(p.Scope, p.Service, p.Key)] = true
	}
	var services, keys []string
	for _, d := range defs {
		if d.IsSensitive() {
			continue
		}
		if saved[paramLookupKey(d.Scope, d.Service, d.Key)] {
			continue
		}
		service := ""
		if d.Scope == "service" {
			service = strings.TrimSpace(d.Service)
			if service == "" {
				continue
			}
		}
		services = append(services, service)
		keys = append(keys, strings.TrimSpace(d.Key))
	}
	if len(keys) == 0 {
		return nil
	}
	envDB, err := s.OpenEnvDB(ctx, envID)
	if err != nil || envDB == nil {
		return nil
	}
	// Pick the environment override before suppressing protected and blank values.
	var out []ParamSuggestion
	err = store.EachRow(ctx, envDB, func(rows *sql.Rows) error {
		var service, key, value string
		var sensitive bool
		if err := rows.Scan(&service, &key, &value, &sensitive); err != nil {
			return err
		}
		if value == "" || sensitive || recordformat.Protected(value) {
			return nil
		}
		scope := "environment"
		if service != "" {
			scope = "service"
		}
		out = append(out, ParamSuggestion{Key: key, Scope: scope, Service: service, Value: value, Source: scope})
		return nil
	}, `SELECT DISTINCT ON (mapping,key_name) mapping,key_name,key_value,sensitive
 FROM delivery_parameters
 WHERE appid IN ($1,'ALL') AND (mapping,key_name) IN (SELECT * FROM unnest($2::text[],$3::text[]))
 ORDER BY mapping,key_name,(appid=$1) DESC`, envID, pq.Array(services), pq.Array(keys))
	if err != nil {
		return nil
	}
	return out
}
