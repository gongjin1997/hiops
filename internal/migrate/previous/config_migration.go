package previous

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"hiops/internal/audit"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/stackops"
	"hiops/internal/environment"
	"hiops/internal/keyring"
	"hiops/internal/store"
	"hiops/internal/upgrade"
)

func (r *runner) stepConfigMigration(ctx context.Context) (map[string]any, error) {
	envMap, err := parseLegacyEnvFile(r.opts.PreviousEnvFile)
	if err != nil {
		return nil, err
	}
	yamlMap, err := parseLegacyYAMLFile(r.opts.PreviousYAMLFile)
	if err != nil {
		return nil, err
	}
	// Merge YAML transition.* entries into envMap (env file takes precedence if both present).
	for k, v := range yamlMap {
		if _, exists := envMap[k]; !exists {
			envMap[k] = v
		}
	}

	summary := ConfigMigrationSummary{
		ImportedIntegrations:   []string{},
		ImportedSystemSettings: []string{},
		DiscardedKeys:          []string{},
	}

	if len(envMap) == 0 {
		r.report.ConfigMigration = summary
		return map[string]any{"sourceProvided": false}, nil
	}

	// 1. Import platform integrations (object_store, software_object_store, oci_registry, delivery_storage, upstream_defaults).
	if err := r.importIntegrationsFromLegacy(ctx, envMap, &summary); err != nil {
		return nil, err
	}

	// 2. Import system_settings (security, salt, runtime, retention).
	if err := r.importSystemSettingsFromLegacy(ctx, envMap, &summary); err != nil {
		return nil, err
	}

	// 3. Import environment-scoped items (send_api_allowlist -> env_api_call_rules, stack checks & commands).
	if err := r.importEnvScopedLegacyConfig(ctx, envMap, &summary); err != nil {
		return nil, err
	}

	// 4. Emit clean hiops.yaml.draft (ONLY retained startup keys per 方案 3.9, NEVER plaintext secrets) and collect discarded keys.
	draftPath, discarded, err := emitCleanDraftYAML(r.opts.BackupDir, envMap)
	if err != nil {
		return nil, err
	}
	summary.DraftConfigPath = draftPath
	summary.DiscardedKeys = discarded

	r.report.ConfigMigration = summary
	return map[string]any{
		"sourceProvided":         true,
		"importedIntegrations":   len(summary.ImportedIntegrations),
		"importedSystemSettings": len(summary.ImportedSystemSettings),
		"importedApiCallRules":   summary.ImportedAPICallRules,
		"importedStackChecks":    summary.ImportedStackChecks,
		"importedStackCommands":  summary.ImportedStackCommands,
		"unimportedStackItems":   summary.UnimportedStackItems,
		"discardedKeys":          len(summary.DiscardedKeys),
		"draftConfigPath":        summary.DraftConfigPath,
	}, nil
}

func parseLegacyEnvFile(path string) (map[string]string, error) {
	out := map[string]string{}
	path = strings.TrimSpace(path)
	if path == "" {
		return out, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("无法读取旧环境变量文件 (%s): %w", path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		if k != "" {
			out[k] = v
		}
	}
	return out, sc.Err()
}

func parseLegacyYAMLFile(path string) (map[string]string, error) {
	out := map[string]string{}
	path = strings.TrimSpace(path)
	if path == "" {
		return out, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("无法读取旧配置文件 (%s): %w", path, err)
	}
	var root map[string]any
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("解析旧配置文件 YAML 失败 (%s): %w", path, err)
	}
	flattenYAML := func(section string, m map[string]any) {
		for k, v := range m {
			if v == nil {
				continue
			}
			envKey := "HIOPS_" + strings.ToUpper(section) + "_" + strings.ToUpper(k)
			switch val := v.(type) {
			case string:
				out[envKey] = val
			case bool:
				out[envKey] = strconv.FormatBool(val)
			case int, int64, float64:
				out[envKey] = fmt.Sprint(val)
			default:
				if b, err := json.Marshal(val); err == nil {
					out[envKey] = string(b)
				}
			}
		}
	}
	for sec, rawSub := range root {
		if sub, ok := rawSub.(map[string]any); ok {
			flattenYAML(sec, sub)
		}
	}
	return out, nil
}

func firstNonEmpty(env map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(env[k]); v != "" {
			return v
		}
	}
	return ""
}

