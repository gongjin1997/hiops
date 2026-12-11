package audit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"hiops/internal/store"
)

// UnifiedAuditSchema creates the two unified, cryptographically signed audit tables:
// audit_platform_logs (control-plane/platform events) and audit_env_events (environment business writes) (方案 6.3).
const UnifiedAuditSchema = `
CREATE TABLE IF NOT EXISTS audit_platform_logs (
 id bigserial PRIMARY KEY,
 occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 actor_type text NOT NULL DEFAULT 'user' CHECK (actor_type IN ('user','service_account','system','node')),
 actor_id text NOT NULL DEFAULT '',
 actor_name text NOT NULL DEFAULT '',
 action text NOT NULL,
 resource_type text NOT NULL DEFAULT '',
 resource_id text NOT NULL DEFAULT '',
 outcome text NOT NULL DEFAULT 'success' CHECK (outcome IN ('success','failure','denied')),
 source_ip text NOT NULL DEFAULT '',
 request_id text NOT NULL DEFAULT '',
 detail jsonb NOT NULL DEFAULT '{}'::jsonb,
 signature text NOT NULL DEFAULT '',
 sign_algorithm text NOT NULL DEFAULT '',
 legacy_ref text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS audit_platform_logs_time ON audit_platform_logs(occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS audit_platform_logs_actor ON audit_platform_logs(actor_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS audit_platform_logs_action ON audit_platform_logs(action, occurred_at DESC);
CREATE INDEX IF NOT EXISTS audit_platform_logs_resource ON audit_platform_logs(resource_type, resource_id, occurred_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS audit_platform_logs_legacy_ref ON audit_platform_logs(legacy_ref) WHERE legacy_ref <> '';

CREATE TABLE IF NOT EXISTS audit_env_events (
 id bigserial PRIMARY KEY,
 project_id text NOT NULL,
 occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 actor_type text NOT NULL DEFAULT 'user' CHECK (actor_type IN ('user','service_account','system','node')),
 actor_id text NOT NULL DEFAULT '',
 actor_name text NOT NULL DEFAULT '',
 action text NOT NULL,
 resource_type text NOT NULL DEFAULT '',
 resource_id text NOT NULL DEFAULT '',
 outcome text NOT NULL DEFAULT 'success' CHECK (outcome IN ('success','failure','denied')),
 source_ip text NOT NULL DEFAULT '',
 request_id text NOT NULL DEFAULT '',
 detail jsonb NOT NULL DEFAULT '{}'::jsonb,
 signature text NOT NULL DEFAULT '',
 sign_algorithm text NOT NULL DEFAULT '',
 legacy_ref text NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS audit_env_events_project_time ON audit_env_events(project_id, occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS audit_env_events_project_actor ON audit_env_events(project_id, actor_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS audit_env_events_project_action ON audit_env_events(project_id, action, occurred_at DESC);
CREATE INDEX IF NOT EXISTS audit_env_events_project_resource ON audit_env_events(project_id, resource_type, resource_id, occurred_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS audit_env_events_legacy_ref ON audit_env_events(project_id, legacy_ref) WHERE legacy_ref <> '';

DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname='audit_platform_logs_frozen') THEN
  CREATE TRIGGER audit_platform_logs_frozen BEFORE UPDATE OR DELETE ON audit_platform_logs FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
 END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname='audit_env_events_frozen') THEN
  CREATE TRIGGER audit_env_events_frozen BEFORE UPDATE OR DELETE ON audit_env_events FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
 END IF;
END $$;
`

// SignKeyIDSchema adds sign_key_id to both unified partitioned audit tables so
// rotated HMAC signing keys verify both historical and newly signed records by key ID (P4-18, Migration v127).
const SignKeyIDSchema = `
ALTER TABLE audit_platform_logs ADD COLUMN IF NOT EXISTS sign_key_id text NOT NULL DEFAULT '';
ALTER TABLE audit_env_events ADD COLUMN IF NOT EXISTS sign_key_id text NOT NULL DEFAULT '';
`

// DBExec is satisfied by both *sql.DB and *sql.Tx.
type DBExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// RequestMeta carries ambient HTTP request context into audit records.
type RequestMeta struct {
	SourceIP  string
	RequestID string
	ActorType string
	ActorName string
}

type requestMetaKey struct{}

// WithRequestMeta attaches request metadata to ctx for downstream audit writes.
func WithRequestMeta(ctx context.Context, meta RequestMeta) context.Context {
	return context.WithValue(ctx, requestMetaKey{}, meta)
}

