package engineering

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/delivery/wire"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/release"
)

const (
	EngineeringTemplateQueueSchema = engineeringTemplateQueueSchema
	ValidationSnapshotSchema       = engineeringValidationSnapshotSchema
)

func RunSchema() string                  { return engineeringRunSchema }
func TemplateQueueIndexesSchema() string { return engineeringTemplateQueueIndexesSchema }

// DeliveryConfig carries the delivery storage and credential settings needed by engineering workflows.
type DeliveryConfig struct {
	CredentialKey          string
	TemplateTargetDir      string
	TemplateTargetBucket   string
	VersionSourceDir       string
	VersionSourceBucket    string
	Storage                objectstore.ObjectStore
	ResolveDeliveryStorage func(context.Context) (wire.DeliveryStorageSettings, bool)
}

// Service owns delivery engineering runs, template validation/import queues, and engineering service checks.
type Service struct {
	DB     *sql.DB
	RootDB *sql.DB
	Routes *httpx.RouteRegistry

	Delivery       DeliveryConfig
	AppDeploy      *contract.Provider
	IACScriptRules contract.IACScriptRegistry

	LegacyProject func() string
	LegacyAppID   func() string

	ProjectAuth func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB   func(ctx context.Context, project string) (*sql.DB, func(), error)

	ObserveService          func() *observe.Service
	OpsService              func() *ops.Service
	IACAgentBackend         func() contract.IACAgentOperations
	IACInstallMinionBackend func() contract.IACInstallMinionBackend

	ApproveModelFile        func(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error)
	ModelFileRiskAllowed    func(ctx context.Context, tx *sql.Tx, order contract.ModelFileOrder) (bool, error)
	TryStackStatusWriteLock func(ctx context.Context, tx *sql.Tx) (bool, error)
	ReserveRelease          func(ctx context.Context, tx *sql.Tx, project, actor, intent, fp string, in release.ReleaseInput) (string, bool, error)

	AuthorizeDeploymentAction           func(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error)
	AuthorizeRuntimeGlobalWrite         func(ctx context.Context, tx *sql.Tx, actor, path string) (bool, error)
	AuthorizeParameterDefaults          func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AuthorizeDeploymentDictionary       func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AuthorizeProtectedParameterDefaults func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)

	ReadTemplateValues               func(ctx context.Context, tx *sql.Tx, app, mapping, credential string) (wire.TemplateValues, error)
	ReadTemplateApplicationValues    func(ctx context.Context, tx *sql.Tx, app, credential string) ([]wire.NamedTemplateValue, error)
	ResolveTemplateServiceParameters func(snapshot wire.TemplateServiceSnapshot, credential string) ([]wire.NamedTemplateValue, error)
	CaptureTemplateServiceParameters func(ctx context.Context, tx *sql.Tx, app string, mappings []string) (map[string]wire.TemplateServiceSnapshot, error)
}
