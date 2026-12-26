package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/recordformat"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	auditpkg "hiops/internal/audit"

	"hiops/internal/httpx"

	"hiops/internal/delivery/wire"
	"hiops/internal/environment/filestore"
	"hiops/internal/environment/ociregistry"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/objectstore"
	"hiops/internal/openapi"
	"hiops/internal/outbound"
)

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(EnvIntegrationWriteRequest{}, schemas)
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "environment_integration_requests",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"PUT /system/integrations/{kind}":                 {RequestSchema: "EnvIntegrationWriteRequest"},
			"PUT /environments/{project}/integrations/{kind}": {RequestSchema: "EnvIntegrationWriteRequest"},
		},
	})
}

const (
	IntegrationScopePlatform = "platform"

	IntegrationKindObjectStore         = "object_store"
	IntegrationKindSoftwareObjectStore = "software_object_store"
	IntegrationKindOCIRegistry         = "oci_registry"
	IntegrationKindDeliveryStorage     = "delivery_storage"
	IntegrationKindUpstreamDefaults    = "upstream_defaults"
)

// EnvIntegrationsSchema creates the control-plane connection configuration table
// storing platform-wide defaults (scope='platform') and per-environment overrides
// (scope='<project_id>') with encrypted credentials and live test results (Migration v133, P4-13).
const EnvIntegrationsSchema = `
CREATE TABLE IF NOT EXISTS env_integrations (
 scope text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('object_store','software_object_store','oci_registry','delivery_storage','upstream_defaults')),
 enabled boolean NOT NULL DEFAULT true,
 config jsonb NOT NULL DEFAULT '{}'::jsonb,
 secret_enc bytea,
 last_test_status text NOT NULL DEFAULT 'untested' CHECK (last_test_status IN ('untested','passed','failed')),
 last_test_message text NOT NULL DEFAULT '',
 last_tested_at timestamptz,
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (scope, kind)
);
CREATE INDEX IF NOT EXISTS env_integrations_kind_idx ON env_integrations(kind, scope);
`

var (
	integrationKindsOrdered = []string{
		IntegrationKindObjectStore,
		IntegrationKindSoftwareObjectStore,
		IntegrationKindOCIRegistry,
		IntegrationKindDeliveryStorage,
		IntegrationKindUpstreamDefaults,
		IntegrationKindK8sCluster,
	}
	integrationKindNames = map[string]string{
		IntegrationKindObjectStore:         "默认对象存储",
		IntegrationKindSoftwareObjectStore: "软件仓库对象存储",
		IntegrationKindOCIRegistry:         "默认镜像仓库",
		IntegrationKindDeliveryStorage:     "交付存储与扫描设置",
		IntegrationKindUpstreamDefaults:    "默认上游服务模板",
		IntegrationKindK8sCluster:          "Kubernetes 集群",
	}
	integrationRegionRe        = regexp.MustCompile(`^[A-Za-z0-9-]{0,64}$`)
	integrationAliasRe         = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	safeOCIRegistryProbeHTTPRe = regexp.MustCompile(`^镜像仓库(认证|连通性测试)失败（HTTP ([0-9]{3})）$`)
)

// envValidationError carries a safe, public Chinese business validation message
// and optional field path without forwarding wrapped lower-layer diagnostics.
type envValidationError struct {
	field   string
	message string
}

func (e *envValidationError) Error() string { return e.message }

func newEnvValidationError(field, message string) error {
	return &envValidationError{field: field, message: message}
}

func safeEnvValidationMessage(err error, fallback string) string {
	var ve *envValidationError
	if errors.As(err, &ve) && ve.message != "" {
		return ve.message
	}
	return fallback
}

// integrationProbeError carries a safe, public Chinese probe failure summary
// without exposing network, TLS, storage, provider, or driver diagnostics.
type integrationProbeError struct {
	message string
}

func (e *integrationProbeError) Error() string { return e.message }

func newIntegrationProbeError(message string) error {
	return &integrationProbeError{message: message}
}

func safeIntegrationProbeMessage(kind string, err error) string {
	var pe *integrationProbeError
	if errors.As(err, &pe) && pe.message != "" {
		return pe.message
	}
	if errors.Is(err, outbound.ErrDenied) {
		return "连接被出站安全策略拒绝，请核对平台白名单"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "连接测试超时，请检查目标地址与网络连通性"
	}
	switch kind {
	case IntegrationKindObjectStore, IntegrationKindSoftwareObjectStore:
		if errors.Is(err, objectstore.ErrStoreConfiguration) {
			return "对象存储配置不完整或地址无效"
		}
		return "对象存储连接测试失败，请核对端点地址、存储桶、访问凭据和网络"
	case IntegrationKindOCIRegistry:
		return "镜像仓库连接测试失败，请核对仓库地址、认证凭据、证书和网络"
	case IntegrationKindDeliveryStorage:
		return "交付存储连接测试失败，请核对存储配置与网络"
	case IntegrationKindUpstreamDefaults:
		return "上游服务连接测试失败，请核对服务地址、证书和网络"
	case IntegrationKindK8sCluster:
		return "无法连接 Kubernetes API Server，请核对地址、证书和网络"
	default:
		return "连接测试失败，请核对集成配置和网络"
	}
}

func integrationSecretOwner(scope, kind string) string {
	return "integration/" + scope + "/" + kind
}

func validIntegrationKind(kind string) bool {
	_, ok := integrationKindNames[kind]
	return ok
}

// IntegrationView is the sanitized API representation of one stored connection.
// Secrets are never returned; only HasCredentials indicates presence.
type IntegrationList struct {
	Scope string            `json:"scope"`
	Items []IntegrationView `json:"items"`
}

type IntegrationTestResult struct {
	OK          bool      `json:"ok"`
	Scope       string    `json:"scope"`
	Kind        string    `json:"kind"`
	Status      string    `json:"status"`
	StatusLabel string    `json:"statusLabel"`
	TestStatus  string    `json:"testStatus"`
	Message     string    `json:"message"`
	TestedAt    time.Time `json:"testedAt"`
	LatencyMS   int64     `json:"latencyMs"`
}

type IntegrationView struct {
	Scope           string         `json:"scope"`
	Kind            string         `json:"kind"`
	Name            string         `json:"name"`
	Configured      bool           `json:"configured"`
	Enabled         bool           `json:"enabled"`
	Status          string         `json:"status"`
	StatusLabel     string         `json:"statusLabel"`
	Source          string         `json:"source"`
	Config          map[string]any `json:"config"`
	HasCredentials  bool           `json:"hasCredentials"`
	LastTestStatus  string         `json:"lastTestStatus"`
	LastTestMessage string         `json:"lastTestMessage,omitempty"`
	LastTestedAt    *time.Time     `json:"lastTestedAt,omitempty"`
	UpdatedBy       string         `json:"updatedBy,omitempty"`
	UpdatedAt       *time.Time     `json:"updatedAt,omitempty"`
}

type integrationRow struct {
	scope           string
	kind            string
	enabled         bool
	configRaw       []byte
	secretEnc       []byte
	lastTestStatus  string
	lastTestMessage string
	lastTestedAt    sql.NullTime
	updatedBy       string
	updatedAt       time.Time
}

// EnvIntegrationWriteRequest is the request payload for PUT /api/v1/system/integrations/{kind}
// and PUT /api/v1/environments/{project}/integrations/{kind}.
type EnvIntegrationWriteRequest struct {
	Enabled     *bool          `json:"enabled,omitempty" label:"是否启用"`
	Config      map[string]any `json:"config,omitempty" label:"集成连接配置"`
	Credentials map[string]any `json:"credentials,omitempty" label:"集成认证凭据" writeOnly:"true"`
}

type objectStoreIntegrationConfig struct {
	Endpoint         string   `json:"endpoint"`
	Bucket           string   `json:"bucket"`
	Region           string   `json:"region,omitempty"`
	SignatureVersion string   `json:"signatureVersion"`
	Sources          []string `json:"sources,omitempty"`
}

type objectStoreIntegrationSecret struct {
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
}