// RequestMetaFromContext extracts ambient request metadata if present.
func RequestMetaFromContext(ctx context.Context) RequestMeta {
	if ctx == nil {
		return RequestMeta{}
	}
	if m, ok := ctx.Value(requestMetaKey{}).(RequestMeta); ok {
		return m
	}
	return RequestMeta{}
}

func randomRequestID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "req_" + hex.EncodeToString(b[:])
}

func clientIPFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return host
}

// RequestContextMiddleware attaches source IP and request ID to every HTTP request context.
func RequestContextMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if reqID == "" || len(reqID) > 128 {
			reqID = randomRequestID()
		}
		w.Header().Set("X-Request-Id", reqID)
		meta := RequestMeta{
			SourceIP:  clientIPFromRequest(r),
			RequestID: reqID,
		}
		next.ServeHTTP(w, r.WithContext(WithRequestMeta(r.Context(), meta)))
	})
}

// Event describes a single unified platform or environment audit record.
type Event struct {
	OccurredAt   time.Time      `json:"occurredAt"`
	ProjectID    string         `json:"projectId,omitempty"`
	ActorType    string         `json:"actorType"`
	ActorID      string         `json:"actorId"`
	ActorName    string         `json:"actorName"`
	Action       string         `json:"action"`
	ResourceType string         `json:"resourceType"`
	ResourceID   string         `json:"resourceId"`
	Outcome      string         `json:"outcome"`
	SourceIP     string         `json:"sourceIp"`
	RequestID    string         `json:"requestId"`
	Detail       map[string]any `json:"detail,omitempty"`
	LegacyRef    string         `json:"-"`
}

const (
	VerifyStatusVerified = "verified"
	VerifyStatusUnsigned = "unsigned"
	VerifyStatusInvalid  = "invalid"
)

// UnifiedAuditEntry is the JSON output returned by unified audit search APIs.
type UnifiedAuditEntry struct {
	ID                 int64          `json:"id"`
	ProjectID          string         `json:"projectId,omitempty"`
	OccurredAt         time.Time      `json:"occurredAt"`
	ActorType          string         `json:"actorType"`
	ActorID            string         `json:"actorId"`
	ActorName          string         `json:"actorName"`
	Action             string         `json:"action"`
	ResourceType       string         `json:"resourceType"`
	ResourceID         string         `json:"resourceId"`
	Outcome            string         `json:"outcome"`
	SourceIP           string         `json:"sourceIp"`
	RequestID          string         `json:"requestId"`
	Detail             map[string]any `json:"detail,omitempty"`
	Signature          string         `json:"signature"`
	SignAlgorithm      string         `json:"signAlgorithm"`
	SignKeyID          string         `json:"signKeyId,omitempty"`
	Verified           bool           `json:"verified"`
	VerificationStatus string         `json:"verificationStatus"`
}

func normalizeActorType(actorType, actorID string) string {
	switch strings.ToLower(strings.TrimSpace(actorType)) {
	case "user", "service_account", "system", "node":
		return strings.ToLower(strings.TrimSpace(actorType))
	}
	id := strings.TrimSpace(actorID)
	switch {
	case strings.HasPrefix(id, "sa_"), strings.HasPrefix(id, "service_account:"):
		return "service_account"
	case id == "", id == "system", id == "scheduler", id == "system-migration", id == "installation":
		return "system"
	case strings.HasPrefix(id, "node:"):
		return "node"
	default:
		return "user"
	}
}

func normalizeOutcome(outcome string) string {
	switch strings.ToLower(strings.TrimSpace(outcome)) {
	case "failure", "fail", "error":
		return "failure"
	case "denied", "forbidden", "rejected":
		return "denied"
	default:
		return "success"
	}
}

