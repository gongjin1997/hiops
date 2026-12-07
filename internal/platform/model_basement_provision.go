package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/nodeprovision"
)

func (s *Server) modelBasementBackend() legacyappmodel.ModelBasementBackend {
	return legacyappmodel.ModelBasementBackend{
		Authorize: s.authorizeBasementModel, Admit: s.admitBasementTarget,
		Observe: s.observeBasementTarget, Report: s.reportBasementAgents, Expire: expireBasementTarget,
	}
}

func (s *Server) authorizeBasementModel(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, stable bool) (bool, error) {
	if o.Project != s.legacyProject() || o.App != s.legacyAppID() || !validModelIACInstallAction(o.Action) ||
		!nodeprovision.ValidRole(o.Role) {
		return false, nil
	}
	if stable {
		if err := s.lockBasementAdmission(ctx, tx, o); err != nil {
			return false, err
		}
	}
	return s.authorizeBasementActor(ctx, tx, o, stable)
}

func (s *Server) lockBasementAdmission(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder) error {
	if o.Role == "agent" {
		if err := legacycmdb.LockIACInstallCatalog(ctx, tx, o.App); err != nil {
			return err
		}
	}
	return lockReleaseProject(ctx, tx, o.Project)
}

func (s *Server) authorizeBasementActor(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, stable bool) (bool, error) {
	if !validModelIACInstallAction(o.Action) || !nodeprovision.ValidRole(o.Role) {
		return false, nil
	}
	return s.authorizeIACInstallActor(ctx, tx, legacyappmodel.IACInstallOrder{
		Project: o.Project, App: o.App, Actor: o.Actor, Action: o.Action,
	}, stable)
}

func isBasementProvision(id string) bool {
	return strings.HasPrefix(id, legacyappmodel.ModelBasementTargetPrefix)
}

func validBasementOrder(o legacyappmodel.ModelBasementOrder, t legacyappmodel.ModelBasementTarget) bool {
	return o.ModelJob != "" && o.ModelTask != "" && !o.Deadline.IsZero() &&
		isBasementProvision(t.ID) && len(t.ID) > len(legacyappmodel.ModelBasementTargetPrefix) && validReleaseText(t.ID, 128)
}

func (s *Server) admitBasementTarget(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder,
	t legacyappmodel.ModelBasementTarget) (legacyappmodel.ModelBasementTarget, error) {
	if !validBasementOrder(o, t) || t.Binding != "" || t.Existing || t.InitiallyHealthy {
		return t, legacyappmodel.IACInstallRejection("模型角色任务缺少可信来源或已有目标绑定")
	}
	ok, err := s.authorizeBasementModel(ctx, tx, o, true)
	if err != nil {
		return t, err
	}
	if !ok {
		return t, installMinionDenied
	}
	var deadlinePassed bool
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()>=$1", o.Deadline).Scan(&deadlinePassed); err != nil {
		return t, err
	}
	if deadlinePassed {
		return t, legacyappmodel.IACInstallRejection("模型角色安装已过截止")
	}
	r, err := s.basementRegistration(ctx, tx, o, t)
	if err != nil {
		return t, err
	}
	t.Name, t.Address, t.NodeID = r.name, r.address, r.node
	if o.Role == "agent" {
		t.AssetID, err = s.basementAsset(ctx, tx, o, r)
		if err != nil {
			return t, err
		}
	}
	if err := s.expireNodeProvision(ctx, tx, o.Project, r.node); err != nil {
		return t, err
	}
	busy, err := basementOtherMaintenance(ctx, tx, o.Project, r.node, t.ID)
	if err != nil {
		return t, err
	}
	if busy {
		return t, legacyappmodel.IACInstallRejection("节点已有其他待完成的维护任务")
	}
	release, existing, err := existingBasementRelease(ctx, tx, o, r)
	if err != nil {
		return t, err
	}
	t.Existing = existing
	if existing {
		t.InitiallyHealthy, err = basementHealthy(ctx, tx, o, r, release, basementQueue{})
		if err != nil {
			return t, err
		}
	} else {
		release, err = basementCandidate(ctx, tx, o, r)
		if err != nil {
			return t, err
		}
		if o.Role == "agent" {
			_, err = s.queueNodeProvisionTx(ctx, tx, o.Project, o.Actor, r.node, "install", release.version, t.ID)
			var rejected *releaseError
			if errors.As(err, &rejected) {
				err = legacyappmodel.IACInstallRejection(rejected.message)
			}
		} else {
			if err = checkRoleTopology(ctx, tx, o.Project, r.cfg, "install", r.node); err != nil {
				return t, legacyappmodel.IACInstallRejection("当前环境的已登记父路由尚未确认健康")
			}
			err = s.writeRoleProvision(ctx, tx, o.Project, o.Actor, t.ID, "install", release.version, release.digest,
				nodeRoleProvisionIdentity{id: r.node, name: r.name, environment: r.environment, credential: r.credential}, r.cfg)
		}
		if err != nil {
			return t, err
		}
	}
	t.Binding = r.binding(o, release.version, release.digest)
	return t, nil
}

