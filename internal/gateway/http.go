// Package legacyruntime implements the ops-runtime configuration, routing directory, and monitoring.
package gateway

import (
	"hiops/internal/httpx"
	"net/http"
	"time"
)

const Prefix = httpx.LegacyPrefix + "/runtime/limitconfig"

type Options struct {
	// Now uses the legacy service JVM clock and local timezone by default.
	Now func() time.Time
	// AuditExport can send successful downloads to the platform audit sink.
	AuditExport func(*http.Request, int)
	// AuditManage receives the released controller audit operation and application status.
	AuditManage func(*http.Request, string, int)
}