// InferResourceType derives a normalized domain resource type from an audit action string.
func InferResourceType(action string) string {
	a := strings.ToLower(strings.TrimSpace(action))
	switch {
	case strings.HasPrefix(a, "auth."), strings.HasPrefix(a, "session."):
		return "auth"
	case strings.HasPrefix(a, "account."):
		return "user"
	case strings.HasPrefix(a, "iam.token."):
		return "token"
	case strings.HasPrefix(a, "iam.service_account."):
		return "service_account"
	case strings.HasPrefix(a, "iam.role."), strings.HasPrefix(a, "system.role."):
		return "role"
	case strings.HasPrefix(a, "iam.group."), strings.HasPrefix(a, "system.group."):
		return "group"
	case strings.HasPrefix(a, "iam.binding."):
		return "binding"
	case strings.HasPrefix(a, "iam.policy."):
		return "policy"
	case strings.HasPrefix(a, "iam.sso."), strings.HasPrefix(a, "system.sso."):
		return "sso"
	case strings.HasPrefix(a, "system.auth."):
		return "auth"
	case strings.HasPrefix(a, "iam."):
		return "iam"
	case strings.HasPrefix(a, "system.environment."), a == "environment.create", a == "environment.update", a == "environment.delete":
		return "environment"
	case strings.HasPrefix(a, "system.menu."), strings.HasPrefix(a, "legacy.system.menu."):
		return "menu"
	case strings.HasPrefix(a, "system.integration."):
		return "integration"
	case strings.HasPrefix(a, "system.dictionary."):
		return "dictionary"
	case strings.HasPrefix(a, "system.config."), strings.HasPrefix(a, "legacy.config."), strings.HasPrefix(a, "config."):
		return "config"
	case strings.HasPrefix(a, "upgrade."), strings.HasPrefix(a, "platform."):
		return "upgrade"
	case strings.HasPrefix(a, "cmdb."), strings.HasPrefix(a, "legacy.cmdb."), strings.HasPrefix(a, "inventory."), strings.HasPrefix(a, "asset."), strings.HasPrefix(a, "group."), strings.HasPrefix(a, "model."):
		return "cmdb"
	case strings.HasPrefix(a, "software."), strings.HasPrefix(a, "file."):
		return "software"
	case strings.HasPrefix(a, "release."), strings.HasPrefix(a, "artifact."):
		return "release"
	case strings.HasPrefix(a, "change."):
		return "change"
	case strings.HasPrefix(a, "flow."), strings.HasPrefix(a, "schedule."):
		return "flow"
	case strings.HasPrefix(a, "approval."), strings.HasPrefix(a, "risk."), strings.HasPrefix(a, "request."):
		return "approval"
	case strings.HasPrefix(a, "deploy."), strings.HasPrefix(a, "appmodel"), strings.HasPrefix(a, "component."), strings.HasPrefix(a, "stack."):
		return "deploy"
	case strings.HasPrefix(a, "delivery."), strings.HasPrefix(a, "engineering."):
		return "delivery"
	case strings.HasPrefix(a, "node."), strings.HasPrefix(a, "salt."), strings.HasPrefix(a, "legacy.salt."):
		return "node"
	case strings.HasPrefix(a, "ops."), strings.HasPrefix(a, "foundation."):
		return "ops"
	case strings.HasPrefix(a, "gateway."), strings.HasPrefix(a, "legacy.runtime."):
		return "gateway"
	case strings.HasPrefix(a, "observe."), strings.HasPrefix(a, "check."), strings.HasPrefix(a, "incident."):
		return "observe"
	default:
		if idx := strings.IndexByte(a, '.'); idx > 0 {
			return a[:idx]
		}
		return "general"
	}
}

// IsPlatformAction identifies events belonging in audit_platform_logs (方案 6.3, 7.6).
func IsPlatformAction(action string) bool {
	a := strings.ToLower(strings.TrimSpace(action))
	switch a {
	case "environment.create", "environment.update", "environment.delete", "environment.archive":
		return true
	}
	for _, prefix := range []string{
		"auth.", "account.", "credential.", "session.",
		"iam.role.", "iam.group.", "iam.service_account.", "iam.token.", "iam.sso.", "iam.mfa.", "iam.auth.",
		"system.role.", "system.group.", "system.sso.", "system.auth.",
		"system.environment.", "system.user.", "system.menu.", "legacy.system.menu.", "system.integration.", "system.settings.",
		"audit.partition.", "admin.", "upgrade.", "platform.", "oplog.",
	} {
		if strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}

// CanonicalAuditPayload builds the deterministic string signed for tamper-evidence.
func CanonicalAuditPayload(scope, projectID string, occurredAt time.Time, actorType, actorID, action, resourceType, resourceID, outcome, sourceIP, requestID string, detailJSON []byte) string {
	type canonical struct {
		Scope        string          `json:"scope"`
		ProjectID    string          `json:"projectId,omitempty"`
		OccurredAt   string          `json:"occurredAt"`
		ActorType    string          `json:"actorType"`
		ActorID      string          `json:"actorId"`
		Action       string          `json:"action"`
		ResourceType string          `json:"resourceType"`
		ResourceID   string          `json:"resourceId"`
		Outcome      string          `json:"outcome"`
		SourceIP     string          `json:"sourceIp"`
		RequestID    string          `json:"requestId"`
		Detail       json.RawMessage `json:"detail"`
	}
	if len(detailJSON) == 0 {
		detailJSON = []byte("{}")
	}
	b, _ := json.Marshal(canonical{
		Scope:        scope,
		ProjectID:    projectID,
		OccurredAt:   occurredAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano),
		ActorType:    actorType,
		ActorID:      actorID,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		Outcome:      outcome,
		SourceIP:     sourceIP,
		RequestID:    requestID,
		Detail:       detailJSON,
	})
	return string(b)
}

