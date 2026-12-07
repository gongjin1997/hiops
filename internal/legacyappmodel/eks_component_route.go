package legacyappmodel

import (
	"context"
	"database/sql"
	"strings"

	"github.com/lib/pq"
)

// Cluster creation and component deployment have independent service accounts.
// Only a verified EKS receipt can associate a new UID with a registered route.
type eksComponentOrigin struct {
	Site    string `json:"site"`
	Binding string `json:"binding"`
	Target  string `json:"target"`
}

func eksComponentKey(id string) string { return "\x00eks.component." + id }
func (m *modelComponentStep) registrationID() string {
	if m.Origin != nil {
		return m.Origin.Target
	}
	return m.Spec.ClusterID
}

func (h eksRuntimeTenant) componentContext() ComponentRuntimeContext {
	return ComponentRuntimeContext{BenefitApp: h.Benefit, Enterprise: h.Enterprise, Account: h.Account}
}

func (p *Provider) eksDestination(app string, r *eksRegisteredSite) *componentSite {
	if r == nil || r.componentTarget == "" {
		return nil
	}
	target := p.componentSite(app, r.componentTarget)
	if target == nil {
		return nil
	}
	if target.runtime != nil && !target.runtime.contexts[r.match.runtimeTenant().componentContext()] {
		return nil
	}
	// A native API endpoint addresses a specific cluster. Pin its original name
	// when associating that endpoint with a UID assigned after provisioning.
	if target.kube != nil && r.match["clusterName"] == "" {
		return nil
	}
	return target
}

func (p *Provider) preparedComponentSite(app string, m *modelComponentStep) *componentSite {
	if m == nil {
		return nil
	}
	if m.Origin == nil {
		return p.componentSite(app, m.Spec.ClusterID)
	}
	if p.EKSBinding(app) == "" {
		return nil
	}
	site := p.eks.sites[m.Origin.Site]
	if site == nil || m.Origin.Binding != site.binding || m.Origin.Target != site.componentTarget {
		return nil
	}
	target := p.eksDestination(app, site)
	if target != nil && target.runtime != nil && m.Context != site.match.runtimeTenant().componentContext() {
		return nil
	}
	return target
}

func (w runtimeWork) componentAdmitted(m *modelComponentStep) bool {
	return m != nil && m.Target != "" && w.componentTargets[m.registrationID()] == m.Target &&
		(m.Origin == nil || w.componentTargets[eksComponentKey(m.Origin.Site)] == m.Origin.Binding)
}

func (s service) eksComponentGrantKey(app string, r *eksRegisteredSite, target *componentSite, uid string) string {
	return resourceNetworkID("eks-provisioned-component-route-v1", s.parameterEnvironment, app, r.binding, target.binding, uid)
}

