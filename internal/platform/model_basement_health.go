package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/nodeprovision"
	"liveops/internal/noderoleevidence"
)

type basementRelease struct {
	version, digest string
}

type basementQueue struct {
	basementRelease
	state, observed string
	config          []byte
	claimed, ended  sql.NullTime
	expired         bool
}

func readBasementQueue(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, target string, r basementRegistration) (basementQueue, error) {
	var q basementQueue
	err := tx.QueryRowContext(ctx, `SELECT coalesce(version,''),coalesce(digest,''),status,
 coalesce(observed_digest,''),role_config,claimed_at,finished_at,
 (status='queued' AND created_at<clock_timestamp()-interval '15 minutes') OR
 (status='leased' AND coalesce(lease_until<clock_timestamp(),true)) FROM relay_node_agent_installs
 WHERE id=$1 AND project_id=$2 AND role=$3 AND actor=$4 AND node_id=$5 AND node_name=$6 AND node_address=$7
 AND node_environment=$8 AND node_token_hash=$9 AND action='install'`,
		target, o.Project, o.Role, o.Actor, r.node, r.name, r.address, r.environment, r.credential).
		Scan(&q.version, &q.digest, &q.state, &q.observed, &q.config, &q.claimed, &q.ended, &q.expired)
	return q, err
}

func basementCandidate(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, r basementRegistration) (basementRelease, error) {
	var release basementRelease
	err := tx.QueryRowContext(ctx, `SELECT version,digest FROM relay_node_agent_candidates
 WHERE node_id=$1 AND project_id=$2 AND role=$3 AND token_hash=$4
 ORDER BY received_at DESC,version DESC LIMIT 1 FOR SHARE`,
		r.node, o.Project, o.Role, r.credential).Scan(&release.version, &release.digest)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!nodeprovision.ValidVersion(release.version) || !nodeprovision.ValidDigest(release.digest)) {
		return release, legacyappmodel.IACInstallRejection("节点尚无当前凭据验证过的对应 Go 角色候选")
	}
	return release, err
}

func existingBasementRelease(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, r basementRegistration) (basementRelease, bool, error) {
	var release basementRelease
	if o.Role != "agent" {
		var raw []byte
		var application string
		var directory int
		err := tx.QueryRowContext(ctx, `SELECT version,digest,app_id,directory_id,config FROM relay_node_role_active
 WHERE project_id=$1 AND node_id=$2 AND role=$3`, o.Project, r.node, o.Role).
			Scan(&release.version, &release.digest, &application, &directory, &raw)
		if errors.Is(err, sql.ErrNoRows) {
			return release, false, nil
		}
		if err != nil {
			return release, false, err
		}
		config, err := decodeRoleBinding(raw)
		if err != nil || application != o.App || directory != r.cfg.Directory || !nodeprovision.SameRoleConfig(config, r.cfg) {
			return release, false, legacyappmodel.IACInstallRejection("已安装角色的本地拓扑与当前目录不同")
		}
		return release, true, nil
	}

	var action string
	err := tx.QueryRowContext(ctx, `SELECT action,coalesce(version,''),coalesce(observed_digest,'')
 FROM relay_node_agent_installs WHERE node_id=$1 AND project_id=$2 AND role='agent'
 AND node_name=$3 AND node_address=$4 AND node_environment=$5 AND status IN ('succeeded','rolled_back')
 AND action IN ('install','upgrade','uninstall')
 ORDER BY finished_at DESC NULLS LAST,id DESC LIMIT 1`, r.node, o.Project, r.name, r.address, r.environment).
		Scan(&action, &release.version, &release.digest)
	if err == nil {
		return release, action != "uninstall", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return release, false, err
	}
	// Pre-enrolled supervisors may have a locally verified running release
	// without an installation task in this database. A matching authenticated
	// boot justifies waiting for health instead of issuing a duplicate install.
	err = tx.QueryRowContext(ctx, `SELECT c.version,b.digest FROM (
 SELECT digest FROM relay_node_agent_boot_observations WHERE project_id=$1 AND node_id=$2
 AND token_hash=$3 AND role='agent' ORDER BY observed_at DESC,nonce_hash DESC LIMIT 1) b
 JOIN relay_node_agent_candidates c ON c.project_id=$1 AND c.node_id=$2 AND c.token_hash=$3
 AND c.role='agent' AND c.digest=b.digest ORDER BY c.received_at DESC,c.version DESC LIMIT 1`,
		o.Project, r.node, r.credential).Scan(&release.version, &release.digest)
	if err == nil {
		return release, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return release, false, err
	}
	healthy, err := basementAgentHealth(ctx, tx, o, r, release, time.Time{})
	return release, healthy, err
}

