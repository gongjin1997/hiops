// Package conf loads and validates Hand Infra OPS configuration from hiops.yaml
// and HIOPS_<SECTION>_<KEY> environment overrides.
package conf

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const DefaultConfigPath = "/etc/hiops/hiops.yaml"

type Config struct {
	Server      ServerConfig      `yaml:"server"`
	Database    DatabaseConfig    `yaml:"database"`
	Security    SecurityConfig    `yaml:"security"`
	Agent       AgentConfig       `yaml:"agent"`
	Delivery    DeliveryConfig    `yaml:"delivery"`
	Software    SoftwareConfig    `yaml:"software"`
	Exec        ExecConfig        `yaml:"exec"`
	Audit       AuditConfig       `yaml:"audit"`
	Maintenance MaintenanceConfig `yaml:"maintenance"`
	Upgrade     UpgradeConfig     `yaml:"upgrade"`
	Transition  TransitionConfig  `yaml:"transition"`
}

type ServerConfig struct {
	Listen       string `yaml:"listen"`
	ExternalURL  string `yaml:"external_url"`
	LANIP        string `yaml:"lan_ip"`
	SecureCookie bool   `yaml:"secure_cookie"`
	AgentBinary  string `yaml:"agent_binary"`
}

type DatabaseConfig struct {
	URL          string `yaml:"url"`
	URLFile      string `yaml:"url_file"`
	MaxOpenConns int    `yaml:"max_open_conns"`
	MaxIdleConns int    `yaml:"max_idle_conns"`
}

type SecurityConfig struct {
	InitialAdminPasswordFile  string `yaml:"initial_admin_password_file"`
	CredentialKeyFile         string `yaml:"credential_key_file"`
	CredentialKeyID           string `yaml:"credential_key_id"`
	CredentialKeyPreviousFile string `yaml:"credential_key_previous_file"`
	CredentialKeyPreviousID   string `yaml:"credential_key_previous_id"`
	ConfigWorkKeyFile         string `yaml:"config_work_key_file"`
	ConfigEnvWorkKeysFile     string `yaml:"config_env_work_keys_file"`
	SM4WorkKeyFile            string `yaml:"sm4_work_key_file"`
	EncryptAlgorithm          string `yaml:"encrypt_algorithm"`
	SensitiveWords            string `yaml:"sensitive_words"`
}

type AgentConfig struct {
	Server             string `yaml:"server"`
	NodeID             string `yaml:"node_id"`
	TokenFile          string `yaml:"token_file"`
	Root               string `yaml:"root"`
	AllowHTTP          bool   `yaml:"allow_http"`
	EnrollmentState    string `yaml:"enrollment_state"`
	ExchangeRoot       string `yaml:"exchange_root"`
	ExchangePrefix     string `yaml:"exchange_prefix"`
	ServicesFile       string `yaml:"services_file"`
	OperationsFile     string `yaml:"operations_file"`
	PeerChecksFile     string `yaml:"peer_checks_file"`
	StackStatusFile    string `yaml:"stack_status_file"`
	ReportInventory    bool   `yaml:"report_inventory"`
	SystemdScope       string `yaml:"systemd_scope"`
	SupervisorState    string `yaml:"supervisor_state"`
	SupervisorReleases string `yaml:"supervisor_releases"`
	SupervisorTrust    string `yaml:"supervisor_trust"`
}

type DeliveryConfig struct {
	KitRoot                string `yaml:"kit_root"`
	ParameterArchiveMonths int    `yaml:"parameter_archive_months"`
}

type SoftwareConfig struct {
	PackageRoot  string `yaml:"package_root"`
	ManualUpload bool   `yaml:"manual_upload"`
	StageDir     string `yaml:"stage_dir"`
}

type ExecConfig struct {
	SaltErrorKeywords string `yaml:"salt_error_keywords"`
}

type AuditConfig struct {
	HMACKeyFile           string `yaml:"hmac_key_file"`
	HMACKeyID             string `yaml:"hmac_key_id"`
	HMACKeyPreviousFile   string `yaml:"hmac_key_previous_file"`
	HMACKeyPreviousID     string `yaml:"hmac_key_previous_id"`
	GMHMACEnabled         bool   `yaml:"gm_hmac_enabled"`
	GMHMACKeyFile         string `yaml:"gm_hmac_key_file"`
	GMHMACKeyPreviousFile string `yaml:"gm_hmac_key_previous_file"`
	OperationLogDays      int    `yaml:"operation_log_days"`
}

type MaintenanceConfig struct {
	Timezone string `yaml:"timezone"`
}

type UpgradeConfig struct {
	StateDir string `yaml:"state_dir"`
	Dir      string `yaml:"dir"`
	Digest   string `yaml:"digest"`
}

// TransitionConfig carries connection settings that move to database tables in
// P4-13 and installation identity settings removed after P4-12/P4-14.
type TransitionConfig struct {
	// Default object storage connection (delivery / deployment)
	ObjectStoreEnabled       *bool  `yaml:"object_store_enabled"`
	ObjectStoreEndpoint      string `yaml:"object_store_endpoint"`
	ObjectStoreBucket        string `yaml:"object_store_bucket"`
	ObjectStoreAccessKeyFile string `yaml:"object_store_access_key_file"`
	ObjectStoreSecretKeyFile string `yaml:"object_store_secret_key_file"`
	ObjectStoreRegion        string `yaml:"object_store_region"`
	ObjectStoreSignature     string `yaml:"object_store_signature"`

	// Software repository object storage connection & sources
	SoftwareObjectStoreEnabled       *bool  `yaml:"software_object_store_enabled"`
	SoftwareObjectStoreEndpoint      string `yaml:"software_object_store_endpoint"`
	SoftwareObjectStoreBucket        string `yaml:"software_object_store_bucket"`
	SoftwareObjectStoreAccessKeyFile string `yaml:"software_object_store_access_key_file"`
	SoftwareObjectStoreSecretKeyFile string `yaml:"software_object_store_secret_key_file"`
	SoftwareObjectStoreRegion        string `yaml:"software_object_store_region"`
	SoftwareObjectStoreSignature     string `yaml:"software_object_store_signature"`
	SoftwareSources                  string `yaml:"software_sources"`

	// Kitting OCI image registry
	KittingRegistryURL               string `yaml:"kitting_registry_url"`
	KittingRegistryNamespace         string `yaml:"kitting_registry_namespace"`
	KittingRegistriesFile            string `yaml:"kitting_registries_file"`
	KittingRegistryCACertFile        string `yaml:"kitting_registry_ca_cert_file"`
	KittingRegistryAllowInsecureHTTP bool   `yaml:"kitting_registry_allow_insecure_http"`

	// Delivery source/target buckets, template target dir & parameter source
	DeliverySourceBucket         string `yaml:"delivery_source_bucket"`
	DeliveryTemplateTargetDir    string `yaml:"delivery_template_target_dir"`
	DeliveryTemplateTargetBucket string `yaml:"delivery_template_target_bucket"`
	DeliveryParameterSourceID    string `yaml:"delivery_parameter_source_id"`

	// Project import manifest scan filter
	ImportPathKeyword string `yaml:"import_path_keyword"`
	ImportDayCount    int    `yaml:"import_day_count"`

	// Runtime/gateway upstreams
	Upstreams string `yaml:"upstreams"`

	// Stack status & stack ops command registrations (until P3-06/P3-07)
	StackStatusRegistrations string `yaml:"stack_status_registrations"`
	StackOpsCommands         string `yaml:"stack_ops_commands"`

	// Installed environment and application identifier (until P4-12/P4-14)
	InstalledEnvironment string `yaml:"installed_environment"`
	InstalledAppID       string `yaml:"installed_app_id"`
}