func basementOtherMaintenance(ctx context.Context, tx *sql.Tx, project, node, target string) (bool, error) {
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_installs
 WHERE project_id=$1 AND node_id=$2 AND id<>$3 AND
 ((status='queued' AND created_at>=clock_timestamp()-interval '15 minutes') OR
  (status='leased' AND lease_until>=clock_timestamp())))`, project, node, target).Scan(&busy)
	return busy, err
}

func basementBusinessError(err error) bool {
	var refused legacyappmodel.IACInstallRejection
	return errors.As(err, &refused)
}

func (s *Server) matchBasementTarget(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder,
	t legacyappmodel.ModelBasementTarget) (basementRegistration, bool, error) {
	if !validBasementOrder(o, t) || t.NodeID == "" || t.Binding == "" {
		return basementRegistration{}, false, nil
	}
	r, err := s.basementRegistration(ctx, tx, o, t)
	if basementBusinessError(err) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	if o.Role != "agent" {
		return r, t.AssetID == "", nil
	}
	asset, err := s.basementAsset(ctx, tx, o, r)
	if basementBusinessError(err) {
		return r, false, nil
	}
	return r, asset == t.AssetID, err
}

func matchBasementQueue(o legacyappmodel.ModelBasementOrder, t legacyappmodel.ModelBasementTarget, r basementRegistration, q basementQueue) bool {
	if !nodeprovision.ValidVersion(q.version) || !nodeprovision.ValidDigest(q.digest) || r.binding(o, q.version, q.digest) != t.Binding {
		return false
	}
	if o.Role == "agent" {
		return len(q.config) == 0
	}
	var bound nodeprovision.RoleConfig
	return json.Unmarshal(q.config, &bound) == nil && nodeprovision.SameRoleConfig(bound, r.cfg)
}

func (s *Server) observeBasementTarget(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder,
	t legacyappmodel.ModelBasementTarget) (string, error) {
	allowed, err := s.authorizeBasementModel(ctx, tx, o, true)
	if err != nil || !allowed {
		return "invalid_binding", err
	}
	r, valid, err := s.matchBasementTarget(ctx, tx, o, t)
	if err != nil || !valid {
		return "invalid_binding", err
	}
	var deadlinePassed bool
	err = tx.QueryRowContext(ctx, "SELECT clock_timestamp()>=$1", o.Deadline).Scan(&deadlinePassed)
	if err != nil || deadlinePassed {
		return "expired", err
	}
	busy, err := basementOtherMaintenance(ctx, tx, o.Project, r.node, t.ID)
	if err != nil || busy {
		return "waiting_health", err
	}
	if t.Existing {
		release, found, err := existingBasementRelease(ctx, tx, o, r)
		if err != nil && !basementBusinessError(err) {
			return "", err
		}
		if !found || r.binding(o, release.version, release.digest) != t.Binding {
			return "invalid_binding", nil
		}
		return observeBasementHealth(ctx, tx, o, r, release, basementQueue{})
	}
	q, err := readBasementQueue(ctx, tx, o, t.ID, r)
	if errors.Is(err, sql.ErrNoRows) {
		return "invalid_binding", nil
	}
	if err != nil {
		return "", err
	}
	if !matchBasementQueue(o, t, r, q) {
		return "invalid_binding", nil
	}
	if q.expired {
		return "expired", nil
	}
	switch q.state {
	case "queued", "leased":
		candidate, err := basementCandidate(ctx, tx, o, r)
		if basementBusinessError(err) {
			return "invalid_binding", nil
		}
		if err != nil {
			return "", err
		}
		if candidate != q.basementRelease {
			return "invalid_binding", nil
		}
		return q.state, nil
	case "succeeded":
		if !q.claimed.Valid || !q.ended.Valid || q.observed != q.digest {
			return "invalid_binding", nil
		}
		if !q.ended.Time.Before(o.Deadline) {
			return "expired", nil
		}
		var replaced bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM relay_node_agent_installs
 WHERE project_id=$1 AND node_id=$2 AND role=$3 AND id<>$4 AND finished_at>$5 AND status IN ('succeeded','rolled_back')
 AND action IN ('install','upgrade','uninstall'))`,
			o.Project, r.node, o.Role, t.ID, q.ended.Time).Scan(&replaced)
		if err != nil || replaced {
			return "invalid_binding", err
		}
		return observeBasementHealth(ctx, tx, o, r, q.basementRelease, q)
	case "failed", "rolled_back":
		return "failed", nil
	case "expired":
		return "expired", nil
	}
	return "invalid_binding", nil
}