type deliveryStorageIntegrationConfig struct {
	SourceBucket         string `json:"sourceBucket,omitempty"`
	TemplateTargetDir    string `json:"templateTargetDir,omitempty"`
	TemplateTargetBucket string `json:"templateTargetBucket,omitempty"`
	ParameterSourceID    string `json:"parameterSourceId,omitempty"`
	ImportPathKeyword    string `json:"importPathKeyword,omitempty"`
	ImportDayCount       int    `json:"importDayCount,omitempty"`
}

type upstreamDefaultItem struct {
	Alias           string `json:"alias"`
	Name            string `json:"name,omitempty"`
	BaseURL         string `json:"baseUrl"`
	TimeoutMs       int    `json:"timeoutMs,omitempty"`
	HealthCheckPath string `json:"healthCheckPath,omitempty"`
	Description     string `json:"description,omitempty"`
	Enabled         bool   `json:"enabled"`
}

type upstreamDefaultsIntegrationConfig struct {
	Items []upstreamDefaultItem `json:"items"`
}

func computeIntegrationStatus(configured, enabled bool, lastTestStatus string) (string, string) {
	if !configured || !enabled {
		return "unconfigured", "未配置"
	}
	switch lastTestStatus {
	case "passed":
		return "configured_tested", "已配置并测试通过"
	case "failed":
		return "test_failed", "测试失败"
	default:
		return "configured_untested", "已配置未测试"
	}
}

func sealFileStore(ctx context.Context, scope string, cfg filestore.FileStoreConfig, c filestore.FileStoreCredentials, key string) ([]byte, []byte, error) {
	config := map[string]any{"endpoint": cfg.Endpoint, "bucket": cfg.Bucket, "region": cfg.Region, "signatureVersion": cfg.SignatureVersion}
	credentials := map[string]any{"accessKey": c.AccessKey, "secretKey": c.SecretKey}
	return validateObjectStoreIntegration(ctx, scope, filestore.Kind, true, config, credentials, nil, nil, false, key)
}

func (s *Service) registerIntegrationCRUD(m *http.ServeMux) {
	api := filestore.API{DB: s.controlDB(), IAM: s.IAM, Key: s.credentialKey, Seal: sealFileStore}
	api.Register(func(spec httpx.RouteSpec, h http.HandlerFunc) { s.registerDeclared(m, spec, h) })

	// Platform-level default integrations (系统管理 › 集成配置).
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/integrations", Response: IntegrationList{}, Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "查询平台级默认集成配置列表"}, s.listPlatformIntegrations)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/integrations/{kind}", Response: IntegrationView{}, Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "查询指定类型的平台级默认集成配置"}, s.getPlatformIntegration)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/system/integrations/{kind}", Response: IntegrationView{}, Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "保存指定类型的平台级默认集成配置", Request: EnvIntegrationWriteRequest{}}, s.putPlatformIntegration)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/system/integrations/{kind}", Response: struct {
		Deleted bool   `json:"deleted"`
		Scope   string `json:"scope"`
		Kind    string `json:"kind"`
	}{}, Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "删除指定类型的平台级默认集成配置"}, s.deletePlatformIntegration)
	s.registerDeclared(m, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: "/system/integrations/{kind}/test", Response: IntegrationTestResult{}, Permission: perm.PermSystemIntegrationWrite, Scope: httpx.ScopePlatform, Summary: "测试已保存的平台级默认集成连接"}, s.testPlatformIntegration)

	// Per-environment integration overrides (环境管理 › 资源).
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/integrations", Response: IntegrationList{}, Permission: perm.PermEnvSettingsRead, PlatformPermission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询当前环境的集成配置列表"}, s.listEnvIntegrations)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/environments/{project}/integrations/{kind}", Response: IntegrationView{}, Permission: perm.PermEnvSettingsRead, PlatformPermission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "查询当前环境指定类型的集成配置"}, s.getEnvIntegration)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/environments/{project}/integrations/{kind}", Response: IntegrationView{}, Permission: perm.PermEnvSettingsWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "保存当前环境指定类型的集成配置", Request: EnvIntegrationWriteRequest{}}, s.putEnvIntegration)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/environments/{project}/integrations/{kind}", Response: struct {
		Deleted bool   `json:"deleted"`
		Scope   string `json:"scope"`
		Kind    string `json:"kind"`
	}{}, Permission: perm.PermEnvSettingsWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "删除当前环境指定类型的集成配置"}, s.deleteEnvIntegration)
	s.registerDeclared(m, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: "/environments/{project}/integrations/{kind}/test", Response: IntegrationTestResult{}, Permission: perm.PermEnvSettingsWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Summary: "测试当前环境已保存的集成连接"}, s.testEnvIntegration)
}

func (s *Service) credentialKey() string {
	if s.RootDeliveryOptions != nil {
		if k := strings.TrimSpace(s.RootDeliveryOptions().CredentialKey); k != "" {
			return k
		}
	}
	return strings.TrimSpace(s.Delivery.CredentialKey)
}

// IntegrationQuerier is satisfied by both *sql.DB and *sql.Tx so live resolvers
// can run inside an active transaction without acquiring a second pool connection.
type IntegrationQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func isNilIntegrationQuerier(q IntegrationQuerier) bool {
	if q == nil {
		return true
	}
	switch v := q.(type) {
	case *sql.DB:
		return v == nil
	case *sql.Tx:
		return v == nil
	default:
		return false
	}
}

func loadIntegrationRow(ctx context.Context, q IntegrationQuerier, scope, kind string) (integrationRow, bool, error) {
	if isNilIntegrationQuerier(q) {
		return integrationRow{}, false, nil
	}
	// When running inside a transaction, check table existence with to_regclass first
	// so minimal unit-test schemas without v133 never abort the caller's transaction.
	if _, inTx := q.(*sql.Tx); inTx {
		var reg sql.NullString
		if err := q.QueryRowContext(ctx, `SELECT to_regclass('env_integrations')`).Scan(&reg); err != nil || !reg.Valid {
			return integrationRow{}, false, nil
		}
	}
	var row integrationRow
	err := q.QueryRowContext(ctx, `SELECT scope, kind, enabled, config, secret_enc, last_test_status, last_test_message, last_tested_at, updated_by, updated_at
FROM env_integrations WHERE scope=$1 AND kind=$2`, scope, kind).Scan(
		&row.scope, &row.kind, &row.enabled, &row.configRaw, &row.secretEnc,
		&row.lastTestStatus, &row.lastTestMessage, &row.lastTestedAt, &row.updatedBy, &row.updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return integrationRow{}, false, nil
	}
	if err != nil {
		return integrationRow{}, false, err
	}
	return row, true, nil
}

func loadIntegrationWithFallback(ctx context.Context, q IntegrationQuerier, scope, kind string) (integrationRow, string, bool, error) {
	if isNilIntegrationQuerier(q) {
		return integrationRow{}, "", false, nil
	}
	if scope != "" && scope != IntegrationScopePlatform {
		row, ok, err := loadIntegrationRow(ctx, q, scope, kind)
		if err != nil {
			return integrationRow{}, "", false, err
		}
		if ok {
			return row, "environment", true, nil
		}
	}
	// Decision D1 / P5-20 #4: Kubernetes cluster integration is strictly environment-scoped (no platform fallback).
	if kind == IntegrationKindK8sCluster {
		return integrationRow{}, "unconfigured", false, nil
	}
	row, ok, err := loadIntegrationRow(ctx, q, IntegrationScopePlatform, kind)
	if err != nil {
		return integrationRow{}, "", false, err
	}
	if ok {
		return row, "platform", true, nil
	}
	return integrationRow{}, "unconfigured", false, nil
}