// ObjectStoreActive reports whether the default transition object store should be wired.
func (t TransitionConfig) ObjectStoreActive() bool {
	if t.ObjectStoreEnabled != nil {
		return *t.ObjectStoreEnabled
	}
	return strings.TrimSpace(t.ObjectStoreEndpoint) != "" ||
		strings.TrimSpace(t.ObjectStoreBucket) != "" ||
		strings.TrimSpace(t.ObjectStoreAccessKeyFile) != "" ||
		strings.TrimSpace(t.ObjectStoreSecretKeyFile) != ""
}

// SoftwareObjectStoreActive reports whether the software repository transition object store should be wired.
func (t TransitionConfig) SoftwareObjectStoreActive() bool {
	if t.SoftwareObjectStoreEnabled != nil {
		return *t.SoftwareObjectStoreEnabled
	}
	return strings.TrimSpace(t.SoftwareObjectStoreEndpoint) != "" ||
		strings.TrimSpace(t.SoftwareObjectStoreBucket) != "" ||
		strings.TrimSpace(t.SoftwareObjectStoreAccessKeyFile) != "" ||
		strings.TrimSpace(t.SoftwareObjectStoreSecretKeyFile) != ""
}

// Secrets holds secret values loaded exclusively from *_FILE paths.
type Secrets struct {
	DatabaseURL                  string
	InitialAdminPassword         string
	CredentialKey                string
	ConfigWorkKey                string
	ConfigEnvWorkKeys            string
	SM4WorkKey                   string
	AuditHMACKey                 string
	AuditGMHMACKey               string
	AgentToken                   string
	ObjectStoreAccessKey         string
	ObjectStoreSecretKey         string
	SoftwareObjectStoreAccessKey string
	SoftwareObjectStoreSecretKey string
	KittingRegistries            string
	KittingRegistryCACertPEM     string
}

// SecretDirectHints returns a copy of direct-secret env vars and their required *_FILE hints.
func SecretDirectHints() map[string]string {
	out := make(map[string]string, len(secretDirectHints))
	for k, v := range secretDirectHints {
		out[k] = v
	}
	return out
}

var secretDirectHints = map[string]string{
	"HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD":             "HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE",
	"HIOPS_SECURITY_CREDENTIAL_KEY":                     "HIOPS_SECURITY_CREDENTIAL_KEY_FILE",
	"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS":            "HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_FILE",
	"HIOPS_SECURITY_CONFIG_WORK_KEY":                    "HIOPS_SECURITY_CONFIG_WORK_KEY_FILE",
	"HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS":               "HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE",
	"HIOPS_SECURITY_SM4_WORK_KEY":                       "HIOPS_SECURITY_SM4_WORK_KEY_FILE",
	"HIOPS_AUDIT_HMAC_KEY":                              "HIOPS_AUDIT_HMAC_KEY_FILE",
	"HIOPS_AUDIT_HMAC_KEY_PREVIOUS":                     "HIOPS_AUDIT_HMAC_KEY_PREVIOUS_FILE",
	"HIOPS_AUDIT_GM_HMAC_KEY":                           "HIOPS_AUDIT_GM_HMAC_KEY_FILE",
	"HIOPS_AUDIT_GM_HMAC_KEY_PREVIOUS":                  "HIOPS_AUDIT_GM_HMAC_KEY_PREVIOUS_FILE",
	"HIOPS_AGENT_TOKEN":                                 "HIOPS_AGENT_TOKEN_FILE",
	"HIOPS_TRANSITION_OBJECT_STORE_ACCESS_KEY":          "HIOPS_TRANSITION_OBJECT_STORE_ACCESS_KEY_FILE",
	"HIOPS_TRANSITION_OBJECT_STORE_SECRET_KEY":          "HIOPS_TRANSITION_OBJECT_STORE_SECRET_KEY_FILE",
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ACCESS_KEY": "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ACCESS_KEY_FILE",
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SECRET_KEY": "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SECRET_KEY_FILE",
	"HIOPS_TRANSITION_KITTING_REGISTRIES":               "HIOPS_TRANSITION_KITTING_REGISTRIES_FILE",
}

// movedSystemSettingEnvHints lists environment variables that have been moved to
// in-system database settings (方案 3.9, P4-15) or removed, with actionable guidance.
var movedSystemSettingEnvHints = map[string]string{
	"HIOPS_SECURITY_OUTBOUND_ALLOWLIST": "配置项 security.outbound_allowlist（HIOPS_SECURITY_OUTBOUND_ALLOWLIST）已迁至系统内配置，请前往“系统管理 › 集成配置 › 安全”维护",
	"HIOPS_SECURITY_OUTBOUND_STRICT":    "配置项 security.outbound_strict（HIOPS_SECURITY_OUTBOUND_STRICT）已迁至系统内配置，请前往“系统管理 › 集成配置 › 安全”维护",
	"HIOPS_SECURITY_SESSION_TTL":        "配置项 security.session_ttl（HIOPS_SECURITY_SESSION_TTL）已移除，会话策略请前往“系统管理 › 集成配置 › 安全”（认证策略）维护",
}

var movedSystemSettingYAMLHints = map[string]map[string]string{
	"security": {
		"outbound_allowlist": "配置项 security.outbound_allowlist 已迁至系统内配置，请前往“系统管理 › 集成配置 › 安全”维护",
		"outbound_strict":    "配置项 security.outbound_strict 已迁至系统内配置，请前往“系统管理 › 集成配置 › 安全”维护",
		"session_ttl":        "配置项 security.session_ttl 已移除，会话策略请前往“系统管理 › 集成配置 › 安全”（认证策略）维护",
	},
}

