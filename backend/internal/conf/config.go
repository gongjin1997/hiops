// Package conf loads and validates Hand Infra OPS configuration from hiops.yaml
// and HIOPS_<SECTION>_<KEY> environment overrides.
package conf

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const DefaultConfigPath = "/etc/hiops/hiops.yaml"

type Config struct {
	Server   ServerConfig   `yaml:"server"`
	Database DatabaseConfig `yaml:"database"`
	Security SecurityConfig `yaml:"security"`
	Agent    AgentConfig    `yaml:"agent"`
	Delivery DeliveryConfig `yaml:"delivery"`
	Software SoftwareConfig `yaml:"software"`
	Audit    AuditConfig    `yaml:"audit"`
	Upgrade  UpgradeConfig  `yaml:"upgrade"`
}

type ServerConfig struct {
	Listen       string `yaml:"listen"`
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
	PeerChecksFile     string `yaml:"peer_checks_file"`
	ReportInventory    bool   `yaml:"report_inventory"`
	SystemdScope       string `yaml:"systemd_scope"`
	SupervisorState    string `yaml:"supervisor_state"`
	SupervisorReleases string `yaml:"supervisor_releases"`
	SupervisorTrust    string `yaml:"supervisor_trust"`
}

type DeliveryConfig struct {
	KitRoot        string `yaml:"kit_root"`
	PrecheckMaxAge string `yaml:"precheck_max_age"`
}

type SoftwareConfig struct {
	PackageRoot string `yaml:"package_root"`
	StageDir    string `yaml:"stage_dir"`
}

type AuditConfig struct {
	HMACKeyFile           string `yaml:"hmac_key_file"`
	HMACKeyID             string `yaml:"hmac_key_id"`
	HMACKeyPreviousFile   string `yaml:"hmac_key_previous_file"`
	HMACKeyPreviousID     string `yaml:"hmac_key_previous_id"`
	GMHMACEnabled         bool   `yaml:"gm_hmac_enabled"`
	GMHMACKeyFile         string `yaml:"gm_hmac_key_file"`
	GMHMACKeyPreviousFile string `yaml:"gm_hmac_key_previous_file"`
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
	AuditHMACKey         string
	AuditGMHMACKey       string
	AgentToken           string
}

// SecretDirectHintsForTest returns a copy of direct-secret env vars and their required *_FILE hints.
func SecretDirectHintsForTest() map[string]string {
	out := make(map[string]string, len(secretDirectHints))
	for k, v := range secretDirectHints {
		out[k] = v
	}
	return out
}

var secretDirectHints = map[string]string{
	"HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD":  "HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE",
	"HIOPS_SECURITY_CREDENTIAL_KEY":          "HIOPS_SECURITY_CREDENTIAL_KEY_FILE",
	"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS": "HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_FILE",
	"HIOPS_AUDIT_HMAC_KEY":                   "HIOPS_AUDIT_HMAC_KEY_FILE",
	"HIOPS_AUDIT_HMAC_KEY_PREVIOUS":          "HIOPS_AUDIT_HMAC_KEY_PREVIOUS_FILE",
	"HIOPS_AUDIT_GM_HMAC_KEY":                "HIOPS_AUDIT_GM_HMAC_KEY_FILE",
	"HIOPS_AUDIT_GM_HMAC_KEY_PREVIOUS":       "HIOPS_AUDIT_GM_HMAC_KEY_PREVIOUS_FILE",
	"HIOPS_AGENT_TOKEN":                      "HIOPS_AGENT_TOKEN_FILE",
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
		Delivery: DeliveryConfig{
			PrecheckMaxAge: "24h",
		},
	}
}

// LoadOptions controls optional secret-file tolerance during special CLI flows (such as admin init).
type LoadOptions struct {
	// AllowMissingInitialAdminPasswordFile skips os.ErrNotExist when reading
	// security.initial_admin_password_file so `hiops admin init` can create it at that path (W12).
	AllowMissingInitialAdminPasswordFile bool
}

// LoadDefault loads configuration from configPath (or HIOPS_CONFIG_FILE / DefaultConfigPath)
// and applies overrides from os.Environ().
func LoadDefault(configPath string) (Config, Secrets, error) {
	return Load(configPath, os.Environ())
}

// LoadForInit loads configuration for `hiops admin init`, allowing the configured
// initial admin password file to not exist yet because init will create it.
func LoadForInit(configPath string) (Config, Secrets, error) {
	return LoadWithOptions(configPath, os.Environ(), LoadOptions{AllowMissingInitialAdminPasswordFile: true})
}

// Load reads YAML configuration, applies HIOPS_* environment overrides,
// reads *_FILE secrets, and validates all fields.
func Load(configPath string, environ []string) (Config, Secrets, error) {
	return LoadWithOptions(configPath, environ, LoadOptions{})
}