func activeSigner() *AuditSigner {
	activeAuditSignerMu.RLock()
	signer := activeAuditSignerMu.signer
	activeAuditSignerMu.RUnlock()
	return signer
}

// SignCanonical signs a canonical audit payload using the active HMAC signer (HmacSHA256 or HmacSM3),
// falling back to a deterministic SHA-256 content digest when no HMAC key is configured.
func SignCanonical(payload string) (signature, algorithm string) {
	sig, alg, _ := SignCanonicalWithKeyID(payload)
	return sig, alg
}

// SignCanonicalWithKeyID signs a canonical audit payload and returns the signature,
// algorithm, and active signing key ID (blank for unkeyed SHA-256 digests).
func SignCanonicalWithKeyID(payload string) (signature, algorithm, keyID string) {
	if signer := activeSigner(); signer != nil {
		return signer.Sign(payload), signer.Algorithm(), signer.ActiveKeyID()
	}
	sum := sha256.Sum256([]byte(payload))
	return strings.ToUpper(hex.EncodeToString(sum[:])), "SHA256", ""
}

// VerifyEntryStatus classifies an audit entry's signature verification result:
//   - "verified": signed with an active or retained historical HMAC key (HmacSHA256 / HmacSM3) and verified cleanly.
//   - "unsigned": written without an HMAC key (SHA256 content digest or blank algorithm);
//     never reported as verified even when the plain SHA-256 digest matches.
//   - "invalid": HMAC signature missing, wrong key/algorithm, or tampered fields.
func VerifyEntryStatus(scope string, e UnifiedAuditEntry) string {
	return VerifyEntryStatusWithSigner(scope, e, activeSigner())
}

// VerifyEntryStatusWithSigner classifies an audit entry using an explicit signer.
func VerifyEntryStatusWithSigner(scope string, e UnifiedAuditEntry, signer *AuditSigner) string {
	detailRaw, _ := json.Marshal(e.Detail)
	if len(e.Detail) == 0 {
		detailRaw = []byte("{}")
	}
	canonical := CanonicalAuditPayload(scope, e.ProjectID, e.OccurredAt, e.ActorType, e.ActorID,
		e.Action, e.ResourceType, e.ResourceID, e.Outcome, e.SourceIP, e.RequestID, detailRaw)
	alg := strings.TrimSpace(e.SignAlgorithm)
	sig := strings.ToUpper(strings.TrimSpace(e.Signature))
	switch alg {
	case "HmacSHA256", "HmacSM3":
		if sig == "" || signer == nil {
			return VerifyStatusInvalid
		}
		if signer.VerifyWithKeyID(canonical, alg, e.SignKeyID, sig) {
			return VerifyStatusVerified
		}
		return VerifyStatusInvalid
	case "SHA256", "":
		// Unkeyed SHA-256 digests are NOT cryptographic signatures and must never
		// pass verification (especially once HMAC signing is enabled).
		return VerifyStatusUnsigned
	default:
		return VerifyStatusInvalid
	}
}

// VerifyEntry reports whether an audit entry carries a valid HMAC cryptographic signature.
func VerifyEntry(scope string, e UnifiedAuditEntry) bool {
	return VerifyEntryStatus(scope, e) == VerifyStatusVerified
}