var knownEnvVars = map[string]bool{
	"HIOPS_CONFIG_FILE": true,

	// server
	"HIOPS_SERVER_LISTEN":        true,
	"HIOPS_SERVER_EXTERNAL_URL":  true,
	"HIOPS_SERVER_LAN_IP":        true,
	"HIOPS_SERVER_SECURE_COOKIE": true,
	"HIOPS_SERVER_AGENT_BINARY":  true,

	// database
	"HIOPS_DATABASE_URL":            true,
	"HIOPS_DATABASE_URL_FILE":       true,
	"HIOPS_DATABASE_MAX_OPEN_CONNS": true,
	"HIOPS_DATABASE_MAX_IDLE_CONNS": true,

	// security
	"HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE":  true,
	"HIOPS_SECURITY_CREDENTIAL_KEY_FILE":          true,
	"HIOPS_SECURITY_CREDENTIAL_KEY_ID":            true,
	"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_FILE": true,
	"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_ID":   true,
	"HIOPS_SECURITY_CONFIG_WORK_KEY_FILE":         true,
	"HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE":    true,
	"HIOPS_SECURITY_SM4_WORK_KEY_FILE":            true,
	"HIOPS_SECURITY_ENCRYPT_ALGORITHM":            true,
	"HIOPS_SECURITY_SENSITIVE_WORDS":              true,

	// agent
	"HIOPS_AGENT_ALLOW_HTTP":           true,
	"HIOPS_AGENT_ENROLLMENT_STATE":     true,
	"HIOPS_AGENT_EXCHANGE_PREFIX":      true,
	"HIOPS_AGENT_EXCHANGE_ROOT":        true,
	"HIOPS_AGENT_NODE_ID":              true,
	"HIOPS_AGENT_OPERATIONS_FILE":      true,
	"HIOPS_AGENT_PEER_CHECKS_FILE":     true,
	"HIOPS_AGENT_PROVISION_BOOT_DIR":   true,
	"HIOPS_AGENT_PROVISION_BOOT_NONCE": true,
	"HIOPS_AGENT_PROVISION_EXEC_FD":    true,
	"HIOPS_AGENT_REPORT_INVENTORY":     true,
	"HIOPS_AGENT_ROOT":                 true,
	"HIOPS_AGENT_SERVER":               true,
	"HIOPS_AGENT_SERVICES_FILE":        true,
	"HIOPS_AGENT_STACK_STATUS_FILE":    true,
	"HIOPS_AGENT_SUPERVISOR_RELEASES":  true,
	"HIOPS_AGENT_SUPERVISOR_STATE":     true,
	"HIOPS_AGENT_SUPERVISOR_TRUST":     true,
	"HIOPS_AGENT_SYSTEMD_SCOPE":        true,
	"HIOPS_AGENT_TOKEN_FILE":           true,

	// delivery
	"HIOPS_DELIVERY_KIT_ROOT":                 true,
	"HIOPS_DELIVERY_PARAMETER_ARCHIVE_MONTHS": true,

	// software
	"HIOPS_SOFTWARE_MANUAL_UPLOAD": true,
	"HIOPS_SOFTWARE_PACKAGE_ROOT":  true,
	"HIOPS_SOFTWARE_STAGE_DIR":     true,

	// exec
	"HIOPS_EXEC_SALT_ERROR_KEYWORDS": true,

	// audit
	"HIOPS_AUDIT_GM_HMAC_ENABLED":           true,
	"HIOPS_AUDIT_GM_HMAC_KEY_FILE":          true,
	"HIOPS_AUDIT_GM_HMAC_KEY_PREVIOUS_FILE": true,
	"HIOPS_AUDIT_HMAC_KEY_FILE":             true,
	"HIOPS_AUDIT_HMAC_KEY_ID":               true,
	"HIOPS_AUDIT_HMAC_KEY_PREVIOUS_FILE":    true,
	"HIOPS_AUDIT_HMAC_KEY_PREVIOUS_ID":      true,
	"HIOPS_AUDIT_OPERATION_LOG_DAYS":        true,

	// maintenance
	"HIOPS_MAINTENANCE_TIMEZONE": true,

	// upgrade
	"HIOPS_UPGRADE_STATE_DIR": true,
	"HIOPS_UPGRADE_DIR":       true,
	"HIOPS_UPGRADE_DIGEST":    true,

	// transition (removed after P4-12 / P4-13 / P4-14)
	"HIOPS_TRANSITION_OBJECT_STORE_ENABLED":                  true,
	"HIOPS_TRANSITION_OBJECT_STORE_ENDPOINT":                 true,
	"HIOPS_TRANSITION_OBJECT_STORE_BUCKET":                   true,
	"HIOPS_TRANSITION_OBJECT_STORE_ACCESS_KEY_FILE":          true,
	"HIOPS_TRANSITION_OBJECT_STORE_SECRET_KEY_FILE":          true,
	"HIOPS_TRANSITION_OBJECT_STORE_REGION":                   true,
	"HIOPS_TRANSITION_OBJECT_STORE_SIGNATURE":                true,
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ENABLED":         true,
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ENDPOINT":        true,
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_BUCKET":          true,
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ACCESS_KEY_FILE": true,
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SECRET_KEY_FILE": true,
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_REGION":          true,
	"HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SIGNATURE":       true,
	"HIOPS_TRANSITION_SOFTWARE_SOURCES":                      true,
	"HIOPS_TRANSITION_KITTING_REGISTRY_URL":                  true,
	"HIOPS_TRANSITION_KITTING_REGISTRY_NAMESPACE":            true,
	"HIOPS_TRANSITION_KITTING_REGISTRIES_FILE":               true,
	"HIOPS_TRANSITION_KITTING_REGISTRY_CA_CERT_FILE":         true,
	"HIOPS_TRANSITION_KITTING_REGISTRY_ALLOW_INSECURE_HTTP":  true,
	"HIOPS_TRANSITION_DELIVERY_SOURCE_BUCKET":                true,
	"HIOPS_TRANSITION_DELIVERY_TEMPLATE_TARGET_DIR":          true,
	"HIOPS_TRANSITION_DELIVERY_TEMPLATE_TARGET_BUCKET":       true,
	"HIOPS_TRANSITION_DELIVERY_PARAMETER_SOURCE_ID":          true,
	"HIOPS_TRANSITION_IMPORT_PATH_KEYWORD":                   true,
	"HIOPS_TRANSITION_IMPORT_DAY_COUNT":                      true,
	"HIOPS_TRANSITION_UPSTREAMS":                             true,
	"HIOPS_TRANSITION_STACK_STATUS_REGISTRATIONS":            true,
	"HIOPS_TRANSITION_STACK_OPS_COMMANDS":                    true,
	"HIOPS_TRANSITION_INSTALLED_ENVIRONMENT":                 true,
	"HIOPS_TRANSITION_INSTALLED_APP_ID":                      true,

	// script runtime helper variable (non-config)
	"HIOPS_BUILTIN_SECRET_PASS": true,

	// documented test-harness variables
	"HIOPS_PARAM":                         true,
	"HIOPS_TEST_AGENT_BIN":                true,
	"HIOPS_TEST_BACKGROUND_SCHEMA":        true,
	"HIOPS_TEST_CATALOG_DSN":              true,
	"HIOPS_TEST_CONTROL_ROUNDS":           true,
	"HIOPS_TEST_CONTROL_SCHEMA":           true,
	"HIOPS_TEST_DATABASE_URL":             true,
	"HIOPS_TEST_EMPTY_STORAGE_RESUME_DSN": true,
	"HIOPS_TEST_EXPECT_GLOBAL_WRITE_LOCK": true,
	"HIOPS_TEST_HANDOFF_DSN":              true,
	"HIOPS_TEST_MIDDLE_IMAGE_RESUME_DSN":  true,
	"HIOPS_TEST_OCI_REGISTRY":             true,
	"HIOPS_TEST_ORPHAN_DOWNLOAD_STAGE":    true,
	"HIOPS_TEST_RELEASE_DSN":              true,
	"HIOPS_TEST_SALT_3008_6_ARCHIVE":      true,
	"HIOPS_TEST_SALT_3008_6_IMAGE":        true,
	"HIOPS_TEST_SALT_FILE_CONFIG":         true,
	"HIOPS_TEST_SALT_OPS_CHILD":           true,
	"HIOPS_TEST_SALT_OPS_CONFIG":          true,
	"HIOPS_TEST_SALT_PRESENCE_CHILD":      true,
	"HIOPS_TEST_UNIT_CONFIG":              true,
}

func Default() Config {
	return Config{
		Server: ServerConfig{
			Listen: "127.0.0.1:17880",
		},
		Database: DatabaseConfig{
			MaxOpenConns: 24,
			MaxIdleConns: 6,
		},
		Agent: AgentConfig{
			ReportInventory: true,
		},
	}
}

