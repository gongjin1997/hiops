package stack

import (
	"context"
	"database/sql"
	"net/url"

	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/node/salt"
)

// SaltCommandAvailable is advisory and read-only. Salt command targets
// never supply members, a binding or an executor for a service check.
func (b *OpsBinding) SaltCommandAvailable(ctx context.Context, tx *sql.Tx) (bool, error) {
	if !b.Legacy || len(b.Members) != 0 || b.Binding != "" || b.Config.TemplateVersion == "" {
		return false, nil
	}
	approved := false
	for _, c := range b.Config.Commands {
		if c.ID != "" && c.CommandName != "" && c.ScriptStatus == "approved" && c.TemplateID == b.Config.TemplateID && c.TemplateVersion == b.Config.TemplateVersion {
			approved = true
			break
		}
	}
	if !approved {
		return false, nil
	}
	// The write-side route authorizer takes locks. Use the equivalent
	// environment permissions in this snapshot; execution still reauthorizes.
	for _, p := range []string{perm.PermDeployStackOpsExec, perm.PermNodeInspectExecute, perm.PermOpsCommandExecute} {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: b.Actor, EnvID: b.Env, ScopeType: perm.ScopeEnvironment, Permission: p})
		if err != nil || !d.Allowed {
			return false, err
		}
	}
	var allowed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_environments e
    JOIN iam_users u ON u.id=$2 AND u.account_status='active'
    WHERE e.id=$1 AND NOT e.maintenance_readonly AND (u.is_admin OR EXISTS(
     SELECT FROM iam_memberships m WHERE m.user_id=u.id AND m.project_id=e.id AND m.level IN ('operate','manage') AND m.role<>'')))`, b.Env, b.Actor).Scan(&allowed); err != nil || !allowed {
		return false, err
	}
	return b.SaltCommandBound(ctx, tx, "")
}

// SaltCommandBound checks the current registration, and, when supplied,
// the immutable origin of the job target. Unlike salt.SaltTargets this
// projection takes no row locks and does not read the master credentials.
func (b *OpsBinding) SaltCommandBound(ctx context.Context, tx *sql.Tx, target string) (bool, error) {
	host, addr := b.Doc.String("hostName"), b.Doc.String("hostIp")
	if !b.Legacy || !salt.ValidTargetSelector(host) || addr == "" || b.Config.TemplateID == "" || b.Config.TemplateVersion == "" {
		return false, nil
	}
	for field, want := range map[string]string{"id": b.ID, "templateId": b.Config.TemplateID, "templateVersion": b.Config.TemplateVersion} {
		if v := b.Doc[field]; v != nil && v != "" && v != want {
			return false, nil
		}
	}
	var local bool
	err := tx.QueryRowContext(ctx, `SELECT count(*)=4 FROM pg_class c JOIN pg_namespace n ON c.relnamespace=n.oid WHERE n.nspname=current_schema()
   AND c.oid IN (to_regclass('node_salt_minion_bindings'),to_regclass('node_salt_masters'),to_regclass('cmdb_instances'),to_regclass('node_basic_salt_ops'))`).Scan(&local)
	if err != nil || !local {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.endpoint FROM node_salt_minion_bindings b
    JOIN cmdb_instances h ON h.kind='cmdb_host_t' AND h.id=b.asset_id AND h.payload->>'appid'=b.app_id
      AND h.payload->>'host_name'=b.host_name AND h.payload->>'host_innerip'=b.host_ip
      AND coalesce(h.payload->>'lifecycle_status','')<>'retired' AND coalesce(h.payload->>'retired_at','')=''
    JOIN node_salt_masters m ON m.id=b.master_id AND m.id::text=ANY(regexp_split_to_array(btrim(coalesce(h.payload->>'pip','')),'\s*,\s*'))
    WHERE b.app_id=$1 AND b.host_name=$2 AND b.host_ip=$3 AND b.minion_id ~ '^[A-Za-z0-9._-]{1,128}$'
      AND b.grant_id IS NOT NULL AND m.revision IS NOT NULL AND lower(left(m.endpoint,8))='https://'
      AND NOT EXISTS(SELECT FROM node_agents n WHERE n.project_id=$4 AND (lower(n.name)=lower(b.host_name) OR n.address=b.host_ip))
      AND NOT EXISTS(SELECT FROM cmdb_instances x WHERE x.kind='cmdb_host_t' AND x.payload->>'appid'=b.app_id AND x.id<>b.asset_id
        AND (lower(x.payload->>'host_name')=lower(b.host_name) OR x.payload->>'host_innerip'=b.host_ip))
      AND NOT EXISTS(SELECT FROM node_salt_minion_bindings x WHERE x.app_id=b.app_id AND x.asset_id<>b.asset_id
        AND (x.host_name=b.host_name OR x.host_ip IN (b.host_ip,b.host_name)))
      AND ($5='' OR EXISTS(SELECT FROM node_basic_salt_ops a WHERE a.target=$5 AND a.app_id=b.app_id AND a.asset_id=b.asset_id
          AND a.grant_id=b.grant_id AND a.master_id=m.id AND a.master_revision=m.revision AND a.minion_id=b.minion_id))
    LIMIT 2`, b.App, host, addr, b.Env, target)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	var endpoint string
	if err = rows.Scan(&endpoint); err != nil {
		return false, err
	}
	if rows.Next() || rows.Err() != nil {
		return false, rows.Err()
	}
	u, e := url.Parse(endpoint)
	return e == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == "", nil
}
