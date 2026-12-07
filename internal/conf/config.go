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
	InitialAdminPasswordFile string `yaml:"initial_admin_password_file"`
	CredentialKeyFile        string `yaml:"credential_key_file"`
	ConfigWorkKeyFile        string `yaml:"config_work_key_file"`
	ConfigEnvWorkKeysFile    string `yaml:"config_env_work_keys_file"`
	SM4WorkKeyFile           string `yaml:"sm4_work_key_file"`
	EncryptAlgorithm         string `yaml:"encrypt_algorithm"`
	OutboundAllowlist        string `yaml:"outbound_allowlist"`
	OutboundStrict           bool   `yaml:"outbound_strict"`
	SensitiveWords           string `yaml:"sensitive_words"`
	SessionTTL               string `yaml:"session_ttl"`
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
	HMACKeyFile      string `yaml:"hmac_key_file"`
	GMHMACEnabled    bool   `yaml:"gm_hmac_enabled"`
	GMHMACKeyFile    string `yaml:"gm_hmac_key_file"`
	OperationLogDays int    `yaml:"operation_log_days"`
}

type MaintenanceConfig struct {
	Timezone string `yaml:"timezone"`
}

type UpgradeConfig struct {
	StateDir string `yaml:"state_dir"`
	Dir      string `yaml:"dir"`
	Digest   string `yaml:"digest"`
}

// Secrets holds secret values loaded exclusively from *_FILE paths.
type Secrets struct {
	DatabaseURL          string
	InitialAdminPassword string
	CredentialKey        string
	ConfigWorkKey        string
	ConfigEnvWorkKeys    string
	SM4WorkKey           string
	AuditHMACKey         string
	AuditGMHMACKey       string
	AgentToken           string
}