// LoadDefault loads configuration from configPath (or HIOPS_CONFIG_FILE / DefaultConfigPath)
// and applies overrides from os.Environ().
func LoadDefault(configPath string) (Config, Secrets, error) {
	return Load(configPath, os.Environ())
}

// Load reads YAML configuration, applies HIOPS_* environment overrides,
// reads *_FILE secrets, and validates all fields.
func Load(configPath string, environ []string) (Config, Secrets, error) {
	envMap, err := parseEnv(environ)
	if err != nil {
		return Config{}, Secrets{}, err
	}

	cfg := Default()
	path := strings.TrimSpace(configPath)
	explicit := path != ""
	if !explicit {
		if envPath := strings.TrimSpace(envMap["HIOPS_CONFIG_FILE"]); envPath != "" {
			path = envPath
			explicit = true
		} else {
			path = DefaultConfigPath
		}
	}
	if err := loadYAML(&cfg, path, explicit); err != nil {
		return Config{}, Secrets{}, err
	}

	if err := applyEnvOverrides(&cfg, envMap); err != nil {
		return Config{}, Secrets{}, err
	}

	secrets, err := loadSecrets(cfg)
	if err != nil {
		return Config{}, Secrets{}, err
	}

	if err := Validate(cfg, secrets); err != nil {
		return Config{}, Secrets{}, err
	}

	return cfg, secrets, nil
}

func parseEnv(environ []string) (map[string]string, error) {
	out := make(map[string]string, len(environ))
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(key, "HIOPS_") {
			if replacement, isDirectSecret := secretDirectHints[key]; isDirectSecret {
				if strings.TrimSpace(value) != "" {
					return nil, fmt.Errorf("密钥配置项 %s 不能直接通过环境变量传入，请改用 %s 指定密钥文件", key, replacement)
				}
				continue
			}
			if hint, isMoved := movedSystemSettingEnvHints[key]; isMoved {
				if strings.TrimSpace(value) != "" {
					return nil, errors.New(hint)
				}
				continue
			}
			if !knownEnvVars[key] && !strings.HasPrefix(key, "HIOPS_AGENT_SUPERVISOR_") {
				return nil, fmt.Errorf("存在无法识别的配置环境变量 %s", key)
			}
		}
		out[key] = value
	}
	return out, nil
}

func loadYAML(cfg *Config, path string, explicit bool) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !explicit {
			return nil
		}
		return fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := checkMovedYAMLKeys(raw); err != nil {
		return fmt.Errorf("配置文件 %s 包含已迁出的配置项: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
	}
	if cfg.Server.Listen == "" {
		cfg.Server.Listen = "127.0.0.1:17880"
	}
	if cfg.Database.MaxOpenConns == 0 {
		cfg.Database.MaxOpenConns = 24
	}
	if cfg.Database.MaxIdleConns == 0 {
		cfg.Database.MaxIdleConns = 6
	}
	return nil
}

