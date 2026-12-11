package app

import (
	"context"
	"hiops/internal/delivery/kitting"
)

func (s *Server) processPackageWork(ctx context.Context) (bool, error) {
	expired, err := s.ExpireBasicJobs(ctx)
	if err != nil {
		return false, err
	}
	packages, err := kitting.ProcessPackageWork(ctx, s.DB, s.EnvironmentService().RegistryDeliveryOptions())
	if err != nil {
		return false, err
	}
	return expired || packages, nil
}