// LoadWithOptions reads YAML configuration, applies HIOPS_* overrides, reads *_FILE secrets, and validates all fields.
func LoadWithOptions(configPath string, environ []string, opts LoadOptions) (Config, Secrets, error) {
	cfg := Default()
	setters := cfg.envSetters()
	envMap, err := parseEnv(environ, setters)
	if err != nil {
		return Config{}, Secrets{}, err
	}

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

	for _, key := range slices.Sorted(maps.Keys(envMap)) {
		if set := setters[key]; set != nil {
			if err := set(envMap[key]); err != nil {
				return Config{}, Secrets{}, fmt.Errorf("配置项 %s %w", key, err)
			}
		}
	}

	secrets, err := loadSecrets(cfg, opts)
	if err != nil {
		return Config{}, Secrets{}, err
	}

	if err := Validate(cfg, secrets); err != nil {
		return Config{}, Secrets{}, err
	}

	return cfg, secrets, nil
}

func parseEnv(environ []string, setters map[string]envSetter) (map[string]string, error) {
	out := make(map[string]string)
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !strings.HasPrefix(key, "HIOPS_") {
			continue
		}
		if replacement, isDirectSecret := secretDirectHints[key]; isDirectSecret {
			if strings.TrimSpace(value) != "" {
				return nil, fmt.Errorf("密钥配置项 %s 不能直接通过环境变量传入，请改用 %s 指定密钥文件", key, replacement)
			}
			continue
		}
		set, registered := setters[key]
		if !registered {
			return nil, fmt.Errorf("存在无法识别的配置环境变量 %s", key)
		}
		if set != nil || key == "HIOPS_CONFIG_FILE" {
			out[key] = value
		}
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

const inventoryKey = "HIOPS_AGENT_REPORT_INVENTORY"

// ForegroundInventory reads the same switch as normal startup. Enrollment
// must not load the platform configuration or open any server secret files.
func ForegroundInventory() (bool, error) {
	cfg := Default()
	if raw, ok := os.LookupEnv(inventoryKey); ok {
		if err := cfg.envSetters()[inventoryKey](raw); err != nil {
			return false, fmt.Errorf("配置项 %s %w", inventoryKey, err)
		}
	}
	return cfg.Agent.ReportInventory, nil
}

type envSetter func(string) error

// Only explicitly bound settings may override YAML. Nil entries are read
// separately by the launcher, bootstrap, script runtime or test harness.
func (cfg *Config) envSetters() map[string]envSetter {
	text := func(dst *string) envSetter {
		return func(v string) error { *dst = v; return nil }
	}
	boolean := func(dst *bool) envSetter {
		return func(v string) error {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "", "false", "0":
				*dst = false
			case "true", "1":
				*dst = true
			default:
				return errors.New("仅支持 true、false、1 或 0")
			}
			return nil
		}
	}
	integer := func(dst *int) envSetter {
		return func(v string) error {
			raw := strings.TrimSpace(v)
			if raw == "" {
				raw = "0"
			}
			n, err := strconv.Atoi(raw)
			if err != nil {
				return errors.New("必须为整数")
			}
			*dst = n
			return nil
		}
	}
	return map[string]envSetter{
		"HIOPS_SERVER_LISTEN": func(v string) error {
			if listen := strings.TrimSpace(v); listen != "" {
				cfg.Server.Listen = listen
			}
			return nil
		},
		"HIOPS_SERVER_LAN_IP":                         text(&cfg.Server.LANIP),
		"HIOPS_SERVER_SECURE_COOKIE":                  boolean(&cfg.Server.SecureCookie),
		"HIOPS_SERVER_AGENT_BINARY":                   text(&cfg.Server.AgentBinary),
		"HIOPS_DATABASE_URL":                          text(&cfg.Database.URL),
		"HIOPS_DATABASE_URL_FILE":                     text(&cfg.Database.URLFile),
		"HIOPS_DATABASE_MAX_OPEN_CONNS":               integer(&cfg.Database.MaxOpenConns),
		"HIOPS_DATABASE_MAX_IDLE_CONNS":               integer(&cfg.Database.MaxIdleConns),
		"HIOPS_SECURITY_INITIAL_ADMIN_PASSWORD_FILE":  text(&cfg.Security.InitialAdminPasswordFile),
		"HIOPS_SECURITY_CREDENTIAL_KEY_FILE":          text(&cfg.Security.CredentialKeyFile),
		"HIOPS_SECURITY_CREDENTIAL_KEY_ID":            text(&cfg.Security.CredentialKeyID),
		"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_FILE": text(&cfg.Security.CredentialKeyPreviousFile),
		"HIOPS_SECURITY_CREDENTIAL_KEY_PREVIOUS_ID":   text(&cfg.Security.CredentialKeyPreviousID),
		"HIOPS_AGENT_SERVER":                          text(&cfg.Agent.Server),
		"HIOPS_AGENT_NODE_ID":                         text(&cfg.Agent.NodeID),
		"HIOPS_AGENT_TOKEN_FILE":                      text(&cfg.Agent.TokenFile),
		"HIOPS_AGENT_ROOT":                            text(&cfg.Agent.Root),
		"HIOPS_AGENT_ALLOW_HTTP":                      boolean(&cfg.Agent.AllowHTTP),
		"HIOPS_AGENT_ENROLLMENT_STATE":                text(&cfg.Agent.EnrollmentState),
		"HIOPS_AGENT_EXCHANGE_ROOT":                   text(&cfg.Agent.ExchangeRoot),
		"HIOPS_AGENT_EXCHANGE_PREFIX":                 text(&cfg.Agent.ExchangePrefix),
		"HIOPS_AGENT_SERVICES_FILE":                   text(&cfg.Agent.ServicesFile),
		"HIOPS_AGENT_PEER_CHECKS_FILE":                text(&cfg.Agent.PeerChecksFile),
		inventoryKey:                                  boolean(&cfg.Agent.ReportInventory),
		"HIOPS_AGENT_SYSTEMD_SCOPE":                   text(&cfg.Agent.SystemdScope),
		"HIOPS_AGENT_SUPERVISOR_STATE":                text(&cfg.Agent.SupervisorState),
		"HIOPS_AGENT_SUPERVISOR_RELEASES":             text(&cfg.Agent.SupervisorReleases),
		"HIOPS_AGENT_SUPERVISOR_TRUST":                text(&cfg.Agent.SupervisorTrust),
		"HIOPS_DELIVERY_KIT_ROOT":                     text(&cfg.Delivery.KitRoot),
		"HIOPS_DELIVERY_PRECHECK_MAX_AGE":             text(&cfg.Delivery.PrecheckMaxAge),
		"HIOPS_SOFTWARE_PACKAGE_ROOT":                 text(&cfg.Software.PackageRoot),
		"HIOPS_SOFTWARE_STAGE_DIR":                    text(&cfg.Software.StageDir),
		"HIOPS_AUDIT_HMAC_KEY_FILE":                   text(&cfg.Audit.HMACKeyFile),
		"HIOPS_AUDIT_HMAC_KEY_ID":                     text(&cfg.Audit.HMACKeyID),
		"HIOPS_AUDIT_HMAC_KEY_PREVIOUS_FILE":          text(&cfg.Audit.HMACKeyPreviousFile),
		"HIOPS_AUDIT_HMAC_KEY_PREVIOUS_ID":            text(&cfg.Audit.HMACKeyPreviousID),
		"HIOPS_AUDIT_GM_HMAC_ENABLED":                 boolean(&cfg.Audit.GMHMACEnabled),
		"HIOPS_AUDIT_GM_HMAC_KEY_FILE":                text(&cfg.Audit.GMHMACKeyFile),
		"HIOPS_AUDIT_GM_HMAC_KEY_PREVIOUS_FILE":       text(&cfg.Audit.GMHMACKeyPreviousFile),
		"HIOPS_UPGRADE_STATE_DIR":                     text(&cfg.Upgrade.StateDir),
		"HIOPS_UPGRADE_DIR":                           text(&cfg.Upgrade.Dir),
		"HIOPS_UPGRADE_DIGEST":                        text(&cfg.Upgrade.Digest),

		"HIOPS_AGENT_PROVISION_BOOT_DIR":   nil,
		"HIOPS_AGENT_PROVISION_BOOT_NONCE": nil,
		"HIOPS_AGENT_PROVISION_EXEC_FD":    nil,
		"HIOPS_BUILTIN_SECRET_PASS":        nil,
		"HIOPS_CONFIG_FILE":                nil,
		"HIOPS_TEST_AGENT_BIN":             nil,
		"HIOPS_TEST_CATALOG_DSN":           nil,
		"HIOPS_TEST_DATABASE_URL":          nil,
		"HIOPS_TEST_ORPHAN_DOWNLOAD_STAGE": nil,
		"HIOPS_TEST_RELEASE_DSN":           nil,
		"HIOPS_TEST_UNIT_CONFIG":           nil,
	}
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

func loadSecrets(cfg Config, opts LoadOptions) (Secrets, error) {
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
		label        string
		path         string
		dest         *string
		allowMissing bool
	}{
		{"security.initial_admin_password_file", cfg.Security.InitialAdminPasswordFile, &s.InitialAdminPassword, opts.AllowMissingInitialAdminPasswordFile},
		{"security.credential_key_file", cfg.Security.CredentialKeyFile, &s.CredentialKey, false},
		{"security.credential_key_previous_file", cfg.Security.CredentialKeyPreviousFile, &credPrev, false},
		{"audit.hmac_key_file", cfg.Audit.HMACKeyFile, &s.AuditHMACKey, false},
		{"audit.hmac_key_previous_file", cfg.Audit.HMACKeyPreviousFile, &auditPrev, false},
		{"audit.gm_hmac_key_file", cfg.Audit.GMHMACKeyFile, &s.AuditGMHMACKey, false},
		{"audit.gm_hmac_key_previous_file", cfg.Audit.GMHMACKeyPreviousFile, &auditGMPrev, false},
		{"agent.token_file", cfg.Agent.TokenFile, &s.AgentToken, false},
	} {
		val, err := ReadSecretFile(item.label, item.path)
		if err != nil {
			if item.allowMissing && errors.Is(err, os.ErrNotExist) {
				*item.dest = ""
				continue
			}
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
func ValidateRequiredForRun(s Secrets) error {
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
	if strings.TrimSpace(cfg.Database.URL) != "" && dsnHasPassword(cfg.Database.URL) {
		return errors.New("database.url / HIOPS_DATABASE_URL 包含密码，请改用 database.url_file / HIOPS_DATABASE_URL_FILE 指定连接串文件")
	}
	if cfg.Database.MaxOpenConns < 1 {
		return errors.New("database.max_open_conns 必须大于 0")
	}
	if cfg.Database.MaxIdleConns < 0 || cfg.Database.MaxIdleConns > cfg.Database.MaxOpenConns {
		return errors.New("database.max_idle_conns 必须介于 0 与 max_open_conns 之间")
	}

	if strings.TrimSpace(s.CredentialKey) != "" {
		if _, err := composeCredentialKeySpec(s.CredentialKey, "", "", ""); err != nil {
			return err
		}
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
	if age := strings.TrimSpace(cfg.Delivery.PrecheckMaxAge); age != "" {
		d, err := time.ParseDuration(age)
		if err != nil || d <= 0 {
			return errors.New("delivery.precheck_max_age（HIOPS_DELIVERY_PRECHECK_MAX_AGE）必须为正时间间隔，例如 24h")
		}
	}
	if state := strings.TrimSpace(cfg.Upgrade.StateDir); state != "" && !filepath.IsAbs(state) {
		return errors.New("HIOPS_UPGRADE_STATE_DIR 必须为绝对路径")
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
	var b strings.Builder
	b.WriteString("Hand Infra OPS 启动配置摘要（不含密钥；运行设置见系统管理 › 集成配置）:\n")
	fmt.Fprintf(&b, "  server.listen=%s server.lan_ip=%s server.secure_cookie=%t server.agent_binary=%s\n",
		c.Server.Listen, textOrUnset(c.Server.LANIP), c.Server.SecureCookie, textOrUnset(c.Server.AgentBinary))
	fmt.Fprintf(&b, "  database.url=%s database.max_open_conns=%d database.max_idle_conns=%d\n",
		RedactDSN(s.DatabaseURL), c.Database.MaxOpenConns, c.Database.MaxIdleConns)
	fmt.Fprintf(&b, "  security.credential_key=%s security.initial_admin_password=%s\n",
		credentialKeySummary(c.Security.CredentialKeyFile, s.CredentialKey),
		fileStatus(c.Security.InitialAdminPasswordFile, s.InitialAdminPassword))
	fmt.Fprintf(&b, "  delivery.kit_root=%s delivery.precheck_max_age=%s\n", textOrUnset(c.Delivery.KitRoot), textOrUnset(c.Delivery.PrecheckMaxAge))
	fmt.Fprintf(&b, "  software.package_root=%s software.stage_dir=%s\n",
		textOrUnset(c.Software.PackageRoot), textOrUnset(c.Software.StageDir))
	fmt.Fprintf(&b, "  audit.hmac_key=%s audit.gm_hmac_enabled=%t audit.gm_hmac_key=%s\n",
		auditKeySummary(c.Audit.HMACKeyFile, s.AuditHMACKey), c.Audit.GMHMACEnabled, auditKeySummary(c.Audit.GMHMACKeyFile, s.AuditGMHMACKey))
	fmt.Fprintf(&b, "  upgrade.state_dir=%s upgrade.dir=%s upgrade.digest=%s\n",
		textOrUnset(c.Upgrade.StateDir), textOrUnset(c.Upgrade.Dir), textOrUnset(c.Upgrade.Digest))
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
	if strings.TrimSpace(c.Software.PackageRoot) == "" {
		warnings = append(warnings, "未配置版本制品库目录（software.package_root / HIOPS_SOFTWARE_PACKAGE_ROOT），将无法引入产品版本")
	}
	return warnings
}