func rowToIntegrationView(scope, kind, source string, row integrationRow, found bool) IntegrationView {
	view := IntegrationView{
		Scope:          scope,
		Kind:           kind,
		Name:           integrationKindNames[kind],
		Source:         source,
		Config:         map[string]any{},
		LastTestStatus: "untested",
	}
	if !found {
		view.Status, view.StatusLabel = computeIntegrationStatus(false, false, "untested")
		return view
	}
	var cfg map[string]any
	if len(row.configRaw) > 0 {
		_ = json.Unmarshal(row.configRaw, &cfg)
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	view.Configured = row.enabled && integrationConfigNonEmpty(kind, row.configRaw)
	view.Enabled = row.enabled
	view.Config = cfg
	view.HasCredentials = len(row.secretEnc) > 0
	view.LastTestStatus = row.lastTestStatus
	view.LastTestMessage = row.lastTestMessage
	if row.lastTestedAt.Valid {
		t := row.lastTestedAt.Time.UTC()
		view.LastTestedAt = &t
	}
	view.UpdatedBy = row.updatedBy
	if !row.updatedAt.IsZero() {
		t := row.updatedAt.UTC()
		view.UpdatedAt = &t
	}
	view.Status, view.StatusLabel = computeIntegrationStatus(view.Configured, view.Enabled, view.LastTestStatus)
	return view
}

// K8sClusterConfigured checks only the public configuration of an enabled
// environment integration. Neither credentials nor a live probe are needed.
func K8sClusterConfigured(raw []byte) bool {
	var c K8sClusterConfig
	return json.Unmarshal(raw, &c) == nil && strings.TrimSpace(c.APIServer) != ""
}

func integrationConfigNonEmpty(kind string, raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	switch kind {
	case IntegrationKindObjectStore, IntegrationKindSoftwareObjectStore:
		var c objectStoreIntegrationConfig
		return json.Unmarshal(raw, &c) == nil && strings.TrimSpace(c.Endpoint) != "" && strings.TrimSpace(c.Bucket) != ""
	case IntegrationKindOCIRegistry:
		var c EnvRegistryConfiguration
		return json.Unmarshal(raw, &c) == nil && strings.TrimSpace(c.URL) != ""
	case IntegrationKindDeliveryStorage:
		var c deliveryStorageIntegrationConfig
		return json.Unmarshal(raw, &c) == nil && (c.SourceBucket != "" || c.TemplateTargetDir != "" || c.TemplateTargetBucket != "" || c.ParameterSourceID != "" || c.ImportPathKeyword != "" || c.ImportDayCount > 0)
	case IntegrationKindUpstreamDefaults:
		var c upstreamDefaultsIntegrationConfig
		if json.Unmarshal(raw, &c) != nil {
			return false
		}
		for _, item := range c.Items {
			if item.Enabled && strings.TrimSpace(item.Alias) != "" && strings.TrimSpace(item.BaseURL) != "" {
				return true
			}
		}
		return false
	case IntegrationKindK8sCluster:
		return K8sClusterConfigured(raw)
	default:
		return false
	}
}

func (s *Service) listPlatformIntegrations(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	s.serveIntegrationList(w, r, IntegrationScopePlatform)
}

func (s *Service) getPlatformIntegration(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	s.serveIntegrationGet(w, r, IntegrationScopePlatform, r.PathValue("kind"))
}

func (s *Service) putPlatformIntegration(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	s.serveIntegrationPut(w, r, actor, IntegrationScopePlatform, r.PathValue("kind"))
}

func (s *Service) deletePlatformIntegration(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	s.serveIntegrationDelete(w, r, actor, IntegrationScopePlatform, r.PathValue("kind"))
}

func (s *Service) testPlatformIntegration(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	s.serveIntegrationTest(w, r, actor, IntegrationScopePlatform, r.PathValue("kind"))
}

func (s *Service) listEnvIntegrations(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	project := strings.TrimSpace(r.PathValue("project"))
	if !s.projectExists(r.Context(), project) {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	s.serveIntegrationList(w, r, project)
}

func (s *Service) getEnvIntegration(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	project := strings.TrimSpace(r.PathValue("project"))
	if !s.projectExists(r.Context(), project) {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	s.serveIntegrationGet(w, r, project, r.PathValue("kind"))
}

func (s *Service) putEnvIntegration(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.PathValue("project"))
	if !s.projectExists(r.Context(), project) {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	s.serveIntegrationPut(w, r, actor, project, r.PathValue("kind"))
}

func (s *Service) deleteEnvIntegration(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.PathValue("project"))
	if !s.projectExists(r.Context(), project) {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	s.serveIntegrationDelete(w, r, actor, project, r.PathValue("kind"))
}

func (s *Service) testEnvIntegration(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.PathValue("project"))
	if !s.projectExists(r.Context(), project) {
		httpx.Fail(w, 404, "环境不存在")
		return
	}
	s.serveIntegrationTest(w, r, actor, project, r.PathValue("kind"))
}

func (s *Service) projectExists(ctx context.Context, project string) bool {
	if project == "" {
		return false
	}
	var ok bool
	_ = s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)`, project).Scan(&ok)
	return ok
}

func (s *Service) serveIntegrationList(w http.ResponseWriter, r *http.Request, scope string) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	items := make([]IntegrationView, 0, len(integrationKindsOrdered))
	for _, kind := range integrationKindsOrdered {
		if scope == IntegrationScopePlatform && kind == IntegrationKindK8sCluster {
			continue
		}
		row, source, found, err := loadIntegrationWithFallback(ctx, s.DB, scope, kind)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, rowToIntegrationView(scope, kind, source, row, found))
	}
	httpx.WriteJSON(w, 200, map[string]any{"scope": scope, "items": items})
}

func (s *Service) serveIntegrationGet(w http.ResponseWriter, r *http.Request, scope, kind string) {
	w.Header().Set("Cache-Control", "no-store")
	if !validIntegrationKind(kind) || (scope == IntegrationScopePlatform && kind == IntegrationKindK8sCluster) {
		httpx.Fail(w, 404, "不支持的集成配置类型")
		return
	}
	row, source, found, err := loadIntegrationWithFallback(r.Context(), s.DB, scope, kind)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, rowToIntegrationView(scope, kind, source, row, found))
}

func (s *Service) serveIntegrationPut(w http.ResponseWriter, r *http.Request, actor httpx.Actor, scope, kind string) {
	w.Header().Set("Cache-Control", "no-store")
	if !validIntegrationKind(kind) {
		httpx.Fail(w, 404, "不支持的集成配置类型")
		return
	}
	if scope == IntegrationScopePlatform && kind == IntegrationKindK8sCluster {
		httpx.Fail(w, 422, "容器集群只按环境登记，不支持平台级配置")
		return
	}
	var in EnvIntegrationWriteRequest
	if !httpx.DecodeLimit(w, r, &in, 128<<10) {
		return
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	ctx := r.Context()
	credKey := s.credentialKey()

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()

	existing, hasExisting, err := loadIntegrationRow(ctx, tx, scope, kind)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	cleanConfigJSON, sealedSecret, err := validateAndSealIntegration(ctx, scope, kind, enabled, in.Config, in.Credentials, existing.configRaw, existing.secretEnc, hasExisting, credKey)
	if err != nil {
		var ve *envValidationError
		if errors.As(err, &ve) && ve.message != "" {
			if ve.field != "" {
				httpx.FailField(w, ve.field, ve.message)
			} else {
				httpx.Fail(w, http.StatusUnprocessableEntity, ve.message)
			}
			return
		}
		httpx.InternalError(w, err)
		return
	}
	var saved integrationRow
	err = tx.QueryRowContext(ctx, `INSERT INTO env_integrations(scope, kind, enabled, config, secret_enc, last_test_status, last_test_message, last_tested_at, updated_by, updated_at)
VALUES($1, $2, $3, $4::jsonb, $5, 'untested', '', NULL, $6, now())
ON CONFLICT (scope, kind) DO UPDATE SET
 enabled=excluded.enabled,
 config=excluded.config,
 secret_enc=excluded.secret_enc,
 last_test_status='untested',
 last_test_message='',
 last_tested_at=NULL,
 updated_by=excluded.updated_by,
 updated_at=now()
RETURNING scope, kind, enabled, config, secret_enc, last_test_status, last_test_message, last_tested_at, updated_by, updated_at`,
		scope, kind, enabled, string(cleanConfigJSON), nullableRegistryCiphertext(sealedSecret), actor.ID,
	).Scan(&saved.scope, &saved.kind, &saved.enabled, &saved.configRaw, &saved.secretEnc,
		&saved.lastTestStatus, &saved.lastTestMessage, &saved.lastTestedAt, &saved.updatedBy, &saved.updatedAt)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}

	if err := recordIntegrationAuditTx(ctx, tx, actor, scope, kind, "update", map[string]any{
		"scope":          scope,
		"kind":           kind,
		"enabled":        enabled,
		"hasCredentials": len(sealedSecret) > 0,
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	source := "platform"
	if scope != IntegrationScopePlatform {
		source = "environment"
	}
	httpx.WriteJSON(w, 200, rowToIntegrationView(scope, kind, source, saved, true))
}

func (s *Service) serveIntegrationDelete(w http.ResponseWriter, r *http.Request, actor httpx.Actor, scope, kind string) {
	w.Header().Set("Cache-Control", "no-store")
	if !validIntegrationKind(kind) || (scope == IntegrationScopePlatform && kind == IntegrationKindK8sCluster) {
		httpx.Fail(w, 404, "不支持的集成配置类型")
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM env_integrations WHERE scope=$1 AND kind=$2`, scope, kind); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := recordIntegrationAuditTx(ctx, tx, actor, scope, kind, "delete", map[string]any{
		"scope": scope,
		"kind":  kind,
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"deleted": true, "scope": scope, "kind": kind})
}