func readValueOrFile(env map[string]string, directKey, fileKey string) (string, error) {
	if fp := strings.TrimSpace(env[fileKey]); fp != "" {
		b, err := os.ReadFile(fp)
		if err != nil {
			return "", fmt.Errorf("读取旧密钥/配置文件 %s (%s) 失败: %w", fileKey, fp, err)
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return strings.TrimSpace(env[directKey]), nil
}

func upsertIntegrationRowTx(ctx context.Context, tx *sql.Tx, scope, kind string, enabled bool, cfgObj any, secretEnc []byte) error {
	cfgRaw, err := json.Marshal(cfgObj)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO env_integrations(scope, kind, enabled, config, secret_enc, last_test_status, last_test_message, updated_by, updated_at)
 VALUES($1,$2,$3,$4::jsonb,$5,'untested','由旧版本升级导入','upgrade-from-previous',now())
 ON CONFLICT (scope, kind) DO UPDATE
 SET enabled=EXCLUDED.enabled, config=EXCLUDED.config, secret_enc=COALESCE(EXCLUDED.secret_enc, env_integrations.secret_enc), updated_by='upgrade-from-previous', updated_at=now()`,
		scope, kind, enabled, string(cfgRaw), secretEnc)
	return err
}

func (r *runner) importIntegrationsFromLegacy(ctx context.Context, env map[string]string, summary *ConfigMigrationSummary) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// 1a. Default object store (LIVEOPS_OBS_* / HIOPS_TRANSITION_OBJECT_STORE_*)
	obsEndpoint := firstNonEmpty(env, "LIVEOPS_OBS_ENDPOINT", "HIOPS_TRANSITION_OBJECT_STORE_ENDPOINT")
	obsBucket := firstNonEmpty(env, "LIVEOPS_OBS_BUCKET", "HIOPS_TRANSITION_OBJECT_STORE_BUCKET")
	if obsEndpoint != "" || obsBucket != "" {
		enabled := parseBoolDefault(firstNonEmpty(env, "LIVEOPS_OBS", "HIOPS_TRANSITION_OBJECT_STORE_ENABLED"), true)
		sigVer := strings.ToLower(firstNonEmpty(env, "LIVEOPS_OBS_SIGNATURE", "HIOPS_TRANSITION_OBJECT_STORE_SIGNATURE"))
		if sigVer == "" {
			sigVer = "v2"
		}
		region := firstNonEmpty(env, "LIVEOPS_OBS_REGION", "HIOPS_TRANSITION_OBJECT_STORE_REGION")
		ak, err := readValueOrFile(env, "LIVEOPS_OBS_ACCESS_KEY", "HIOPS_TRANSITION_OBJECT_STORE_ACCESS_KEY_FILE")
		if err != nil {
			return err
		}
		sk, err := readValueOrFile(env, "LIVEOPS_OBS_SECRET_KEY", "HIOPS_TRANSITION_OBJECT_STORE_SECRET_KEY_FILE")
		if err != nil {
			return err
		}
		var sealed []byte
		if ak != "" && sk != "" {
			if r.opts.CredentialKey == "" {
				return errors.New("导入对象存储凭据需要配置凭据密钥（security.credential_key_file / HIOPS_SECURITY_CREDENTIAL_KEY_FILE）")
			}
			secRaw, _ := json.Marshal(map[string]string{"accessKey": ak, "secretKey": sk})
			sealed, err = keyring.SealCredential(r.opts.CredentialKey, "integration/platform/object_store", string(secRaw))
			if err != nil {
				return err
			}
		}
		cfg := map[string]any{
			"endpoint":         obsEndpoint,
			"bucket":           obsBucket,
			"region":           region,
			"signatureVersion": sigVer,
		}
		if err := upsertIntegrationRowTx(ctx, tx, environment.IntegrationScopePlatform, environment.IntegrationKindObjectStore, enabled, cfg, sealed); err != nil {
			return err
		}
		summary.ImportedIntegrations = append(summary.ImportedIntegrations, "object_store")
	}

	// 1b. Software object store (LIVEOPS_SOFTWARE_OBS_* / HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_*)
	swEndpoint := firstNonEmpty(env, "LIVEOPS_SOFTWARE_OBS_ENDPOINT", "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ENDPOINT")
	swBucket := firstNonEmpty(env, "LIVEOPS_SOFTWARE_OBS_BUCKET", "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_BUCKET")
	swSourcesRaw := firstNonEmpty(env, "LIVEOPS_SOFTWARE_SOURCES", "HIOPS_TRANSITION_SOFTWARE_SOURCES")
	if swEndpoint != "" || swBucket != "" || swSourcesRaw != "" {
		enabled := parseBoolDefault(firstNonEmpty(env, "LIVEOPS_SOFTWARE_OBS", "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ENABLED"), true)
		sigVer := strings.ToLower(firstNonEmpty(env, "LIVEOPS_SOFTWARE_OBS_SIGNATURE", "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SIGNATURE"))
		if sigVer == "" {
			sigVer = "v2"
		}
		region := firstNonEmpty(env, "LIVEOPS_SOFTWARE_OBS_REGION", "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_REGION")
		ak, err := readValueOrFile(env, "LIVEOPS_SOFTWARE_OBS_ACCESS_KEY", "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_ACCESS_KEY_FILE")
		if err != nil {
			return err
		}
		sk, err := readValueOrFile(env, "LIVEOPS_SOFTWARE_OBS_SECRET_KEY", "HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE_SECRET_KEY_FILE")
		if err != nil {
			return err
		}
		var sealed []byte
		if ak != "" && sk != "" {
			if r.opts.CredentialKey == "" {
				return errors.New("导入软件仓库对象存储凭据需要配置凭据密钥")
			}
			secRaw, _ := json.Marshal(map[string]string{"accessKey": ak, "secretKey": sk})
			sealed, err = keyring.SealCredential(r.opts.CredentialKey, "integration/platform/software_object_store", string(secRaw))
			if err != nil {
				return err
			}
		}
		var sources []string
		if swSourcesRaw != "" {
			_ = json.Unmarshal([]byte(swSourcesRaw), &sources)
		}
		cfg := map[string]any{
			"endpoint":         swEndpoint,
			"bucket":           swBucket,
			"region":           region,
			"signatureVersion": sigVer,
			"sources":          sources,
		}
		if err := upsertIntegrationRowTx(ctx, tx, environment.IntegrationScopePlatform, environment.IntegrationKindSoftwareObjectStore, enabled, cfg, sealed); err != nil {
			return err
		}
		summary.ImportedIntegrations = append(summary.ImportedIntegrations, "software_object_store")
	}

	// 1c. OCI Registry (LIVEOPS_KITTING_MODEL_REGISTRY / HIOPS_TRANSITION_KITTING_REGISTRY_*)
	regURL := firstNonEmpty(env, "LIVEOPS_KITTING_MODEL_REGISTRY", "HIOPS_TRANSITION_KITTING_REGISTRY_URL")
	if regURL != "" {
		ns := firstNonEmpty(env, "LIVEOPS_KITTING_MODEL_NAMESPACE", "HIOPS_TRANSITION_KITTING_REGISTRY_NAMESPACE")
		allowHTTP := parseBoolDefault(firstNonEmpty(env, "LIVEOPS_KITTING_REGISTRY_ALLOW_INSECURE_HTTP", "HIOPS_TRANSITION_KITTING_REGISTRY_ALLOW_INSECURE_HTTP"), false)
		caCert, err := readValueOrFile(env, "LIVEOPS_KITTING_REGISTRY_CA_CERT", "HIOPS_TRANSITION_KITTING_REGISTRY_CA_CERT_FILE")
		if err != nil {
			return err
		}
		cfg := map[string]any{
			"url":               regURL,
			"namespace":         ns,
			"mode":              "anonymous",
			"allowInsecureHttp": allowHTTP,
			"caCertPem":         caCert,
		}
		if err := upsertIntegrationRowTx(ctx, tx, environment.IntegrationScopePlatform, environment.IntegrationKindOCIRegistry, true, cfg, nil); err != nil {
			return err
		}
		summary.ImportedIntegrations = append(summary.ImportedIntegrations, "oci_registry")
	}

	// 1d. Delivery storage settings (LIVEOPS_DELIVERY_* / LIVEOPS_IMPORT_*)
	srcBucket := firstNonEmpty(env, "LIVEOPS_DELIVERY_SOURCE_BUCKET", "HIOPS_TRANSITION_DELIVERY_SOURCE_BUCKET")
	tplDir := firstNonEmpty(env, "LIVEOPS_DELIVERY_TEMPLATE_TARGET_DIR", "HIOPS_TRANSITION_DELIVERY_TEMPLATE_TARGET_DIR")
	tplBucket := firstNonEmpty(env, "LIVEOPS_DELIVERY_TEMPLATE_TARGET_BUCKET", "HIOPS_TRANSITION_DELIVERY_TEMPLATE_TARGET_BUCKET")
	paramSrc := firstNonEmpty(env, "LIVEOPS_DELIVERY_PARAMETER_SOURCE_ID", "HIOPS_TRANSITION_DELIVERY_PARAMETER_SOURCE_ID")
	impKw := firstNonEmpty(env, "LIVEOPS_IMPORT_PATH_KEYWORD", "HIOPS_TRANSITION_IMPORT_PATH_KEYWORD")
	impDaysStr := firstNonEmpty(env, "LIVEOPS_IMPORT_DAY_COUNT", "HIOPS_TRANSITION_IMPORT_DAY_COUNT")
	if srcBucket != "" || tplDir != "" || tplBucket != "" || paramSrc != "" || impKw != "" || impDaysStr != "" {
		impDays, _ := strconv.Atoi(impDaysStr)
		cfg := map[string]any{
			"sourceBucket":         srcBucket,
			"templateTargetDir":    tplDir,
			"templateTargetBucket": tplBucket,
			"parameterSourceId":    paramSrc,
			"importPathKeyword":    impKw,
			"importDayCount":       impDays,
		}
		if err := upsertIntegrationRowTx(ctx, tx, environment.IntegrationScopePlatform, environment.IntegrationKindDeliveryStorage, true, cfg, nil); err != nil {
			return err
		}
		summary.ImportedIntegrations = append(summary.ImportedIntegrations, "delivery_storage")
	}

	// 1e. Upstream defaults (LIVEOPS_UPSTREAMS / HIOPS_TRANSITION_UPSTREAMS)
	upstreamsRaw := firstNonEmpty(env, "LIVEOPS_UPSTREAMS", "HIOPS_TRANSITION_UPSTREAMS")
	if upstreamsRaw != "" {
		var parsed map[string]string
		if err := json.Unmarshal([]byte(upstreamsRaw), &parsed); err != nil {
			if lErr := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
				Migration: 144,
				Category:  "config_import_error",
				Source:    "LIVEOPS_UPSTREAMS",
				ItemKey:   "LIVEOPS_UPSTREAMS",
				Reason:    "旧环境变量 LIVEOPS_UPSTREAMS 不是有效的 JSON 对象，无法自动导入上游配置",
				Payload:   map[string]any{"error": err.Error()},
			}); lErr != nil {
				return lErr
			}
		} else if len(parsed) > 0 {
			aliases := make([]string, 0, len(parsed))
			for k := range parsed {
				aliases = append(aliases, k)
			}
			sort.Strings(aliases)
			items := make([]map[string]any, 0, len(aliases))
			for _, alias := range aliases {
				baseURL := strings.TrimSpace(parsed[alias])
				if _, uErr := url.ParseRequestURI(baseURL); uErr != nil {
					continue
				}
				items = append(items, map[string]any{
					"alias":   alias,
					"name":    alias,
					"baseUrl": baseURL,
					"enabled": true,
				})
			}
			if len(items) > 0 {
				if err := upsertIntegrationRowTx(ctx, tx, environment.IntegrationScopePlatform, environment.IntegrationKindUpstreamDefaults, true, map[string]any{"items": items}, nil); err != nil {
					return err
				}
				summary.ImportedIntegrations = append(summary.ImportedIntegrations, "upstream_defaults")
			}
		}
	}

	return tx.Commit()
}

func (r *runner) importSystemSettingsFromLegacy(ctx context.Context, env map[string]string, summary *ConfigMigrationSummary) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	upsertSetting := func(key, category string, val any) error {
		b, err := json.Marshal(val)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO system_settings(key, category, value, updated_by, updated_at)
 VALUES($1,$2,$3::jsonb,'upgrade-from-previous',now())
 ON CONFLICT (key) DO UPDATE SET category=EXCLUDED.category, value=EXCLUDED.value, updated_by='upgrade-from-previous', updated_at=now()`,
			key, category, string(b))
		if err == nil {
			summary.ImportedSystemSettings = append(summary.ImportedSystemSettings, key)
		}
		return err
	}

	if v := firstNonEmpty(env, "LIVEOPS_OUTBOUND_STRICT", "HIOPS_SECURITY_OUTBOUND_STRICT"); v != "" {
		if err := upsertSetting(environment.SettingOutboundStrict, "security", parseBoolDefault(v, true)); err != nil {
			return err
		}
	}
	if v := firstNonEmpty(env, "LIVEOPS_OUTBOUND_ALLOWLIST", "HIOPS_SECURITY_OUTBOUND_ALLOWLIST"); v != "" {
		if err := upsertSetting(environment.SettingOutboundAllowlist, "security", splitCSVTrim(v)); err != nil {
			return err
		}
	}
	if v := firstNonEmpty(env, "LIVEOPS_SENSITIVE_WORDS", "HIOPS_SECURITY_SENSITIVE_WORDS"); v != "" {
		if err := upsertSetting(environment.SettingSensitiveWords, "security", splitCSVTrim(v)); err != nil {
			return err
		}
	}
	if v := firstNonEmpty(env, "LIVEOPS_SALT_ERROR_KEYWORDS", "HIOPS_EXEC_SALT_ERROR_KEYWORDS"); v != "" {
		if err := upsertSetting(environment.SettingSaltErrorKeywords, "salt", splitCSVTrim(v)); err != nil {
			return err
		}
	}
	if v := firstNonEmpty(env, "LIVEOPS_MAINTENANCE_TIMEZONE", "HIOPS_MAINTENANCE_TIMEZONE"); v != "" {
		if err := upsertSetting(environment.SettingMaintenanceTimezone, "runtime", v); err != nil {
			return err
		}
	}
	if v := firstNonEmpty(env, "LIVEOPS_PARAMETER_ARCHIVE_MONTHS", "HIOPS_DELIVERY_PARAMETER_ARCHIVE_MONTHS"); v != "" {
		if months, err := strconv.Atoi(v); err == nil && months >= 0 && months <= environment.MaxParameterArchiveMonths {
			if err := upsertSetting(environment.SettingParameterArchiveMonths, "runtime", months); err != nil {
				return err
			}
		}
	}
	if v := firstNonEmpty(env, "LIVEOPS_SOFTWARE_MANUAL_UPLOAD", "HIOPS_SOFTWARE_MANUAL_UPLOAD"); v != "" {
		if err := upsertSetting(environment.SettingManualUpload, "runtime", parseBoolDefault(v, false)); err != nil {
			return err
		}
	}
	if v := firstNonEmpty(env, "LIVEOPS_OPERATION_LOG_DAYS", "HIOPS_AUDIT_OPERATION_LOG_DAYS"); v != "" {
		if days, err := strconv.Atoi(v); err == nil && days >= 0 {
			if err := upsertSetting(environment.SettingOperationLogDays, "runtime", days); err != nil {
				return err
			}
			// Keep unified audit retention >= legal 180-day floor (P4-17).
			auditDays := days
			if auditDays < audit.MinAuditRetentionDays {
				auditDays = audit.MinAuditRetentionDays
			}
			if err := upsertSetting(environment.SettingAuditRetentionDays, "security", auditDays); err != nil {
				return err
			}
		}
	}
	if v := firstNonEmpty(env, "HIOPS_SERVER_EXTERNAL_URL"); v != "" {
		if err := upsertSetting(environment.SettingExternalURL, "runtime", v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *runner) importEnvScopedLegacyConfig(ctx context.Context, env map[string]string, summary *ConfigMigrationSummary) error {
	envNS, err := lookupEnvNamespace(ctx, r.db, r.state.InstalledEnvironment)
	if err != nil || envNS == "" {
		return err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	err = store.WithEnvironmentScope(ctx, tx, envNS, func() error {
		// 3a. Import LIVEOPS_SEND_API_ALLOWLIST / HIOPS_TRANSITION_SEND_API_ALLOWLIST_FILE -> env_api_call_rules.
		allowlistRaw, err := readValueOrFile(env, "LIVEOPS_SEND_API_ALLOWLIST", "HIOPS_TRANSITION_SEND_API_ALLOWLIST_FILE")
		if err != nil {
			return err
		}
		if allowlistRaw != "" {
			if err := importLegacySendAPIAllowlistTx(ctx, tx, r.state.InstalledEnvironment, r.state.InstalledAppID, allowlistRaw, summary); err != nil {
				return err
			}
		}

		// 3b. Import stack_status_registrations -> deploy_template_stack_checks.
		stackStatusRaw := firstNonEmpty(env, "LIVEOPS_STACK_STATUS_REGISTRATIONS", "HIOPS_TRANSITION_STACK_STATUS_REGISTRATIONS")
		if stackStatusRaw != "" {
			if err := importLegacyStackStatusTx(ctx, tx, r.state.InstalledEnvironment, r.state.InstalledAppID, stackStatusRaw, summary); err != nil {
				return err
			}
		}

		// 3c. Import stack_ops_commands -> deploy_template_stack_commands.
		stackCmdsRaw := firstNonEmpty(env, "LIVEOPS_STACK_OPS_COMMANDS", "HIOPS_TRANSITION_STACK_OPS_COMMANDS")
		if stackCmdsRaw != "" {
			if err := importLegacyStackCommandsTx(ctx, tx, r.state.InstalledEnvironment, r.state.InstalledAppID, stackCmdsRaw, summary); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}

func importLegacySendAPIAllowlistTx(ctx context.Context, tx *sql.Tx, envID, appID, raw string, summary *ConfigMigrationSummary) error {
	var prefixes []string
	if err := json.Unmarshal([]byte(raw), &prefixes); err != nil {
		// Also accept object map {env/app: [prefixes]} or comma-separated strings.
		var byScope map[string][]string
		if mapErr := json.Unmarshal([]byte(raw), &byScope); mapErr == nil {
			for _, list := range byScope {
				prefixes = append(prefixes, list...)
			}
		} else {
			prefixes = splitCSVTrim(raw)
		}
	}
	for i, p := range prefixes {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		in := apicall.APICallRuleInput{
			Name:        fmt.Sprintf("升级导入规则-%d", i+1),
			HTTPSPrefix: p,
			AuthType:    apicall.AuthTypeNone,
		}
		if err := apicall.NormalizeInput(&in, false); err != nil {
			if lErr := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
				Migration:     144,
				Category:      "invalid_api_call_rule",
				EnvironmentID: envID,
				Source:        "LIVEOPS_SEND_API_ALLOWLIST",
				ItemKey:       fmt.Sprintf("%s:%s", envID, p),
				Reason:        fmt.Sprintf("旧接口白名单地址 %q 不符合新结构化 HTTPS 规则要求（%v），未自动导入", p, err),
				Payload:       map[string]any{"prefix": p, "error": err.Error()},
			}); lErr != nil {
				return lErr
			}
			continue
		}
		sum := sha256.Sum256([]byte(appID + "\x00" + in.HTTPSPrefix))
		id := "upg-api-" + hex.EncodeToString(sum[:8])
		if _, err := tx.ExecContext(ctx, `INSERT INTO env_api_call_rules(id, app_id, name, https_prefix, auth_type, credentials_encrypted, created_by, updated_by)
 VALUES($1,$2,$3,$4,'none','','upgrade-from-previous','upgrade-from-previous')
 ON CONFLICT (id) DO NOTHING`, id, appID, in.Name, in.HTTPSPrefix); err != nil {
			return err
		}
		summary.ImportedAPICallRules++
	}
	return nil
}

func importLegacyStackStatusTx(ctx context.Context, tx *sql.Tx, envID, defaultAppID, raw string, summary *ConfigMigrationSummary) error {
	rules, err := stackops.ParseStackStatusRegistrations(raw)
	if err != nil {
		summary.UnimportedStackItems++
		return upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
			Migration:     144,
			Category:      "stack_ops_import",
			EnvironmentID: envID,
			Source:        "transition.stack_status_registrations",
			ItemKey:       envID + ":parse_error",
			Reason:        "旧堆栈状态检查登记格式解析失败，无法导入 deploy_template_stack_checks，请手动在部署模板“堆栈运维”页签配置",
			Payload:       map[string]any{"error": err.Error()},
		})
	}
	for _, rule := range rules {
		appID := strings.TrimSpace(rule.App)
		if appID == "" {
			appID = defaultAppID
		}
		// Match template by ID or name in deploy_templates; if no unique template exists, record in upgrade_leftovers.
		var tplID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM deploy_templates
 WHERE family='dp_appmodel_t' AND (id=$1 OR payload->>'name'=$1)
 ORDER BY id LIMIT 1`, rule.ID).Scan(&tplID)
		if errors.Is(err, sql.ErrNoRows) {
			summary.UnimportedStackItems++
			if lErr := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
				Migration:     144,
				Category:      "stack_ops_import",
				EnvironmentID: envID,
				Source:        "transition.stack_status_registrations",
				ItemKey:       fmt.Sprintf("%s:%s:%s:%d", rule.Environment, rule.Host, rule.ID, rule.Port),
				Reason:        fmt.Sprintf("堆栈状态检查登记 %s（节点 %s，端口 %d，进程规则 %s）未匹配到对应部署模板，已列入升级遗留", rule.ID, rule.Host, rule.Port, rule.Rule),
				Payload:       map[string]any{"rule": rule},
			}); lErr != nil {
				return lErr
			}
			continue
		}
		if err != nil {
			return err
		}
		cfgRaw, _ := json.Marshal(map[string]any{
			"host":        rule.Address,
			"port":        rule.Port,
			"processRule": rule.Rule,
			"nodeId":      rule.Node,
			"hostName":    rule.Host,
		})
		sum := sha256.Sum256([]byte(appID + "\x00" + tplID + "\x00" + rule.ID + "\x00" + strconv.Itoa(rule.Port)))
		id := "upg-sc-" + hex.EncodeToString(sum[:8])
		name := fmt.Sprintf("升级导入-%s-%d", rule.Host, rule.Port)
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_checks(id, app_id, template_id, template_version, name, check_type, config, timeout_seconds, created_by, updated_by)
 VALUES($1,$2,$3,'',$4,'process',$5::jsonb,15,'upgrade-from-previous','upgrade-from-previous')
 ON CONFLICT (app_id, template_id, template_version, name) DO NOTHING`, id, appID, tplID, name, string(cfgRaw)); err != nil {
			return err
		}
		summary.ImportedStackChecks++
	}
	return nil
}

type legacyStackOpsCommandInput struct {
	TemplateID      string            `json:"templateId"`
	TemplateVersion string            `json:"templateVersion"`
	AppID           string            `json:"appId"`
	CommandName     string            `json:"commandName"`
	ScriptID        string            `json:"scriptId"`
	ScriptName      string            `json:"scriptName"`
	ParamMappings   map[string]string `json:"paramMappings"`
	TimeoutSeconds  int               `json:"timeoutSeconds"`
	ExecUser        string            `json:"execUser"`
}

func importLegacyStackCommandsTx(ctx context.Context, tx *sql.Tx, envID, defaultAppID, raw string, summary *ConfigMigrationSummary) error {
	var items []legacyStackOpsCommandInput
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		summary.UnimportedStackItems++
		return upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
			Migration:     144,
			Category:      "stack_ops_import",
			EnvironmentID: envID,
			Source:        "transition.stack_ops_commands",
			ItemKey:       envID + ":commands_parse_error",
			Reason:        "旧堆栈运维命令登记 JSON 格式无效，无法自动导入 deploy_template_stack_commands",
			Payload:       map[string]any{"error": err.Error()},
		})
	}
	for idx, it := range items {
		appID := strings.TrimSpace(it.AppID)
		if appID == "" {
			appID = defaultAppID
		}
		tplID := strings.TrimSpace(it.TemplateID)
		cmdName := strings.TrimSpace(it.CommandName)
		scriptID := strings.TrimSpace(it.ScriptID)
		scriptName := strings.TrimSpace(it.ScriptName)

		var tplExists bool
		if tplID != "" {
			_ = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_templates WHERE id=$1)`, tplID).Scan(&tplExists)
		}
		var resolvedScriptID, resolvedScriptName string
		if scriptID != "" || scriptName != "" {
			_ = tx.QueryRowContext(ctx, `SELECT id, coalesce(script_name,'') FROM ops_scripts WHERE id=$1 OR script_name=$2 ORDER BY id LIMIT 1`, scriptID, scriptName).
				Scan(&resolvedScriptID, &resolvedScriptName)
		}
		if !tplExists || cmdName == "" || resolvedScriptID == "" {
			summary.UnimportedStackItems++
			if lErr := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
				Migration:     144,
				Category:      "stack_ops_import",
				EnvironmentID: envID,
				Source:        "transition.stack_ops_commands",
				ItemKey:       fmt.Sprintf("%s:%d:%s", envID, idx, cmdName),
				Reason:        fmt.Sprintf("堆栈运维命令 %q 未能匹配到已存在的部署模板或脚本仓库条目，已列入升级遗留", cmdName),
				Payload:       map[string]any{"item": it},
			}); lErr != nil {
				return lErr
			}
			continue
		}
		timeout := it.TimeoutSeconds
		if timeout <= 0 || timeout > 86400 {
			timeout = 300
		}
		mappings := it.ParamMappings
		if mappings == nil {
			mappings = map[string]string{}
		}
		mapRaw, _ := json.Marshal(mappings)
		sum := sha256.Sum256([]byte(appID + "\x00" + tplID + "\x00" + it.TemplateVersion + "\x00" + cmdName))
		id := "upg-cmd-" + hex.EncodeToString(sum[:8])
		if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_template_stack_commands(id, app_id, template_id, template_version, command_name, script_id, script_name, param_mappings, timeout_seconds, exec_user, created_by, updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10,'upgrade-from-previous','upgrade-from-previous')
 ON CONFLICT (app_id, template_id, template_version, command_name) DO NOTHING`,
			id, appID, tplID, strings.TrimSpace(it.TemplateVersion), cmdName, resolvedScriptID, resolvedScriptName, string(mapRaw), timeout, strings.TrimSpace(it.ExecUser)); err != nil {
			return err
		}
		summary.ImportedStackCommands++
	}
	return nil
}

