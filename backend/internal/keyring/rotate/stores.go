package rotate

import (
	"encoding/base64"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/workflow"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/environment"
	"hiops/internal/environment/dbconn"
	"hiops/internal/environment/filestore"
	"hiops/internal/iam/sso"
	"hiops/internal/iam/totp"
	"hiops/internal/notification"
	"hiops/internal/ops"
	"hiops/internal/recordformat"
)

// sealedColumn is one place that keeps sealed values. Rotation and
// verification walk the same list, so a place added here gets both.
type sealedColumn struct {
	name  string                              // in reports and errors: table.column
	env   bool                                // one table per environment; otherwise one platform table
	table string                              // table to read and update
	id    []string                            // primary key
	value string                              // the sealed value
	where string                              // narrows the rows; empty and missing values are always left out
	extra []string                            // more columns the owner is built from
	owner func(env string, c []string) string // c: the key, then the extra columns, as text
	text  *textForm                           // nil: the value is bytea
}

// textForm is how a sealed value is written in a text column.
type textForm struct {
	prefix   string
	encoding *base64.Encoding
}

var (
	plainText  = &textForm{encoding: base64.StdEncoding}
	sealedText = &textForm{prefix: "sealed:", encoding: base64.StdEncoding}
	paramText  = &textForm{prefix: recordformat.ParameterPrefix, encoding: base64.RawStdEncoding}
)

var sealedColumns = []sealedColumn{
	{
		name: "env_registries.sealed_credentials", table: "env_registries", id: []string{"environment_id"}, value: "sealed_credentials",
		extra: []string{"registry_url", "registry_namespace", "token_realm", "auth_mode", "ca_cert_pem", "allow_insecure_http"},
		owner: func(_ string, c []string) string {
			return environment.RegistrySecretOwner(c[0], environment.EnvRegistryConfiguration{
				URL: c[1], Namespace: c[2], TokenRealm: c[3], Mode: c[4], CACertPEM: c[5], AllowInsecureHTTP: c[6] == "true"})
		},
	},
	{
		name: "env_integrations.secret_enc", table: "env_integrations", id: []string{"scope", "kind"}, value: "secret_enc",
		owner: func(_ string, c []string) string { return environment.IntegrationSecretOwner(c[0], c[1]) },
	},
	{
		name: "env_file_stores.sealed", table: "env_file_stores", id: []string{"id"}, value: "sealed",
		extra: []string{"environment_id", "endpoint", "bucket", "region"},
		owner: func(_ string, c []string) string { return filestore.SecretOwner(c[0], c[1], c[2], c[3], c[4]) },
	},
	{
		name: "env_database_connections.sealed", table: "env_database_connections", id: []string{"id"}, value: "sealed",
		extra: []string{"environment_id", "name", "dbname", "revision"},
		owner: func(_ string, c []string) string { return dbconn.SecretOwner(c[1], c[0], c[2], c[3], c[4]) },
	},
	{
		name: "iam_sso_providers.secret_ciphertext", table: "iam_sso_providers", id: []string{"kind"}, value: "secret_ciphertext",
		owner: func(_ string, c []string) string { return sso.SecretOwner(c[0]) },
	},
	{
		name: "iam_mfa.secret_ciphertext", table: "iam_mfa", id: []string{"user_id"}, value: "secret_ciphertext",
		owner: func(_ string, c []string) string { return totp.SecretOwner(c[0]) },
	},
	{
		name: "node_agents.script_signing_key_enc", table: "node_agents", id: []string{"id"}, value: "script_signing_key_enc",
		owner: func(_ string, c []string) string { return ops.ScriptKeyOwner(c[0]) },
	},
	{
		name: "node_agents.script_signing_key_prev_enc", table: "node_agents", id: []string{"id"}, value: "script_signing_key_prev_enc",
		owner: func(_ string, c []string) string { return ops.PreviousScriptKeyOwner(c[0]) },
	},
	{
		name: "notification_channels.url_enc", table: "notification_channels", id: []string{"id"}, value: "url_enc",
		owner: func(_ string, c []string) string { return notification.URLOwner(c[0]) },
	},
	{
		name: "notification_channels.signing_enc", table: "notification_channels", id: []string{"id"}, value: "signing_enc",
		owner: func(_ string, c []string) string { return notification.SigningOwner(c[0]) },
	},
	{
		name: "delivery_site_param_values.value_text", table: "delivery_site_param_values", id: []string{"id"}, value: "value_text",
		where: "sensitive AND value_text LIKE 'sealed:%'", extra: []string{"environment_id", "product", "param_key"}, text: sealedText,
		owner: func(_ string, c []string) string { return site.ParamSecretOwner(c[1], c[2], c[3]) },
	},
	{
		name: "delivery_v2_param_snapshots.values_enc", table: "delivery_v2_param_snapshots", id: []string{"id"}, value: "values_enc", text: sealedText,
		owner: func(_ string, c []string) string { return workflow.SnapshotSecretOwner(c[0]) },
	},
	{
		name: "deploy_template_passwords.sealed", env: true, table: "deploy_template_passwords", id: []string{"id"}, value: "sealed",
		extra: []string{"template_id", "step_digest"},
		owner: func(env string, c []string) string { return deployapi.PasswordOwner(env, c[1], c[2]) },
	},
	{
		name: "env_api_call_rules.credentials_encrypted", env: true, table: "env_api_call_rules", id: []string{"id"}, value: "credentials_encrypted",
		text:  plainText,
		owner: func(_ string, c []string) string { return apicall.RuleSecretOwner(c[0]) },
	},
	{
		name: "delivery_parameter_versions.key_value", env: true, table: "delivery_parameter_versions", id: []string{"id"}, value: "key_value",
		where: "key_value LIKE '" + recordformat.ParameterPrefix + "%'", extra: []string{"parameter_type", "appid", "mapping", "key_name"}, text: paramText,
		owner: func(_ string, c []string) string { return parameter.SecretOwner(c[1], c[2], c[3], c[4]) },
	},
	{
		name: "config_items.secret", env: true, table: "config_items", id: []string{"id"}, value: "secret",
		owner: func(env string, c []string) string { return configcenter.ItemSecretOwner(env, c[0]) },
	},
	{
		name: "config_file_revisions.contents", env: true, table: "config_file_revisions", id: []string{"file_id", "revision"}, value: "contents",
		where: "content_encoding = 'sealed'",
		owner: func(_ string, c []string) string { return configcenter.FileSecretOwner(c[0]) },
	},
}

// Work in progress keeps its input sealed too, with the key of the moment. It
// is not rotated: it finishes within the day, and the old key stays until then.
var inFlight = []struct{ name, query string }{
	{"exec_runs", "SELECT count(*) FROM exec_runs WHERE finished_at IS NULL"},
	{"ops_collection_objects", "SELECT count(*) FROM ops_collection_objects WHERE expires_at > now()"},
}