func (s *Service) serveIntegrationTest(w http.ResponseWriter, r *http.Request, actor httpx.Actor, scope, kind string) {
	w.Header().Set("Cache-Control", "no-store")
	if !validIntegrationKind(kind) || (scope == IntegrationScopePlatform && kind == IntegrationKindK8sCluster) {
		httpx.Fail(w, 404, "不支持的集成配置类型")
		return
	}
	ctx := r.Context()
	row, found, err := loadIntegrationRow(ctx, s.DB, scope, kind)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !found || !row.enabled || !integrationConfigNonEmpty(kind, row.configRaw) {
		httpx.Fail(w, 422, "该集成尚未配置或未启用，无法执行连接测试")
		return
	}

	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	start := time.Now()
	probeErr := s.runIntegrationProbe(probeCtx, row)
	latencyMs := time.Since(start).Milliseconds()

	testStatus := "passed"
	testMsg := "连接测试通过"
	if probeErr != nil {
		reqID := httpx.SetRequestID(w.Header(), w.Header())
		log.Printf("integration probe failed id=%s scope=%s kind=%s type=%T", reqID, scope, kind, probeErr)
		testStatus = "failed"
		testMsg = safeIntegrationProbeMessage(kind, probeErr)
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var testedAt time.Time
	if err := tx.QueryRowContext(ctx, `UPDATE env_integrations
SET last_test_status=$3, last_test_message=$4, last_tested_at=now()
WHERE scope=$1 AND kind=$2
RETURNING last_tested_at`, scope, kind, testStatus, testMsg).Scan(&testedAt); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := recordIntegrationAuditTx(ctx, tx, actor, scope, kind, "test", map[string]any{
		"scope":     scope,
		"kind":      kind,
		"result":    testStatus,
		"message":   testMsg,
		"latencyMs": latencyMs,
	}); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	status, label := computeIntegrationStatus(true, true, testStatus)
	httpx.WriteJSON(w, 200, map[string]any{
		"ok":          probeErr == nil,
		"scope":       scope,
		"kind":        kind,
		"status":      status,
		"statusLabel": label,
		"testStatus":  testStatus,
		"message":     testMsg,
		"testedAt":    testedAt.UTC(),
		"latencyMs":   latencyMs,
	})
}

func recordIntegrationAuditTx(ctx context.Context, tx *sql.Tx, actor httpx.Actor, scope, kind, op string, detail map[string]any) error {
	if scope == IntegrationScopePlatform {
		return auditpkg.RecordPlatform(ctx, tx, auditpkg.Event{
			ActorType:    "user",
			ActorID:      actor.ID,
			ActorName:    actor.Username,
			Action:       "system.integration." + op,
			ResourceType: "integration",
			ResourceID:   kind,
			Outcome:      "success",
			Detail:       detail,
		})
	}
	return auditpkg.RecordEnv(ctx, tx, auditpkg.Event{
		ProjectID:    scope,
		ActorType:    "user",
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       "env.integration." + op,
		ResourceType: "integration",
		ResourceID:   scope + "/" + kind,
		Outcome:      "success",
		Detail:       detail,
	})
}

func validateAndSealIntegration(
	ctx context.Context,
	scope, kind string,
	enabled bool,
	rawConfig, rawCreds map[string]any,
	existingConfig, existingSecret []byte,
	hasExisting bool,
	credKey string,
) ([]byte, []byte, error) {
	if rawConfig == nil {
		rawConfig = map[string]any{}
	}
	// Reject any secret fields passed inside plaintext config JSON.
	for _, forbidden := range []string{"accessKey", "secretKey", "password", "token", "secret"} {
		if v, ok := rawConfig[forbidden]; ok && strings.TrimSpace(fmt.Sprint(v)) != "" {
			return nil, nil, newEnvValidationError("config."+forbidden, fmt.Sprintf("凭据字段 %s 必须通过 credentials 提交，不能写入 config", forbidden))
		}
	}

	switch kind {
	case IntegrationKindObjectStore, IntegrationKindSoftwareObjectStore:
		return validateObjectStoreIntegration(ctx, scope, kind, enabled, rawConfig, rawCreds, existingConfig, existingSecret, hasExisting, credKey)
	case IntegrationKindOCIRegistry:
		return validateOCIRegistryIntegration(ctx, scope, kind, enabled, rawConfig, rawCreds, existingConfig, existingSecret, hasExisting, credKey)
	case IntegrationKindDeliveryStorage:
		return validateDeliveryStorageIntegration(rawConfig)
	case IntegrationKindUpstreamDefaults:
		return validateUpstreamDefaultsIntegration(ctx, scope, rawConfig)
	case IntegrationKindK8sCluster:
		return validateK8sClusterIntegration(ctx, scope, kind, enabled, rawConfig, rawCreds, existingConfig, existingSecret, hasExisting, credKey)
	default:
		return nil, nil, newEnvValidationError("", "不支持的集成配置类型")
	}
}

func validateBucketName(bucket string) bool {
	if bucket == "" || len(bucket) > 128 || bucket == "." || bucket == ".." {
		return false
	}
	return !strings.ContainsAny(bucket, "/\\\r\n\x00 ")
}

func validateObjectStoreIntegration(
	ctx context.Context,
	scope, kind string,
	enabled bool,
	rawConfig, rawCreds map[string]any,
	existingConfig, existingSecret []byte,
	hasExisting bool,
	credKey string,
) ([]byte, []byte, error) {
	for _, key := range []string{"cachePath", "cache_path", "cacheDir", "cache_dir"} {
		v, ok := rawConfig[key]
		if !ok || v == nil {
			continue
		}
		if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
			continue
		}
		return nil, nil, newEnvValidationError("config", "本地缓存目录由平台按数据目录自动推导，不允许手工指定")
	}
	b, err := json.Marshal(rawConfig)
	if err != nil {
		return nil, nil, newEnvValidationError("config", "对象存储配置格式无效")
	}
	var cfg objectStoreIntegrationConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, nil, newEnvValidationError("config", "对象存储配置格式无效")
	}
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	cfg.Bucket = strings.TrimSpace(cfg.Bucket)
	cfg.Region = strings.TrimSpace(cfg.Region)
	cfg.SignatureVersion = strings.ToLower(strings.TrimSpace(cfg.SignatureVersion))
	if cfg.SignatureVersion == "" {
		cfg.SignatureVersion = objectstore.SignatureV4
	}
	if cfg.SignatureVersion != objectstore.SignatureV2 && cfg.SignatureVersion != objectstore.SignatureV4 {
		return nil, nil, newEnvValidationError("config.signatureVersion", "对象存储签名版本仅支持 v4 或 v2")
	}
	if !integrationRegionRe.MatchString(cfg.Region) {
		return nil, nil, newEnvValidationError("config.region", "对象存储区域格式无效")
	}
	if kind == IntegrationKindSoftwareObjectStore && len(cfg.Sources) > 0 {
		cleaned := make([]string, 0, len(cfg.Sources))
		seen := map[string]bool{}
		for _, src := range cfg.Sources {
			src = strings.TrimSpace(src)
			if src == "" || seen[src] {
				continue
			}
			if len(src) > 64 || strings.ContainsAny(src, "/\\\r\n\x00") {
				return nil, nil, newEnvValidationError("config.sources", "软件仓库来源名称无效")
			}
			seen[src] = true
			cleaned = append(cleaned, src)
		}
		cfg.Sources = cleaned
	} else {
		cfg.Sources = nil
	}

	if enabled || cfg.Endpoint != "" || cfg.Bucket != "" {
		u, err := url.Parse(cfg.Endpoint)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
			return nil, nil, newEnvValidationError("config.endpoint", "对象存储端点地址无效（须为 http 或 https 地址）")
		}
		purpose := outbound.Purpose{Name: "object-store", PlatformPurpose: "object_store"}
		if scope == IntegrationScopePlatform || kind == filestore.Kind {
			// Platform-level registration itself becomes the trusted infrastructure endpoint
			// (always-denied metadata addresses are still refused).
			purpose.Registered = []string{cfg.Endpoint}
		}
		if err := outbound.CheckPurposeURLForSave(ctx, nil, purpose, cfg.Endpoint); err != nil {
			return nil, nil, newEnvValidationError("config.endpoint", "对象存储端点未通过出站安全策略校验，请核对端点地址与平台白名单")
		}
		if !validateBucketName(cfg.Bucket) {
			return nil, nil, newEnvValidationError("config.bucket", "对象存储默认桶名称无效")
		}
	}

	var sealed []byte
	if rawCreds != nil {
		cb, _ := json.Marshal(rawCreds)
		var sec objectStoreIntegrationSecret
		if err := json.Unmarshal(cb, &sec); err != nil {
			return nil, nil, newEnvValidationError("credentials", "对象存储凭据格式无效")
		}
		sec.AccessKey = strings.TrimSpace(sec.AccessKey)
		sec.SecretKey = strings.TrimSpace(sec.SecretKey)
		if sec.AccessKey == "" || sec.SecretKey == "" || len(sec.AccessKey) > 512 || len(sec.SecretKey) > 512 ||
			strings.ContainsAny(sec.AccessKey+sec.SecretKey, "\r\n\x00") {
			return nil, nil, newEnvValidationError("credentials", "对象存储访问密钥（accessKey 与 secretKey）不能为空且格式须有效")
		}
		plain, err := json.Marshal(sec)
		if err != nil {
			return nil, nil, err
		}
		sealed, err = keyring.SealCredential(credKey, integrationSecretOwner(scope, kind), string(plain))
		if err != nil {
			return nil, nil, newEnvValidationError("", "凭据加密密钥未配置，无法保存对象存储凭据")
		}
	} else if hasExisting && len(existingSecret) > 0 {
		var oldCfg objectStoreIntegrationConfig
		_ = json.Unmarshal(existingConfig, &oldCfg)
		if strings.TrimRight(strings.TrimSpace(oldCfg.Endpoint), "/") != strings.TrimRight(cfg.Endpoint, "/") {
			return nil, nil, newEnvValidationError("credentials", "修改对象存储端点地址后，必须重新填写访问凭据")
		}
		sealed = existingSecret
	} else if enabled {
		return nil, nil, newEnvValidationError("credentials", "启用对象存储时必须提供 accessKey 与 secretKey")
	}

	outJSON, err := json.Marshal(cfg)
	return outJSON, sealed, err
}

