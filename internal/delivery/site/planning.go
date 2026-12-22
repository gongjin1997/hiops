package site

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/recordformat"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

// Options configures the Site Planning, Precheck, and Live Inventory service (P5-17).
type Options struct {
	DB             *sql.DB
	CredentialKey  string
	VersionService *version.Service
	PrecheckMaxAge time.Duration
	Routes         *httpx.RouteRegistry

	ProjectAuth func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB   func(ctx context.Context, envID string) (*sql.DB, string, error)
	// Optional hook to inspect live file SHA-256 and process status on a host during drift checks.
	InspectHostFiles func(ctx context.Context, envID, targetKey string, paths []string) (fileDigests map[string]string, runningProcs []string, err error)
}

// Service owns environment deployment planning, prechecks, certificates, and live inventory ledger.
type Service struct {
	DB             *sql.DB
	CredentialKey  string
	VersionService *version.Service
	PrecheckMaxAge time.Duration
	Routes         *httpx.RouteRegistry

	ProjectAuth               func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB                 func(ctx context.Context, envID string) (*sql.DB, string, error)
	InspectHostFiles          func(ctx context.Context, envID, targetKey string, paths []string) (map[string]string, []string, error)
	OnBeforeRecordInventoryTx func(ctx context.Context, tx *sql.Tx, entry LiveInventoryEntry) error
	OnSitePlanSaved           func(ctx context.Context, envID, product, versionID string, bindings []ServiceBinding, actorID string)
}

// NewService creates a Site Service instance.
func NewService(opts Options) *Service {
	return &Service{
		DB:               opts.DB,
		CredentialKey:    opts.CredentialKey,
		VersionService:   opts.VersionService,
		PrecheckMaxAge:   opts.PrecheckMaxAge,
		Routes:           opts.Routes,
		ProjectAuth:      opts.ProjectAuth,
		OpenEnvDB:        opts.OpenEnvDB,
		InspectHostFiles: opts.InspectHostFiles,
	}
}

// ValidateParamValues checks env/service parameter values against a ProductVersion's
// Manifest v2 parameter definitions (required keys + type constraints).
func ValidateParamValues(defs []version.ParamDefinition, values map[string]string) []string {
	fe := validateParamValuesFields(defs, values, nil)
	if !fe.Any() {
		return nil
	}
	list := fe.List()
	errs := make([]string, 0, len(list))
	for _, item := range list {
		errs = append(errs, item.Message)
	}
	return errs
}

func validateParamValuesFields(defs []version.ParamDefinition, values map[string]string, submittedIdx map[string]int) httpx.FieldErrors {
	var fe httpx.FieldErrors
	addErr := func(lookupKey, msg string) {
		if idx, ok := submittedIdx[lookupKey]; ok {
			fe.Add(fmt.Sprintf("parameters[%d].value", idx), msg)
			return
		}
		fe.Add("parameters", msg)
	}
	for _, d := range defs {
		k := paramLookupKey(d.Scope, d.Service, d.Key)
		val, exists := values[k]
		if !exists || strings.TrimSpace(val) == "" {
			if strings.TrimSpace(d.DefaultValue) != "" {
				val = d.DefaultValue
			} else if d.Required {
				place := "环境参数"
				if d.Scope == "service" {
					place = "服务 " + strings.TrimSpace(d.Service)
				}
				addErr(k, fmt.Sprintf("缺少必填参数 %s（%s）", d.Key, place))
				continue
			} else {
				continue
			}
		}
		v := strings.TrimSpace(val)
		switch strings.ToLower(strings.TrimSpace(d.Type)) {
		case "int", "integer":
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				addErr(k, fmt.Sprintf("参数 %s 类型不符：需要整数（int）", d.Key))
			}
		case "bool", "boolean":
			if v != "true" && v != "false" && v != "1" && v != "0" {
				addErr(k, fmt.Sprintf("参数 %s 类型不符：需要布尔值（bool）", d.Key))
			}
		case "jdbc":
			lv := strings.ToLower(v)
			if !strings.HasPrefix(lv, "jdbc:postgresql://") && !strings.HasPrefix(lv, "postgres://") && !strings.HasPrefix(lv, "postgresql://") {
				addErr(k, fmt.Sprintf("参数 %s 类型不符：需要合法的 PostgreSQL 连接串（jdbc）", d.Key))
			}
		}
	}
	return fe
}

