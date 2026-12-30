package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/store"
	"log/slog"

	"github.com/lib/pq"
)

// 规划保存、执行预检和受理校验只需服务与交付物，不读脚本、文件和模板正文。
const serviceModesSQL = `coalesce((SELECT jsonb_object_agg(s.service_name,s.deploy_mode)
 FROM delivery_version_services s WHERE s.version_id=v.id),'{}'::jsonb)`

// PlanningService is the part of a version needed by the deployment editor.
// TargetKind is resolved against this environment only when building the public plan.
type PlanningService struct {
	Name              string            `json:"name" label:"服务名"`
	Tier              string            `json:"tier" label:"层级"`
	TargetKind        string            `json:"targetKind" enum:"host,container,database,external" label:"当前部署目标"`
	Selectable        bool              `json:"selectable" label:"可切换主机或 Kubernetes"`
	DefaultReplicas   int               `json:"defaultReplicas" label:"版本默认实例数"`
	DefaultSpec       map[string]string `json:"defaultSpec,omitempty" label:"默认规格"`
	Connection        string            `json:"connection,omitempty" label:"数据库连接名"`
	SQLFile           string            `json:"sqlFile,omitempty" label:"SQL 文件"`
	ContainerManifest string            `json:"containerManifest,omitempty" label:"容器清单文件"`
}

// SitePlanVersion contains the inputs required to validate planned values.
// Reading a plan never requires materializing scripts, files or artifacts.
type SitePlanVersion struct {
	Services   []PlanningService
	Modes      map[string]string
	Product    string
	Parameters []ParamDefinition
}

// SitePlanVersionTx applies the version picker rules in the caller's
// snapshot. Keep the selected version stable throughout a save.
func SitePlanVersionTx(ctx context.Context, tx *sql.Tx, id string, forSave bool) (SitePlanVersion, error) {
	if !validVersionID(id) {
		return SitePlanVersion{}, sql.ErrNoRows
	}
	query := "SELECT product FROM delivery_product_versions WHERE id=$1 AND " + readyVersion
	if forSave {
		query += " FOR SHARE"
	}
	plan := SitePlanVersion{Modes: map[string]string{}}
	if err := tx.QueryRowContext(ctx, query, id).Scan(&plan.Product); err != nil {
		return SitePlanVersion{}, err
	}
	services, err := store.Rows(ctx, tx, func(row *sql.Rows, s *PlanningService) error {
		var mode string
		if err := row.Scan(&s.Name, &s.Tier, &mode, &s.DefaultReplicas, jsonField{&s.DefaultSpec}, &s.Connection, &s.SQLFile, &s.ContainerManifest); err != nil {
			return err
		}
		plan.Modes[s.Name] = mode
		s.Selectable = mode == "dual"
		return nil
	}, `SELECT service_name,tier,deploy_mode,default_replicas,default_spec,connection_name,sql_file,container_manifest
 FROM delivery_version_services WHERE version_id=$1 ORDER BY position,service_name`, id)
	if err != nil {
		return SitePlanVersion{}, err
	}
	plan.Services = services
	var pv ProductVersion
	if err := singleVersion(id, &pv).parameters(ctx, tx); err != nil {
		return SitePlanVersion{}, err
	}
	plan.Parameters = pv.Parameters
	return plan, nil
}

// PrecheckVersion is an internal projection for recomputing the gate. It
// can contain sensitive defaults and must not be returned in a project.
type PrecheckVersion struct {
	Product     string
	Connections []ConnectionSpec
	Defaults    []ParamDefinition
	Modes       map[string]string
}

// Read referenced connections, defaults and in-scope container names in
// one query. Never load script bodies, artifacts or manifest contents.
func PrecheckInputsTx(ctx context.Context, tx *sql.Tx, id string) (PrecheckVersion, error) {
	if !validVersionID(id) {
		return PrecheckVersion{}, sql.ErrNoRows
	}
	var v PrecheckVersion
	var connections, defaults []byte
	err := tx.QueryRowContext(ctx, `SELECT product,coalesce(connections,'[]'::jsonb),
 coalesce((SELECT jsonb_agg(jsonb_build_object('scope',p.scope,'service',p.service_name,
  'key',p.param_key,'targetKind',p.target_kind,'defaultValue',p.default_value))
 FROM delivery_version_params p WHERE p.version_id=v.id AND (p.default_value<>'' OR p.target_kind<>'')),'[]'::jsonb),
 `+serviceModesSQL+` FROM delivery_product_versions v WHERE id=$1 AND `+readyVersion, id).Scan(&v.Product, &connections, &defaults, jsonField{&v.Modes})
	if err != nil {
		return PrecheckVersion{}, err
	}
	if err := json.Unmarshal(connections, &v.Connections); err != nil {
		return PrecheckVersion{}, err
	}
	if err := json.Unmarshal(defaults, &v.Defaults); err != nil {
		return PrecheckVersion{}, err
	}
	return v, nil
}

// Report only a match in the current environment and product. Empty upgradeFrom
// means the version puts no restrictions on its source.
func upgradeAllowedSQL(env string) string {
	return `(cardinality(p.upgrade_from)=0 OR EXISTS (
 SELECT 1 FROM delivery_live_inventory i
 WHERE i.environment_id=` + env + ` AND i.product=p.product AND i.running_replicas>0
 AND i.version<>'' AND i.version=ANY(p.upgrade_from)))`
}