func applyEnvOverrides(cfg *Config, env map[string]string) error {
	setString := func(key string, target *string) {
		if v, ok := env[key]; ok {
			*target = v
		}
	}
	setBool := func(key string, target *bool) error {
		v, ok := env[key]
		if !ok {
			return nil
		}
		raw := strings.ToLower(strings.TrimSpace(v))
		switch raw {
		case "", "false", "0":
			*target = false
		case "true", "1":
			*target = true
		default:
			return fmt.Errorf("%s 仅支持 true、false、1 或 0", key)
		}
		return nil
	}
	setOptBool := func(key string, target **bool) error {
		v, ok := env[key]
		if !ok {
			return nil
		}
		raw := strings.ToLower(strings.TrimSpace(v))
		if raw == "" {
			return nil
		}
		var b bool
		switch raw {
		case "false", "0":
			b = false
		case "true", "1":
			b = true
		default:
			return fmt.Errorf("%s 仅支持 true、false、1 或 0", key)
		}
		*target = &b
		return nil
	}
	setInt := func(key string, target *int) error {
		v, ok := env[key]
		if !ok {
			return nil
		}
		raw := strings.TrimSpace(v)
		if raw == "" {
			*target = 0
			return nil
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			return fmt.Errorf("%s 必须为整数", key)
		}
		*target = n
		return nil
	}

	// server
	if v, ok := env["HIOPS_SERVER_LISTEN"]; ok && strings.TrimSpace(v) != "" {
		cfg.Server.Listen = strings.TrimSpace(v)
	}
	setString("HIOPS_SERVER_EXTERNAL_URL", &cfg.Server.ExternalURL)
	setString("HIOPS_SERVER_LAN_IP", &cfg.Server.LANIP)
	if err := setBool("HIOPS_SERVER_SECURE_COOKIE", &cfg.Server.SecureCookie); err != nil {
		return err
	}
	setString("HIOPS_SERVER_AGENT_BINARY", &cfg.Server.AgentBinary)

	// database
	setString("HIOPS_DATABASE_URL", &cfg.Database.URL)
	setString("HIOPS_DATABASE_URL_FILE", &cfg.Database.URLFile)
	if err := setInt("HIOPS_DATABASE_MAX_OPEN_CONNS", &cfg.Database.MaxOpenConns); err != nil {
		return err
	}
	if err := setInt("HIOPS_DATABASE_MAX_IDLE_CONNS", &cfg.Database.MaxIdleConns); err != nil {
		return err
	}

	// security
	setString("HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE", &cfg.Security.InitialAdminPasswordFile)
	setString("HIOPS_SECURITY_CREDENTIAL_KEY_FILE", &cfg.Security.CredentialKeyFile)
	setString("HIOPS_SECURITY_CREDENTIAL_KEY_ID", &cfg.Security.CredentialKeyID)
	setString("HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_FILE", &cfg.Security.CredentialKeyPreviousFile)
	setString("HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_ID", &cfg.Security.CredentialKeyPreviousID)
	setString("HIOPS_SECURITY_CONFIG_WORK_KEY_FILE", &cfg.Security.ConfigWorkKeyFile)
	setString("HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE", &cfg.Security.ConfigEnvWorkKeysFile)
	setString("HIOPS_SECURITY_SM4_WORK_KEY_FILE", &cfg.Security.SM4WorkKeyFile)
	setString("HIOPS_SECURITY_ENCRYPT_ALGORITHM", &cfg.Security.EncryptAlgorithm)
	setString("HIOPS_SECURITY_SENSITIVE_WORDS", &cfg.Security.SensitiveWords)

	// agent
	setString("HIOPS_AGENT_SERVER", &cfg.Agent.Server)
	setString("HIOPS_AGENT_NODE_ID", &cfg.Agent.NodeID)
	setString("HIOPS_AGENT_TOKEN_FILE", &cfg.Agent.TokenFile)
	setString("HIOPS_AGENT_ROOT", &cfg.Agent.Root)
	if err := setBool("HIOPS_AGENT_ALLOW_HTTP", &cfg.Agent.AllowHTTP); err != nil {
		return err
	}
	setString("HIOPS_AGENT_ENROLLMENT_STATE", &cfg.Agent.EnrollmentState)
	setString("HIOPS_AGENT_EXCHANGE_ROOT", &cfg.Agent.ExchangeRoot)
	setString("HIOPS_AGENT_EXCHANGE_PREFIX", &cfg.Agent.ExchangePrefix)
	setString("HIOPS_AGENT_SERVICES_FILE", &cfg.Agent.ServicesFile)
	setString("HIOPS_AGENT_OPERATIONS_FILE", &cfg.Agent.OperationsFile)
	setString("HIOPS_AGENT_PEER_CHECKS_FILE", &cfg.Agent.PeerChecksFile)
	setString("HIOPS_AGENT_STACK_STATUS_FILE", &cfg.Agent.StackStatusFile)
	if err := setBool("HIOPS_AGENT_REPORT_INVENTORY", &cfg.Agent.ReportInventory); err != nil {
		return err
	}
	setString("HIOPS_AGENT_SYSTEMD_SCOPE", &cfg.Agent.SystemdScope)
	setString("HIOPS_AGENT_SUPERVISOR_STATE", &cfg.Agent.SupervisorState)
	setString("HIOPS_AGENT_SUPERVISOR_RELEASES", &cfg.Agent.SupervisorReleases)
	setString("HIOPS_AGENT_SUPERVISOR_TRUST", &cfg.Agent.SupervisorTrust)

	// delivery
	setString("HIOPS_DELIVERY_KIT_ROOT", &cfg.Delivery.KitRoot)
	if err := setInt("HIOPS_DELIVERY_PARAMETER_ARCHIVE_MONTHS", &cfg.Delivery.ParameterArchiveMonths); err != nil {
		return err
	}

	// software
	setString("HIOPS_SOFTWARE_PACKAGE_ROOT", &cfg.Software.PackageRoot)
	if err := setBool("HIOPS_SOFTWARE_MANUAL_UPLOAD", &cfg.Software.ManualUpload); err != nil {
		return err
	}
	setString("HIOPS_SOFTWARE_STAGE_DIR", &cfg.Software.StageDir)

	// exec
	setString("HIOPS_EXEC_SALT_ERROR_KEYWORDS", &cfg.Exec.SaltErrorKeywords)

	// audit
	setString("HIOPS_AUDIT_HMAC_KEY_FILE", &cfg.Audit.HMACKeyFile)
	setString("HIOPS_AUDIT_HMAC_KEY_ID", &cfg.Audit.HMACKeyID)
	setString("HIOPS_AUDIT_HMAC_KEY_PREVIOUS_FILE", &cfg.Audit.HMACKeyPreviousFile)
	setString("HIOPS_AUDIT_HMAC_KEY_PREVIOUS_ID", &cfg.Audit.HMACKeyPreviousID)
	if err := setBool("HIOPS_AUDIT_GM_HMAC_ENABLED", &cfg.Audit.GMHMACEnabled); err != nil {
		return err
	}
	setString("HIOPS_AUDIT_GM_HMAC_KEY_FILE", &cfg.Audit.GMHMACKeyFile)
	setString("HIOPS_AUDIT_GM_HMAC_KEY_PREVIOUS_FILE", &cfg.Audit.GMHMACKeyPreviousFile)
	if err := setInt("HIOPS_AUDIT_OPERATION_LOG_DAYS", &cfg.Audit.OperationLogDays); err != nil {
		return err
	}

	// maintenance
	setString("HIOPS_MAINTENANCE_TIMEZONE", &cfg.Maintenance.Timezone)

	// upgrade
	setString("HIOPS_UPGRADE_STATE_DIR", &cfg.Upgrade.StateDir)
	setString("HIOPS_UPGRADE_DIR", &cfg.Upgrade.Dir)
	setString("HIOPS_UPGRADE_DIGEST", &cfg.Upgrade.Digest)

	// transition
	if err := setOptBool("HIOPS_TRANSITION_OBJECT_STORE_ENABLED", &cfg.Transition.ObjectStoreEnabled); err != nil {
		return err
	}
	setString("HIOPS_TRANSITION_OBJECT_STORE_ENDPOINT", &cfg.Transition.ObjectStoreEndpoint)
	setString("HIOPS_TRANSITION_OBJECT_STORE_BUCKET", &cfg.Transition.ObjectStoreBucket)
	setString("HIOPS_TRANSITION_OBJECT_STORE_ACCESS_KEY_FILE", &cfg.Transition.ObjectStoreAccessKeyFile)
	setString("HIOPS_TRANSITION_OBJECT_STORE_SECRET_KEY_FILE", &cfg.Transition.ObjectStoreSecretKeyFile)
	setString("HIOPS_TRANSITION_OBJECT_STORE_REGION", &cfg.Transition.ObjectStoreRegion)
	setString("HIOPS_TRANSITION_OBJECT_STORE_SIGNATURE", &cfg.Transition.ObjectStoreSignature)

	if err := setOptBool("HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ENABLED", &cfg.Transition.SoftwareObjectStoreEnabled); err != nil {
		return err
	}
	setString("HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ENDPOINT", &cfg.Transition.SoftwareObjectStoreEndpoint)
	setString("HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_BUCKET", &cfg.Transition.SoftwareObjectStoreBucket)
	setString("HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ACCESS_KEY_FILE", &cfg.Transition.SoftwareObjectStoreAccessKeyFile)
	setString("HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SECRET_KEY_FILE", &cfg.Transition.SoftwareObjectStoreSecretKeyFile)
	setString("HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_REGION", &cfg.Transition.SoftwareObjectStoreRegion)
	setString("HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SIGNATURE", &cfg.Transition.SoftwareObjectStoreSignature)
	setString("HIOPS_TRANSITION_SOFTWARE_SOURCES", &cfg.Transition.SoftwareSources)

	setString("HIOPS_TRANSITION_KITTING_REGISTRY_URL", &cfg.Transition.KittingRegistryURL)
	setString("HIOPS_TRANSITION_KITTING_REGISTRY_NAMESPACE", &cfg.Transition.KittingRegistryNamespace)
	setString("HIOPS_TRANSITION_KITTING_REGISTRIES_FILE", &cfg.Transition.KittingRegistriesFile)
	setString("HIOPS_TRANSITION_KITTING_REGISTRY_CA_CERT_FILE", &cfg.Transition.KittingRegistryCACertFile)
	if err := setBool("HIOPS_TRANSITION_KITTING_REGISTRY_ALLOW_INSECURE_HTTP", &cfg.Transition.KittingRegistryAllowInsecureHTTP); err != nil {
		return err
	}

	setString("HIOPS_TRANSITION_DELIVERY_SOURCE_BUCKET", &cfg.Transition.DeliverySourceBucket)
	setString("HIOPS_TRANSITION_DELIVERY_TEMPLATE_TARGET_DIR", &cfg.Transition.DeliveryTemplateTargetDir)
	setString("HIOPS_TRANSITION_DELIVERY_TEMPLATE_TARGET_BUCKET", &cfg.Transition.DeliveryTemplateTargetBucket)
	setString("HIOPS_TRANSITION_DELIVERY_PARAMETER_SOURCE_ID", &cfg.Transition.DeliveryParameterSourceID)

	setString("HIOPS_TRANSITION_IMPORT_PATH_KEYWORD", &cfg.Transition.ImportPathKeyword)
	if err := setInt("HIOPS_TRANSITION_IMPORT_DAY_COUNT", &cfg.Transition.ImportDayCount); err != nil {
		return err
	}

	setString("HIOPS_TRANSITION_UPSTREAMS", &cfg.Transition.Upstreams)
	setString("HIOPS_TRANSITION_STACK_STATUS_REGISTRATIONS", &cfg.Transition.StackStatusRegistrations)
	setString("HIOPS_TRANSITION_STACK_OPS_COMMANDS", &cfg.Transition.StackOpsCommands)
	setString("HIOPS_TRANSITION_INSTALLED_ENVIRONMENT", &cfg.Transition.InstalledEnvironment)
	setString("HIOPS_TRANSITION_INSTALLED_APP_ID", &cfg.Transition.InstalledAppID)

	return nil
}

