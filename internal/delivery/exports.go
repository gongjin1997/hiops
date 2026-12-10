package delivery

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/kitting/oci"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
)

const (
	Prefix                            = wire.Prefix
	LogSchema                         = wire.LogSchema
	ServicePrefix                     = Prefix + "/service"
	CatalogPrefix                     = preparation.CatalogPrefix
	ConfigPrefix                      = preparation.ConfigPrefix
	SpecificationPrefix               = specification.SpecificationPrefix
	SpecificationHistoryPrefix        = specification.SpecificationHistoryPrefix
	ExpansionPrefix                   = specification.ExpansionPrefix
	BucketListPath                    = artifact.BucketListPath
	FilePreviewPath                   = artifact.FilePreviewPath
	ManualUploadSchema                = artifact.ManualUploadSchema
	ManualUploadRetentionSchema       = artifact.ManualUploadRetentionSchema
	ManualUploadDiskStageSchema       = artifact.ManualUploadDiskStageSchema
	RepositorySignatureBackfillSchema = artifact.RepositorySignatureBackfillSchema
	PackageSchema                     = artifact.PackageSchema
	ProjectParamsPath                 = artifact.ProjectParamsPath
	ProjectVersionsPath               = artifact.ProjectVersionsPath
	RepositorySchema                  = artifact.RepositorySchema
	TemplateFileListPath              = artifact.TemplateFileListPath
	CertPrefix                        = parameter.CertPrefix
	CertificateSchema                 = parameter.CertificateSchema
	GlobalParameterPath               = parameter.GlobalParameterPath
	ParameterImportSchema             = parameter.ParameterImportSchema
	ParameterPrefix                   = parameter.ParameterPrefix
	ServiceParameterImportPath        = parameter.ServiceParameterImportPath
	KittingWorkSchema                 = kitting.KittingWorkSchema
	PackageWorkSchema                 = kitting.PackageWorkSchema
)

var (
	Schema                     = wire.ProjectSchema
	CatalogSchema              = preparation.CatalogSchema
	PreparationSchema          = preparation.PreparationSchema
	SpecificationSchema        = specification.SpecificationSchema
	RulesSchema                = artifact.RulesSchema
	UnifiedArtifactRulesSchema = artifact.UnifiedArtifactRulesSchema
	ParameterImportWorkSchema  = parameter.ParameterImportWorkSchema
)

type (
	Options                      = wire.Options
	DeliveryStorageSettings      = wire.DeliveryStorageSettings
	ParameterImportScope         = wire.ParameterImportScope
	RegistryTarget               = wire.RegistryTarget
	EnvironmentRegistry          = wire.EnvironmentRegistry
	NamedTemplateValue           = wire.NamedTemplateValue
	TemplateServiceSnapshot      = wire.TemplateServiceSnapshot
	TemplateServiceSnapshotEntry = wire.TemplateServiceSnapshotEntry
	TemplateValue                = wire.TemplateValue
	TemplateValues               = wire.TemplateValues
	ArtifactRuleConflict         = artifact.ArtifactRuleConflict
	ArtifactRuleMigrationReport  = artifact.ArtifactRuleMigrationReport
	ArtifactRuleRecord           = artifact.ArtifactRuleRecord
	ArtifactRulesetRecord        = artifact.ArtifactRulesetRecord
	UnifiedArtifactRulesService  = artifact.UnifiedArtifactRulesService
	DeploymentGlobalParameter    = parameter.DeploymentGlobalParameter
	EnvironmentParameter         = parameter.EnvironmentParameter
)

func ParameterImportSourceID(dir, registered string) string {
	return wire.ParameterImportSourceID(dir, registered)
}

func ProbeRegistry(ctx context.Context, base, credentials, caCertPEM string, allowInsecureHTTP bool) error {
	return oci.ProbeRegistry(ctx, base, credentials, caCertPEM, allowInsecureHTTP)
}

func IsRuleQuery(r *http.Request) bool {
	return artifact.IsRuleQuery(r)
}

func MigrateLegacyArtifactRulesTx(ctx context.Context, tx *sql.Tx) (ArtifactRuleMigrationReport, error) {
	return artifact.MigrateLegacyArtifactRulesTx(ctx, tx)
}

func CaptureTemplateServiceParameters(ctx context.Context, tx *sql.Tx, app string, mappings []string) (map[string]TemplateServiceSnapshot, error) {
	return parameter.CaptureTemplateServiceParameters(ctx, tx, app, mappings)
}