// Both permanent keys belong to the originating attempt. Like other resource
// receipts, the issued UID remains usable after old deployment jobs are pruned.
func (s service) publishEKSCluster(ctx context.Context, tx *sql.Tx, work *runtimeWork, step admittedStackStep, values map[string]any) error {
	if err := work.publishEKSOutputs(values); err != nil {
		return err
	}
	source, ok := s.currentEKSSite(work.appID, *work, step.Input.EKS)
	if !ok {
		return errEKSSiteSelection
	}
	destination := s.provider.eksDestination(work.appID, source)
	if destination == nil || work.eksTargets[eksComponentKey(source.id)] != destination.binding {
		return nil
	}
	if !validECRID(step.EKSClusterID) || step.EKSOwner == "" {
		return errEKSSiteSelection
	}
	grant := s.eksComponentGrantKey(work.appID, source, destination, step.EKSClusterID)
	remote := resourceNetworkID("eks-cluster-uid-v1", source.clusterScope(step.Input.EKS.Plan), step.EKSClusterID)
	result, err := tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner(resource_key,owner_key)
 SELECT $1,owner_key FROM liveops_elb_resource_owner WHERE resource_key=$2 AND owner_key=$3
 ON CONFLICT(resource_key) DO UPDATE SET owner_key=EXCLUDED.owner_key
 WHERE liveops_elb_resource_owner.owner_key=EXCLUDED.owner_key`, grant, remote, step.EKSOwner)
	return requireRuntimeWorkRow(result, err)
}

func (s service) findProvisionedComponent(ctx context.Context, tx *sql.Tx, app, uid string, admitted map[string]string, header document) (*eksRegisteredSite, error) {
	if s.provider.EKSBinding(app) == "" || !validECRID(uid) {
		return nil, errComponentTarget
	}
	candidates := map[string]*eksRegisteredSite{}
	var grants, remotes []string
	for _, site := range s.provider.eks.sites {
		target := s.provider.eksDestination(app, site)
		if target == nil || admitted[eksComponentKey(site.id)] != site.binding || admitted[target.id] != target.binding {
			continue
		}
		tenant := site.match.runtimeTenant().componentContext()
		if header.string("type") == "string" && header["value"] != nil && header["value"] != "" {
			value, ok := header["value"].(string)
			if !ok || len(value) > 16384 {
				return nil, errComponentTarget
			}
			attrs, ok := ecrObject([]byte(value))
			if !ok {
				return nil, errComponentTarget
			}
			if ecrAttribute(attrs, "benifitprojectid") != tenant.BenefitApp || ecrAttribute(attrs, "enterpriseid") != tenant.Enterprise || ecrAttribute(attrs, "accountid") != tenant.Account {
				continue
			}
		}
		grant := s.eksComponentGrantKey(app, site, target, uid)
		candidates[grant] = site
		grants = append(grants, grant)
		remotes = append(remotes, resourceNetworkID("eks-cluster-uid-v1", site.clusterScope(site.match), uid))
	}
	if len(grants) == 0 {
		return nil, errComponentTarget
	}
	// Pair each registration with its own physical cluster namespace in one read.
	rows, err := tx.QueryContext(ctx, `SELECT g.resource_key FROM unnest($1::text[],$2::text[]) AS candidate(grant_key,remote_key)
 JOIN liveops_elb_resource_owner g ON g.resource_key=candidate.grant_key
 JOIN liveops_elb_resource_owner owner ON owner.resource_key=candidate.remote_key AND owner.owner_key=g.owner_key LIMIT 2`, pq.Array(grants), pq.Array(remotes))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matched *eksRegisteredSite
	for rows.Next() {
		var grant string
		if err := rows.Scan(&grant); err != nil {
			return nil, err
		}
		if matched != nil {
			return nil, errComponentTarget
		}
		matched = candidates[grant]
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if matched == nil {
		return nil, errComponentTarget
	}
	return matched, nil
}

func (s service) resolveComponentRoute(ctx context.Context, tx *sql.Tx, app string, admitted map[string]string, m *modelComponentStep, header document) (*componentSite, error) {
	if direct := s.provider.componentSite(app, m.Spec.ClusterID); direct != nil {
		if admitted[direct.id] != direct.binding {
			return nil, errComponentTarget
		}
		if err := direct.prepare(m, header); err != nil {
			return nil, err
		}
		return direct, nil
	}
	source, err := s.findProvisionedComponent(ctx, tx, app, m.Spec.ClusterID, admitted, header)
	if err != nil {
		return nil, err
	}
	target := s.provider.eksDestination(app, source)
	m.Origin = &eksComponentOrigin{Site: source.id, Binding: source.binding, Target: target.id}
	// The provider scope attached to the original, verified UID is authoritative
	// even for a later component job that only supplies the resulting ID.
	if target.runtime != nil {
		contextValue := source.match.runtimeTenant().hic(false)
		data, err := controlText(contextValue)
		if err != nil {
			return nil, err
		}
		header = document{"key": eksHeaderOutput, "type": "string", "value": data}
	}
	if err = target.prepare(m, header); err != nil {
		return nil, err
	}
	return target, nil
}

func knownClusterInput(plan *deploymentJob, key string) (string, bool) {
	if plan.mapped[key] {
		return "", false
	}
	v, ok := plan.inputs[key]["value"].(string)
	return v, ok && strings.TrimSpace(v) != "" && !controlVariable.MatchString(v) && !hasDeploymentFunction(v)
}
