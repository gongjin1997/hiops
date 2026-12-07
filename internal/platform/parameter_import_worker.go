package platform

import (
	"context"
	"database/sql"

	"liveops/internal/legacydelivery"
)

func (s *Server) processParameterImports(ctx context.Context) (bool, error) {
	opts := s.options.Delivery
	opts.ParameterImport = s.parameterImportScope()
	return legacydelivery.ProcessParameterImport(ctx, s.DB, opts)
}

func (s *Server) parameterImportScope() legacydelivery.ParameterImportScope {
	return legacydelivery.ParameterImportScope{
		Environment: s.legacyProject(), Application: s.legacyAppID(), Authorize: s.authorizeParameterImport,
	}
}

func (s *Server) authorizeParameterImport(ctx context.Context, tx *sql.Tx, actor string, stable bool) (bool, error) {
	return s.authorizeDeploymentAction(ctx, tx, actor, legacydelivery.ServiceParameterImportPath, stable)
}