func prepareEvent(ctx context.Context, scope string, ev Event) (Event, []byte, string, string, string) {
	meta := RequestMetaFromContext(ctx)
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now().UTC().Truncate(time.Microsecond)
	} else {
		ev.OccurredAt = ev.OccurredAt.UTC().Truncate(time.Microsecond)
	}
	if ev.SourceIP == "" {
		ev.SourceIP = meta.SourceIP
	}
	if ev.RequestID == "" {
		ev.RequestID = meta.RequestID
	}
	ctxSubjectType := store.SubjectTypeFromContext(ctx)
	if ev.ActorType == "" {
		if ctxSubjectType == store.SubjectTypeServiceAccount {
			ev.ActorType = "service_account"
		} else if meta.ActorType != "" {
			ev.ActorType = meta.ActorType
		} else if ctxSubjectType != "" {
			ev.ActorType = "user"
		}
	}
	ev.ActorType = normalizeActorType(ev.ActorType, ev.ActorID)
	if ev.ActorName == "" {
		ev.ActorName = meta.ActorName
	}
	if ev.ActorName == "" {
		ev.ActorName = ev.ActorID
	}
	if ev.ResourceType == "" {
		ev.ResourceType = InferResourceType(ev.Action)
	}
	ev.Outcome = normalizeOutcome(ev.Outcome)
	if len(ev.Detail) == 0 {
		ev.Detail = map[string]any{}
	} else {
		// Normalize arbitrary Go structs/typed slices into generic JSON maps/slices
		// before redaction and signing so canonical JSON matches jsonb read-back deterministically.
		if raw, merr := json.Marshal(ev.Detail); merr == nil {
			var generic map[string]any
			if uerr := json.Unmarshal(raw, &generic); uerr == nil && generic != nil {
				ev.Detail = generic
			}
		}
		sanitized := redactSensitiveJSONValue(ev.Detail)
		if m, ok := sanitized.(map[string]any); ok {
			ev.Detail = m
		}
	}
	if ctxSubjectType == store.SubjectTypePersonalToken {
		if _, exists := ev.Detail["authSubjectType"]; !exists {
			ev.Detail["authSubjectType"] = store.SubjectTypePersonalToken
		}
	}
	detailRaw, err := json.Marshal(ev.Detail)
	if err != nil || len(detailRaw) == 0 {
		detailRaw = []byte("{}")
	}
	canonical := CanonicalAuditPayload(scope, ev.ProjectID, ev.OccurredAt, ev.ActorType, ev.ActorID,
		ev.Action, ev.ResourceType, ev.ResourceID, ev.Outcome, ev.SourceIP, ev.RequestID, detailRaw)
	sig, alg, keyID := SignCanonicalWithKeyID(canonical)
	return ev, detailRaw, sig, alg, keyID
}