func observeBasementHealth(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder,
	r basementRegistration, release basementRelease, q basementQueue) (string, error) {
	if healthy, err := basementHealthy(ctx, tx, o, r, release, q); err != nil || !healthy {
		return "waiting_health", err
	}
	return "healthy", nil
}

func expireBasementTarget(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, t legacyappmodel.ModelBasementTarget) error {
	if t.Existing || !validBasementOrder(o, t) || !nodeprovision.ValidRole(o.Role) {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE relay_node_agent_installs SET status='expired',finished_at=clock_timestamp()
 WHERE id=$1 AND project_id=$2 AND actor=$3 AND role=$4 AND node_id=$5 AND action='install' AND status='queued'`,
		t.ID, o.Project, o.Actor, o.Role, t.NodeID)
	return err
}

func (s *Server) reportBasementAgents(ctx context.Context, tx *sql.Tx, o legacyappmodel.ModelBasementOrder, targets []legacyappmodel.ModelBasementTarget) error {
	if o.Role != "agent" || len(targets) == 0 {
		return legacyappmodel.IACInstallRejection("批量主机上报只接受已确认健康的 Agent")
	}
	seen := make(map[string]bool, len(targets))
	assets := make([]legacycmdb.BasementAgent, 0, len(targets))
	for _, t := range targets {
		if t.NodeID == "" || seen[t.NodeID] {
			return legacyappmodel.IACInstallRejection("批量上报存在重复节点")
		}
		seen[t.NodeID] = true
		phase, err := s.observeBasementTarget(ctx, tx, o, t)
		if err != nil {
			return err
		}
		if phase != "healthy" {
			return legacyappmodel.IACInstallRejection("批量主机当前健康或资产绑定已变更")
		}
		assets = append(assets, legacycmdb.BasementAgent{ID: t.AssetID, Name: t.Name, Address: t.Address})
	}
	var expired bool
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()>=$1", o.Deadline).Scan(&expired); err != nil {
		return err
	}
	if expired {
		return legacyappmodel.IACInstallRejection("模型角色安装已过截止")
	}
	err := s.roleEnvironmentSQL(ctx, tx, o.Project, func() error {
		return legacycmdb.ReportBasementAgents(ctx, tx, o.App, o.Actor, assets)
	})
	if legacycmdb.IsBusinessError(err) {
		return legacyappmodel.IACInstallRejection("本应用主机资产冲突，批量上报未完成")
	}
	return err
}
