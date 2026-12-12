package approval

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/httpx"
)

// Service holds dependencies for approval webhook delivery workers retained until Z8 table removal.
type Service struct {
	DB                *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyProject     string
	LegacyAPIV1Prefix string
	CredentialKey     string
	WebhookHTTP       *WebhookHTTPConfig
	SecureCookie      bool
	ActorAuth         func(http.ResponseWriter, *http.Request) (httpx.Actor, bool)
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	BusinessEnv       func(*http.Request, string) (string, error)
	LockLocalSession  func(*http.Request, *sql.Tx, string, bool) (string, bool, error)
	DecideCheckpoint  func(ctx context.Context, tx *sql.Tx, project, runID, stepKey, actorID, action, reason string) (string, string, error)
}

const (
	LegacyRiskAPI          = httpx.LegacyPrefix + "/system/api/" + httpx.LegacyRiskAPISegment
	RiskClearInstallation  = "platform.installation.clear"
	RiskSendFile           = "basicom.sendfile"
	RiskPushFile           = "basicom.pushfile"
	RiskRunScript          = "basicom.runscript"
	RiskLegacyFileMethod   = httpx.LegacyRiskFileMethod
	RiskLegacyScriptMethod = httpx.LegacyRiskScriptMethod
)