func paramLookupKey(scope, service, key string) string {
	if scope != "service" {
		scope = "environment"
		service = ""
	}
	return scope + "|" + strings.TrimSpace(service) + "|" + strings.TrimSpace(key)
}

const sealedParamPrefix = "sealed:"

// Only parameter reads carry this type. Driver and decryption errors may contain
// values, so keep the cause for errors.Is/As without exposing its text.
type paramReadError struct{ cause error }

func (e *paramReadError) Error() string {
	return "无法读取或解密现场参数，请检查参数配置和凭据密钥"
}

func (e *paramReadError) Unwrap() error { return e.cause }

func (s *Service) encryptSecret(owner, plain string) (string, error) {
	if plain == "" || strings.TrimSpace(s.CredentialKey) == "" {
		return plain, nil
	}
	sealed, err := keyring.SealCredential(s.CredentialKey, owner, plain)
	if err != nil {
		return "", err
	}
	return sealedParamPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func (s *Service) decryptSecret(owner, raw string) (string, error) {
	if raw == "" || !strings.HasPrefix(raw, sealedParamPrefix) {
		return raw, nil
	}
	if strings.TrimSpace(s.CredentialKey) == "" {
		return "", errors.New("未配置凭据密钥，无法解密敏感参数")
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, sealedParamPrefix))
	if err != nil {
		return "", err
	}
	return keyring.OpenCredential(s.CredentialKey, owner, decoded)
}

// Keep only public resource quantities in the revision history. Custom
// extension fields, target names and connection details never enter it.
func resourceRevision(replicas int, spec map[string]string) string {
	resource := make(map[string]string)
	for k, v := range spec {
		if !isKnownSpecResourceKey(k) || strings.TrimSpace(v) == "" {
			continue
		}
		// Older rows can predate the current unit checks.
		parse := ParseSpecCPU
		if strings.HasPrefix(k, "memory") {
			parse = ParseSpecMemory
		}
		if _, err := parse(v); err != nil {
			return ""
		}
		resource[k] = v
	}
	raw, _ := json.Marshal(struct {
		Replicas int               `json:"replicas"`
		Spec     map[string]string `json:"spec"`
	}{replicas, resource})
	return string(raw)
}

var errBindingChanged = errors.New("服务规划已变更")

