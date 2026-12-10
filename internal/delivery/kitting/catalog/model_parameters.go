package catalog

import (
	"context"
	"database/sql"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

// resolveKittingRuleProject reads the noncredential rule parameters formerly
// backed by platform global settings or the deployment dictionary. Transport settings remain
// instance-owned and are never copied to the artifact catalog.
func resolveKittingRuleProject(ctx context.Context, tx *sql.Tx, opts wire.Options, registry wire.EnvironmentRegistry, app, project, version, key string) (wire.Object, string, error) {
	opts = opts.ResolvedTx(ctx, tx)
	const sourceKey = httpx.LegacyStoreConfigFromKey
	keys := []string{"envconfig_rulesetid", "envconfig_imagerepo", "envconfig_imageorga"}
	ruleProject := registry.RuleValues()
	ruleProject["projectId"], ruleProject["version"], ruleProject["jsonPath"] = project, version, key
	ruleProject["sourceBucket"], ruleProject["targetBucket"] = opts.VersionSourceBucket, opts.Storage.DefaultBucket
	ruleProject["storageType"] = httpx.LegacyStoreTypeUpper
	if opts.VersionSourceDir != "" {
		ruleProject["storageType"] = httpx.LegacyStorageTypeMountUpper
	}

	var available bool
	if err := tx.QueryRowContext(ctx, "SELECT to_regclass('config_dictionaries') IS NOT NULL AND to_regclass('legacy_deploy_parameter_version') IS NOT NULL").Scan(&available); err != nil {
		return nil, "", err
	}
	ruleset := DefaultModelKittingRuleset
	if !available || app == "" {
		ruleProject["ruleSetId"] = ruleset
		return ruleProject, ruleset, nil
	}
	var from string
	if err := tx.QueryRowContext(ctx, `SELECT coalesce((SELECT value FROM config_dictionaries
 WHERE namespace='delivery' AND code=$1 ORDER BY updated_at DESC NULLS LAST,id LIMIT 1),'')`, sourceKey).Scan(&from); err != nil {
		return nil, "", err
	}
	var rows *sql.Rows
	var err error
	if from == "" || strings.EqualFold(from, "iac") {
		rows, err = tx.QueryContext(ctx, `SELECT DISTINCT ON (lower(key_name)) lower(key_name),key_name,coalesce(key_value,''),coalesce(encrypt_tag,''),appid
 FROM legacy_deploy_parameter_version WHERE parameter_type='global' AND version_tag='last' AND appid IN ($1,'ALL')
 AND lower(key_name)=ANY($2::text[])
 ORDER BY lower(key_name),(appid=$1) DESC,last_updated_time DESC NULLS LAST,version_time DESC,id`, app, pq.Array(keys))
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT DISTINCT ON (lower(code)) lower(code),code,coalesce(value,''),'',''
 FROM config_dictionaries WHERE namespace='delivery' AND lower(code)=ANY($1::text[]) ORDER BY lower(code),updated_at DESC NULLS LAST,id`, pq.Array(keys))
	}
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	values := map[string]string{}
	for rows.Next() {
		var normalized, key, value, tag, owner string
		if err := rows.Scan(&normalized, &key, &value, &tag, &owner); err != nil {
			return nil, "", err
		}
		clear, reason := wire.VisibleParameterValue(value, tag, owner+"/"+key, opts.CredentialKey, true)
		if reason != "" {
			return nil, "", wire.RuleArgumentError("工程路径规则参数无法解密")
		}
		values[normalized] = clear
	}
	if err = rows.Err(); err != nil {
		return nil, "", err
	}
	if value := values["envconfig_rulesetid"]; value != "" {
		ruleset = value
	} else if strings.EqualFold(from, "iac") {
		return nil, "", wire.RuleArgumentError("缺少全局配置参数：envConfig_ruleSetId")
	}
	if strings.EqualFold(from, "iac") {
		for _, key := range []struct{ name, original string }{
			{"envconfig_imagerepo", "envConfig_imageRepo"}, {"envconfig_imageorga", "envConfig_imageOrga"},
		} {
			if _, exists := values[key.name]; !exists {
				return nil, "", wire.RuleArgumentError("缺少全局配置参数：" + key.original)
			}
		}
	}
	for key, field := range map[string]string{"envconfig_imagerepo": "imageRepo", "envconfig_imageorga": "imageOrga"} {
		if value := values[key]; value != "" {
			ruleProject[field] = value
		}
	}
	if from != "" {
		ruleProject["from"] = from
	}
	ruleProject["ruleSetId"] = ruleset
	return ruleProject, ruleset, nil
}