func ResolveTemplateServiceParameters(snapshot TemplateServiceSnapshot, credential string) ([]NamedTemplateValue, error) {
	return parameter.ResolveTemplateServiceParameters(snapshot, credential)
}

func ReadTemplateValues(ctx context.Context, tx *sql.Tx, app, mapping, credential string) (TemplateValues, error) {
	return parameter.ReadTemplateValues(ctx, tx, app, mapping, credential)
}

func ReadTemplateGlobalValues(ctx context.Context, tx *sql.Tx, app, credential string) (map[string]TemplateValue, error) {
	return parameter.ReadTemplateGlobalValues(ctx, tx, app, credential)
}

func ReadTemplateApplicationValues(ctx context.Context, tx *sql.Tx, app, credential string) ([]NamedTemplateValue, error) {
	return parameter.ReadTemplateApplicationValues(ctx, tx, app, credential)
}

func ReadDeploymentGlobalDefaults(ctx context.Context, tx *sql.Tx, app string, names []string, credential string, authorizeSensitive func() error) (map[string]TemplateValue, error) {
	return parameter.ReadDeploymentGlobalDefaults(ctx, tx, app, names, credential, authorizeSensitive)
}

func RestoreGlobalParameter(tx *sql.Tx, r *http.Request, app, key, value string, description *string, encrypt *bool, opts Options) (wire.Response, error) {
	return parameter.RestoreGlobalParameter(tx, r, app, key, value, description, encrypt, opts)
}

func RevealExportValue(value, app, key, localKey string) string {
	return parameter.RevealExportValue(value, app, key, localKey)
}

func StoreDeploymentGlobalParameter(ctx context.Context, tx *sql.Tx, env, user string, param DeploymentGlobalParameter, credential string) (wire.Response, error) {
	return parameter.StoreDeploymentGlobalParameter(ctx, tx, env, user, param, credential)
}

func ParseEnvironmentParameters(data []byte) ([]EnvironmentParameter, error) {
	return parameter.ParseEnvironmentParameters(data)
}

func ExportEnvironmentParameters(ctx context.Context, db *sql.DB, app string, opts Options) ([]EnvironmentParameter, error) {
	return parameter.ExportEnvironmentParameters(ctx, db, app, opts)
}

func ImportEnvironmentParameters(ctx context.Context, db *sql.DB, r *http.Request, app string, data []byte, opts Options) (int, error) {
	return parameter.ImportEnvironmentParameters(ctx, db, r, app, data, opts)
}

func ImportEnvironmentParametersUpload(ctx context.Context, db *sql.DB, r *http.Request, app string, opts Options) (int, error) {
	return parameter.ImportEnvironmentParametersUpload(ctx, db, r, app, opts)
}

func ImportEnvironmentParametersObject(ctx context.Context, db *sql.DB, r *http.Request, app, bucket, filePath string, opts Options) (int, error) {
	return parameter.ImportEnvironmentParametersObject(ctx, db, r, app, bucket, filePath, opts)
}

func ProcessParameterImport(ctx context.Context, db *sql.DB, opts Options) (bool, error) {
	return parameter.ProcessParameterImport(ctx, db, opts)
}

func NormalizeRegistryTarget(base, namespace string) (RegistryTarget, error) {
	return oci.NormalizeRegistryTarget(base, namespace)
}

func NormalizeRegistryTargetWithOptions(base, namespace string, allowInsecureHTTP bool) (RegistryTarget, error) {
	return oci.NormalizeRegistryTargetWithOptions(base, namespace, allowInsecureHTTP)
}

func NormalizeRegistryRealm(raw string) (string, error) {
	return oci.NormalizeRegistryRealm(raw)
}

func NormalizeRegistryRealmWithOptions(raw string, allowInsecureHTTP bool) (string, error) {
	return oci.NormalizeRegistryRealmWithOptions(raw, allowInsecureHTTP)
}

func ValidRegistryCredential(target RegistryTarget, raw string) error {
	return oci.ValidRegistryCredential(target, raw)
}

func ValidateRegistryCACert(raw string) error {
	return oci.ValidateRegistryCACert(raw)
}

func ProcessPackageWork(ctx context.Context, db *sql.DB, opts Options) (bool, error) {
	return kitting.ProcessPackageWork(ctx, db, opts)
}
