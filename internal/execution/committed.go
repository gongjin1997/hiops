package execution

import (
	"context"
	"log"
)

// AdvanceCommitted opportunistically starts work after a successful commit.
// The caller always has an acknowledgement even if the optional refresh
// fails. Only runnable states need a kick. In particular, a scoped manual
// resolution must not immediately probe other unconfirmed targets.
func (s *Service) AdvanceCommitted(ctx context.Context, committed Run) Run {
	if ctx.Err() != nil || committed.Status != StatusPending && committed.Status != StatusRunning {
		return committed
	}
	if _, err := s.AdvanceRun(ctx, committed.ID); err != nil && ctx.Err() == nil {
		log.Printf("execution advance run=%s (type=%T)", committed.ID, err)
	}
	if ctx.Err() != nil {
		return committed
	}
	// Even a failed advance can have committed an earlier phase.
	fresh, err := s.GetRun(ctx, committed.EnvID, committed.ID)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("execution refresh run=%s (type=%T)", committed.ID, err)
		}
		return committed
	}
	if !sameRunOrigin(committed, fresh) {
		log.Printf("execution refresh origin changed run=%s", committed.ID)
		return committed
	}
	return fresh
}

func sameRunOrigin(a, b Run) bool {
	return a.ID == b.ID && a.EnvID == b.EnvID && a.Kind == b.Kind && a.SourceRef == b.SourceRef &&
		a.ParentRunID == b.ParentRunID && a.ServiceName == b.ServiceName && a.Actor == b.Actor && a.ActorType == b.ActorType
}
