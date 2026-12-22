package rotate

import (
	"context"
	"database/sql"
	"encoding/base64"
	"hiops/internal/recordformat"
	"strconv"

	"hiops/internal/keyring"
)

// VerifyAll verifies that every encrypted credential across all control-plane
// and environment schemas can be opened by kr, without mutating any data.
func VerifyAll(ctx context.Context, db *sql.DB, kr *keyring.Keyring, installedEnv string) (VerifyReport, error) {
	if kr == nil {
		return VerifyReport{}, keyring.ErrNoKey
	}
	rootSchema, scopes, err := discoverEnvScopes(ctx, db, installedEnv)
	if err != nil {
		return VerifyReport{}, err
	}
	report := VerifyReport{ActiveKeyID: kr.Active()}

	record := func(scopeName, storeName string, checked, active, legacy int64, fails []VerifyFailure) {
		report.TotalChecked += checked
		report.ActiveCount += active
		report.LegacyCount += legacy
		report.FailedCount += int64(len(fails))
		report.Stores = append(report.Stores, StoreCount{
			Scope:   scopeName,
			Store:   storeName,
			Checked: checked,
			Active:  active,
			Legacy:  legacy,
		})
		for _, f := range fails {
			if len(report.Failures) < 20 {
				report.Failures = append(report.Failures, f)
			}
		}
	}

	checkOne := func(scopeName, storeName, rowID, owner string, raw []byte, allowLegacyNoAAD bool, checked, active, legacy *int64, fails *[]VerifyFailure) {
		*checked++
		var err error
		if allowLegacyNoAAD {
			_, err = kr.OpenWithLegacyNoAAD(owner, raw)
		} else {
			_, err = kr.Open(owner, raw)
		}
		if err != nil {
			*fails = append(*fails, VerifyFailure{Scope: scopeName, Store: storeName, RowID: rowID, Owner: owner, Error: err.Error()})
			return
		}
		if kr.HasActiveHeader(raw) {
			*active++
		} else {
			*legacy++
		}
	}

	// Control-plane checks.
	{
		tx, err := beginScopedTx(ctx, db, rootSchema, true)
		if err != nil {
			return report, err
		}
		defer tx.Rollback()

		// 1. environment_registry
		regTable := "env_registries"
		if ok, err := tableExists(ctx, tx, regTable); err != nil {
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT environment_id, registry_url, registry_namespace, token_realm, auth_mode,
 coalesce(ca_cert_pem,''), coalesce(allow_insecure_http,false), sealed_credentials
FROM `+regTable+` WHERE sealed_credentials IS NOT NULL AND octet_length(sealed_credentials) > 0 ORDER BY environment_id`)
			if err != nil {
				return report, err
			}
			for rows.Next() {
				var envID, u, ns, realm, mode, ca string
				var insecure bool
				var sealed []byte
				if err := rows.Scan(&envID, &u, &ns, &realm, &mode, &ca, &insecure, &sealed); err != nil {
					rows.Close()
					return report, err
				}
				owner := registrySecretBinding(envID, u, ns, realm, mode, ca, insecure)
				checkOne("platform", "environment_registry", envID, owner, sealed, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return report, err
			}
			record("platform", "environment_registry", c, a, l, fails)
		}

		if ok, err := tableExists(ctx, tx, databaseConnectionStore); err != nil {
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			err := scanDatabaseConnections(ctx, tx, " ORDER BY id", func(row databaseConnectionRow) error {
				c++
				// The binding contains names, so never copy it into a failure report.
				plain, err := kr.Open(row.CredentialBinding(), row.sealed)
				clear(plain)
				switch {
				case err != nil:
					fails = append(fails, VerifyFailure{Scope: "platform", Store: databaseConnectionStore, RowID: row.ID, Error: "无法解开数据库连接凭据"})
				case kr.HasActiveHeader(row.sealed):
					a++
				default:
					l++
				}
				return nil
			})
			if err != nil {
				return report, err
			}
			record("platform", databaseConnectionStore, c, a, l, fails)
		}

		// 2. iam_sso_providers
		if ok, err := tableExists(ctx, tx, "iam_sso_providers"); err != nil {
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT kind, secret_ciphertext FROM iam_sso_providers
WHERE secret_ciphertext IS NOT NULL AND octet_length(secret_ciphertext) > 0 ORDER BY kind`)
			if err != nil {
				return report, err
			}
			for rows.Next() {
				var kind string
				var sealed []byte
				if err := rows.Scan(&kind, &sealed); err != nil {
					rows.Close()
					return report, err
				}
				checkOne("platform", "iam_sso_providers", kind, "iam-sso-provider:"+kind, sealed, true, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return report, err
			}
			record("platform", "iam_sso_providers", c, a, l, fails)
		}

		// 3. iam_mfa
		if ok, err := tableExists(ctx, tx, "iam_mfa"); err != nil {
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT user_id, secret_ciphertext FROM iam_mfa
WHERE secret_ciphertext IS NOT NULL AND octet_length(secret_ciphertext) > 0 ORDER BY user_id`)
			if err != nil {
				return report, err
			}
			for rows.Next() {
				var userID string
				var sealed []byte
				if err := rows.Scan(&userID, &sealed); err != nil {
					rows.Close()
					return report, err
				}
				checkOne("platform", "iam_mfa", userID, "iam-mfa-totp:"+userID, sealed, true, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return report, err
			}
			record("platform", "iam_mfa", c, a, l, fails)
		}

		// 4. nodes.script_signing_keys
		var hasNodeKeyCol bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='node_agents' AND column_name='script_signing_key_enc')`).Scan(&hasNodeKeyCol); err != nil {
			return report, err
		}
		if hasNodeKeyCol {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id, script_signing_key_enc, script_signing_key_prev_enc FROM node_agents
WHERE (script_signing_key_enc IS NOT NULL AND octet_length(script_signing_key_enc) > 0)
   OR (script_signing_key_prev_enc IS NOT NULL AND octet_length(script_signing_key_prev_enc) > 0)
ORDER BY id`)
			if err != nil {
				return report, err
			}
			for rows.Next() {
				var id string
				var cur, prev []byte
				if err := rows.Scan(&id, &cur, &prev); err != nil {
					rows.Close()
					return report, err
				}
				if len(cur) > 0 {
					checkOne("platform", "nodes.script_signing_keys", id, "node-script-signing-key:"+id, cur, false, &c, &a, &l, &fails)
				}
				if len(prev) > 0 {
					checkOne("platform", "nodes.script_signing_keys", id+":prev", "node-script-signing-key-prev:"+id, prev, false, &c, &a, &l, &fails)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return report, err
			}
			record("platform", "nodes.script_signing_keys", c, a, l, fails)
		}

		// 5. Platform notification targets and optional signing credentials.
		if ok, err := tableExists(ctx, tx, "notification_channels"); err != nil {
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id,url_enc,signing_enc FROM notification_channels ORDER BY id`)
			if err != nil {
				return report, err
			}
			for rows.Next() {
				var id string
				var target, signing []byte
				if err := rows.Scan(&id, &target, &signing); err != nil {
					rows.Close()
					return report, err
				}
				if len(target) > 0 {
					checkOne("platform", "notification_channels", id, "notification-url:"+id, target, false, &c, &a, &l, &fails)
				}
				if len(signing) > 0 {
					checkOne("platform", "notification_channels", id, "notification-signing:"+id, signing, false, &c, &a, &l, &fails)
				}
			}
			rows.Close()
			if err = rows.Err(); err != nil {
				return report, err
			}
			record("platform", "notification_channels", c, a, l, fails)
		}

		// Historical channels and queued copies retain their original credential owner.
		if ok, err := tableExists(ctx, tx, "approval_notification_channels"); err != nil {
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id, secret_enc FROM approval_notification_channels
WHERE secret_enc IS NOT NULL AND octet_length(secret_enc) > 0 ORDER BY id`)
			if err != nil {
				return report, err
			}
			for rows.Next() {
				var id string
				var sealed []byte
				if err := rows.Scan(&id, &sealed); err != nil {
					rows.Close()
					return report, err
				}
				checkOne("platform", "approval_notification_channels", id, "approval-webhook-channel:"+id, sealed, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return report, err
			}
			record("platform", "approval_notification_channels", c, a, l, fails)
		}

		// Each delivery is bound to the channel ID, even after the channel is removed.
		if ok, err := tableExists(ctx, tx, "approval_webhook_deliveries"); err != nil {
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id, channel_id, secret_enc FROM approval_webhook_deliveries
WHERE secret_enc IS NOT NULL AND octet_length(secret_enc) > 0 ORDER BY id`)
			if err != nil {
				return report, err
			}
			for rows.Next() {
				var id, channelID string
				var sealed []byte
				if err := rows.Scan(&id, &channelID, &sealed); err != nil {
					rows.Close()
					return report, err
				}
				checkOne("platform", "approval_webhook_deliveries", id, "approval-webhook-channel:"+channelID, sealed, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return report, err
			}
			record("platform", "approval_webhook_deliveries", c, a, l, fails)
		}

		// 6b. env_integrations
		if ok, err := tableExists(ctx, tx, "env_integrations"); err != nil {
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT scope, kind, secret_enc FROM env_integrations
WHERE secret_enc IS NOT NULL AND octet_length(secret_enc) > 0 ORDER BY scope, kind`)
			if err != nil {
				return report, err
			}
			for rows.Next() {
				var scope, kind string
				var sealed []byte
				if err := rows.Scan(&scope, &kind, &sealed); err != nil {
					rows.Close()
					return report, err
				}
				owner := "integration/" + scope + "/" + kind
				checkOne("platform", "env_integrations", scope+"/"+kind, owner, sealed, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return report, err
			}
			record("platform", "env_integrations", c, a, l, fails)
		}
		for _, st := range textStores {
			if !st.control {
				continue
			}
			c, a, l, fails, err := verifyTextStore(ctx, tx, envScope{envID: installedEnv, schema: rootSchema}, st, kr)
			if err != nil {
				return report, err
			}
			record("platform", st.name, c, a, l, fails)
		}
		_ = tx.Rollback()
	}

	// Per-environment checks.

	for _, sc := range scopes {
		scopeName := "env:" + sc.envID
		tx, err := beginScopedTx(ctx, db, sc.schema, true)
		if err != nil {
			return report, err
		}

		// 7. delivery_object_stores
		if ok, err := tableExists(ctx, tx, "delivery_object_stores"); err != nil {
			_ = tx.Rollback()
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id, access_keyid, secret_accesskey FROM delivery_object_stores ORDER BY id`)
			if err != nil {
				_ = tx.Rollback()
				return report, err
			}
			for rows.Next() {
				var id string
				var ak, sk []byte
				if err := rows.Scan(&id, &ak, &sk); err != nil {
					rows.Close()
					_ = tx.Rollback()
					return report, err
				}
				if len(ak) > 0 {
					checkOne(scopeName, "delivery_object_stores", id+":ak", id+"/accessKeyId", ak, false, &c, &a, &l, &fails)
				}
				if len(sk) > 0 {
					checkOne(scopeName, "delivery_object_stores", id+":sk", id+"/secretAccesskey", sk, false, &c, &a, &l, &fails)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				_ = tx.Rollback()
				return report, err
			}
			record(scopeName, "delivery_object_stores", c, a, l, fails)
		}

		// 8. deploy_api_call_rules
		if ok, err := tableExists(ctx, tx, "env_api_call_rules"); err != nil {
			_ = tx.Rollback()
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id, app_id, credentials_encrypted FROM env_api_call_rules
WHERE auth_type <> 'none' AND credentials_encrypted <> '' ORDER BY id`)
			if err != nil {
				_ = tx.Rollback()
				return report, err
			}
			for rows.Next() {
				var id, appID, enc string
				if err := rows.Scan(&id, &appID, &enc); err != nil {
					rows.Close()
					_ = tx.Rollback()
					return report, err
				}
				raw, decErr := base64.StdEncoding.DecodeString(enc)
				if decErr != nil {
					c++
					fails = append(fails, VerifyFailure{Scope: scopeName, Store: "env_api_call_rules", RowID: id, Owner: apiCallRuleOwner(appID, id), Error: "base64 decode failed"})
					continue
				}
				checkOne(scopeName, "env_api_call_rules", id, apiCallRuleOwner(appID, id), raw, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				_ = tx.Rollback()
				return report, err
			}
			record(scopeName, "env_api_call_rules", c, a, l, fails)
		}

		// 9. deploy_cert_parameter
		if ok, err := tableExists(ctx, tx, "delivery_cert_parameters"); err != nil {
			_ = tx.Rollback()
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id, cert_value FROM delivery_cert_parameters WHERE octet_length(cert_value) > 0 ORDER BY id`)
			if err != nil {
				_ = tx.Rollback()
				return report, err
			}
			for rows.Next() {
				var id string
				var sealed []byte
				if err := rows.Scan(&id, &sealed); err != nil {
					rows.Close()
					_ = tx.Rollback()
					return report, err
				}
				checkOne(scopeName, "delivery_cert_parameters", id, "certificate/"+id, sealed, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				_ = tx.Rollback()
				return report, err
			}
			record(scopeName, "delivery_cert_parameters", c, a, l, fails)
		}

		// 10. legacy_deploy_parameter_version
		if ok, err := tableExists(ctx, tx, "delivery_parameter_versions"); err != nil {
			_ = tx.Rollback()
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id, parameter_type, coalesce(appid,''), coalesce(mapping,''), key_name, key_value
FROM delivery_parameter_versions
WHERE key_value IS NOT NULL AND key_value ~ $1 ORDER BY id`, recordformat.ProtectedPattern())
			if err != nil {
				_ = tx.Rollback()
				return report, err
			}
			for rows.Next() {
				var id, ptype, appID, mapping, keyName, val string
				if err := rows.Scan(&id, &ptype, &appID, &mapping, &keyName, &val); err != nil {
					rows.Close()
					_ = tx.Rollback()
					return report, err
				}
				owner := parameterOwner(ptype, appID, mapping, keyName)
				encoded, recognized := recordformat.CutParameter(val)
				if !recognized {
					c++
					fails = append(fails, VerifyFailure{Scope: scopeName, Store: "delivery_parameter_versions", RowID: id, Owner: owner, Error: "unknown parameter envelope"})
					continue
				}
				raw, decErr := base64.RawStdEncoding.DecodeString(encoded)
				if decErr != nil {
					c++
					fails = append(fails, VerifyFailure{Scope: scopeName, Store: "delivery_parameter_versions", RowID: id, Owner: owner, Error: "base64 decode failed"})
					continue
				}
				checkOne(scopeName, "delivery_parameter_versions", id, owner, raw, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				_ = tx.Rollback()
				return report, err
			}
			record(scopeName, "delivery_parameter_versions", c, a, l, fails)
		}

		// 11. master_configs
		masterTable := "node_salt_masters"
		if ok, err := tableExists(ctx, tx, masterTable); err != nil {
			_ = tx.Rollback()
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT id, secret,host(address),coalesce(properties->>'source'='api_v1',false) FROM `+masterTable+` WHERE octet_length(secret) > 0 ORDER BY id`)
			if err != nil {
				_ = tx.Rollback()
				return report, err
			}
			for rows.Next() {
				var id int64
				var sealed []byte
				var address string
				var canonical bool
				if err := rows.Scan(&id, &sealed, &address, &canonical); err != nil {
					rows.Close()
					_ = tx.Rollback()
					return report, err
				}
				owner := keyring.SaltMasterOwner(sc.envID, id, address, canonical)
				checkOne(scopeName, "master_configs", strconv.FormatInt(id, 10), owner, sealed, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				_ = tx.Rollback()
				return report, err
			}
			record(scopeName, "master_configs", c, a, l, fails)
		}

		// 12. config_revision
		revTable := "config_file_revisions"
		if ok, err := tableExists(ctx, tx, revTable); err != nil {
			_ = tx.Rollback()
			return report, err
		} else if ok {
			var hasEncCol bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1 AND column_name='content_encoding')`, revTable).Scan(&hasEncCol); err != nil {
				_ = tx.Rollback()
				return report, err
			}
			filter := `octet_length(contents) > 0`
			if hasEncCol {
				filter = `coalesce(content_encoding,'sealed') = 'sealed' AND ` + filter
			}
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT file_id, revision, contents FROM `+revTable+` WHERE `+filter+` ORDER BY file_id, revision`)
			if err != nil {
				_ = tx.Rollback()
				return report, err
			}
			for rows.Next() {
				var fileID string
				var rev int
				var sealed []byte
				if err := rows.Scan(&fileID, &rev, &sealed); err != nil {
					rows.Close()
					_ = tx.Rollback()
					return report, err
				}
				checkOne(scopeName, "config_revision", fileID+":v"+strconv.Itoa(rev), "config/"+fileID, sealed, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				_ = tx.Rollback()
				return report, err
			}
			record(scopeName, "config_revision", c, a, l, fails)
		}

		// 13. config_client
		clientTable := "config_client_keys"
		if ok, err := tableExists(ctx, tx, clientTable); err != nil {
			_ = tx.Rollback()
			return report, err
		} else if ok {
			var c, a, l int64
			var fails []VerifyFailure
			rows, err := tx.QueryContext(ctx, `SELECT user_id, api_secret FROM `+clientTable+` WHERE octet_length(api_secret) > 0 ORDER BY user_id`)
			if err != nil {
				_ = tx.Rollback()
				return report, err
			}
			for rows.Next() {
				var userID string
				var sealed []byte
				if err := rows.Scan(&userID, &sealed); err != nil {
					rows.Close()
					_ = tx.Rollback()
					return report, err
				}
				checkOne(scopeName, "config_client", userID, "config-client/"+userID, sealed, false, &c, &a, &l, &fails)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				_ = tx.Rollback()
				return report, err
			}
			record(scopeName, "config_client", c, a, l, fails)
		}

		// 14. Report counts of in-flight encrypted work-input rows (P4-18 suggestion 1a).
		countInFlight := func(label, table, query string) error {
			ok, err := tableExists(ctx, tx, table)
			if err != nil || !ok {
				return err
			}
			var n int64
			if err := tx.QueryRowContext(ctx, query).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				if report.InFlightWorkInputs == nil {
					report.InFlightWorkInputs = map[string]int64{}
				}
				report.InFlightWorkInputs[label] += n
			}
			return nil
		}
		if err := countInFlight("delivery_template_works", "delivery_template_works",
			`SELECT count(*) FROM delivery_template_works WHERE state IN ('queued','snapshot_queued','running','snapshot_running')`); err != nil {
			_ = tx.Rollback()
			return report, err
		}
		if err := countInFlight("deploy_runtime_work", "deploy_stacks",
			`SELECT count(*) FROM deploy_stacks WHERE payload ? 'pending_request' OR (coalesce(payload->>'runtimeGlobalWork','')='true' AND lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','dispatching','unconfirmed'))`); err != nil {
			_ = tx.Rollback()
			return report, err
		}
		if err := countInFlight("deploy_stack_config_works", "deploy_stack_config_works",
			`SELECT count(*) FROM deploy_stack_config_works WHERE lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','dispatching','unconfirmed')`); err != nil {
			_ = tx.Rollback()
			return report, err
		}
		for _, st := range textStores {
			if st.control {
				continue
			}
			c, a, l, fails, err := verifyTextStore(ctx, tx, sc, st, kr)
			if err != nil {
				_ = tx.Rollback()
				return report, err
			}
			record(scopeName, st.name, c, a, l, fails)
		}

		_ = tx.Rollback()
	}

	return report, nil
}