func basementAgentHealth(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, r basementRegistration,
	release basementRelease, claimed time.Time) (bool, error) {
	var healthy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes n LEFT JOIN LATERAL (
 SELECT b.observed_at,b.digest FROM relay_node_agent_boot_observations b WHERE b.project_id=n.project_id
 AND b.node_id=n.id AND b.token_hash=n.token_hash AND b.role='agent'
 ORDER BY b.observed_at DESC,b.nonce_hash DESC LIMIT 1) b ON true
 WHERE n.id=$1 AND n.project_id=$2 AND n.token_hash=$3 AND n.disabled_at IS NULL
 AND coalesce((SELECT q.action NOT IN ('stop','uninstall') FROM relay_node_agent_installs q
  WHERE q.node_id=n.id AND q.project_id=n.project_id AND q.role='agent' AND q.node_token_hash=n.token_hash
   AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address
   AND q.status IN ('succeeded','rolled_back')
   AND (q.action IN ('install','upgrade','uninstall') OR q.lifecycle_binding->>'application'=$7)
  ORDER BY q.finished_at DESC NULLS LAST,q.id DESC LIMIT 1),true)
 AND n.last_seen>=clock_timestamp()-interval '2 minutes' AND n.last_seen<=$4
 AND (b.observed_at IS NULL OR (n.last_seen>=b.observed_at AND b.observed_at>=$6))
 AND ($5='' OR (b.digest=$5 AND b.observed_at IS NOT NULL)))`,
		r.node, o.Project, r.credential, o.Deadline, release.digest, claimed, o.App).Scan(&healthy)
	return healthy, err
}

func basementRoleHealth(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, r basementRegistration,
	release basementRelease, finished time.Time) (bool, error) {
	raw, _ := json.Marshal(r.cfg)
	var healthy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_role_active a
 JOIN nodes n ON n.id=a.node_id AND n.project_id=a.project_id AND n.disabled_at IS NULL
 JOIN LATERAL (SELECT b.nonce_hash,b.observed_at,b.token_hash FROM relay_node_agent_boot_observations b
 WHERE b.project_id=a.project_id AND b.node_id=a.node_id AND b.role=a.role AND b.digest=a.digest
 ORDER BY b.observed_at DESC,b.nonce_hash DESC LIMIT 1) boot ON boot.token_hash=n.token_hash
 WHERE a.project_id=$1 AND a.node_id=$2 AND a.app_id=$3 AND a.role=$4 AND a.directory_id=$5
 AND a.version=$6 AND a.digest=$7 AND a.config=$8::jsonb AND n.token_hash=$9
 AND a.stopped_at IS NULL AND a.observed_at>=boot.observed_at AND a.observed_at>=$10 AND a.observed_at<=$11
 AND a.observed_at>=clock_timestamp()-interval '2 minutes'
 AND EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=a.project_id AND q.node_id=a.node_id
 AND q.role=a.role AND q.status='succeeded' AND q.action IN ('install','upgrade') AND q.digest=a.digest AND q.role_config=a.config
 AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address)
 AND ((a.role='router' AND $12<1) OR EXISTS(SELECT 1 FROM relay_node_role_events e
 JOIN (`+noderoleevidence.CurrentRouter+`) p ON p.project_id=e.project_id AND p.app_id=a.app_id
 AND p.node_id=e.parent_node AND p.directory_id=e.parent_directory AND p.endpoint=$13
 WHERE e.project_id=a.project_id AND e.child_node=a.node_id AND e.child_role=a.role AND e.child_nonce=boot.nonce_hash
 AND e.parent_directory=$12 AND e.received_at>=p.boot_at AND e.received_at>=boot.observed_at
 AND e.received_at>=clock_timestamp()-interval '2 minutes' AND e.received_at<=$11)))`,
		o.Project, r.node, o.App, o.Role, r.cfg.Directory, release.version, release.digest, string(raw), r.credential,
		finished, o.Deadline, r.cfg.Parent, r.cfg.ParentAddress).Scan(&healthy)
	return healthy, err
}

func basementHealthy(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, r basementRegistration,
	release basementRelease, q basementQueue) (bool, error) {
	if o.Role == "agent" {
		return basementAgentHealth(ctx, tx, o, r, release, q.claimed.Time)
	}
	// A stored result updates the active row before finishing its queue row.
	// A later health report is required for a newly installed role.
	finished := q.ended.Time
	if q.ended.Valid {
		finished = finished.Add(time.Microsecond)
	}
	return basementRoleHealth(ctx, tx, o, r, release, finished)
}