// ReadSecretFile reads a single secret from path, trimming trailing CR/LF.
func ReadSecretFile(label, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("无法读取密钥文件 %s (%s): %w", label, path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("密钥文件 %s (%s) 必须为普通文件", label, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("无法读取密钥文件 %s (%s): %w", label, path, err)
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}

func loadSecrets(cfg Config) (Secrets, error) {
	var s Secrets
	var err error
	s.DatabaseURL = strings.TrimSpace(cfg.Database.URL)
	if strings.TrimSpace(cfg.Database.URLFile) != "" {
		if s.DatabaseURL, err = ReadSecretFile("database.url_file", cfg.Database.URLFile); err != nil {
			return Secrets{}, err
		}
	}
	var credPrev, auditPrev, auditGMPrev string
	for _, item := range []struct {
		label string
		path  string
		dest  *string
	}{
		{"security.initial_admin_password_file", cfg.Security.InitialAdminPasswordFile, &s.InitialAdminPassword},
		{"security.credential_key_file", cfg.Security.CredentialKeyFile, &s.CredentialKey},
		{"security.credential_key_previous_file", cfg.Security.CredentialKeyPreviousFile, &credPrev},
		{"security.config_work_key_file", cfg.Security.ConfigWorkKeyFile, &s.ConfigWorkKey},
		{"security.config_env_work_keys_file", cfg.Security.ConfigEnvWorkKeysFile, &s.ConfigEnvWorkKeys},
		{"security.sm4_work_key_file", cfg.Security.SM4WorkKeyFile, &s.SM4WorkKey},
		{"audit.hmac_key_file", cfg.Audit.HMACKeyFile, &s.AuditHMACKey},
		{"audit.hmac_key_previous_file", cfg.Audit.HMACKeyPreviousFile, &auditPrev},
		{"audit.gm_hmac_key_file", cfg.Audit.GMHMACKeyFile, &s.AuditGMHMACKey},
		{"audit.gm_hmac_key_previous_file", cfg.Audit.GMHMACKeyPreviousFile, &auditGMPrev},
		{"agent.token_file", cfg.Agent.TokenFile, &s.AgentToken},
		{"transition.object_store_access_key_file", cfg.Transition.ObjectStoreAccessKeyFile, &s.ObjectStoreAccessKey},
		{"transition.object_store_secret_key_file", cfg.Transition.ObjectStoreSecretKeyFile, &s.ObjectStoreSecretKey},
		{"transition.software_object_store_access_key_file", cfg.Transition.SoftwareObjectStoreAccessKeyFile, &s.SoftwareObjectStoreAccessKey},
		{"transition.software_object_store_secret_key_file", cfg.Transition.SoftwareObjectStoreSecretKeyFile, &s.SoftwareObjectStoreSecretKey},
		{"transition.kitting_registries_file", cfg.Transition.KittingRegistriesFile, &s.KittingRegistries},
		{"transition.kitting_registry_ca_cert_file", cfg.Transition.KittingRegistryCACertFile, &s.KittingRegistryCACertPEM},
	} {
		val, err := ReadSecretFile(item.label, item.path)
		if err != nil {
			return Secrets{}, err
		}
		*item.dest = val
	}
	if s.CredentialKey, err = composeCredentialKeySpec(s.CredentialKey, credPrev, cfg.Security.CredentialKeyID, cfg.Security.CredentialKeyPreviousID); err != nil {
		return Secrets{}, err
	}
	if s.AuditHMACKey, err = composeAuditKeySpec("audit.hmac_key_file", s.AuditHMACKey, auditPrev, cfg.Audit.HMACKeyID, cfg.Audit.HMACKeyPreviousID); err != nil {
		return Secrets{}, err
	}
	if s.AuditGMHMACKey, err = composeAuditKeySpec("audit.gm_hmac_key_file", s.AuditGMHMACKey, auditGMPrev, cfg.Audit.HMACKeyID, cfg.Audit.HMACKeyPreviousID); err != nil {
		return Secrets{}, err
	}
	return s, nil
}

func dsnHasPassword(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if u, err := url.Parse(trimmed); err == nil && u.Scheme != "" && u.User != nil {
		if _, ok := u.User.Password(); ok {
			return true
		}
	}
	// Keyword/value PostgreSQL DSN format: password=...
	for _, field := range strings.Fields(trimmed) {
		k, v, ok := strings.Cut(field, "=")
		if ok && strings.EqualFold(k, "password") && strings.Trim(v, "'\"") != "" {
			return true
		}
	}
	return false
}

// ValidateRequiredForRun ensures required startup settings exist for hiops admin config check.
func ValidateRequiredForRun(cfg Config, s Secrets) error {
	var missing []string
	if strings.TrimSpace(s.DatabaseURL) == "" {
		missing = append(missing, "database.url_file / HIOPS_DATABASE_URL_FILE（或不含密码的 database.url）")
	}
	if strings.TrimSpace(s.CredentialKey) == "" {
		missing = append(missing, "security.credential_key_file / HIOPS_SECURITY_CREDENTIAL_KEY_FILE")
	}
	if len(missing) > 0 {
		return fmt.Errorf("缺少必填配置项：%s", strings.Join(missing, "、"))
	}
	return nil
}

func Validate(cfg Config, s Secrets) error {
	if _, _, err := net.SplitHostPort(cfg.Server.Listen); err != nil {
		return fmt.Errorf("server.listen 格式无效（须为 host:port）: %w", err)
	}
	if ext := strings.TrimSpace(cfg.Server.ExternalURL); ext != "" {
		u, err := url.Parse(ext)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("server.external_url 必须为合法的 http 或 https 地址")
		}
	}
	if strings.TrimSpace(cfg.Database.URL) != "" && dsnHasPassword(cfg.Database.URL) {
		return errors.New("database.url / HIOPS_DATABASE_URL 包含密码，请改用 database.url_file / HIOPS_DATABASE_URL_FILE 指定连接串文件")
	}
	if cfg.Database.MaxOpenConns < 1 {
		return errors.New("database.max_open_conns 必须大于 0")
	}
	if cfg.Database.MaxIdleConns < 0 || cfg.Database.MaxIdleConns > cfg.Database.MaxOpenConns {
		return errors.New("database.max_idle_conns 必须介于 0 与 max_open_conns 之间")
	}

	alg := strings.ToLower(strings.TrimSpace(cfg.Security.EncryptAlgorithm))
	if alg != "" && alg != "aes" && alg != "sm4" {
		return errors.New("security.encrypt_algorithm 仅支持 aes 或 sm4")
	}
	if strings.TrimSpace(s.CredentialKey) != "" {
		if _, err := composeCredentialKeySpec(s.CredentialKey, "", "", ""); err != nil {
			return err
		}
	}
	switch len(s.ConfigWorkKey) {
	case 0, 16, 24, 32:
	default:
		return errors.New("HIOPS_SECURITY_CONFIG_WORK_KEY_FILE 内容必须为空或为 16、24、32 字节的 AES 工作密钥")
	}
	if strings.TrimSpace(s.ConfigEnvWorkKeys) != "" {
		if err := validateEnvWorkKeysJSON(s.ConfigEnvWorkKeys); err != nil {
			return err
		}
	}
	if s.SM4WorkKey != "" {
		if !validSM4Key(s.SM4WorkKey) {
			return errors.New("HIOPS_SECURITY_SM4_WORK_KEY_FILE 内容必须为空、32 位十六进制字符串或 16 字节密钥")
		}
	}
	if alg == "sm4" && strings.TrimSpace(s.SM4WorkKey) == "" {
		return errors.New("启用 SM4 加密算法时必须配置 HIOPS_SECURITY_SM4_WORK_KEY_FILE")
	}

	if strings.TrimSpace(s.AuditHMACKey) != "" && strings.HasPrefix(strings.TrimSpace(s.AuditHMACKey), "{") {
		if err := validateAuditKeyringJSON("audit.hmac_key_file", s.AuditHMACKey); err != nil {
			return err
		}
	}
	if strings.TrimSpace(s.AuditGMHMACKey) != "" && strings.HasPrefix(strings.TrimSpace(s.AuditGMHMACKey), "{") {
		if err := validateAuditKeyringJSON("audit.gm_hmac_key_file", s.AuditGMHMACKey); err != nil {
			return err
		}
	}
	if cfg.Audit.GMHMACEnabled && strings.TrimSpace(s.AuditGMHMACKey) == "" {
		return errors.New("启用 HIOPS_AUDIT_GM_HMAC_ENABLED 时必须配置 HIOPS_AUDIT_GM_HMAC_KEY_FILE")
	}
	if cfg.Audit.OperationLogDays < 0 {
		return errors.New("HIOPS_AUDIT_OPERATION_LOG_DAYS 必须为非负整数")
	}
	if cfg.Delivery.ParameterArchiveMonths < 0 {
		return errors.New("HIOPS_DELIVERY_PARAMETER_ARCHIVE_MONTHS 必须为非负整数")
	}
	if tz := strings.TrimSpace(cfg.Maintenance.Timezone); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return fmt.Errorf("HIOPS_MAINTENANCE_TIMEZONE 时区无效: %s", tz)
		}
	}
	if scope := strings.TrimSpace(cfg.Agent.SystemdScope); scope != "" && scope != "system" && scope != "user" {
		return errors.New("HIOPS_AGENT_SYSTEMD_SCOPE 仅支持 system 或 user")
	}
	if digest := strings.TrimSpace(cfg.Upgrade.Digest); digest != "" {
		if len(digest) != 64 {
			return errors.New("HIOPS_UPGRADE_DIGEST 必须为 64 位十六进制 SHA-256 摘要")
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return errors.New("HIOPS_UPGRADE_DIGEST 必须为 64 位十六进制 SHA-256 摘要")
		}
	}
	if state := strings.TrimSpace(cfg.Upgrade.StateDir); state != "" && !filepath.IsAbs(state) {
		return errors.New("HIOPS_UPGRADE_STATE_DIR 必须为绝对路径")
	}

	// transition validation
	if err := validateTransition(cfg.Transition, s); err != nil {
		return err
	}
	return nil
}