func validateOCIRegistryIntegration(
	ctx context.Context,
	scope, kind string,
	enabled bool,
	rawConfig, rawCreds map[string]any,
	existingConfig, existingSecret []byte,
	hasExisting bool,
	credKey string,
) ([]byte, []byte, error) {
	b, err := json.Marshal(rawConfig)
	if err != nil {
		return nil, nil, newEnvValidationError("config", "镜像仓库配置格式无效")
	}
	var cfg EnvRegistryConfiguration
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, nil, newEnvValidationError("config", "镜像仓库配置格式无效")
	}
	cfg.CACertPEM = strings.TrimSpace(cfg.CACertPEM)
	if err := ociregistry.ValidateRegistryCACert(cfg.CACertPEM); err != nil {
		return nil, nil, newEnvValidationError("config.caCertPem", safeRegistryCACertError(cfg.CACertPEM))
	}
	if cfg.Mode == "" {
		cfg.Mode = "anonymous"
	}
	if enabled || strings.TrimSpace(cfg.URL) != "" {
		target, err := ociregistry.NormalizeRegistryTargetWithOptions(cfg.URL, cfg.Namespace, cfg.AllowInsecureHTTP)
		if err != nil {
			return nil, nil, newEnvValidationError("config.url", safeRegistryTargetError(cfg.URL, cfg.Namespace, cfg.AllowInsecureHTTP))
		}
		realm, err := ociregistry.NormalizeRegistryRealmWithOptions(cfg.TokenRealm, cfg.AllowInsecureHTTP)
		if err != nil {
			return nil, nil, newEnvValidationError("config.tokenRealm", "镜像仓库固定令牌地址无效")
		}
		purpose := outbound.Purpose{Name: "oci-registry", PlatformPurpose: "oci_registry"}
		if scope == IntegrationScopePlatform {
			purpose.Registered = []string{target.URL, realm}
		}
		if err := outbound.CheckPurposeURLForSave(ctx, nil, purpose, target.URL); err != nil {
			return nil, nil, newEnvValidationError("config.url", "镜像仓库地址未通过出站安全策略校验，请核对地址与平台白名单")
		}
		if realm != "" {
			if err := outbound.CheckPurposeURLForSave(ctx, nil, purpose, realm); err != nil {
				return nil, nil, newEnvValidationError("config.tokenRealm", "令牌地址未通过出站安全策略校验，请核对地址与平台白名单")
			}
		}
		cfg.URL, cfg.Namespace, cfg.TokenRealm = target.URL, target.Namespace, realm
		switch cfg.Mode {
		case "anonymous", "basic", "bearer", recordformat.V1().Reference.RegistryMode:
		default:
			return nil, nil, newEnvValidationError("config.mode", "请选择有效的仓库认证方式（anonymous/basic/bearer）")
		}
	}

	var sealed []byte
	if cfg.Mode == "anonymous" {
		sealed = nil
	} else if rawCreds != nil {
		cb, _ := json.Marshal(rawCreds)
		var sec EnvRegistryCredentialsInput
		if err := json.Unmarshal(cb, &sec); err != nil {
			return nil, nil, newEnvValidationError("credentials", "镜像仓库凭据格式无效")
		}
		wireStr, err := RegistryCredentialsWire(cfg, sec)
		if err != nil {
			return nil, nil, newEnvValidationError("credentials", safeEnvValidationMessage(err, "镜像仓库凭据无效"))
		}
		sealed, err = keyring.SealCredential(credKey, integrationSecretOwner(scope, kind), wireStr)
		if err != nil {
			return nil, nil, newEnvValidationError("", "凭据加密密钥未配置，无法保存镜像仓库凭据")
		}
	} else if hasExisting && len(existingSecret) > 0 {
		var oldCfg EnvRegistryConfiguration
		_ = json.Unmarshal(existingConfig, &oldCfg)
		if strings.TrimRight(strings.TrimSpace(oldCfg.URL), "/") != strings.TrimRight(cfg.URL, "/") ||
			strings.TrimRight(strings.TrimSpace(oldCfg.TokenRealm), "/") != strings.TrimRight(cfg.TokenRealm, "/") ||
			strings.TrimSpace(oldCfg.Mode) != cfg.Mode {
			return nil, nil, newEnvValidationError("credentials", "修改镜像仓库地址、令牌地址或认证方式后，必须重新填写认证凭据")
		}
		sealed = existingSecret
	} else if enabled {
		return nil, nil, newEnvValidationError("credentials", "非匿名镜像仓库必须提供认证凭据")
	}

	outJSON, err := json.Marshal(cfg)
	return outJSON, sealed, err
}

