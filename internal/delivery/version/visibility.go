package version

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"

	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

// Scope and owner are assigned at import. Neither an environment header nor
// a selected session environment can authorize a system lookup by version ID.
const (
	readyVersion          = `coalesce(status,'ready')='ready'`
	sharedVersion         = `(scope='platform' AND format_version=2 AND env_id='')`
	localVersion          = `(scope='env_local' AND format_version=1 AND env_id<>'')`
	platformVersionFilter = sharedVersion + ` AND ` + readyVersion
	// $1 is the authorized environment, including for the file picker.
	environmentVersionFilter = `(` + sharedVersion + ` OR (` + localVersion + ` AND env_id=$1)) AND ` + readyVersion
)

func validVersionID(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

// SitePlanVersion contains the inputs required to validate planned values.
// Reading a plan never requires materializing scripts, files or artifacts.
type SitePlanVersion struct {
	Product    string
	Parameters []ParamDefinition
}

// SitePlanVersionTx applies the environment picker rules in the caller's
// snapshot. Keep the selected version stable throughout a save.
func SitePlanVersionTx(ctx context.Context, tx *sql.Tx, envID, id string, forSave bool) (SitePlanVersion, error) {
	if envID == "" || !validVersionID(id) {
		return SitePlanVersion{}, sql.ErrNoRows
	}
	query := "SELECT product FROM delivery_product_versions WHERE id=$2 AND " + environmentVersionFilter
	if forSave {
		query += " FOR SHARE"
	}
	var plan SitePlanVersion
	if err := tx.QueryRowContext(ctx, query, envID, id).Scan(&plan.Product); err != nil {
		return SitePlanVersion{}, err
	}
	params, err := loadParamDefinitions(ctx, tx, id)
	if err != nil {
		return SitePlanVersion{}, err
	}
	plan.Parameters = params
	return plan, nil
}

// PrecheckVersion is an internal projection for recomputing the gate. It
// can contain sensitive defaults and must not be returned in a project.
type PrecheckVersion struct {
	Product     string
	Connections []ConnectionSpec
	Defaults    []ParamDefinition
}

// PrecheckInputsTx reads just the declared connections and nonempty
// defaults in one scoped query. It never loads script bodies or artifacts.
func PrecheckInputsTx(ctx context.Context, tx *sql.Tx, envID, id string) (PrecheckVersion, error) {
	if envID == "" || !validVersionID(id) {
		return PrecheckVersion{}, sql.ErrNoRows
	}
	var v PrecheckVersion
	var connections, defaults []byte
	err := tx.QueryRowContext(ctx, `SELECT product,coalesce(connections,'[]'::jsonb),
 coalesce((SELECT jsonb_agg(jsonb_build_object('scope',p.scope,'service',p.service_name,
  'key',p.param_key,'defaultValue',p.default_value))
 FROM delivery_version_params p WHERE p.version_id=v.id AND p.default_value<>''),'[]'::jsonb)
 FROM delivery_product_versions v WHERE id=$2 AND `+environmentVersionFilter, envID, id).Scan(&v.Product, &connections, &defaults)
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

// ProjectVersion is the part of the imported version needed to bind a
// project or seal a report. It excludes scripts, defaults and file paths.
type ProjectVersion struct {
	Product, Version, ManifestSHA256 string
	Disabled                         bool
}

// LockProjectVersion shares the picker scope and keeps it stable through
// the caller's write. Disabling a version affects only new projects.
func LockProjectVersion(ctx context.Context, tx *sql.Tx, envID, id string) (ProjectVersion, error) {
	if envID == "" || !validVersionID(id) {
		return ProjectVersion{}, sql.ErrNoRows
	}
	var v ProjectVersion
	err := tx.QueryRowContext(ctx, `SELECT product, version, manifest_sha256, disabled_at IS NOT NULL
 FROM delivery_product_versions WHERE id=$2 AND `+environmentVersionFilter+` FOR SHARE`, envID, id).Scan(
		&v.Product, &v.Version, &v.ManifestSHA256, &v.Disabled)
	return v, err
}

type versionReader struct {
	// Supply the authenticated user on system routes or the authorized path
	// environment on environment routes. An empty scope grants no access.
	actorID string
	envID   string
}

func (reader versionReader) check(ctx context.Context, tx *sql.Tx, id string) error {
	if !validVersionID(id) {
		return sql.ErrNoRows
	}
	if reader.envID != "" {
		var visible bool
		return tx.QueryRowContext(ctx, `SELECT true FROM delivery_product_versions
 WHERE id=$2 AND `+environmentVersionFilter, reader.envID, id).Scan(&visible)
	}
	if reader.actorID == "" {
		return sql.ErrNoRows
	}
	var owner string
	if err := tx.QueryRowContext(ctx, `SELECT env_id FROM delivery_product_versions WHERE id=$1 AND `+
		readyVersion+` AND (`+sharedVersion+` OR `+localVersion+`)`, id).Scan(&owner); err != nil {
		return err
	}
	if owner == "" {
		return nil
	}
	decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{
		SubjectID: reader.actorID, Permission: perm.PermDeliveryProjectRead,
		ScopeType: perm.ScopeEnvironment, EnvID: owner,
	})
	if err != nil {
		return err
	}
	if !decision.Allowed {
		return sql.ErrNoRows
	}
	return nil
}

// Evaluate both sides before fetching any child rows. Keep IAM, ownership,
// readiness and version data in the same snapshot for this request only.
func (s *Service) readVersions(ctx context.Context, reader versionReader, ids ...string) ([]ProductVersion, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if err := reader.check(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	result := make([]ProductVersion, len(ids))
	for i, id := range ids {
		result[i], err = loadVersion(ctx, tx, id)
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// ProductServiceVersion names one service of a product version visible in an
// environment.
type ProductServiceVersion struct {
	VersionID   string
	Version     string
	ServiceName string
}

// EnvironmentProductServices lists the services of every ready version of
// product that envID can use, newest version first.
func (s *Service) EnvironmentProductServices(ctx context.Context, envID, product string) ([]ProductServiceVersion, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT v.id, v.version, s.service_name
FROM (SELECT id, version, created_at FROM delivery_product_versions WHERE `+environmentVersionFilter+` AND product=$2) v
JOIN delivery_version_services s ON s.version_id=v.id
ORDER BY v.created_at DESC, v.id DESC, s.service_name`, envID, strings.TrimSpace(product))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProductServiceVersion
	for rows.Next() {
		var r ProductServiceVersion
		if err := rows.Scan(&r.VersionID, &r.Version, &r.ServiceName); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ManifestBaseline identifies one checked version file for a planned service.
type ManifestBaseline struct {
	VersionID, Version, ServiceName, Content string
}

// SitePlanManifests selects one visible version before filtering its services.
// Omitting the version means the latest visible version of this product,
// not an older release that happens to have a matching file. Platform
// imports pass an explicit shared version ID with no local environment.
func SitePlanManifests(ctx context.Context, db *sql.DB, envID, product, versionID string, services []string) ([]ManifestBaseline, error) {
	if (envID == "" && versionID == "") || product == "" || len(services) == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `WITH selected AS (
 SELECT id,version FROM delivery_product_versions
 WHERE `+environmentVersionFilter+` AND product=$2 AND ($3='' OR id=$3)
 ORDER BY created_at DESC,id DESC LIMIT 1
)
 SELECT v.id,v.version,s.service_name,f.rel_path,f.content,f.sha256
 FROM selected v JOIN delivery_version_services s ON s.version_id=v.id
 JOIN delivery_version_files f ON f.version_id=v.id AND f.service_name=s.service_name AND f.kind='container_manifest'
 WHERE s.service_name=ANY($4::text[]) AND (s.deploy_mode='container' OR btrim(s.container_manifest)<>'')
 ORDER BY s.service_name`, envID, product, versionID, pq.Array(services))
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