func validateTransition(t TransitionConfig, s Secrets) error {
	if err := validateObjectStoreSig("transition.object_store_signature", t.ObjectStoreSignature); err != nil {
		return err
	}
	if err := validateObjectStoreSig("transition.software_object_store_signature", t.SoftwareObjectStoreSignature); err != nil {
		return err
	}
	if t.ObjectStoreEnabled != nil && *t.ObjectStoreEnabled && strings.TrimSpace(t.ObjectStoreEndpoint) == "" {
		return errors.New("启用 transition.object_store_enabled 时必须配置 transition.object_store_endpoint")
	}
	if t.SoftwareObjectStoreEnabled != nil && *t.SoftwareObjectStoreEnabled && strings.TrimSpace(t.SoftwareObjectStoreEndpoint) == "" {
		return errors.New("启用 transition.software_object_store_enabled 时必须配置 transition.software_object_store_endpoint")
	}
	if t.ImportDayCount < 0 {
		return errors.New("transition.import_day_count 必须为非负整数")
	}
	if strings.TrimSpace(s.KittingRegistries) != "" {
		if err := validateSingleJSONObject("transition.kitting_registries_file", s.KittingRegistries); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.Upstreams) != "" {
		if err := validateSingleJSONObject("transition.upstreams", t.Upstreams); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.StackStatusRegistrations) != "" {
		if err := validateSingleJSONArray("transition.stack_status_registrations", t.StackStatusRegistrations); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.StackOpsCommands) != "" {
		if err := validateSingleJSONArray("transition.stack_ops_commands", t.StackOpsCommands); err != nil {
			return err
		}
	}
	if err := validateTransitionID("transition.installed_environment", t.InstalledEnvironment); err != nil {
		return err
	}
	if err := validateTransitionID("transition.installed_app_id", t.InstalledAppID); err != nil {
		return err
	}
	return nil
}

func validateObjectStoreSig(name, sig string) error {
	v := strings.ToLower(strings.TrimSpace(sig))
	if v != "" && v != "v2" && v != "v4" {
		return fmt.Errorf("%s 仅支持 v2 或 v4", name)
	}
	return nil
}

func validateTransitionID(name, value string) error {
	if value == "" {
		return nil
	}
	if !utf8.ValidString(value) || strings.TrimSpace(value) != value || len(value) > 128 || strings.ContainsFunc(value, unicode.IsControl) {
		return fmt.Errorf("%s 格式无效", name)
	}
	return nil
}

func validateSingleJSONObject(label, raw string) error {
	dec := json.NewDecoder(strings.NewReader(raw))
	var parsed map[string]any
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return fmt.Errorf("%s 必须为合法 JSON 对象", label)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%s 必须为单个 JSON 对象", label)
	}
	return nil
}

func validateSingleJSONArray(label, raw string) error {
	dec := json.NewDecoder(strings.NewReader(raw))
	var parsed []any
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return fmt.Errorf("%s 必须为合法 JSON 数组", label)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%s 必须为单个 JSON 数组", label)
	}
	return nil
}

func validSM4Key(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 32 {
		if b, err := hex.DecodeString(trimmed); err == nil && len(b) == 16 {
			return true
		}
	}
	return len(raw) == 16
}

func validateEnvWorkKeysJSON(raw string) error {
	dec := json.NewDecoder(strings.NewReader(raw))
	var parsed map[string]string
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return errors.New("HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE 内容必须为环境 ID 到 16、24 或 32 字节 AES 工作密钥的 JSON 对象")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE 内容必须为单个 JSON 对象")
	}
	for _, val := range parsed {
		switch len(val) {
		case 16, 24, 32:
		default:
			return errors.New("HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE 包含长度非 16、24 或 32 字节的密钥")
		}
	}
	return nil
}

// RedactDSN returns a display-safe version of a PostgreSQL DSN with credentials removed.
func RedactDSN(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "(未配置)"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return "(已配置)"
	}
	return u.Redacted()
}

func fileStatus(path, value string) string {
	if strings.TrimSpace(path) != "" || value != "" {
		return "已配置(文件)"
	}
	return "未配置"
}