// The picker is only a snapshot. Check the locked target again on submission.
func CanUpgrade(ctx context.Context, tx *sql.Tx, env, id string) (bool, error) {
	var allowed bool
	err := tx.QueryRowContext(ctx, "SELECT "+upgradeAllowedSQL("$2")+" FROM delivery_product_versions p WHERE p.id=$1", id, env).Scan(&allowed)
	return allowed, err
}

// ProjectVersion contains only the values used when binding a new project.
type ProjectVersion struct {
	Product, Version string
	Disabled         bool
}

// LockProjectVersion shares the picker scope and keeps it stable through
// the caller's write. Disabling a version affects only new projects.
func LockProjectVersion(ctx context.Context, tx *sql.Tx, id string) (ProjectVersion, error) {
	if !validVersionID(id) {
		return ProjectVersion{}, sql.ErrNoRows
	}
	var v ProjectVersion
	err := tx.QueryRowContext(ctx, `SELECT product, version, disabled_at IS NOT NULL
 FROM delivery_product_versions WHERE id=$1 AND `+readyVersion+` FOR SHARE`, id).Scan(
		&v.Product, &v.Version, &v.Disabled)
	return v, err
}

// ManifestBaseline identifies one checked version file for a planned service.
type ManifestBaseline struct {
	VersionID, Version, ServiceName, Content string
}

// SitePlanManifests selects one visible version before filtering its services.
// Omitting the version means the latest visible version of this product,
// not an older release that happens to have a matching file.
func SitePlanManifests(ctx context.Context, db *sql.DB, product, versionID string, services []string) ([]ManifestBaseline, error) {
	if product == "" || len(services) == 0 {
		return nil, nil
	}
	var files []ManifestBaseline
	err := store.EachRow(ctx, db, func(rows *sql.Rows) error {
		var file ManifestBaseline
		var path, digest string
		if err := rows.Scan(&file.VersionID, &file.Version, &file.ServiceName, &path, &file.Content, &digest); err != nil {
			return err
		}
		if _, err := checkVersionFileDigest(path, "container_manifest", file.Content, digest); err != nil {
			// A damaged file must not suppress another service's valid proposal.
			slog.WarnContext(ctx, "ignoring inconsistent container baseline", "versionId", file.VersionID, "service", file.ServiceName)
			return nil
		}
		files = append(files, file)
		return nil
	}, `WITH selected AS (
 SELECT id,version FROM delivery_product_versions
 WHERE `+readyVersion+` AND product=$1 AND ($2='' OR id=$2)
 ORDER BY created_at DESC,id DESC LIMIT 1
)
 SELECT v.id,v.version,s.service_name,f.rel_path,f.content,f.sha256
 FROM selected v JOIN delivery_version_services s ON s.version_id=v.id
 JOIN delivery_version_files f ON f.version_id=v.id AND f.service_name=s.service_name AND f.kind='container_manifest'
 WHERE s.service_name=ANY($3::text[]) AND s.deploy_mode IN ('container','dual')
 ORDER BY s.service_name`, product, versionID, pq.Array(services))
	if err != nil {
		return nil, err
	}
	return files, nil
}

// ServiceKey identifies a service in an imported version. One project
// can roll the same service back to several different versions.
type ServiceKey struct {
	VersionID, Name string
}

type RolloutInput struct {
	DeployTimeoutSeconds int
	FailurePolicy        FailurePolicySpec
	Steps                []ProductStep
}

func (s *ServiceSpec) Rollout() (RolloutInput, error) {
	steps, err := s.DeploymentSteps()
	return RolloutInput{DeployTimeoutSeconds: s.DeployTimeoutSeconds, FailurePolicy: s.FailurePolicy, Steps: steps}, err
}

// RolloutInputs reads only the settings needed for a plan preview, in
// one snapshot. Pair the two columns to avoid a cross product.
func (s *Service) RolloutInputs(ctx context.Context, product string, keys []ServiceKey) (map[ServiceKey]RolloutInput, error) {
	inputs := make(map[ServiceKey]RolloutInput, len(keys))
	if len(keys) == 0 {
		return inputs, nil
	}
	ids, names := make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		ids[i], names[i] = k.VersionID, k.Name
	}
	err := store.EachRow(ctx, s.DB, func(rows *sql.Rows) error {
		var k ServiceKey
		var svc ServiceSpec
		if err := rows.Scan(&k.VersionID, &svc.Name, &svc.DeployTimeoutSeconds, jsonField{&svc.FailurePolicy}, &svc.TemplateRef, &svc.TemplateDoc); err != nil {
			return err
		}
		k.Name = svc.Name
		settings, err := svc.Rollout()
		if err == nil {
			inputs[k] = settings
		}
		return err
	}, `SELECT s.version_id,s.service_name,s.deploy_timeout_seconds,s.failure_policy,s.template_ref,s.template_doc
 FROM unnest($1::text[], $2::text[]) AS wanted(version_id,service_name)
 JOIN delivery_version_services s USING (version_id,service_name)
 JOIN delivery_product_versions v ON v.id=s.version_id
 WHERE v.product=$3 AND `+readyVersion, pq.Array(ids), pq.Array(names), product)
	if err != nil {
		return nil, err
	}
	return inputs, nil
}
