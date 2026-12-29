package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"

	"github.com/lib/pq"
)

// SitePlanVersion contains the inputs required to validate planned values.
// Reading a plan never requires materializing scripts, files or artifacts.
type SitePlanVersion struct {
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
	var plan SitePlanVersion
	if err := tx.QueryRowContext(ctx, query, id).Scan(&plan.Product); err != nil {
		return SitePlanVersion{}, err
	}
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
	Containers  []string
}

// Read referenced connections, defaults and in-scope container names in
// one query. Never load script bodies, artifacts or manifest contents.
func PrecheckInputsTx(ctx context.Context, tx *sql.Tx, id string, scope []string) (PrecheckVersion, error) {
	if !validVersionID(id) {
		return PrecheckVersion{}, sql.ErrNoRows
	}
	var v PrecheckVersion
	var connections, defaults []byte
	err := tx.QueryRowContext(ctx, `SELECT product,coalesce(connections,'[]'::jsonb),
 coalesce((SELECT jsonb_agg(jsonb_build_object('scope',p.scope,'service',p.service_name,
  'key',p.param_key,'defaultValue',p.default_value))
 FROM delivery_version_params p WHERE p.version_id=v.id AND p.default_value<>''),'[]'::jsonb),
 ARRAY(SELECT s.service_name FROM delivery_version_services s WHERE s.version_id=v.id
  AND s.deploy_mode<>'none' AND (s.deploy_mode='container' OR s.container_manifest<>'')
  AND (coalesce(cardinality($2::text[]),0)=0 OR s.service_name=ANY($2)))
 FROM delivery_product_versions v WHERE id=$1 AND `+readyVersion, id, pq.Array(scope)).Scan(&v.Product, &connections, &defaults, pq.Array(&v.Containers))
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

// ProjectVersion is the part of the imported version needed to bind a
// project or seal a report. It excludes scripts, defaults and file paths.
type ProjectVersion struct {
	Product, Version, ManifestSHA256 string
	Disabled                         bool
}

// LockProjectVersion shares the picker scope and keeps it stable through
// the caller's write. Disabling a version affects only new projects.
func LockProjectVersion(ctx context.Context, tx *sql.Tx, id string) (ProjectVersion, error) {
	if !validVersionID(id) {
		return ProjectVersion{}, sql.ErrNoRows
	}
	var v ProjectVersion
	err := tx.QueryRowContext(ctx, `SELECT product, version, manifest_sha256, disabled_at IS NOT NULL
 FROM delivery_product_versions WHERE id=$1 AND `+readyVersion+` FOR SHARE`, id).Scan(
		&v.Product, &v.Version, &v.ManifestSHA256, &v.Disabled)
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
	rows, err := db.QueryContext(ctx, `WITH selected AS (
 SELECT id,version FROM delivery_product_versions
 WHERE `+readyVersion+` AND product=$1 AND ($2='' OR id=$2)
 ORDER BY created_at DESC,id DESC LIMIT 1
)
 SELECT v.id,v.version,s.service_name,f.rel_path,f.content,f.sha256
 FROM selected v JOIN delivery_version_services s ON s.version_id=v.id
 JOIN delivery_version_files f ON f.version_id=v.id AND f.service_name=s.service_name AND f.kind='container_manifest'
 WHERE s.service_name=ANY($3::text[]) AND (s.deploy_mode='container' OR btrim(s.container_manifest)<>'')
 ORDER BY s.service_name`, product, versionID, pq.Array(services))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []ManifestBaseline
	for rows.Next() {
		var file ManifestBaseline
		var path, digest string
		if err := rows.Scan(&file.VersionID, &file.Version, &file.ServiceName, &path, &file.Content, &digest); err != nil {
			return nil, err
		}
		if _, err := checkVersionFileDigest(path, "container_manifest", file.Content, digest); err != nil {
			// A damaged file must not suppress another service's valid proposal.
			slog.WarnContext(ctx, "ignoring inconsistent container baseline", "versionId", file.VersionID, "service", file.ServiceName)
			continue
		}
		files = append(files, file)
	}
	return files, rows.Err()
}

// ServiceKey identifies a service in an imported version. One project
// can roll the same service back to several different versions.
type ServiceKey struct {
	VersionID, Name string
}

type RolloutInput struct {
	DeployTimeoutSeconds int
	FailurePolicy        FailurePolicySpec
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
	rows, err := s.DB.QueryContext(ctx, `SELECT s.version_id,s.service_name,s.deploy_timeout_seconds,s.failure_policy
 FROM unnest($1::text[], $2::text[]) AS wanted(version_id,service_name)
 JOIN delivery_version_services s USING (version_id,service_name)
 JOIN delivery_product_versions v ON v.id=s.version_id
 WHERE v.product=$3 AND `+readyVersion, pq.Array(ids), pq.Array(names), product)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k ServiceKey
		var settings RolloutInput
		var policy []byte
		if err := rows.Scan(&k.VersionID, &k.Name, &settings.DeployTimeoutSeconds, &policy); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(policy, &settings.FailurePolicy); err != nil {
			return nil, err
		}
		inputs[k] = settings
	}
	return inputs, rows.Err()
}