var secretDirectHints = map[string]string{
	"HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD": "HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE",
	"HIOPS_SECURITY_CREDENTIAL_KEY":         "HIOPS_SECURITY_CREDENTIAL_KEY_FILE",
	"HIOPS_SECURITY_CONFIG_WORK_KEY":        "HIOPS_SECURITY_CONFIG_WORK_KEY_FILE",
	"HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS":   "HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE",
	"HIOPS_SECURITY_SM4_WORK_KEY":           "HIOPS_SECURITY_SM4_WORK_KEY_FILE",
	"HIOPS_AUDIT_HMAC_KEY":                  "HIOPS_AUDIT_HMAC_KEY_FILE",
	"HIOPS_AUDIT_GM_HMAC_KEY":               "HIOPS_AUDIT_GM_HMAC_KEY_FILE",
	"HIOPS_AGENT_TOKEN":                     "HIOPS_AGENT_TOKEN_FILE",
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
	"HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE": true,
	"HIOPS_SECURITY_CREDENTIAL_KEY_FILE":         true,
	"HIOPS_SECURITY_CONFIG_WORK_KEY_FILE":        true,
	"HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE":   true,
	"HIOPS_SECURITY_SM4_WORK_KEY_FILE":           true,
	"HIOPS_SECURITY_ENCRYPT_ALGORITHM":           true,
	"HIOPS_SECURITY_OUTBOUND_ALLOWLIST":          true,
	"HIOPS_SECURITY_OUTBOUND_STRICT":             true,
	"HIOPS_SECURITY_SENSITIVE_WORDS":             true,
	"HIOPS_SECURITY_SESSION_TTL":                 true,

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
	"HIOPS_AUDIT_GM_HMAC_ENABLED":    true,
	"HIOPS_AUDIT_GM_HMAC_KEY_FILE":   true,
	"HIOPS_AUDIT_HMAC_KEY_FILE":      true,
	"HIOPS_AUDIT_OPERATION_LOG_DAYS": true,

	// maintenance
	"HIOPS_MAINTENANCE_TIMEZONE": true,

	// upgrade
	"HIOPS_UPGRADE_STATE_DIR": true,
	"HIOPS_UPGRADE_DIR":       true,
	"HIOPS_UPGRADE_DIGEST":    true,

	// script runtime helper variable (non-config)
	"HIOPS_BUILTIN_SECRET_PASS": true,

	// documented test-harness variables
	"HIOPS_PARAM":                           true,
	"HIOPS_TEST_AGENT_BIN":                  true,
	"HIOPS_TEST_BACKGROUND_SCHEMA":          true,
	"HIOPS_TEST_CATALOG_DSN":                true,
	"HIOPS_TEST_CONTROL_ROUNDS":             true,
	"HIOPS_TEST_CONTROL_SCHEMA":             true,
	"HIOPS_TEST_DATABASE_URL":               true,
	"HIOPS_TEST_EMPTY_STORAGE_RESUME_DSN":   true,
	"HIOPS_TEST_EXPECT_GLOBAL_WRITE_LOCK":   true,
	"HIOPS_TEST_HANDOFF_DSN":                true,
	"HIOPS_TEST_MIDDLE_IMAGE_RESUME_DSN":    true,
	"HIOPS_TEST_OCI_REGISTRY":               true,
	"HIOPS_TEST_ORPHAN_DOWNLOAD_STAGE":      true,
	"HIOPS_TEST_RELEASE_DSN":                true,
	"HIOPS_TEST_SALT_3008_6_ARCHIVE":        true,
	"HIOPS_TEST_SALT_3008_6_IMAGE":          true,
	"HIOPS_TEST_SALT_FILE_CONFIG":           true,
	"HIOPS_TEST_SALT_OPS_CHILD":             true,
	"HIOPS_TEST_SALT_OPS_CONFIG":            true,
	"HIOPS_TEST_SALT_PRESENCE_CHILD":        true,
	"HIOPS_TEST_UNIT_CONFIG":                true,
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
	if cfg.Database.URL == "" && cfg.Database.URLFile == "" {
		if v := env["DATABASE_URL"]; v != "" {
			cfg.Database.URL = v
		}
	}
	if err := setInt("HIOPS_DATABASE_MAX_OPEN_CONNS", &cfg.Database.MaxOpenConns); err != nil {
		return err
	}
	if err := setInt("HIOPS_DATABASE_MAX_IDLE_CONNS", &cfg.Database.MaxIdleConns); err != nil {
		return err
	}

	// security
	setString("HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE", &cfg.Security.InitialAdminPasswordFile)
	setString("HIOPS_SECURITY_CREDENTIAL_KEY_FILE", &cfg.Security.CredentialKeyFile)
	setString("HIOPS_SECURITY_CONFIG_WORK_KEY_FILE", &cfg.Security.ConfigWorkKeyFile)
	setString("HIOPS_SECURITY_CONFIG_ENV_WORK_KEYS_FILE", &cfg.Security.ConfigEnvWorkKeysFile)
	setString("HIOPS_SECURITY_SM4_WORK_KEY_FILE", &cfg.Security.SM4WorkKeyFile)
	setString("HIOPS_SECURITY_ENCRYPT_ALGORITHM", &cfg.Security.EncryptAlgorithm)
	setString("HIOPS_SECURITY_OUTBOUND_ALLOWLIST", &cfg.Security.OutboundAllowlist)
	if err := setBool("HIOPS_SECURITY_OUTBOUND_STRICT", &cfg.Security.OutboundStrict); err != nil {
		return err
	}
	setString("HIOPS_SECURITY_SENSITIVE_WORDS", &cfg.Security.SensitiveWords)
	setString("HIOPS_SECURITY_SESSION_TTL", &cfg.Security.SessionTTL)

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
	if err := setBool("HIOPS_AUDIT_GM_HMAC_ENABLED", &cfg.Audit.GMHMACEnabled); err != nil {
		return err
	}
	setString("HIOPS_AUDIT_GM_HMAC_KEY_FILE", &cfg.Audit.GMHMACKeyFile)
	if err := setInt("HIOPS_AUDIT_OPERATION_LOG_DAYS", &cfg.Audit.OperationLogDays); err != nil {
		return err
	}

	// maintenance
	setString("HIOPS_MAINTENANCE_TIMEZONE", &cfg.Maintenance.Timezone)

	// upgrade
	setString("HIOPS_UPGRADE_STATE_DIR", &cfg.Upgrade.StateDir)
	setString("HIOPS_UPGRADE_DIR", &cfg.Upgrade.Dir)
	setString("HIOPS_UPGRADE_DIGEST", &cfg.Upgrade.Digest)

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
	for _, item := range []struct {
		label string
		path  string
		dest  *string
	}{
		{"security.initial_admin_password_file", cfg.Security.InitialAdminPasswordFile, &s.InitialAdminPassword},
		{"security.credential_key_file", cfg.Security.CredentialKeyFile, &s.CredentialKey},
		{"security.config_work_key_file", cfg.Security.ConfigWorkKeyFile, &s.ConfigWorkKey},
		{"security.config_env_work_keys_file", cfg.Security.ConfigEnvWorkKeysFile, &s.ConfigEnvWorkKeys},
		{"security.sm4_work_key_file", cfg.Security.SM4WorkKeyFile, &s.SM4WorkKey},
		{"audit.hmac_key_file", cfg.Audit.HMACKeyFile, &s.AuditHMACKey},
		{"audit.gm_hmac_key_file", cfg.Audit.GMHMACKeyFile, &s.AuditGMHMACKey},
		{"agent.token_file", cfg.Agent.TokenFile, &s.AgentToken},
	} {
		val, err := ReadSecretFile(item.label, item.path)
		if err != nil {
			return Secrets{}, err
		}
		*item.dest = val
	}
	return s, nil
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
	if s.CredentialKey != "" {
		raw, err := hex.DecodeString(strings.TrimSpace(s.CredentialKey))
		if err != nil || len(raw) != 32 {
			return errors.New("HIOPS_SECURITY_CREDENTIAL_KEY_FILE 内容必须为空或 64 位十六进制（32 字节）密钥")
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
	if ttl := strings.TrimSpace(cfg.Security.SessionTTL); ttl != "" {
		d, err := time.ParseDuration(ttl)
		if err != nil || d <= 0 {
			return errors.New("security.session_ttl 必须为正时长（如 12h）")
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
	var b strings.Builder
	b.WriteString("Hand Infra OPS 配置摘要（不含密钥）:\n")
	fmt.Fprintf(&b, "  server.listen=%s server.lan_ip=%s server.external_url=%s server.secure_cookie=%t server.agent_binary=%s\n",
		c.Server.Listen, textOrUnset(c.Server.LANIP), textOrUnset(c.Server.ExternalURL), c.Server.SecureCookie, textOrUnset(c.Server.AgentBinary))
	fmt.Fprintf(&b, "  database.url=%s database.max_open_conns=%d database.max_idle_conns=%d\n",
		RedactDSN(s.DatabaseURL), c.Database.MaxOpenConns, c.Database.MaxIdleConns)
	fmt.Fprintf(&b, "  security.encrypt_algorithm=%s security.outbound_strict=%t security.outbound_allowlist=%s security.credential_key=%s security.config_work_key=%s security.config_env_work_keys=%s security.sm4_work_key=%s security.initial_admin_password=%s\n",
		alg, c.Security.OutboundStrict, textOrUnset(c.Security.OutboundAllowlist),
		fileStatus(c.Security.CredentialKeyFile, s.CredentialKey),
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
		fileStatus(c.Audit.HMACKeyFile, s.AuditHMACKey), c.Audit.GMHMACEnabled, fileStatus(c.Audit.GMHMACKeyFile, s.AuditGMHMACKey), c.Audit.OperationLogDays)
	fmt.Fprintf(&b, "  maintenance.timezone=%s\n", tz)
	fmt.Fprintf(&b, "  upgrade.state_dir=%s upgrade.dir=%s upgrade.digest=%s\n",
		textOrUnset(c.Upgrade.StateDir), textOrUnset(c.Upgrade.Dir), textOrUnset(c.Upgrade.Digest))
	return b.String()
}
