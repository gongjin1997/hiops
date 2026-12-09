package software

import (
	"context"
	"database/sql"
	"sync"
)

// AuditExec is satisfied by both *sql.DB and *sql.Tx.
type AuditExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// AuditRecorder persists unified signed audit entries for software repository and release record writes.
type AuditRecorder func(ctx context.Context, db AuditExec, project, actor, action, resourceType, resourceID, legacyRef string, detail map[string]any) error

var (
	auditRecorderMu sync.RWMutex
	auditRecorder   AuditRecorder
)

// SetAuditRecorder registers the platform audit sink without introducing a circular package dependency.
func SetAuditRecorder(fn AuditRecorder) {
	auditRecorderMu.Lock()
	auditRecorder = fn
	auditRecorderMu.Unlock()
}

func recordSoftwareAudit(ctx context.Context, db AuditExec, project, actor, action, resourceType, resourceID, legacyRef string, detail map[string]any) error {
	if project == "" {
		return nil
	}
	auditRecorderMu.RLock()
	fn := auditRecorder
	auditRecorderMu.RUnlock()
	if fn != nil {
		return fn(ctx, db, project, actor, action, resourceType, resourceID, legacyRef, detail)
	}
	return nil
}
