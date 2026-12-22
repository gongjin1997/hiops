// Package rotate implements resumable batched credential key rotation and
// full-database decryption verification across all control-plane and
// per-environment credential stores (P4-18).
package rotate

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"hiops/internal/recordformat"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

const DefaultBatchSize = 100

// StoreCount reports rotated or checked row counts for one credential store.
type StoreCount struct {
	Scope   string `json:"scope"`
	Store   string `json:"store"`
	Rotated int64  `json:"rotated,omitempty"`
	Checked int64  `json:"checked,omitempty"`
	Active  int64  `json:"active,omitempty"`
	Legacy  int64  `json:"legacy,omitempty"`
}

// RotateReport summarizes a completed credential key rotation run.
type RotateReport struct {
	ActiveKeyID  string       `json:"activeKeyId"`
	TotalRotated int64        `json:"totalRotated"`
	Stores       []StoreCount `json:"stores"`
}

type envScope struct {
	envID  string
	schema string
}

func discoverEnvScopes(ctx context.Context, db *sql.DB, installedEnv string) (string, []envScope, error) {
	if strings.TrimSpace(installedEnv) == "" {
		installedEnv = "main"
	}
	var rootSchema string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&rootSchema); err != nil {
		return "", nil, err
	}
	var scopes []envScope
	seenNS := map[string]bool{}
	hasInstalled := false

	envTable := "env_storages"
	if ok, err := tableExists(ctx, db, envTable); err != nil {
		return "", nil, err
	} else if ok {
		rows, err := db.QueryContext(ctx, `SELECT environment_id, namespace FROM `+envTable+` ORDER BY environment_id`)
		if err != nil {
			return "", nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var envID, ns string
			if err := rows.Scan(&envID, &ns); err != nil {
				return "", nil, err
			}
			if ns == "" || seenNS[ns] {
				continue
			}
			var nsExists bool
			if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname=$1)`, ns).Scan(&nsExists); err != nil {
				return "", nil, err
			}
			if !nsExists {
				continue
			}
			seenNS[ns] = true
			if envID == installedEnv {
				hasInstalled = true
			}
			scopes = append(scopes, envScope{envID: envID, schema: ns})
		}
		if err := rows.Err(); err != nil {
			return "", nil, err
		}
	}
	if !hasInstalled && !seenNS[rootSchema] {
		scopes = append([]envScope{{envID: installedEnv, schema: rootSchema}}, scopes...)
	}
	return rootSchema, scopes, nil
}

func tableExists(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, name string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok)
	return ok, err
}

func beginScopedTx(ctx context.Context, db *sql.DB, schema string, readOnly bool) (*sql.Tx, error) {
	var opts *sql.TxOptions
	if readOnly {
		opts = &sql.TxOptions{ReadOnly: true}
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if schema != "" {
		if _, err := tx.ExecContext(ctx, `SET LOCAL search_path TO `+pq.QuoteIdentifier(schema)); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

func registrySecretBinding(env, regURL, namespace, tokenRealm, authMode, caCertPEM string, allowInsecureHTTP bool) string {
	parts := []string{recordformat.V1().Envelope.Registry, env, regURL, namespace, tokenRealm, authMode}
	if caCertPEM != "" || allowInsecureHTTP {
		flag := "0"
		if allowInsecureHTTP {
			flag = "1"
		}
		parts = append(parts, caCertPEM, flag)
	}
	return strings.Join(parts, "\x00")
}

func apiCallRuleOwner(app, ruleID string) string {
	return "hiops-api-call-rule-v1:" + app + ":" + ruleID
}

func parameterOwner(paramType, appID, mapping, keyName string) string {
	if paramType == "global" {
		return appID + "/" + keyName
	}
	return "service/" + mapping + "/" + keyName
}

// RotateAll re-encrypts every encrypted credential across all control-plane and
// environment schemas using kr's active key in resumable batches.
// If any single row cannot be decrypted, rotation stops immediately and names
// the exact schema, table, row ID, and owner so no unreadable record is skipped.
func RotateAll(ctx context.Context, db *sql.DB, kr *keyring.Keyring, installedEnv string, batchSize int) (RotateReport, error) {
	if kr == nil {
		return RotateReport{}, keyring.ErrNoKey
	}
	if batchSize <= 0 {
		batchSize = DefaultBatchSize
	}
	rootSchema, scopes, err := discoverEnvScopes(ctx, db, installedEnv)
	if err != nil {
		return RotateReport{}, err
	}
	report := RotateReport{ActiveKeyID: kr.Active()}

	addCount := func(scopeName, storeName string, n int64) {
		report.TotalRotated += n
		report.Stores = append(report.Stores, StoreCount{Scope: scopeName, Store: storeName, Rotated: n})
	}

	// 1. Control-plane credential stores (root schema).
	controlTasks := []struct {
		name string
		fn   func(context.Context, *sql.DB, string, *keyring.Keyring, int) (int64, error)
	}{
		{"environment_registry", rotateEnvironmentRegistry},
		{"iam_sso_providers", rotateIAMSSOProviders},
		{"iam_mfa", rotateIAMMFA},
		{"nodes.script_signing_keys", rotateNodeScriptKeys},
		{"notification_channels", rotateNotificationChannels},
		// Retired approval data still needs re-encryption before the old key is removed.
		{"approval_notification_channels", rotateApprovalChannels},
		{"approval_webhook_deliveries", rotateApprovalDeliveries},
		{"env_integrations", rotateEnvIntegrations},
		{databaseConnectionStore, rotateDatabaseConnections},
	}
	for _, task := range controlTasks {
		n, err := task.fn(ctx, db, rootSchema, kr, batchSize)
		if err != nil {
			return report, err
		}
		addCount("platform", task.name, n)
	}
	root := envScope{envID: installedEnv, schema: rootSchema}
	for _, st := range textStores {
		if !st.control {
			continue
		}
		n, err := rotateTextStore(ctx, db, root, st, kr, batchSize)
		if err != nil {
			return report, err
		}
		addCount("platform", st.name, n)
	}

	// 2. Per-environment credential stores (installed env + every isolated env schema).
	for _, sc := range scopes {
		envTasks := []struct {
			name string
			fn   func(context.Context, *sql.DB, envScope, *keyring.Keyring, int) (int64, error)
		}{
			{"delivery_object_stores", rotateObjectStores},
			{"env_api_call_rules", rotateAPICallRules},
			{"delivery_cert_parameters", rotateCertificates},
			{"delivery_parameter_versions", rotateDeployParameters},
			{"master_configs", rotateSaltMasters},
			{"config_revision", rotateConfigRevisions},
			{"config_client", rotateConfigClients},
		}
		for _, task := range envTasks {
			n, err := task.fn(ctx, db, sc, kr, batchSize)
			if err != nil {
				return report, err
			}
			addCount("env:"+sc.envID, task.name, n)
		}
		for _, st := range textStores {
			if st.control {
				continue
			}
			n, err := rotateTextStore(ctx, db, sc, st, kr, batchSize)
			if err != nil {
				return report, err
			}
			addCount("env:"+sc.envID, st.name, n)
		}
	}
	return report, nil
}

func runBatches(ctx context.Context, fn func() (int, error)) (int64, error) {
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := fn()
		total += int64(n)
		if err != nil || n == 0 {
			return total, err
		}
	}
}

func rotateEnvironmentRegistry(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	table := "env_registries"
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, table); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT environment_id, registry_url, registry_namespace, token_realm, auth_mode,
 coalesce(ca_cert_pem,''), coalesce(allow_insecure_http,false), sealed_credentials
FROM `+table+`
WHERE sealed_credentials IS NOT NULL AND octet_length(sealed_credentials) > 0
  AND substring(sealed_credentials FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY environment_id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			envID, url, ns, realm, mode, ca string
			insecure                        bool
			sealed                          []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.envID, &it.url, &it.ns, &it.realm, &it.mode, &it.ca, &it.insecure, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := registrySecretBinding(it.envID, it.url, it.ns, it.realm, it.mode, it.ca, it.insecure)
			plain, err := kr.Open(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.%s 记录 environment_id=%s 凭据无法解开，轮换已停止: %w", schema, table, it.envID, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET sealed_credentials=$2 WHERE environment_id=$1`, it.envID, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateIAMSSOProviders(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, "iam_sso_providers"); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT kind, secret_ciphertext FROM iam_sso_providers
WHERE secret_ciphertext IS NOT NULL AND octet_length(secret_ciphertext) > 0
  AND substring(secret_ciphertext FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY kind LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			kind   string
			sealed []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.kind, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := "iam-sso-provider:" + it.kind
			plain, err := kr.OpenWithLegacyNoAAD(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.iam_sso_providers 记录 kind=%s（%s）无法解开，轮换已停止: %w", schema, it.kind, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE iam_sso_providers SET secret_ciphertext=$2 WHERE kind=$1`, it.kind, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateIAMMFA(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, "iam_mfa"); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT user_id, secret_ciphertext FROM iam_mfa
WHERE secret_ciphertext IS NOT NULL AND octet_length(secret_ciphertext) > 0
  AND substring(secret_ciphertext FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY user_id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			userID string
			sealed []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.userID, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := "iam-mfa-totp:" + it.userID
			plain, err := kr.OpenWithLegacyNoAAD(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.iam_mfa 记录 user_id=%s（%s）无法解开，轮换已停止: %w", schema, it.userID, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE iam_mfa SET secret_ciphertext=$2 WHERE user_id=$1`, it.userID, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateNodeScriptKeys(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		var hasCol bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='node_agents' AND column_name='script_signing_key_enc')`).Scan(&hasCol); err != nil || !hasCol {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, script_signing_key_enc, script_signing_key_prev_enc FROM node_agents
WHERE (script_signing_key_enc IS NOT NULL AND octet_length(script_signing_key_enc) > 0 AND substring(script_signing_key_enc FROM 1 FOR $1) IS DISTINCT FROM $2)
   OR (script_signing_key_prev_enc IS NOT NULL AND octet_length(script_signing_key_prev_enc) > 0 AND substring(script_signing_key_prev_enc FROM 1 FOR $1) IS DISTINCT FROM $2)
ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			id      string
			curEnc  []byte
			prevEnc []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.curEnc, &it.prevEnc); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			nextCur := it.curEnc
			if len(it.curEnc) > 0 && !kr.HasActiveHeader(it.curEnc) {
				owner := "node-script-signing-key:" + it.id
				plain, err := kr.Open(owner, it.curEnc)
				if err != nil {
					return 0, fmt.Errorf("表 %s.node_agents 记录 id=%s（%s）脚本签名密钥无法解开，轮换已停止: %w", schema, it.id, owner, err)
				}
				nextCur = kr.Seal(owner, plain)
			}
			nextPrev := it.prevEnc
			if len(it.prevEnc) > 0 && !kr.HasActiveHeader(it.prevEnc) {
				owner := "node-script-signing-key-prev:" + it.id
				plain, err := kr.Open(owner, it.prevEnc)
				if err != nil {
					return 0, fmt.Errorf("表 %s.node_agents 记录 id=%s（%s）旧脚本签名密钥无法解开，轮换已停止: %w", schema, it.id, owner, err)
				}
				nextPrev = kr.Seal(owner, plain)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE node_agents SET script_signing_key_enc=$2, script_signing_key_prev_enc=$3 WHERE id=$1`, it.id, nextCur, nextPrev); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateNotificationChannels(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, "notification_channels"); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,url_enc,signing_enc FROM notification_channels
 WHERE (url_enc IS NOT NULL AND octet_length(url_enc) > 0 AND substring(url_enc FROM 1 FOR $1) IS DISTINCT FROM $2)
 OR (signing_enc IS NOT NULL AND octet_length(signing_enc) > 0 AND substring(signing_enc FROM 1 FOR $1) IS DISTINCT FROM $2)
 ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			id              string
			target, signing []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.target, &it.signing); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			for prefix, sealed := range map[string]*[]byte{"notification-url:": &it.target, "notification-signing:": &it.signing} {
				if len(*sealed) == 0 || kr.HasActiveHeader(*sealed) {
					continue
				}
				owner := prefix + it.id
				plain, err := kr.Open(owner, *sealed)
				if err != nil {
					return 0, fmt.Errorf("表 %s.notification_channels 记录 id=%s 无法解开，轮换已停止", schema, it.id)
				}
				*sealed = kr.Seal(owner, plain)
			}
			var targetArg, signingArg any
			if len(it.target) > 0 {
				targetArg = it.target
			}
			if len(it.signing) > 0 {
				signingArg = it.signing
			}
			if _, err = tx.ExecContext(ctx, `UPDATE notification_channels SET url_enc=$2,signing_enc=$3 WHERE id=$1`, it.id, targetArg, signingArg); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateApprovalChannels(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, "approval_notification_channels"); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, secret_enc FROM approval_notification_channels
WHERE secret_enc IS NOT NULL AND octet_length(secret_enc) > 0
  AND substring(secret_enc FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			id     string
			sealed []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := "approval-webhook-channel:" + it.id
			plain, err := kr.Open(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.approval_notification_channels 记录 id=%s（%s）无法解开，轮换已停止: %w", schema, it.id, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE approval_notification_channels SET secret_enc=$2 WHERE id=$1`, it.id, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateApprovalDeliveries(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, "approval_webhook_deliveries"); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, channel_id, secret_enc FROM approval_webhook_deliveries
WHERE secret_enc IS NOT NULL AND octet_length(secret_enc) > 0
  AND substring(secret_enc FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			id, channelID string
			sealed        []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.channelID, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := "approval-webhook-channel:" + it.channelID
			plain, err := kr.Open(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.approval_webhook_deliveries 记录 id=%s（%s）无法解开，轮换已停止: %w", schema, it.id, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE approval_webhook_deliveries SET secret_enc=$2 WHERE id=$1`, it.id, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateEnvIntegrations(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, "env_integrations"); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT scope, kind, secret_enc FROM env_integrations
WHERE secret_enc IS NOT NULL AND octet_length(secret_enc) > 0
  AND substring(secret_enc FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY scope, kind LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			scope, kind string
			sealed      []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.scope, &it.kind, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := "integration/" + it.scope + "/" + it.kind
			plain, err := kr.Open(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.env_integrations 记录 %s/%s（%s）无法解开，轮换已停止: %w", schema, it.scope, it.kind, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE env_integrations SET secret_enc=$3 WHERE scope=$1 AND kind=$2`, it.scope, it.kind, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateObjectStores(ctx context.Context, db *sql.DB, sc envScope, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, sc.schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, "delivery_object_stores"); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, access_keyid, secret_accesskey FROM delivery_object_stores
WHERE (octet_length(access_keyid) > 0 AND substring(access_keyid FROM 1 FOR $1) IS DISTINCT FROM $2)
   OR (octet_length(secret_accesskey) > 0 AND substring(secret_accesskey FROM 1 FOR $1) IS DISTINCT FROM $2)
ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			id     string
			ak, sk []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.ak, &it.sk); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			nextAK := it.ak
			if len(it.ak) > 0 && !kr.HasActiveHeader(it.ak) {
				owner := it.id + "/accessKeyId"
				plain, err := kr.Open(owner, it.ak)
				if err != nil {
					return 0, fmt.Errorf("表 %s.delivery_object_stores 记录 id=%s（%s）无法解开，轮换已停止: %w", sc.schema, it.id, owner, err)
				}
				nextAK = kr.Seal(owner, plain)
			}
			nextSK := it.sk
			if len(it.sk) > 0 && !kr.HasActiveHeader(it.sk) {
				owner := it.id + "/secretAccesskey"
				plain, err := kr.Open(owner, it.sk)
				if err != nil {
					return 0, fmt.Errorf("表 %s.delivery_object_stores 记录 id=%s（%s）无法解开，轮换已停止: %w", sc.schema, it.id, owner, err)
				}
				nextSK = kr.Seal(owner, plain)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_object_stores SET access_keyid=$2, secret_accesskey=$3 WHERE id=$1`, it.id, nextAK, nextSK); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateAPICallRules(ctx context.Context, db *sql.DB, sc envScope, kr *keyring.Keyring, batch int) (int64, error) {
	var total int64
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		tx, err := beginScopedTx(ctx, db, sc.schema, false)
		if err != nil {
			return total, err
		}
		ok, err := tableExists(ctx, tx, "env_api_call_rules")
		if err != nil || !ok {
			_ = tx.Rollback()
			return total, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, app_id, credentials_encrypted FROM env_api_call_rules
WHERE auth_type <> 'none' AND credentials_encrypted <> '' AND id > $1
ORDER BY id LIMIT $2 FOR UPDATE SKIP LOCKED`, cursor, batch)
		if err != nil {
			_ = tx.Rollback()
			return total, err
		}
		type item struct{ id, appID, enc string }
		var page []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.appID, &it.enc); err != nil {
				rows.Close()
				_ = tx.Rollback()
				return total, err
			}
			page = append(page, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			_ = tx.Rollback()
			return total, err
		}
		if len(page) == 0 {
			_ = tx.Rollback()
			return total, nil
		}
		var updated int64
		for _, it := range page {
			cursor = it.id
			raw, err := base64.StdEncoding.DecodeString(it.enc)
			if err != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("表 %s.env_api_call_rules 记录 id=%s 密文 Base64 损坏，轮换已停止: %w", sc.schema, it.id, err)
			}
			if kr.HasActiveHeader(raw) {
				continue
			}
			owner := apiCallRuleOwner(it.appID, it.id)
			plain, err := kr.Open(owner, raw)
			if err != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("表 %s.env_api_call_rules 记录 id=%s（%s）无法解开，轮换已停止: %w", sc.schema, it.id, owner, err)
			}
			rewrapped := base64.StdEncoding.EncodeToString(kr.Seal(owner, plain))
			if _, err := tx.ExecContext(ctx, `UPDATE env_api_call_rules SET credentials_encrypted=$2 WHERE id=$1`, it.id, rewrapped); err != nil {
				_ = tx.Rollback()
				return total, err
			}
			updated++
		}
		if err := tx.Commit(); err != nil {
			return total, err
		}
		total += updated
		if len(page) < batch {
			return total, nil
		}
	}
}

func rotateCertificates(ctx context.Context, db *sql.DB, sc envScope, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, sc.schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, "delivery_cert_parameters"); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, cert_value FROM delivery_cert_parameters
WHERE octet_length(cert_value) > 0 AND substring(cert_value FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			id     string
			sealed []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := "certificate/" + it.id
			plain, err := kr.Open(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.delivery_cert_parameters 记录 id=%s（%s）无法解开，轮换已停止: %w", sc.schema, it.id, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_cert_parameters SET cert_value=$2 WHERE id=$1`, it.id, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateDeployParameters(ctx context.Context, db *sql.DB, sc envScope, kr *keyring.Keyring, batch int) (int64, error) {
	prefix := httpx.LegacySecretPrefix
	var total int64
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		tx, err := beginScopedTx(ctx, db, sc.schema, false)
		if err != nil {
			return total, err
		}
		ok, err := tableExists(ctx, tx, "delivery_parameter_versions")
		if err != nil || !ok {
			_ = tx.Rollback()
			return total, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, parameter_type, coalesce(appid,''), coalesce(mapping,''), key_name, key_value
FROM delivery_parameter_versions
WHERE key_value IS NOT NULL AND key_value ~ $1 AND id > $2
ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, recordformat.ProtectedPattern(), cursor, batch)
		if err != nil {
			_ = tx.Rollback()
			return total, err
		}
		type item struct{ id, ptype, appID, mapping, keyName, val string }
		var page []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.ptype, &it.appID, &it.mapping, &it.keyName, &it.val); err != nil {
				rows.Close()
				_ = tx.Rollback()
				return total, err
			}
			page = append(page, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			_ = tx.Rollback()
			return total, err
		}
		if len(page) == 0 {
			_ = tx.Rollback()
			return total, nil
		}
		var updated int64
		for _, it := range page {
			cursor = it.id
			encoded, recognized := recordformat.CutParameter(it.val)
			if !recognized {
				_ = tx.Rollback()
				return total, fmt.Errorf("表 %s.delivery_parameter_versions 记录 id=%s 密文版本未知，轮换已停止", sc.schema, it.id)
			}
			raw, err := base64.RawStdEncoding.DecodeString(encoded)
			if err != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("表 %s.delivery_parameter_versions 记录 id=%s 密文 Base64 损坏，轮换已停止: %w", sc.schema, it.id, err)
			}
			if kr.HasActiveHeader(raw) {
				continue
			}
			owner := parameterOwner(it.ptype, it.appID, it.mapping, it.keyName)
			plain, err := kr.Open(owner, raw)
			if err != nil {
				_ = tx.Rollback()
				return total, fmt.Errorf("表 %s.delivery_parameter_versions 记录 id=%s（%s）无法解开，轮换已停止: %w", sc.schema, it.id, owner, err)
			}
			rewrapped := prefix + base64.RawStdEncoding.EncodeToString(kr.Seal(owner, plain))
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_parameter_versions SET key_value=$2 WHERE id=$1`, it.id, rewrapped); err != nil {
				_ = tx.Rollback()
				return total, err
			}
			updated++
		}
		if err := tx.Commit(); err != nil {
			return total, err
		}
		total += updated
		if len(page) < batch {
			return total, nil
		}
	}
}

func rotateSaltMasters(ctx context.Context, db *sql.DB, sc envScope, kr *keyring.Keyring, batch int) (int64, error) {
	table := "node_salt_masters"
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, sc.schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, table); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, secret,host(address),coalesce(properties->>'source'='api_v1',false) FROM `+table+`
WHERE octet_length(secret) > 0 AND substring(secret FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			id        int64
			sealed    []byte
			address   string
			canonical bool
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.sealed, &it.address, &it.canonical); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := keyring.SaltMasterOwner(sc.envID, it.id, it.address, it.canonical)
			plain, err := kr.Open(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.%s 记录 id=%d（%s）无法解开，轮换已停止: %w", sc.schema, table, it.id, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET secret=$2 WHERE id=$1`, it.id, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateConfigRevisions(ctx context.Context, db *sql.DB, sc envScope, kr *keyring.Keyring, batch int) (int64, error) {
	table := "config_file_revisions"
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, sc.schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, table); err != nil || !ok {
			return 0, err
		}
		var hasEncCol bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1 AND column_name='content_encoding')`, table).Scan(&hasEncCol); err != nil {
			return 0, err
		}
		filter := `octet_length(contents) > 0 AND substring(contents FROM 1 FOR $1) IS DISTINCT FROM $2`
		if hasEncCol {
			filter = `coalesce(content_encoding,'sealed') = 'sealed' AND ` + filter
		}
		rows, err := tx.QueryContext(ctx, `SELECT file_id, revision, contents FROM `+table+`
WHERE `+filter+`
ORDER BY file_id, revision LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			fileID   string
			revision int
			sealed   []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.fileID, &it.revision, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		if len(todo) == 0 {
			return 0, nil
		}
		if _, err := tx.ExecContext(ctx, `SET LOCAL hiops.key_rotate_rewrap = 'on'`); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := "config/" + it.fileID
			plain, err := kr.Open(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.%s 记录 file_id=%s revision=%d（%s）无法解开，轮换已停止: %w", sc.schema, table, it.fileID, it.revision, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET contents=$3 WHERE file_id=$1 AND revision=$2`, it.fileID, it.revision, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

func rotateConfigClients(ctx context.Context, db *sql.DB, sc envScope, kr *keyring.Keyring, batch int) (int64, error) {
	table := "config_client_keys"
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, sc.schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, table); err != nil || !ok {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT user_id, api_secret FROM `+table+`
WHERE octet_length(api_secret) > 0 AND substring(api_secret FROM 1 FOR $1) IS DISTINCT FROM $2
ORDER BY user_id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		type item struct {
			userID string
			sealed []byte
		}
		var todo []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.userID, &it.sealed); err != nil {
				rows.Close()
				return 0, err
			}
			todo = append(todo, it)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, it := range todo {
			owner := "config-client/" + it.userID
			plain, err := kr.Open(owner, it.sealed)
			if err != nil {
				return 0, fmt.Errorf("表 %s.%s 记录 user_id=%s（%s）无法解开，轮换已停止: %w", sc.schema, table, it.userID, owner, err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET api_secret=$2 WHERE user_id=$1`, it.userID, kr.Seal(owner, plain)); err != nil {
				return 0, err
			}
		}
		return len(todo), tx.Commit()
	})
}

// VerifyFailure names one encrypted record that could not be opened during verification.
type VerifyFailure struct {
	Scope string `json:"scope"`
	Store string `json:"store"`
	RowID string `json:"rowId"`
	Owner string `json:"owner"`
	Error string `json:"error"`
}

// VerifyReport summarizes full-database credential decryption verification (P4-18).
type VerifyReport struct {
	ActiveKeyID        string           `json:"activeKeyId"`
	TotalChecked       int64            `json:"totalChecked"`
	ActiveCount        int64            `json:"activeCount"`
	LegacyCount        int64            `json:"legacyCount"`
	FailedCount        int64            `json:"failedCount"`
	InFlightWorkInputs map[string]int64 `json:"inFlightWorkInputs,omitempty"`
	Stores             []StoreCount     `json:"stores"`
	Failures           []VerifyFailure  `json:"failures,omitempty"`
}

func (r VerifyReport) OK() bool { return r.FailedCount == 0 }

// ValidateBatchSize checks a CLI-provided batch size.
func ValidateBatchSize(batch int) error {
	if batch < 1 || batch > 10000 {
		return errors.New("--batch 必须介于 1 与 10000 之间")
	}
	return nil
}
