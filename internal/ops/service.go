package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"hiops/internal/agentproto"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/objectstore"
)

const (
	FoundationSendFileRoute          = foundationSendFileRoute
	FoundationSaltJobSchemaVersion   = foundationSaltJobSchemaVersion
	FoundationSaltJobSchema          = foundationSaltJobSchema
	FoundationSaltOpsSchemaVersion   = foundationSaltOpsSchemaVersion
	FoundationSaltOpsSchema          = foundationSaltOpsSchema
	ModelFileFingerprintPrefix       = "model-send-file-v1/"
	StackConfigFileFingerprintPrefix = "stack-config-file-v1/"
	ServiceCheckFingerprintPrefix    = "service-check-v1/"

	modelFileFingerprintPrefix       = ModelFileFingerprintPrefix
	stackConfigFileFingerprintPrefix = StackConfigFileFingerprintPrefix
	serviceCheckFingerprintPrefix    = ServiceCheckFingerprintPrefix
)

func BasicNodeOperationsSchema() string { return basicNodeOperationsSchema }

// BasicTargetCancelSchema adds cancel_requested_at to ops_basic_targets so running
// agent jobs receive cooperative cancel signals via 5s heartbeat without losing their
// in-flight running state until the node reports back (B20).
const BasicTargetCancelSchema = `
ALTER TABLE ops_basic_targets ADD COLUMN IF NOT EXISTS cancel_requested_at timestamptz;
`

var ErrFoundationSaltClaimLost = errFoundationSaltClaimLost

type (
	BasicNodeIdentity    = basicNodeIdentity
	BasicClaim           = basicClaim
	BasicJobInput        = basicJobInput
	BasicServer          = basicServer
	BasicParameters      = basicParameters
	BasicScriptParameter = basicScriptParameter
	BasicTargetPlan      = basicTargetPlan
	BasicSaltTargetPlan  = basicSaltTargetPlan
	FoundationSaltWork   = foundationSaltWork
	FoundationSaltOpWork = foundationSaltOpWork
)

func IsModelFileTransport(job, fp string) bool {
	return strings.HasPrefix(job, contract.ModelFileTransportPrefix) || isModelFileFingerprint(fp)
}

func isModelFileFingerprint(fp string) bool {
	return strings.HasPrefix(fp, modelFileFingerprintPrefix) || strings.HasPrefix(fp, stackConfigFileFingerprintPrefix)
}

func (a BasicNodeIdentity) ID() string      { return a.id }
func (a BasicNodeIdentity) Project() string { return a.project }
func (a BasicNodeIdentity) App() string     { return a.app }
func (a BasicNodeIdentity) Env() string     { return a.env }
func (a BasicNodeIdentity) Name() string    { return a.name }
func (a BasicNodeIdentity) Address() string { return a.address }
func (a BasicNodeIdentity) Hash() string    { return a.hash }

func (c BasicClaim) ID() string                  { return c.id }
func (c BasicClaim) Job() string                 { return c.job }
func (c BasicClaim) Task() string                { return c.task }
func (c BasicClaim) Kind() string                { return c.kind }
func (c BasicClaim) Status() string              { return c.status }
func (c BasicClaim) Fingerprint() string         { return c.fingerprint }
func (c BasicClaim) Digest() string              { return c.digest }
func (c BasicClaim) Size() int64                 { return c.size }
func (c BasicClaim) Deadline() time.Time         { return c.deadline }
func (c BasicClaim) Parameters() json.RawMessage { return c.parameters }

func (w FoundationSaltWork) ID() string    { return w.id }
func (w FoundationSaltWork) Job() string   { return w.job }
func (w FoundationSaltWork) Phase() string { return w.phase }
func (w FoundationSaltWork) Child() string { return w.child }
func (w FoundationSaltWork) Grant() string { return w.grant }
func (w FoundationSaltWork) Claim() string { return w.claim }

func NewBasicNodeIdentity(id, project, app, env, name, address, hash string) BasicNodeIdentity {
	return basicNodeIdentity{id: id, project: project, app: app, env: env, name: name, address: address, hash: hash}
}

type Service struct {
	DB                     *sql.DB
	RootDB                 *sql.DB
	Node                   *node.Service
	Storage                objectstore.ObjectStore
	CredentialKey          string
	LegacyAgentPrefix      string
	LegacyProject          func() string
	LegacyAppID            func() string
	LegacyAccess           func(http.Handler) http.Handler
	OpenScopedEnv          func(ctx context.Context, env string) (*sql.DB, string, error)
	AuthorizeIACRoute      func(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error)
	AuthorizeIACComponent  func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AllowModelFileHandoff  func(ctx context.Context, tx *sql.Tx, a BasicNodeIdentity, job, fingerprint, kind, target string, report bool) (contract.ModelFileOrder, bool, bool, error)
	AllowStackStatus       func(ctx context.Context, tx *sql.Tx, a BasicNodeIdentity, job, fingerprint string, meta *agentproto.StackStatusWork) (bool, error)
	SendModelFile          func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a BasicNodeIdentity, c BasicClaim)
	SendStageArtifact      func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a BasicNodeIdentity, c BasicClaim) bool
	ModelFileCredentialKey func(project string) string
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, s.LegacyAgentPrefix, method, path, h)
}
