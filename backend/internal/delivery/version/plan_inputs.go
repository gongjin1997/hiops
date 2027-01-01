package version

import (
	"context"
	"database/sql"
	"fmt"

	"hiops/internal/artifact"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// PlanningService is the part of a version needed by the deployment editor.
// TargetKind is resolved against this environment only when building the public plan.
type PlanningService struct {
	Name              string            `json:"name" label:"服务名"`
	Tier              string            `json:"tier" label:"层级"`
	TargetKind        string            `json:"targetKind" enum:"host,container,database,external" label:"当前部署目标"`
	TargetIssue       string            `json:"targetIssue,omitempty" label:"目标待完善原因"`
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
	Connections []ConnectionSpec
	Services    []ServiceSpec
	Modes       map[string]string
	Product     string
	Parameters  []ParamDefinition
}

// SitePlanVersionTx applies the version picker rules in the caller's
// snapshot. Keep the selected version stable throughout a save.
func SitePlanVersionTx(ctx context.Context, tx *sql.Tx, id string, forSave bool) (SitePlanVersion, error) {
	if !validVersionID(id) {
		return SitePlanVersion{}, sql.ErrNoRows
	}
	query := "SELECT product,coalesce(connections,'[]'::jsonb) FROM delivery_product_versions WHERE id=$1"
	if forSave {
		query += " FOR SHARE"
	}
	plan := SitePlanVersion{Modes: map[string]string{}}
	if err := tx.QueryRowContext(ctx, query, id).Scan(&plan.Product, jsonField{&plan.Connections}); err != nil {
		return SitePlanVersion{}, err
	}
	services, err := store.Rows(ctx, tx, func(row *sql.Rows, s *ServiceSpec) error {
		if err := row.Scan(&s.Name, &s.Tier, &s.DeployMode, &s.DefaultReplicas, jsonField{&s.DefaultSpec}, &s.Connection, &s.SQLFile, &s.ContainerManifest, pq.Array(&s.ArtifactRefs)); err != nil {
			return err
		}
		plan.Modes[s.Name] = s.DeployMode
		return nil
	}, `SELECT service_name,tier,deploy_mode,default_replicas,default_spec,connection_name,sql_file,container_manifest,artifact_refs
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

// RenderInputsTx 复核已计划版本的渲染结果时只需要参数声明和制品元数据。
func RenderInputsTx(ctx context.Context, tx *sql.Tx, id string) (ProductVersion, error) {
	pv := ProductVersion{ID: id}
	b := singleVersion(id, &pv)
	if err := b.parameters(ctx, tx); err != nil {
		return ProductVersion{}, err
	}
	if err := b.artifacts(ctx, tx); err != nil {
		return ProductVersion{}, err
	}
	return pv, nil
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
 FROM delivery_product_versions WHERE id=$1 FOR SHARE`, id).Scan(
		&v.Product, &v.Version, &v.Disabled)
	return v, err
}

// ManifestBaseline identifies one checked version file for a planned service.
type ManifestBaseline struct {
	VersionID, Version, ServiceName, FileID, SHA256 string
}

// SitePlanManifests 只读取当前规划点名的版本和容器服务。
func (s *Service) SitePlanManifests(ctx context.Context, tx *sql.Tx, product, versionID string, services []string) ([]ManifestBaseline, error) {
	if product == "" || versionID == "" || len(services) == 0 {
		return nil, nil
	}
	files, err := store.Rows(ctx, tx, func(rows *sql.Rows, f *ManifestBaseline) error {
		return rows.Scan(&f.VersionID, &f.Version, &f.ServiceName, &f.FileID, &f.SHA256)
	}, `SELECT v.id,v.version,s.service_name,coalesce(f.file_id,''),coalesce(a.sha256,'')
 FROM delivery_product_versions v JOIN delivery_version_services s ON s.version_id=v.id
 LEFT JOIN delivery_version_files f ON f.version_id=v.id AND f.service_name=s.service_name AND f.kind='container_manifest' AND f.rel_path=s.container_manifest
 LEFT JOIN artifact_files a ON a.id=f.file_id AND a.scope='' AND a.published_at IS NOT NULL AND a.size_bytes>0 AND a.text_utf8
 WHERE v.product=$1 AND v.id=$2 AND s.service_name=ANY($3::text[]) AND s.deploy_mode IN ('container','dual')
 ORDER BY s.service_name`, product, versionID, pq.Array(services))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.FileID == "" || f.SHA256 == "" {
			return nil, fmt.Errorf("服务 %s 的产品清单校验失败", f.ServiceName)
		}
	}
	return files, nil
}

// ManifestText reads one pinned file, after matching the revision scope.
// Version baselines never copy the YAML into an environment's revision row.
func ManifestText(ctx context.Context, q artifact.Queryer, key, scope, id, digest string) (string, error) {
	file, err := artifact.Open(ctx, q, key, scope, id)
	if err != nil {
		return "", err
	}
	if file.SHA256 != digest || file.Size == 0 {
		return "", artifact.ErrIntegrity
	}
	return file.Text()
}

// SQLFile returns the immutable reference without opening a bucket while
// building a plan or examining a rollback chain.
func (pv ProductVersion) SQLFile(service string, rollback bool) (VersionFile, bool) {
	kind := "sql"
	if rollback {
		kind = "sql_rollback"
	}
	for _, f := range pv.Files {
		if f.ServiceName == service && f.Kind == kind {
			return f, true
		}
	}
	return VersionFile{}, false
}

// ServiceKey identifies a service in an imported version. One project
// can roll the same service back to several different versions.
type ServiceKey struct {
	VersionID, Name string
}

type RolloutInput struct {
	HasArtifacts         bool
	DeployTimeoutSeconds int
	FailurePolicy        FailurePolicySpec
	Steps                []ProductStep
}

// RollbackSteps 只在复用安装脚本时保留末步的参数和执行用户，不重做准备动作。
func (r RolloutInput) RollbackSteps(script string) []ProductStep {
	if len(r.Steps) == 0 || script == "" {
		return nil
	}
	last := r.Steps[len(r.Steps)-1]
	if last.Config.String("scriptName") != script {
		return nil
	}
	last.DependsOn = nil
	return []ProductStep{last}
}

func (s *ServiceSpec) Rollout() (RolloutInput, error) {
	tpl, err := s.deploymentTemplate()
	return RolloutInput{HasArtifacts: len(s.ArtifactRefs) > 0, DeployTimeoutSeconds: s.DeployTimeoutSeconds, FailurePolicy: s.FailurePolicy, Steps: tpl.Steps}, err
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
		if err := rows.Scan(&k.VersionID, &svc.Name, &svc.DeployTimeoutSeconds, jsonField{&svc.FailurePolicy}, &svc.TemplateRef, &svc.TemplateDoc, pq.Array(&svc.ArtifactRefs)); err != nil {
			return err
		}
		k.Name = svc.Name
		settings, err := svc.Rollout()
		if err == nil {
			inputs[k] = settings
		}
		return err
	}, `SELECT s.version_id,s.service_name,s.deploy_timeout_seconds,s.failure_policy,s.template_ref,s.template_doc,s.artifact_refs
 FROM unnest($1::text[], $2::text[]) AS wanted(version_id,service_name)
 JOIN delivery_version_services s USING (version_id,service_name)
 JOIN delivery_product_versions v ON v.id=s.version_id
 WHERE v.product=$3`, pq.Array(ids), pq.Array(names), product)
	if err != nil {
		return nil, err
	}
	return inputs, nil
}