func validateDeliveryStorageIntegration(rawConfig map[string]any) ([]byte, []byte, error) {
	b, err := json.Marshal(rawConfig)
	if err != nil {
		return nil, nil, newEnvValidationError("config", "交付存储配置格式无效")
	}
	var cfg deliveryStorageIntegrationConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, nil, newEnvValidationError("config", "交付存储配置格式无效")
	}
	cfg.SourceBucket = strings.TrimSpace(cfg.SourceBucket)
	cfg.TemplateTargetDir = strings.TrimSpace(cfg.TemplateTargetDir)
	cfg.TemplateTargetBucket = strings.TrimSpace(cfg.TemplateTargetBucket)
	cfg.ParameterSourceID = strings.TrimSpace(cfg.ParameterSourceID)
	cfg.ImportPathKeyword = strings.TrimSpace(cfg.ImportPathKeyword)

	if cfg.SourceBucket != "" && !validateBucketName(cfg.SourceBucket) {
		return nil, nil, newEnvValidationError("config.sourceBucket", "齐套来源桶名称无效")
	}
	if cfg.TemplateTargetBucket != "" && !validateBucketName(cfg.TemplateTargetBucket) {
		return nil, nil, newEnvValidationError("config.templateTargetBucket", "模板目标桶名称无效")
	}
	if cfg.TemplateTargetDir != "" && (len(cfg.TemplateTargetDir) > 512 || strings.Contains(cfg.TemplateTargetDir, "..") || strings.ContainsFunc(cfg.TemplateTargetDir, unicode.IsControl)) {
		return nil, nil, newEnvValidationError("config.templateTargetDir", "模板目标目录格式无效")
	}
	if cfg.ParameterSourceID != "" && (!utf8.ValidString(cfg.ParameterSourceID) || len(cfg.ParameterSourceID) > 128 || strings.ContainsFunc(cfg.ParameterSourceID, unicode.IsControl)) {
		return nil, nil, newEnvValidationError("config.parameterSourceId", "工程参数来源标识格式无效")
	}
	if cfg.ImportPathKeyword != "" && (!utf8.ValidString(cfg.ImportPathKeyword) || len(cfg.ImportPathKeyword) > 128 || strings.ContainsFunc(cfg.ImportPathKeyword, unicode.IsControl)) {
		return nil, nil, newEnvValidationError("config.importPathKeyword", "导入工程路径关键字格式无效")
	}
	if cfg.ImportDayCount < 0 || cfg.ImportDayCount > 3650 {
		return nil, nil, newEnvValidationError("config.importDayCount", "导入工程扫描天数须在 0 至 3650 之间")
	}
	outJSON, err := json.Marshal(cfg)
	return outJSON, nil, err
}

func validateUpstreamDefaultsIntegration(ctx context.Context, scope string, rawConfig map[string]any) ([]byte, []byte, error) {
	b, err := json.Marshal(rawConfig)
	if err != nil {
		return nil, nil, newEnvValidationError("config", "上游服务模板格式无效")
	}
	var cfg upstreamDefaultsIntegrationConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, nil, newEnvValidationError("config", "上游服务模板格式无效")
	}
	if len(cfg.Items) > 200 {
		return nil, nil, newEnvValidationError("config.items", "默认上游服务模板数量不能超过 200 条")
	}
	seen := map[string]bool{}
	cleaned := make([]upstreamDefaultItem, 0, len(cfg.Items))
	for _, it := range cfg.Items {
		it.Alias = strings.TrimSpace(it.Alias)
		it.Name = strings.TrimSpace(it.Name)
		it.BaseURL = strings.TrimSpace(it.BaseURL)
		it.HealthCheckPath = strings.TrimSpace(it.HealthCheckPath)
		it.Description = strings.TrimSpace(it.Description)
		if !integrationAliasRe.MatchString(it.Alias) {
			return nil, nil, newEnvValidationError("config.items", "上游服务别名无效（仅支持字母、数字、下划线和连字符，且不超过 64 个字符）")
		}
		if seen[it.Alias] {
			return nil, nil, newEnvValidationError("config.items", fmt.Sprintf("上游服务别名 %q 重复", it.Alias))
		}
		seen[it.Alias] = true
		if it.Name == "" {
			it.Name = it.Alias
		}
		u, err := url.Parse(it.BaseURL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.Path, "..") {
			return nil, nil, newEnvValidationError("config.items", fmt.Sprintf("上游服务 %q 地址无效", it.Alias))
		}
		ip := net.ParseIP(u.Hostname())
		isLoopback := strings.EqualFold(u.Hostname(), "localhost") || (ip != nil && ip.IsLoopback())
		if scope == IntegrationScopePlatform {
			if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback) {
				return nil, nil, newEnvValidationError("config.items", fmt.Sprintf("上游服务 %q 需要固定 HTTPS 地址，平台级允许本机回环 HTTP", it.Alias))
			}
		} else if u.Scheme != "https" {
			return nil, nil, newEnvValidationError("config.items", fmt.Sprintf("环境级上游服务 %q 仅允许固定 HTTPS 地址", it.Alias))
		}
		purpose := outbound.Purpose{Name: "gateway-upstream", PlatformPurpose: "gateway_upstream"}
		if scope == IntegrationScopePlatform {
			purpose.Registered = []string{it.BaseURL}
		}
		if err := outbound.CheckPurposeURLForSave(ctx, nil, purpose, it.BaseURL); err != nil {
			return nil, nil, newEnvValidationError("config.items", fmt.Sprintf("上游服务 %q 地址未通过出站安全策略校验，请核对地址与平台白名单", it.Alias))
		}
		if it.TimeoutMs == 0 {
			it.TimeoutMs = 15000
		}
		if it.TimeoutMs < 100 || it.TimeoutMs > 300000 {
			return nil, nil, newEnvValidationError("config.items", fmt.Sprintf("上游服务 %q 超时需在 100 至 300000 毫秒之间", it.Alias))
		}
		if it.HealthCheckPath != "" && (!strings.HasPrefix(it.HealthCheckPath, "/") || strings.Contains(it.HealthCheckPath, "..") || strings.ContainsAny(it.HealthCheckPath, "\r\n\x00")) {
			return nil, nil, newEnvValidationError("config.items", fmt.Sprintf("上游服务 %q 健康检查路径无效", it.Alias))
		}
		cleaned = append(cleaned, it)
	}
	cfg.Items = cleaned
	outJSON, err := json.Marshal(cfg)
	return outJSON, nil, err
}

func classifyOCIRegistryProbeError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, outbound.ErrDenied) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch err.Error() {
	case "镜像仓库登记配置无效":
		return newIntegrationProbeError("镜像仓库登记配置无效")
	case "镜像仓库需要 HTTPS 或本机 HTTP":
		return newIntegrationProbeError("镜像仓库需要 HTTPS 或本机 HTTP")
	case "镜像仓库自签 CA 证书格式无效":
		return newIntegrationProbeError("镜像仓库自签 CA 证书格式无效")
	case "镜像仓库自签 CA 证书超出长度上限":
		return newIntegrationProbeError("镜像仓库自签 CA 证书超出长度上限")
	}
	if m := safeOCIRegistryProbeHTTPRe.FindStringSubmatch(err.Error()); len(m) == 3 {
		if m[1] == "认证" {
			return newIntegrationProbeError("镜像仓库认证失败（HTTP " + m[2] + "）")
		}
		return newIntegrationProbeError("镜像仓库连通性测试失败（HTTP " + m[2] + "）")
	}
	return err
}