func configuredStatus(active bool) string {
	if active {
		return "已配置"
	}
	return "未配置"
}

func textOrUnset(v string) string {
	if strings.TrimSpace(v) == "" {
		return "(未配置)"
	}
	return strings.TrimSpace(v)
}

// Summary formats a sanitized startup configuration overview containing no secrets.
func (c Config) Summary(s Secrets) string {
	alg := strings.ToLower(strings.TrimSpace(c.Security.EncryptAlgorithm))
	if alg == "" {
		alg = "aes"
	}
	tz := strings.TrimSpace(c.Maintenance.Timezone)
	if tz == "" {
		tz = "系统默认"
	}
	t := c.Transition
	var b strings.Builder
	b.WriteString("Hand Infra OPS 配置摘要（不含密钥）:\n")
	fmt.Fprintf(&b, "  server.listen=%s server.lan_ip=%s server.external_url=%s server.secure_cookie=%t server.agent_binary=%s\n",
		c.Server.Listen, textOrUnset(c.Server.LANIP), textOrUnset(c.Server.ExternalURL), c.Server.SecureCookie, textOrUnset(c.Server.AgentBinary))
	fmt.Fprintf(&b, "  database.url=%s database.max_open_conns=%d database.max_idle_conns=%d\n",
		RedactDSN(s.DatabaseURL), c.Database.MaxOpenConns, c.Database.MaxIdleConns)
	fmt.Fprintf(&b, "  security.encrypt_algorithm=%s security.credential_key=%s security.config_work_key=%s security.config_env_work_keys=%s security.sm4_work_key=%s security.initial_admin_password=%s (出站地址防护见系统管理 › 集成配置 › 安全)\n",
		alg,
		credentialKeySummary(c.Security.CredentialKeyFile, s.CredentialKey),
		fileStatus(c.Security.ConfigWorkKeyFile, s.ConfigWorkKey),
		fileStatus(c.Security.ConfigEnvWorkKeysFile, s.ConfigEnvWorkKeys),
		fileStatus(c.Security.SM4WorkKeyFile, s.SM4WorkKey),
		fileStatus(c.Security.InitialAdminPasswordFile, s.InitialAdminPassword))
	fmt.Fprintf(&b, "  delivery.kit_root=%s delivery.parameter_archive_months=%d\n",
		textOrUnset(c.Delivery.KitRoot), c.Delivery.ParameterArchiveMonths)
	fmt.Fprintf(&b, "  software.package_root=%s software.stage_dir=%s software.manual_upload=%t\n",
		textOrUnset(c.Software.PackageRoot), textOrUnset(c.Software.StageDir), c.Software.ManualUpload)
	fmt.Fprintf(&b, "  exec.salt_error_keywords=%s\n", textOrUnset(c.Exec.SaltErrorKeywords))
	fmt.Fprintf(&b, "  audit.hmac_key=%s audit.gm_hmac_enabled=%t audit.gm_hmac_key=%s audit.operation_log_days=%d\n",
		auditKeySummary(c.Audit.HMACKeyFile, s.AuditHMACKey), c.Audit.GMHMACEnabled, auditKeySummary(c.Audit.GMHMACKeyFile, s.AuditGMHMACKey), c.Audit.OperationLogDays)
	fmt.Fprintf(&b, "  maintenance.timezone=%s\n", tz)
	fmt.Fprintf(&b, "  upgrade.state_dir=%s upgrade.dir=%s upgrade.digest=%s\n",
		textOrUnset(c.Upgrade.StateDir), textOrUnset(c.Upgrade.Dir), textOrUnset(c.Upgrade.Digest))
	fmt.Fprintf(&b, "  transition.object_store=%s transition.software_object_store=%s transition.software_sources=%s\n",
		configuredStatus(t.ObjectStoreActive()),
		configuredStatus(t.SoftwareObjectStoreActive()),
		configuredStatus(strings.TrimSpace(t.SoftwareSources) != ""))
	fmt.Fprintf(&b, "  transition.kitting_registry=%s transition.kitting_registries=%s transition.kitting_registry_ca_cert=%s transition.kitting_registry_allow_insecure_http=%t\n",
		configuredStatus(strings.TrimSpace(t.KittingRegistryURL) != "" || strings.TrimSpace(t.KittingRegistryNamespace) != ""),
		fileStatus(t.KittingRegistriesFile, s.KittingRegistries),
		fileStatus(t.KittingRegistryCACertFile, s.KittingRegistryCACertPEM),
		t.KittingRegistryAllowInsecureHTTP)
	fmt.Fprintf(&b, "  transition.delivery_source_bucket=%s transition.delivery_template_target_dir=%s transition.delivery_template_target_bucket=%s transition.delivery_parameter_source_id=%s\n",
		configuredStatus(strings.TrimSpace(t.DeliverySourceBucket) != ""),
		configuredStatus(strings.TrimSpace(t.DeliveryTemplateTargetDir) != ""),
		configuredStatus(strings.TrimSpace(t.DeliveryTemplateTargetBucket) != ""),
		configuredStatus(strings.TrimSpace(t.DeliveryParameterSourceID) != ""))
	fmt.Fprintf(&b, "  transition.import_path_keyword=%s transition.import_day_count=%s transition.upstreams=%s\n",
		configuredStatus(strings.TrimSpace(t.ImportPathKeyword) != ""),
		configuredStatus(t.ImportDayCount > 0),
		configuredStatus(strings.TrimSpace(t.Upstreams) != ""))
	fmt.Fprintf(&b, "  transition.stack_status_registrations=%s transition.stack_ops_commands=%s transition.installed_environment=%s transition.installed_app_id=%s\n",
		configuredStatus(strings.TrimSpace(t.StackStatusRegistrations) != ""),
		configuredStatus(strings.TrimSpace(t.StackOpsCommands) != ""),
		configuredStatus(strings.TrimSpace(t.InstalledEnvironment) != ""),
		configuredStatus(strings.TrimSpace(t.InstalledAppID) != ""))
	for _, w := range c.Warnings(s) {
		fmt.Fprintf(&b, "  [警告] %s\n", w)
	}
	return b.String()
}

// Warnings returns non-fatal configuration warnings displayed by hiops admin config check and startup logs.
func (c Config) Warnings(s Secrets) []string {
	var warnings []string
	if strings.TrimSpace(s.AuditHMACKey) == "" && (!c.Audit.GMHMACEnabled || strings.TrimSpace(s.AuditGMHMACKey) == "") {
		warnings = append(warnings, "未配置 audit.hmac_key_file（或国密 HMAC 密钥），新写入的审计记录将标记为“未签名”")
	}
	if strings.TrimSpace(c.Transition.StackOpsCommands) != "" {
		warnings = append(warnings, "transition.stack_ops_commands 已迁至部署模板“堆栈运维”页签维护，当前运行不再读取该配置；请使用 hiops migrate --upgrade-from-previous 导入数据库")
	}
	return warnings
}

func checkMovedYAMLKeys(raw []byte) error {
	var top map[string]any
	if err := yaml.Unmarshal(raw, &top); err != nil {
		return nil
	}
	for section, keys := range movedSystemSettingYAMLHints {
		sub, ok := top[section].(map[string]any)
		if !ok {
			continue
		}
		for key, hint := range keys {
			if _, present := sub[key]; present {
				return errors.New(hint)
			}
		}
	}
	return nil
}