func auditTableExists(ctx context.Context, db DBExec, table string) bool {
	if db == nil {
		return false
	}
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// RecordPlatform writes a signed event to audit_platform_logs.
// Unlike the previous silent-skip behavior, if audit_platform_logs is missing the INSERT
// returns an explicit database error. Live writes in the pre-created partition window perform
// zero catalog lookups (partition status is cached once at startup by InitAuditStorage).
func RecordPlatform(ctx context.Context, db DBExec, ev Event) error {
	if db == nil {
		return nil
	}
	ev.ProjectID = ""
	ev, detailRaw, sig, alg, keyID := prepareEvent(ctx, "platform", ev)
	if !withinPrecreatedMonthWindow(ev.OccurredAt, time.Now().UTC()) {
		if err := EnsureAuditMonthPartition(ctx, db, "audit_platform_logs", ev.OccurredAt); err != nil {
			return err
		}
	}
	conflictClause := ""
	if ev.LegacyRef != "" {
		if isAuditTablePartitioned("audit_platform_logs") {
			conflictClause = ` ON CONFLICT (legacy_ref, occurred_at) WHERE legacy_ref <> '' DO NOTHING`
		} else {
			conflictClause = ` ON CONFLICT (legacy_ref) WHERE legacy_ref <> '' DO NOTHING`
		}
	}
	var err error
	if auditSignKeyIDColumnPresent.Load() {
		_, err = db.ExecContext(ctx, `INSERT INTO audit_platform_logs(
 occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id,
 outcome, source_ip, request_id, detail, signature, sign_algorithm, sign_key_id, legacy_ref
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb,$12,$13,$14,$15)`+conflictClause,
			ev.OccurredAt, ev.ActorType, ev.ActorID, ev.ActorName, ev.Action, ev.ResourceType, ev.ResourceID,
			ev.Outcome, ev.SourceIP, ev.RequestID, string(detailRaw), sig, alg, keyID, ev.LegacyRef)
	} else {
		_, err = db.ExecContext(ctx, `INSERT INTO audit_platform_logs(
 occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id,
 outcome, source_ip, request_id, detail, signature, sign_algorithm, legacy_ref
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb,$12,$13,$14)`+conflictClause,
			ev.OccurredAt, ev.ActorType, ev.ActorID, ev.ActorName, ev.Action, ev.ResourceType, ev.ResourceID,
			ev.Outcome, ev.SourceIP, ev.RequestID, string(detailRaw), sig, alg, ev.LegacyRef)
	}
	if err == nil {
		if signer := activeSigner(); signer != nil {
			log.Printf("security_audit %s", signer.FormatSignedAuditRecord(ev.OccurredAt, "platform", ev.ActorID, ev.Action, ev.ResourceID))
		}
	}
	return err
}

// RecordEnv writes a signed event to audit_env_events (or routes platform-only actions to audit_platform_logs).
// Missing audit tables return an error instead of silently skipping.
func RecordEnv(ctx context.Context, db DBExec, ev Event) error {
	if db == nil {
		return nil
	}
	if ev.ProjectID == "" || IsPlatformAction(ev.Action) {
		if ev.ProjectID != "" {
			if ev.Detail == nil {
				ev.Detail = map[string]any{}
			}
			if _, ok := ev.Detail["projectId"]; !ok {
				ev.Detail["projectId"] = ev.ProjectID
			}
		}
		return RecordPlatform(ctx, db, ev)
	}
	ev, detailRaw, sig, alg, keyID := prepareEvent(ctx, "environment", ev)
	if !withinPrecreatedMonthWindow(ev.OccurredAt, time.Now().UTC()) {
		if err := EnsureAuditMonthPartition(ctx, db, "audit_env_events", ev.OccurredAt); err != nil {
			return err
		}
	}
	conflictClause := ""
	if ev.LegacyRef != "" {
		if isAuditTablePartitioned("audit_env_events") {
			conflictClause = ` ON CONFLICT (project_id, legacy_ref, occurred_at) WHERE legacy_ref <> '' DO NOTHING`
		} else {
			conflictClause = ` ON CONFLICT (project_id, legacy_ref) WHERE legacy_ref <> '' DO NOTHING`
		}
	}
	var err error
	if auditSignKeyIDColumnPresent.Load() {
		_, err = db.ExecContext(ctx, `INSERT INTO audit_env_events(
 project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id,
 outcome, source_ip, request_id, detail, signature, sign_algorithm, sign_key_id, legacy_ref
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14,$15,$16)`+conflictClause,
			ev.ProjectID, ev.OccurredAt, ev.ActorType, ev.ActorID, ev.ActorName, ev.Action, ev.ResourceType, ev.ResourceID,
			ev.Outcome, ev.SourceIP, ev.RequestID, string(detailRaw), sig, alg, keyID, ev.LegacyRef)
	} else {
		_, err = db.ExecContext(ctx, `INSERT INTO audit_env_events(
 project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id,
 outcome, source_ip, request_id, detail, signature, sign_algorithm, legacy_ref
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14,$15)`+conflictClause,
			ev.ProjectID, ev.OccurredAt, ev.ActorType, ev.ActorID, ev.ActorName, ev.Action, ev.ResourceType, ev.ResourceID,
			ev.Outcome, ev.SourceIP, ev.RequestID, string(detailRaw), sig, alg, ev.LegacyRef)
	}
	if err == nil {
		if signer := activeSigner(); signer != nil {
			log.Printf("security_audit %s", signer.FormatSignedAuditRecord(ev.OccurredAt, ev.ProjectID, ev.ActorID, ev.Action, ev.ResourceID))
		}
	}
	return err
}

// RecordEnvSimple records a business write in the unified signed audit_env_events
// (or audit_platform_logs for platform actions). Legacy audit_events dual-write was removed in P4-12.
func RecordEnvSimple(ctx context.Context, db DBExec, projectID, actorID, action, target string) error {
	if db == nil {
		return nil
	}
	return RecordEnv(ctx, db, Event{
		ProjectID:    projectID,
		ActorID:      actorID,
		Action:       action,
		ResourceType: InferResourceType(action),
		ResourceID:   target,
		Outcome:      "success",
	})
}

// RecordAccountEventDB writes a platform account/auth/session event using either *sql.DB or *sql.Tx.
// Legacy account_events dual-write was removed in P4-12.
func RecordAccountEventDB(ctx context.Context, db DBExec, actor, subject, action string) error {
	if db == nil {
		return nil
	}
	return RecordPlatform(ctx, db, Event{
		ActorID:      actor,
		Action:       action,
		ResourceType: InferResourceType(action),
		ResourceID:   subject,
		Outcome:      "success",
	})
}

func formatLegacyRef(kind string, id any) string {
	return fmt.Sprintf("%s:%v", kind, id)
}