func (s *Service) runIntegrationProbe(ctx context.Context, row integrationRow) error {
	credKey := s.credentialKey()
	switch row.kind {
	case IntegrationKindObjectStore, IntegrationKindSoftwareObjectStore:
		st, err := objectStoreFromRow(row, credKey)
		if err != nil {
			return err
		}
		return st.Probe(ctx)
	case IntegrationKindOCIRegistry:
		var cfg EnvRegistryConfiguration
		if err := json.Unmarshal(row.configRaw, &cfg); err != nil {
			return newIntegrationProbeError("镜像仓库配置损坏")
		}
		var creds string
		if cfg.Mode != "anonymous" && len(row.secretEnc) > 0 {
			var err error
			creds, err = keyring.OpenCredential(credKey, integrationSecretOwner(row.scope, row.kind), row.secretEnc)
			if err != nil {
				return newIntegrationProbeError("无法解密镜像仓库凭据")
			}
		}
		return classifyOCIRegistryProbeError(ociregistry.ProbeRegistry(ctx, cfg.URL, creds, cfg.CACertPEM, cfg.AllowInsecureHTTP))
	case IntegrationKindDeliveryStorage:
		var cfg deliveryStorageIntegrationConfig
		if err := json.Unmarshal(row.configRaw, &cfg); err != nil {
			return newIntegrationProbeError("交付存储配置损坏")
		}
		if cfg.TemplateTargetDir != "" {
			info, err := os.Stat(cfg.TemplateTargetDir)
			if err != nil || !info.IsDir() {
				return newIntegrationProbeError("模板目标目录不存在或不可访问")
			}
		}
		if cfg.SourceBucket != "" || cfg.TemplateTargetBucket != "" {
			if st, ok := ResolveObjectStore(ctx, s.DB, credKey, row.scope); ok {
				if cfg.SourceBucket != "" {
					probeStore := st
					probeStore.DefaultBucket = cfg.SourceBucket
					if err := probeStore.Probe(ctx); err != nil {
						if errors.Is(err, outbound.ErrDenied) || errors.Is(err, context.DeadlineExceeded) {
							return err
						}
						return newIntegrationProbeError("齐套来源桶不可访问，请核对对象存储配置、凭据和网络")
					}
				}
				if cfg.TemplateTargetBucket != "" && cfg.TemplateTargetBucket != cfg.SourceBucket {
					probeStore := st
					probeStore.DefaultBucket = cfg.TemplateTargetBucket
					if err := probeStore.Probe(ctx); err != nil {
						if errors.Is(err, outbound.ErrDenied) || errors.Is(err, context.DeadlineExceeded) {
							return err
						}
						return newIntegrationProbeError("模板目标桶不可访问，请核对对象存储配置、凭据和网络")
					}
				}
			}
		}
		return nil
	case IntegrationKindUpstreamDefaults:
		var cfg upstreamDefaultsIntegrationConfig
		if err := json.Unmarshal(row.configRaw, &cfg); err != nil {
			return newIntegrationProbeError("上游服务模板配置损坏")
		}
		probed := 0
		for _, item := range cfg.Items {
			if !item.Enabled {
				continue
			}
			probed++
			target := strings.TrimRight(item.BaseURL, "/")
			if item.HealthCheckPath != "" {
				target += item.HealthCheckPath
			} else {
				target += "/"
			}
			timeout := time.Duration(item.TimeoutMs) * time.Millisecond
			if timeout <= 0 || timeout > 10*time.Second {
				timeout = 5 * time.Second
			}
			client := outbound.NewClient(nil, outbound.Purpose{
				Name:            "gateway-upstream",
				PlatformPurpose: "gateway_upstream",
			}, timeout, outbound.WithUseLastResponse())
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			if err != nil {
				return newIntegrationProbeError(fmt.Sprintf("上游 %s 地址配置无效", item.Alias))
			}
			resp, err := client.Do(req)
			if err != nil {
				if errors.Is(err, outbound.ErrDenied) {
					return newIntegrationProbeError(fmt.Sprintf("上游 %s 连接被出站安全策略拒绝，请核对平台白名单", item.Alias))
				}
				if errors.Is(err, context.DeadlineExceeded) {
					return newIntegrationProbeError(fmt.Sprintf("上游 %s 连接测试超时", item.Alias))
				}
				return newIntegrationProbeError(fmt.Sprintf("上游 %s 不可达，请核对服务地址、证书和网络", item.Alias))
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if item.HealthCheckPath != "" && (resp.StatusCode < 200 || resp.StatusCode >= 400) {
				return newIntegrationProbeError(fmt.Sprintf("上游 %s 健康检查返回异常状态码 HTTP %d", item.Alias, resp.StatusCode))
			}
			if resp.StatusCode >= 500 {
				return newIntegrationProbeError(fmt.Sprintf("上游 %s 返回服务端错误 HTTP %d", item.Alias, resp.StatusCode))
			}
		}
		if probed == 0 {
			return newIntegrationProbeError("未启用任何默认上游服务，无法测试")
		}
		return nil
	case IntegrationKindK8sCluster:
		return probeK8sClusterIntegration(ctx, row, credKey)
	default:
		return newIntegrationProbeError("不支持的集成配置类型")
	}
}

func objectStoreFromRow(row integrationRow, credKey string) (objectstore.ObjectStore, error) {
	var cfg objectStoreIntegrationConfig
	if err := json.Unmarshal(row.configRaw, &cfg); err != nil {
		return objectstore.ObjectStore{}, newIntegrationProbeError("对象存储配置损坏")
	}
	if strings.TrimSpace(cfg.Endpoint) == "" || strings.TrimSpace(cfg.Bucket) == "" {
		return objectstore.ObjectStore{}, newIntegrationProbeError("对象存储端点或默认桶未配置")
	}
	plain, err := keyring.OpenCredential(credKey, integrationSecretOwner(row.scope, row.kind), row.secretEnc)
	if err != nil {
		return objectstore.ObjectStore{}, newIntegrationProbeError("无法解密对象存储凭据")
	}
	var sec objectStoreIntegrationSecret
	if err := json.Unmarshal([]byte(plain), &sec); err != nil {
		return objectstore.ObjectStore{}, newIntegrationProbeError("对象存储凭据损坏")
	}
	sigVer := strings.TrimSpace(cfg.SignatureVersion)
	if sigVer == "" {
		sigVer = objectstore.SignatureV4
	}
	return objectstore.ObjectStore{
		Endpoint:         strings.TrimSpace(cfg.Endpoint),
		DefaultBucket:    strings.TrimSpace(cfg.Bucket),
		AccessKey:        sec.AccessKey,
		SecretKey:        sec.SecretKey,
		Region:           strings.TrimSpace(cfg.Region),
		SignatureVersion: sigVer,
	}, nil
}

// ResolveObjectStore reads the live default S3/MinIO object store for envID
// (checking per-environment override first, then platform default) from env_integrations.
func ResolveObjectStore(ctx context.Context, db IntegrationQuerier, credKey, envID string) (objectstore.ObjectStore, bool) {
	if isNilIntegrationQuerier(db) || strings.TrimSpace(credKey) == "" {
		return objectstore.ObjectStore{}, false
	}
	row, _, found, err := loadIntegrationWithFallback(ctx, db, envID, IntegrationKindObjectStore)
	if err != nil || !found || !row.enabled {
		return objectstore.ObjectStore{}, false
	}
	st, err := objectStoreFromRow(row, credKey)
	if err != nil || !st.Configured() {
		return objectstore.ObjectStore{}, false
	}
	return st, true
}

// ResolveSoftwareRepository reads the live software repository S3/MinIO connection
// and eligible source prefixes from env_integrations.
func ResolveSoftwareRepository(ctx context.Context, db IntegrationQuerier, credKey, envID string) (objectstore.Repository, bool) {
	if isNilIntegrationQuerier(db) || strings.TrimSpace(credKey) == "" {
		return objectstore.Repository{}, false
	}
	row, _, found, err := loadIntegrationWithFallback(ctx, db, envID, IntegrationKindSoftwareObjectStore)
	if err != nil || !found || !row.enabled {
		return objectstore.Repository{}, false
	}
	st, err := objectStoreFromRow(row, credKey)
	if err != nil || !st.Configured() {
		return objectstore.Repository{}, false
	}
	var cfg objectStoreIntegrationConfig
	_ = json.Unmarshal(row.configRaw, &cfg)
	return objectstore.Repository{
		Store:   st,
		Sources: cfg.Sources,
	}, true
}

// ResolveOCIRegistry reads the live OCI registry integration (env override -> platform default)
// from env_integrations for environments without a row in the per-environment registry table.
func ResolveOCIRegistry(ctx context.Context, db IntegrationQuerier, credKey, envID string) (wire.EnvironmentRegistry, RegistrySettingsView, bool) {
	if isNilIntegrationQuerier(db) {
		return wire.EnvironmentRegistry{}, RegistrySettingsView{}, false
	}
	row, source, found, err := loadIntegrationWithFallback(ctx, db, envID, IntegrationKindOCIRegistry)
	if err != nil || !found || !row.enabled {
		return wire.EnvironmentRegistry{}, RegistrySettingsView{}, false
	}
	var cfg EnvRegistryConfiguration
	if err := json.Unmarshal(row.configRaw, &cfg); err != nil || strings.TrimSpace(cfg.URL) == "" {
		return wire.EnvironmentRegistry{}, RegistrySettingsView{}, false
	}
	target := wire.RegistryTarget{URL: cfg.URL, Namespace: cfg.Namespace}
	view := RegistrySettingsView{
		EnvRegistryConfiguration: cfg,
		HasCredentials:           len(row.secretEnc) > 0,
		Source:                   source,
	}
	envReg := wire.EnvironmentRegistry{
		Target:            target,
		CACertPEM:         cfg.CACertPEM,
		AllowInsecureHTTP: cfg.AllowInsecureHTTP,
		Credentials: func(actual wire.RegistryTarget) (string, error) {
			if target != actual || cfg.Mode == "anonymous" || len(row.secretEnc) == 0 {
				return "", nil
			}
			clear, err := keyring.OpenCredential(credKey, integrationSecretOwner(row.scope, row.kind), row.secretEnc)
			if err != nil {
				return "", errors.New("无法解密镜像仓库凭据")
			}
			return clear, nil
		},
	}
	return envReg, view, true
}

// ResolveDeliveryStorage reads live delivery storage & import scan settings
// (env override -> platform default) from env_integrations.
func ResolveDeliveryStorage(ctx context.Context, db IntegrationQuerier, envID string) (wire.DeliveryStorageSettings, bool) {
	if isNilIntegrationQuerier(db) {
		return wire.DeliveryStorageSettings{}, false
	}
	row, _, found, err := loadIntegrationWithFallback(ctx, db, envID, IntegrationKindDeliveryStorage)
	if err != nil || !found || !row.enabled {
		return wire.DeliveryStorageSettings{}, false
	}
	var cfg deliveryStorageIntegrationConfig
	if err := json.Unmarshal(row.configRaw, &cfg); err != nil {
		return wire.DeliveryStorageSettings{}, false
	}
	return wire.DeliveryStorageSettings{
		SourceBucket:         cfg.SourceBucket,
		TemplateTargetDir:    cfg.TemplateTargetDir,
		TemplateTargetBucket: cfg.TemplateTargetBucket,
		ParameterSourceID:    cfg.ParameterSourceID,
		ImportPathKeyword:    cfg.ImportPathKeyword,
		ImportDayCount:       cfg.ImportDayCount,
	}, true
}

// ResolveUpstreamDefaults reads live platform/environment default upstreams from env_integrations.
// Per-environment rows in gateway_upstreams always take precedence over these defaults.
func ResolveUpstreamDefaults(ctx context.Context, db IntegrationQuerier, envID string) map[string]*url.URL {
	if isNilIntegrationQuerier(db) {
		return nil
	}
	out := map[string]*url.URL{}
	apply := func(scope string) {
		row, ok, err := loadIntegrationRow(ctx, db, scope, IntegrationKindUpstreamDefaults)
		if err != nil || !ok || !row.enabled {
			return
		}
		var cfg upstreamDefaultsIntegrationConfig
		if json.Unmarshal(row.configRaw, &cfg) != nil {
			return
		}
		for _, item := range cfg.Items {
			if !item.Enabled {
				delete(out, item.Alias)
				continue
			}
			u, err := url.Parse(strings.TrimSpace(item.BaseURL))
			if err == nil && u.Hostname() != "" {
				out[item.Alias] = u
			}
		}
	}
	apply(IntegrationScopePlatform)
	if envID != "" && envID != IntegrationScopePlatform {
		apply(envID)
	}
	return out
}

// PlatformRegisteredEndpoints returns ONLY platform-level registered infrastructure endpoints
// (scope='platform' in env_integrations, enabled platform SSO/LDAP providers, and startup config
// passed in extra) for the given purpose (方案 3.9 / 问题 24). Environment-scoped rows are NEVER included.
func PlatformRegisteredEndpoints(ctx context.Context, db *sql.DB, purpose string, extra map[string][]string) []string {
	var out []string
	if extra != nil {
		out = append(out, extra[purpose]...)
	}
	if db == nil {
		return out
	}
	if ctx == nil {
		ctx = context.Background()
	}
	switch purpose {
	case "object_store":
		// Only platform administrators can register these endpoints. Environment
		// managers can select an existing entry but cannot supply a URL.
		rows, err := db.QueryContext(ctx, `SELECT DISTINCT i.config->>'endpoint' FROM env_integrations i JOIN env_file_stores s USING(scope,kind) WHERE i.enabled AND i.kind=$1`, filestore.Kind)
		if err == nil {
			// Publish the registered set only after reading the entire result.
			var registered []string
			for rows.Next() {
				var endpoint string
				if err = rows.Scan(&endpoint); err != nil {
					break
				}
				if endpoint != "" {
					registered = append(registered, endpoint)
				}
			}
			closeErr := rows.Close()
			if err == nil && rows.Err() == nil && closeErr == nil {
				out = append(out, registered...)
			}
		}
		for _, kind := range []string{IntegrationKindObjectStore, IntegrationKindSoftwareObjectStore} {
			row, ok, err := loadIntegrationRow(ctx, db, IntegrationScopePlatform, kind)
			if err != nil || !ok || !row.enabled {
				continue
			}
			var cfg objectStoreIntegrationConfig
			if json.Unmarshal(row.configRaw, &cfg) == nil && strings.TrimSpace(cfg.Endpoint) != "" {
				out = append(out, strings.TrimSpace(cfg.Endpoint))
			}
		}
	case "oci_registry":
		row, ok, err := loadIntegrationRow(ctx, db, IntegrationScopePlatform, IntegrationKindOCIRegistry)
		if err == nil && ok && row.enabled {
			var cfg EnvRegistryConfiguration
			if json.Unmarshal(row.configRaw, &cfg) == nil {
				if strings.TrimSpace(cfg.URL) != "" {
					out = append(out, strings.TrimSpace(cfg.URL))
				}
				if strings.TrimSpace(cfg.TokenRealm) != "" {
					out = append(out, strings.TrimSpace(cfg.TokenRealm))
				}
			}
		}
	case "gateway_upstream":
		row, ok, err := loadIntegrationRow(ctx, db, IntegrationScopePlatform, IntegrationKindUpstreamDefaults)
		if err == nil && ok && row.enabled {
			var cfg upstreamDefaultsIntegrationConfig
			if json.Unmarshal(row.configRaw, &cfg) == nil {
				for _, item := range cfg.Items {
					if item.Enabled && strings.TrimSpace(item.BaseURL) != "" {
						out = append(out, strings.TrimSpace(item.BaseURL))
					}
				}
			}
		}
	case "k8s_cluster":
		// Decision D1 / P5-20 #4: Kubernetes cluster integrations are strictly per-environment; no platform default.
	case "ldap":
		rows, err := db.QueryContext(ctx, `SELECT config_json FROM iam_sso_providers WHERE kind='ldap' AND enabled=true`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var raw []byte
				if rows.Scan(&raw) != nil {
					continue
				}
				var cfg map[string]any
				if json.Unmarshal(raw, &cfg) != nil {
					continue
				}
				rawURL, _ := cfg["url"].(string)
				if strings.TrimSpace(rawURL) == "" {
					rawURL, _ = cfg["serverUrl"].(string)
				}
				if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil && u.Host != "" {
					host := u.Host
					if _, _, splitErr := net.SplitHostPort(host); splitErr != nil {
						if u.Scheme == "ldaps" {
							host = net.JoinHostPort(host, "636")
						} else {
							host = net.JoinHostPort(host, "389")
						}
					}
					out = append(out, strings.ToLower(host))
				}
			}
			_ = rows.Err()
		}
	}
	return out
}
