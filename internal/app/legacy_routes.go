package app

import (
	auditpkg "hiops/internal/audit"
	"log"
	"net/http"
)

func (s *Server) recordLegacyAudit(r *http.Request, operation, target string) {
	if err := auditpkg.RecordEnvSimple(r.Context(), s.DB, s.LegacyProject(), r.Header.Get("userid"), operation, target); err != nil {
		log.Printf("hiops audit: %v", err)
	}
}