// SaveSitePlan validates and persists service->host bindings and typed parameter values for an environment.
func (s *Service) SaveSitePlan(ctx context.Context, envID string, req SavePlanRequest, actorID, actorName, actorType string) (SitePlanView, error) {
	req.Product = strings.TrimSpace(req.Product)
	req.VersionID = strings.TrimSpace(req.VersionID)
	var fe httpx.FieldErrors
	var pv *version.ProductVersion
	if req.VersionID != "" && s.VersionService != nil {
		loaded, err := s.VersionService.GetVersion(ctx, req.VersionID)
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
		fe.Add("product", "请填写产品标识或选择目标产品版本")
	}
	for i, b := range req.Bindings {
		if strings.TrimSpace(b.ServiceName) == "" {
			fe.Add(fmt.Sprintf("bindings[%d].serviceName", i), "服务绑定缺少服务名称")
		}
	}
	if err := ValidateBindingsSpec(req.Bindings); err != nil {
		if specFE, ok := httpx.AsFieldErrors(err); ok {
			for _, item := range specFE.List() {
				fe.Add(item.Field, item.Message)
			}
		} else {
			return SitePlanView{}, err
		}
	}
	submittedParamIdx := make(map[string]int, len(req.Parameters))
	for i, p := range req.Parameters {
		key := strings.TrimSpace(p.Key)
		if key == "" {
			fe.Add(fmt.Sprintf("parameters[%d].key", i), "参数取值缺少参数键")
			continue
		}
		scope := p.Scope
		svc := ""
		if scope == "service" {
			svc = strings.TrimSpace(p.Service)
		} else {
			scope = "environment"
		}
		submittedParamIdx[paramLookupKey(scope, svc, key)] = i
	}
	if fe.Any() {
		return SitePlanView{}, fe.Err()
	}

	// Build sensitive flag lookup from ProductVersion definitions when present.
	sensitiveByKey := map[string]bool{}
	if pv != nil {
		for _, d := range pv.Parameters {
			if d.Sensitive || strings.EqualFold(d.Type, "secret") {
				sensitiveByKey[paramLookupKey(d.Scope, d.Service, d.Key)] = true
			}
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SitePlanView{}, err
	}
	defer tx.Rollback()

	if len(req.Bindings) > 0 {
		// Serialize first inserts as well as updates for the same product.
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(json_build_array('site-plan', $1::text, $2::text)::text,0))`, envID, req.Product); err != nil {
			return SitePlanView{}, err
		}
	}
	for _, b := range req.Bindings {
		b.ServiceName = strings.TrimSpace(b.ServiceName)
		if b.ServiceName == "" {
			return SitePlanView{}, httpx.Rejection("服务绑定缺少 serviceName")
		}
		if b.TargetEnvironment == "" {
			b.TargetEnvironment = "staging"
		}
		if b.Replicas <= 0 {
			if len(b.Hosts) > 0 {
				b.Replicas = len(b.Hosts)
			} else {
				b.Replicas = 1
			}
		}
		var prior ServiceBinding
		var oldSpec []byte
		err := tx.QueryRowContext(ctx, `SELECT id,updated_at,replicas,spec FROM delivery_site_service_bindings
 WHERE env_id=$1 AND product=$2 AND service_name=$3 FOR UPDATE`, envID, req.Product, b.ServiceName).Scan(&prior.ID, &prior.UpdatedAt, &prior.Replicas, &oldSpec)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return SitePlanView{}, err
		}
		if !b.UpdatedAt.IsZero() && (!b.UpdatedAt.Equal(prior.UpdatedAt) || b.ID != "" && b.ID != prior.ID) {
			return SitePlanView{}, errBindingChanged
		}
		action, previous := "create", ""
		if prior.ID != "" {
			if err = json.Unmarshal(oldSpec, &prior.Spec); err != nil {
				return SitePlanView{}, err
			}
			action = "update"
			previous = resourceRevision(prior.Replicas, prior.Spec)
		}
		hostsJSON, _ := json.Marshal(b.Hosts)
		if len(b.Hosts) == 0 {
			hostsJSON = []byte("[]")
		}
		specJSON, _ := json.Marshal(b.Spec)
		if len(b.Spec) == 0 {
			specJSON = []byte("{}")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_site_service_bindings(
 id, env_id, product, service_name, target_environment, hosts, dynamic_group_id, replicas, spec, port, work_path, updated_by, updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())
ON CONFLICT(env_id, product, service_name) DO UPDATE SET
 target_environment=EXCLUDED.target_environment, hosts=EXCLUDED.hosts, dynamic_group_id=EXCLUDED.dynamic_group_id,
 replicas=EXCLUDED.replicas, spec=EXCLUDED.spec, port=EXCLUDED.port, work_path=EXCLUDED.work_path,
 updated_by=EXCLUDED.updated_by, updated_at=now()`,
			store.UID(), envID, req.Product, b.ServiceName, b.TargetEnvironment, hostsJSON, strings.TrimSpace(b.DynamicGroupID),
			b.Replicas, specJSON, b.Port, strings.TrimSpace(b.WorkPath), actorID,
		); err != nil {
			return SitePlanView{}, err
		}
		if next := resourceRevision(b.Replicas, b.Spec); next != "" && next != previous {
			_, err = tx.ExecContext(ctx, `INSERT INTO delivery_param_history(
 id,env_id,category,scope,service_name,param_key,action,old_value,new_value,description,actor_id,actor_name,created_at)
 VALUES($1,$2,'spec',$3,$4,'工程规格与容量',$5,$6,$7,$8,$9,$10,clock_timestamp())`,
				store.UID(), envID, req.Product, b.ServiceName, action, previous, next, req.VersionID, actorID, actorName)
			if err != nil {
				return SitePlanView{}, err
			}
		}
	}

	for _, p := range req.Parameters {
		p.Key = strings.TrimSpace(p.Key)
		if p.Key == "" {
			return SitePlanView{}, httpx.Rejection("参数取值缺少 key")
		}
		scope := p.Scope
		if scope != "service" {
			scope = "environment"
			p.Service = ""
		} else {
			p.Service = strings.TrimSpace(p.Service)
		}
		isSens := p.Sensitive || sensitiveByKey[paramLookupKey(scope, p.Service, p.Key)]
		if isSens && strings.TrimSpace(p.Value) == "" {
			// The form never shows a secret, so a blank one means "keep it".
			continue
		}
		var priorRaw string
		var priorSens bool
		priorErr := tx.QueryRowContext(ctx, `SELECT value_text, sensitive FROM delivery_site_param_values
 WHERE env_id=$1 AND product=$2 AND scope=$3 AND service_name=$4 AND param_key=$5`,
			envID, req.Product, scope, p.Service, p.Key).Scan(&priorRaw, &priorSens)
		existed := priorErr == nil
		storedVal := p.Value
		if isSens && storedVal != "" {
			enc, eerr := s.encryptSecret(envID+":"+req.Product+":"+p.Key, storedVal)
			if eerr != nil {
				return SitePlanView{}, fmt.Errorf("加密密文参数 %s 失败: %w", p.Key, eerr)
			}
			storedVal = enc
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_site_param_values(
 id, env_id, product, scope, service_name, param_key, value_text, sensitive, updated_by, updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,now())
ON CONFLICT(env_id, product, scope, service_name, param_key) DO UPDATE SET
 value_text=EXCLUDED.value_text, sensitive=EXCLUDED.sensitive, updated_by=EXCLUDED.updated_by, updated_at=now()`,
			store.UID(), envID, req.Product, scope, p.Service, p.Key, storedVal, isSens, actorID,
		); err != nil {
			return SitePlanView{}, err
		}
		// Record into unified delivery_param_history when available (P5-24 G04).
		var hasHistTable bool
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass('delivery_param_history') IS NOT NULL`).Scan(&hasHistTable); err == nil && hasHistTable {
			histAction := "create"
			if existed {
				histAction = "update"
			}
			oldDisp := priorRaw
			if (priorSens || isSens) && oldDisp != "" {
				oldDisp = "已设置"
			}
			newDisp := p.Value
			if isSens && newDisp != "" {
				newDisp = "已设置"
			}
			histActor := strings.TrimSpace(actorName)
			if histActor == "" {
				histActor = actorID
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_param_history(
 id, env_id, category, scope, service_name, param_key, action, old_value, new_value, sensitive, description, actor_id, actor_name, created_at
) VALUES($1,$2,'site_plan',$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())`,
				store.UID(), envID, scope, p.Service, p.Key, histAction, oldDisp, newDisp, isSens, req.Product, actorID, histActor); err != nil {
				return SitePlanView{}, err
			}
		}
	}

	// Check only what this request submitted, inside the tx so invalid values roll
	// back. Parameters are filled in one at a time: the ones still missing are
	// listed in validationErrors and stop the precheck, not this save.
	if pv != nil && len(submittedParamIdx) > 0 {
		plainMap, _, perr := s.loadPlainParamMapTx(ctx, tx, envID, req.Product, nil)
		if perr != nil {
			return SitePlanView{}, perr
		}
		submitted := slices.DeleteFunc(slices.Clone(pv.Parameters), func(d version.ParamDefinition) bool {
			_, ok := submittedParamIdx[paramLookupKey(d.Scope, d.Service, d.Key)]
			return !ok
		})
		if paramFE := validateParamValuesFields(submitted, plainMap, submittedParamIdx); paramFE.Any() {
			return SitePlanView{}, paramFE.Err()
		}
	}

	if err := tx.Commit(); err != nil {
		return SitePlanView{}, err
	}
	if s.OnSitePlanSaved != nil {
		s.OnSitePlanSaved(ctx, envID, req.Product, req.VersionID, req.Bindings, actorID)
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "site.plan.save", req.Product, map[string]any{
		"product":   req.Product,
		"versionId": req.VersionID,
		"bindings":  len(req.Bindings),
		"params":    len(req.Parameters),
	})
	return s.GetSitePlan(ctx, envID, req.Product, req.VersionID)
}

// ParamSnapshotEntry describes one redacted parameter entry captured in a delivery parameter snapshot (B05).
type ParamSnapshotEntry struct {
	Scope       string `json:"scope"`
	ServiceName string `json:"serviceName,omitempty"`
	Key         string `json:"key"`
	Value       string `json:"value"`
	Sensitive   bool   `json:"sensitive"`
}

// OneVersion is the usual versions argument of the loaders below: every service
// runs versionID.
func OneVersion(versionID string) map[string]string {
	return map[string]string{"": versionID}
}

// loadPlainParamMapTx reads the saved values and fills blank ones with the
// defaults of the versions the services run (service name -> version ID).
func (s *Service) loadPlainParamMapTx(ctx context.Context, tx *sql.Tx, envID, product string, versions map[string]string) (map[string]string, []ParamSnapshotEntry, error) {
	rows, err := tx.QueryContext(ctx, `SELECT scope, service_name, param_key, value_text, sensitive
FROM delivery_site_param_values WHERE env_id=$1 AND product=$2 ORDER BY scope, service_name, param_key`, envID, product)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	redacted := make([]ParamSnapshotEntry, 0)
	for rows.Next() {
		var sc, svc, key, val string
		var sens bool
		if err := rows.Scan(&sc, &svc, &key, &val, &sens); err != nil {
			return nil, nil, err
		}
		plainVal := val
		if sens && val != "" {
			dec, derr := s.decryptSecret(envID+":"+product+":"+key, val)
			if derr != nil {
				return nil, nil, fmt.Errorf("解密敏感参数 %s 失败: %w", key, derr)
			}
			plainVal = dec
		}
		out[paramLookupKey(sc, svc, key)] = plainVal
		redVal := plainVal
		if sens {
			redVal = "已设置"
		}
		redacted = append(redacted, ParamSnapshotEntry{
			Scope:       sc,
			ServiceName: svc,
			Key:         key,
			Value:       redVal,
			Sensitive:   sens,
		})
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	redacted, err = fillParamDefaults(ctx, tx, versions, out, redacted)
	return out, redacted, err
}

// fillParamDefaults gives blank parameters the version's default, the rule
// ValidateParamValues checks by, so execution runs on the values the precheck
// accepted. When services run different versions, as a rollback can, defaults
// are filled per service and each one keeps its own version's value.
func fillParamDefaults(ctx context.Context, tx *sql.Tx, versions, vals map[string]string, entries []ParamSnapshotEntry) ([]ParamSnapshotEntry, error) {
	distinct := slices.Compact(slices.Sorted(maps.Values(versions)))
	if len(distinct) == 1 {
		versions = OneVersion(distinct[0])
	}
	blank := func(key string) bool { return strings.TrimSpace(vals[key]) == "" }
	for _, svc := range slices.Sorted(maps.Keys(versions)) {
		// Service parameters come first: they win over an environment one of the same name.
		rows, err := tx.QueryContext(ctx, `SELECT scope,service_name,param_key,default_value,sensitive OR lower(param_type)='secret'
 FROM delivery_version_params
 WHERE version_id=$1 AND btrim(default_value)<>'' AND ($2='' OR scope='environment' OR btrim(service_name)=$2)
 ORDER BY scope DESC,service_name,param_key`, versions[svc], svc)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var e ParamSnapshotEntry
			if err := rows.Scan(&e.Scope, &e.ServiceName, &e.Key, &e.Value, &e.Sensitive); err != nil {
				rows.Close()
				return nil, err
			}
			key := paramLookupKey(e.Scope, e.ServiceName, e.Key)
			if svc != "" && e.Scope != "service" && blank(key) {
				e.Scope, e.ServiceName = "service", svc
				key = paramLookupKey(e.Scope, e.ServiceName, e.Key)
			}
			if !blank(key) {
				continue
			}
			vals[key] = e.Value
			if e.Sensitive {
				e.Value = "已设置"
			}
			entries = append(slices.DeleteFunc(entries, func(old ParamSnapshotEntry) bool {
				return paramLookupKey(old.Scope, old.ServiceName, old.Key) == key
			}), e)
		}
		if err := errors.Join(rows.Close(), rows.Err()); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(entries, func(a, b ParamSnapshotEntry) int {
		return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.ServiceName, b.ServiceName), cmp.Compare(a.Key, b.Key))
	})
	return entries, nil
}

func computeParamDigest(vals map[string]string) string {
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		_, _ = h.Write([]byte(k + "=" + vals[k] + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LoadPlainParamValues loads decrypted parameter values, blank ones filled with
// the versions' defaults (for execution/precheck only, never serialized directly to HTTP).
func (s *Service) LoadPlainParamValues(ctx context.Context, envID, product string, versions map[string]string) (map[string]string, string, error) {
	vals, _, digest, err := s.LoadParamSnapshotData(ctx, envID, product, versions)
	if err != nil {
		return nil, "", &paramReadError{err}
	}
	return vals, digest, nil
}

// LoadParamSnapshotData loads decrypted parameter values, redacted entries, and SHA-256 digest
// over all plaintext values (including secrets) for B05 frozen parameter snapshots.
func (s *Service) LoadParamSnapshotData(ctx context.Context, envID, product string, versions map[string]string) (map[string]string, []ParamSnapshotEntry, string, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, "", err
	}
	defer tx.Rollback()
	return s.LoadParamSnapshotDataTx(ctx, tx, envID, product, versions)
}

// LoadParamSnapshotDataTx runs inside an existing transaction (e.g., B06 StartExecution tx).
func (s *Service) LoadParamSnapshotDataTx(ctx context.Context, tx *sql.Tx, envID, product string, versions map[string]string) (map[string]string, []ParamSnapshotEntry, string, error) {
	vals, redacted, err := s.loadPlainParamMapTx(ctx, tx, envID, product, versions)
	if err != nil {
		return nil, nil, "", err
	}
	return vals, redacted, computeParamDigest(vals), nil
}

// GetSitePlan reads the current deployment plan (bindings, redacted parameters, auto-generated host params, certificates).
func (s *Service) GetSitePlan(ctx context.Context, envID, product, versionID string) (SitePlanView, error) {
	if product == "" && versionID != "" && s.VersionService != nil {
		if pv, err := s.VersionService.GetVersion(ctx, versionID); err == nil {
			product = pv.Product
		}
	}
	view := SitePlanView{
		EnvID:              envID,
		Product:            product,
		VersionID:          versionID,
		Bindings:           []ServiceBinding{},
		Parameters:         []ParamValueView{},
		GeneratedHostParam: map[string]any{},
		Certificates:       []SiteCertificate{},
	}

	bRows, err := s.DB.QueryContext(ctx, `SELECT id, env_id, product, service_name, target_environment, hosts, dynamic_group_id, replicas, spec, port, work_path, updated_by, updated_at
FROM delivery_site_service_bindings WHERE env_id=$1 AND ($2='' OR product=$2) ORDER BY service_name`, envID, product)
	if err != nil {
		return SitePlanView{}, err
	}
	for bRows.Next() {
		var b ServiceBinding
		var hostsRaw, specRaw []byte
		if err := bRows.Scan(&b.ID, &b.EnvID, &b.Product, &b.ServiceName, &b.TargetEnvironment, &hostsRaw, &b.DynamicGroupID, &b.Replicas, &specRaw, &b.Port, &b.WorkPath, &b.UpdatedBy, &b.UpdatedAt); err != nil {
			bRows.Close()
			return SitePlanView{}, err
		}
		_ = json.Unmarshal(hostsRaw, &b.Hosts)
		_ = json.Unmarshal(specRaw, &b.Spec)
		view.Bindings = append(view.Bindings, b)
		// Auto-generate structured host parameters from planning (方案 6.14 / P5-17).
		paramName := strings.ToUpper(strings.ReplaceAll(b.ServiceName, "-", "_")) + "_HOSTS"
		view.GeneratedHostParam[paramName] = b.Hosts
	}
	if err := bRows.Close(); err != nil {
		return SitePlanView{}, err
	}
	if err := bRows.Err(); err != nil {
		return SitePlanView{}, err
	}

	pRows, err := s.DB.QueryContext(ctx, `SELECT scope, service_name, param_key, value_text, sensitive, updated_at
FROM delivery_site_param_values WHERE env_id=$1 AND ($2='' OR product=$2) ORDER BY scope, service_name, param_key`, envID, product)
	if err != nil {
		return SitePlanView{}, &paramReadError{err}
	}
	plainForVal := map[string]string{}
	var decryptErrs []string
	for pRows.Next() {
		var sc, svc, key, val string
		var sens bool
		var uAt time.Time
		if err := pRows.Scan(&sc, &svc, &key, &val, &sens, &uAt); err != nil {
			pRows.Close()
			return SitePlanView{}, &paramReadError{err}
		}
		pvItem := ParamValueView{
			Key:       key,
			Scope:     sc,
			Service:   svc,
			Sensitive: sens,
			HasValue:  val != "",
			UpdatedAt: uAt,
		}
		if !sens {
			pvItem.Value = val
			plainForVal[paramLookupKey(sc, svc, key)] = val
		} else if val != "" {
			if dec, derr := s.decryptSecret(envID+":"+product+":"+key, val); derr == nil {
				plainForVal[paramLookupKey(sc, svc, key)] = dec
			} else {
				decryptErrs = append(decryptErrs, fmt.Sprintf("敏感参数 %s 无法解密，请检查凭据密钥或重新填写", key))
			}
		}
		view.Parameters = append(view.Parameters, pvItem)
	}
	if err := pRows.Close(); err != nil {
		return SitePlanView{}, &paramReadError{err}
	}
	if err := pRows.Err(); err != nil {
		return SitePlanView{}, &paramReadError{err}
	}

	if versionID != "" && s.VersionService != nil {
		if pv, err := s.VersionService.GetVersion(ctx, versionID); err == nil {
			view.ValidationErrors = ValidateParamValues(pv.Parameters, plainForVal)
			view.Suggestions = s.environmentParamSuggestions(ctx, envID, product, pv.Parameters, plainForVal)
		}
	}
	if len(decryptErrs) > 0 {
		view.ValidationErrors = append(view.ValidationErrors, decryptErrs...)
	}

	certs, err := s.ListCertificates(ctx, envID)
	if err != nil {
		return SitePlanView{}, err
	}
	view.Certificates = certs
	return view, nil
}

// UpsertCertificate saves a site certificate and computes its expiry status.
func (s *Service) UpsertCertificate(ctx context.Context, envID string, in SiteCertificate, actorID, actorName, actorType string) (SiteCertificate, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || in.ExpiresAt.IsZero() {
		return SiteCertificate{}, httpx.Rejection("证书名称与到期时间（expiresAt）必填")
	}
	id := store.UID()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO delivery_site_certificates(id, env_id, name, service_name, subject, expires_at, updated_by, updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,now())
ON CONFLICT(env_id, name) DO UPDATE SET
 service_name=EXCLUDED.service_name, subject=EXCLUDED.subject, expires_at=EXCLUDED.expires_at, updated_by=EXCLUDED.updated_by, updated_at=now()`,
		id, envID, in.Name, strings.TrimSpace(in.ServiceName), strings.TrimSpace(in.Subject), in.ExpiresAt.UTC(), actorID,
	); err != nil {
		return SiteCertificate{}, err
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "site.certificate.upsert", in.Name, map[string]any{
		"expiresAt": in.ExpiresAt.UTC().Format(time.RFC3339),
	})
	certs, err := s.ListCertificates(ctx, envID)
	if err != nil {
		return SiteCertificate{}, err
	}
	for _, c := range certs {
		if c.Name == in.Name {
			return c, nil
		}
	}
	return in, nil
}

// ListCertificates lists all site certificates with live expiry countdown & warning status.
func (s *Service) ListCertificates(ctx context.Context, envID string) ([]SiteCertificate, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, env_id, name, service_name, subject, expires_at, updated_by, updated_at
FROM delivery_site_certificates WHERE env_id=$1 ORDER BY expires_at ASC, name ASC`, envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := time.Now().UTC()
	out := []SiteCertificate{}
	for rows.Next() {
		var c SiteCertificate
		if err := rows.Scan(&c.ID, &c.EnvID, &c.Name, &c.ServiceName, &c.Subject, &c.ExpiresAt, &c.UpdatedBy, &c.UpdatedAt); err != nil {
			return nil, err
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
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) recordEnvAudit(ctx context.Context, envID, actorID, actorName, actorType, action, resID string, detail map[string]any) {
	if s.DB == nil {
		return
	}
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		if actorType == store.SubjectTypePersonalToken {
			if detail == nil {
				detail = map[string]any{}
			}
			detail["authSubjectType"] = store.SubjectTypePersonalToken
		}
		actorType = "user"
	}
	_ = auditpkg.RecordEnv(ctx, s.DB, auditpkg.Event{
		ProjectID:    envID,
		ActorType:    actorType,
		ActorID:      actorID,
		ActorName:    actorName,
		Action:       action,
		ResourceType: "site_plan",
		ResourceID:   resID,
		Outcome:      "success",
		Detail:       detail,
	})
}

// D-02: environmentParamSuggestions offers values from the parameter page's
// environment and service tabs (the store deploy templates read) for planned
// parameters that have no saved value yet. They only prefill the planning
// form; nothing is saved until the user saves the plan. Sensitive definitions
// and protected values are never suggested, and a failed read only means no
// suggestions.
func (s *Service) environmentParamSuggestions(ctx context.Context, envID, product string, defs []version.ParamDefinition, saved map[string]string) []ParamSuggestion {
	if s.OpenEnvDB == nil {
		return nil
	}
	var globalKeys, serviceKeys []string
	for _, d := range defs {
		if d.Sensitive || strings.EqualFold(d.Type, "secret") {
			continue
		}
		if _, ok := saved[paramLookupKey(d.Scope, d.Service, d.Key)]; ok {
			continue
		}
		if d.Scope == "service" {
			serviceKeys = append(serviceKeys, strings.TrimSpace(d.Service)+"|"+strings.TrimSpace(d.Key))
		} else {
			globalKeys = append(globalKeys, strings.TrimSpace(d.Key))
		}
	}
	if len(globalKeys) == 0 && len(serviceKeys) == 0 {
		return nil
	}
	envDB, appID, err := s.OpenEnvDB(ctx, envID)
	if err != nil || envDB == nil {
		return nil
	}
	var exists bool
	if err := envDB.QueryRowContext(ctx, `SELECT to_regclass('delivery_parameter_versions') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return nil
	}
	usable := func(value, tag string) bool {
		return value != "" && tag != "1" && !strings.EqualFold(tag, "true") && !recordformat.Protected(value)
	}
	var out []ParamSuggestion
	if len(globalKeys) > 0 {
		rows, err := envDB.QueryContext(ctx, `SELECT DISTINCT ON (key_name) key_name,coalesce(key_value,''),coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions WHERE parameter_type='global' AND version_tag='last' AND appid IN ($1,$3,'ALL') AND key_name=ANY($2::text[])
 ORDER BY key_name,(appid=$3) DESC,(appid=$1) DESC,last_updated_time DESC NULLS LAST,version_time DESC,id`, product, pq.Array(globalKeys), appID)
		if err != nil {
			return nil
		}
		for rows.Next() {
			var key, value, tag string
			if rows.Scan(&key, &value, &tag) == nil && usable(value, tag) {
				out = append(out, ParamSuggestion{Key: key, Scope: "environment", Value: value, Source: "environment"})
			}
		}
		if rows.Close() != nil || rows.Err() != nil {
			return nil
		}
	}
	if len(serviceKeys) > 0 {
		rows, err := envDB.QueryContext(ctx, `SELECT DISTINCT ON (mapping,key_name) coalesce(mapping,''),key_name,coalesce(key_value,''),coalesce(encrypt_tag,'')
 FROM delivery_parameter_versions WHERE parameter_type='service' AND version_tag='last' AND coalesce(mapping,'')||'|'||key_name=ANY($1::text[])
 ORDER BY mapping,key_name,last_updated_time DESC NULLS LAST,version_time DESC,id`, pq.Array(serviceKeys))
		if err != nil {
			return out
		}
		for rows.Next() {
			var svc, key, value, tag string
			if rows.Scan(&svc, &key, &value, &tag) == nil && usable(value, tag) {
				out = append(out, ParamSuggestion{Key: key, Scope: "service", Service: svc, Value: value, Source: "service"})
			}
		}
		if rows.Close() != nil || rows.Err() != nil {
			return out
		}
	}
	return out
}
