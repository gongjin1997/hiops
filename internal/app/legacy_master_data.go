package app

import (
	"context"
	"hiops/internal/delivery"
)

func (s *Server) processPackageWork(ctx context.Context) (bool, error) {
	expired, err := s.expireBasicJob(ctx)
	if err != nil {
		return false, err
	}
	packages, err := delivery.ProcessPackageWork(ctx, s.DB, s.registryDeliveryOptions())
	if err != nil {
		return false, err
	}
	return expired || packages, nil
}