func emitCleanDraftYAML(backupDir string, env map[string]string) (string, []string, error) {
	listen := firstNonEmpty(env, "HIOPS_SERVER_LISTEN", "LIVEOPS_LISTEN")
	if listen == "" {
		listen = ":17880"
	}
	lanIP := firstNonEmpty(env, "HIOPS_SERVER_LAN_IP", "LIVEOPS_LAN_IP")
	secureCookie := parseBoolDefault(firstNonEmpty(env, "HIOPS_SERVER_SECURE_COOKIE", "LIVEOPS_SECURE_COOKIE"), false)
	agentBin := firstNonEmpty(env, "HIOPS_SERVER_AGENT_BINARY", "LIVEOPS_AGENT_BINARY")
	kitRoot := firstNonEmpty(env, "HIOPS_DELIVERY_KIT_ROOT", "LIVEOPS_DELIVERY_KIT_ROOT")
	pkgRoot := firstNonEmpty(env, "HIOPS_SOFTWARE_PACKAGE_ROOT", "LIVEOPS_SOFTWARE_PACKAGE_ROOT")
	stageDir := firstNonEmpty(env, "HIOPS_SOFTWARE_STAGE_DIR", "LIVEOPS_SOFTWARE_STAGE_DIR")
	upgradeState := firstNonEmpty(env, "HIOPS_UPGRADE_STATE_DIR", "LIVEOPS_PLATFORM_STATE")
	upgradeDir := firstNonEmpty(env, "HIOPS_UPGRADE_DIR", "LIVEOPS_PLATFORM_UPGRADE_DIR")
	upgradeDigest := firstNonEmpty(env, "HIOPS_UPGRADE_DIGEST", "LIVEOPS_PLATFORM_UPGRADE_DIGEST")

	// Never emit plaintext secrets into hiops.yaml.draft; always emit *_file paths.
	dbURLFile := firstNonEmpty(env, "HIOPS_DATABASE_URL_FILE")
	if dbURLFile == "" {
		dbURLFile = "/etc/hiops/secrets/database.url"
	}
	credKeyFile := firstNonEmpty(env, "HIOPS_SECURITY_CREDENTIAL_KEY_FILE")
	if credKeyFile == "" {
		credKeyFile = "/etc/hiops/secrets/credential.key"
	}
	auditHMACFile := firstNonEmpty(env, "HIOPS_AUDIT_HMAC_KEY_FILE")
	if auditHMACFile == "" {
		auditHMACFile = "/etc/hiops/secrets/audit.hmac.key"
	}

	var b strings.Builder
	b.WriteString("# Hand Infra OPS 启动配置草稿（由 hiops migrate --upgrade-from-previous 生成）\n")
	b.WriteString("# 仅保留方案 3.9 规定的启动项；所有连接配置与运行设置已导入数据库（系统管理 › 集成配置）。\n")
	b.WriteString("# 所有密钥必须存放在独立 0600 文件中，切勿将明文写入本文件。\n\n")
	fmt.Fprintf(&b, "server:\n  listen: %q\n", listen)
	if lanIP != "" {
		fmt.Fprintf(&b, "  lan_ip: %q\n", lanIP)
	}
	fmt.Fprintf(&b, "  secure_cookie: %t\n", secureCookie)
	if agentBin != "" {
		fmt.Fprintf(&b, "  agent_binary: %q\n", agentBin)
	}
	fmt.Fprintf(&b, "\ndatabase:\n  url_file: %q\n  max_open_conns: 24\n  max_idle_conns: 8\n", dbURLFile)
	fmt.Fprintf(&b, "\nsecurity:\n  credential_key_file: %q\n", credKeyFile)
	if v := firstNonEmpty(env, "HIOPS_SECURITY_CONFIG_WORK_KEY_FILE"); v != "" {
		fmt.Fprintf(&b, "  config_work_key_file: %q\n", v)
	}
	if v := firstNonEmpty(env, "HIOPS_SECURITY_SM4_WORK_KEY_FILE"); v != "" {
		fmt.Fprintf(&b, "  sm4_work_key_file: %q\n", v)
	}
	if kitRoot != "" {
		fmt.Fprintf(&b, "\ndelivery:\n  kit_root: %q\n", kitRoot)
	}
	if pkgRoot != "" || stageDir != "" {
		b.WriteString("\nsoftware:\n")
		if pkgRoot != "" {
			fmt.Fprintf(&b, "  package_root: %q\n", pkgRoot)
		}
		if stageDir != "" {
			fmt.Fprintf(&b, "  stage_dir: %q\n", stageDir)
		}
	}
	fmt.Fprintf(&b, "\naudit:\n  hmac_key_file: %q\n", auditHMACFile)
	if upgradeState != "" || upgradeDir != "" || upgradeDigest != "" {
		b.WriteString("\nupgrade:\n")
		if upgradeState != "" {
			fmt.Fprintf(&b, "  state_dir: %q\n", upgradeState)
		}
		if upgradeDir != "" {
			fmt.Fprintf(&b, "  dir: %q\n", upgradeDir)
		}
		if upgradeDigest != "" {
			fmt.Fprintf(&b, "  digest: %q\n", upgradeDigest)
		}
	}

	draftPath := filepath.Join(backupDir, "hiops.yaml.draft")
	if err := os.WriteFile(draftPath, []byte(b.String()), 0600); err != nil {
		return "", nil, err
	}

	retainedOrImported := map[string]bool{
		"HIOPS_SERVER_LISTEN": true, "LIVEOPS_LISTEN": true,
		"HIOPS_SERVER_LAN_IP": true, "LIVEOPS_LAN_IP": true,
		"HIOPS_SERVER_SECURE_COOKIE": true, "LIVEOPS_SECURE_COOKIE": true,
		"HIOPS_SERVER_AGENT_BINARY": true, "LIVEOPS_AGENT_BINARY": true,
		"HIOPS_DATABASE_URL_FILE": true, "HIOPS_DATABASE_URL": true, "LIVEOPS_DATABASE_URL": true,
		"HIOPS_SECURITY_CREDENTIAL_KEY_FILE": true, "LIVEOPS_CREDENTIAL_KEY": true,
		"HIOPS_SECURITY_CONFIG_WORK_KEY_FILE": true, "HIOPS_SECURITY_SM4_WORK_KEY_FILE": true, "LIVEOPS_SM4_WORK_KEY": true,
		"HIOPS_DELIVERY_KIT_ROOT": true, "LIVEOPS_DELIVERY_KIT_ROOT": true,
		"HIOPS_SOFTWARE_PACKAGE_ROOT": true, "LIVEOPS_SOFTWARE_PACKAGE_ROOT": true,
		"HIOPS_SOFTWARE_STAGE_DIR": true, "LIVEOPS_SOFTWARE_STAGE_DIR": true,
		"HIOPS_AUDIT_HMAC_KEY_FILE": true, "HIOPS_UPGRADE_STATE_DIR": true, "LIVEOPS_PLATFORM_STATE": true,
		"HIOPS_UPGRADE_DIR": true, "LIVEOPS_PLATFORM_UPGRADE_DIR": true,
		"HIOPS_UPGRADE_DIGEST": true, "LIVEOPS_PLATFORM_UPGRADE_DIGEST": true,
		"LIVEOPS_OBS": true, "LIVEOPS_OBS_ENDPOINT": true, "LIVEOPS_OBS_BUCKET": true, "LIVEOPS_OBS_REGION": true, "LIVEOPS_OBS_SIGNATURE": true, "LIVEOPS_OBS_ACCESS_KEY": true, "LIVEOPS_OBS_SECRET_KEY": true,
		"LIVEOPS_SOFTWARE_OBS": true, "LIVEOPS_SOFTWARE_OBS_ENDPOINT": true, "LIVEOPS_SOFTWARE_OBS_BUCKET": true, "LIVEOPS_SOFTWARE_OBS_REGION": true, "LIVEOPS_SOFTWARE_OBS_SIGNATURE": true, "LIVEOPS_SOFTWARE_OBS_ACCESS_KEY": true, "LIVEOPS_SOFTWARE_OBS_SECRET_KEY": true, "LIVEOPS_SOFTWARE_SOURCES": true,
		"LIVEOPS_KITTING_MODEL_REGISTRY": true, "LIVEOPS_KITTING_MODEL_NAMESPACE": true, "LIVEOPS_KITTING_REGISTRY_CA_CERT": true, "LIVEOPS_KITTING_REGISTRY_ALLOW_INSECURE_HTTP": true,
		"LIVEOPS_DELIVERY_SOURCE_BUCKET": true, "LIVEOPS_DELIVERY_TEMPLATE_TARGET_DIR": true, "LIVEOPS_DELIVERY_TEMPLATE_TARGET_BUCKET": true, "LIVEOPS_DELIVERY_PARAMETER_SOURCE_ID": true, "LIVEOPS_IMPORT_PATH_KEYWORD": true, "LIVEOPS_IMPORT_DAY_COUNT": true,
		"LIVEOPS_UPSTREAMS": true, "LIVEOPS_SEND_API_ALLOWLIST": true, "LIVEOPS_STACK_STATUS_REGISTRATIONS": true, "LIVEOPS_STACK_OPS_COMMANDS": true,
		"LIVEOPS_OUTBOUND_STRICT": true, "LIVEOPS_OUTBOUND_ALLOWLIST": true, "LIVEOPS_SENSITIVE_WORDS": true, "LIVEOPS_SALT_ERROR_KEYWORDS": true,
		"LIVEOPS_MAINTENANCE_TIMEZONE": true, "LIVEOPS_PARAMETER_ARCHIVE_MONTHS": true, "LIVEOPS_SOFTWARE_MANUAL_UPLOAD": true, "LIVEOPS_OPERATION_LOG_DAYS": true,
	}
	discarded := []string{}
	for k := range env {
		if !retainedOrImported[k] {
			discarded = append(discarded, k)
		}
	}
	sort.Strings(discarded)
	return draftPath, discarded, nil
}

func lookupEnvNamespace(ctx context.Context, db *sql.DB, envID string) (string, error) {
	var ns string
	err := db.QueryRowContext(ctx, `SELECT namespace FROM env_storages WHERE environment_id=$1`, envID).Scan(&ns)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return ns, err
}

func parseBoolDefault(v string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func splitCSVTrim(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}
