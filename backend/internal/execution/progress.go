package execution

import (
	"math"
	"time"
)

// The dispatcher and the scheduler must agree on the first open batch.
// An unresolved result neither consumes a dispatch slot nor counts as a
// failure, but the next batch cannot start until its outcome is known.
type stepProgress struct {
	batch, pendingBatch, retryBatch         int
	retryAt                                 time.Time
	running, failed, unconfirmed, manual    int
	succeeded, warnings, skipped, cancelled int
	stopQueue                               bool
}

func (st *Step) progress(now time.Time) stepProgress {
	p := stepProgress{batch: math.MaxInt, pendingBatch: math.MaxInt, retryBatch: math.MaxInt}
	for i := range st.Targets {
		t := &st.Targets[i]
		switch t.Status {
		case StatusRunning:
			p.running++
		case StatusPending:
			p.pendingBatch = min(p.pendingBatch, t.BatchIndex)
		case StatusFailed:
			if !t.hasAttemptsLeft() {
				p.failed++
				continue
			}
			retry := now
			if t.NextRetryAt != nil {
				retry = *t.NextRetryAt
			}
			if t.BatchIndex < p.retryBatch || (t.BatchIndex == p.retryBatch && retry.Before(p.retryAt)) {
				p.retryBatch, p.retryAt = t.BatchIndex, retry
			}
		case StatusUnconfirmed:
			p.unconfirmed++
		case StatusManualIntervention:
			p.manual++
		case StatusSucceeded:
			p.succeeded++
			continue
		case StatusSucceededWithWarnings:
			p.warnings++
			continue
		case StatusSkipped:
			p.skipped++
			continue
		case StatusCancelled:
			p.cancelled++
			continue
		default:
			continue
		}
		p.batch = min(p.batch, t.BatchIndex)
	}
	p.stopQueue = st.Policy.EffectiveCancelOthers() && st.Policy.exceedsFailureTolerance(p.failed, len(st.Targets))
	return p
}

// Only work that is actually eligible should bring a scheduled retry
// forward. The queue still needs closing promptly on strict failure.
func (p stepProgress) nextWork(st *Step, now time.Time) (time.Time, bool) {
	queued := p.pendingBatch != math.MaxInt || p.retryBatch != math.MaxInt
	if p.running > 0 || (p.stopQueue && queued) {
		return now, true
	}
	if !queued {
		return time.Time{}, false
	}
	if p.pendingBatch == p.batch {
		if st.Policy.StartAfterSeconds > 0 && st.StartedAt != nil {
			readyAt := st.StartedAt.Add(time.Duration(st.Policy.StartAfterSeconds) * time.Second)
			if now.Before(readyAt) {
				return readyAt, true
			}
		}
		return now, true
	}
	return p.retryAt, p.retryBatch == p.batch
}

func (p stepProgress) finalStatus(st *Step, expired bool) string {
	total := len(st.Targets)
	if p.failed == 0 && p.cancelled == 0 {
		if p.warnings > 0 {
			return StatusSucceededWithWarnings
		}
		if p.succeeded == 0 && p.skipped == total {
			return StatusSkipped
		}
		return StatusSucceeded
	}
	// Failure tolerance does not cover undispatched work past the deadline.
	if p.failed > 0 {
		mayContinue := !st.Policy.exceedsFailureTolerance(p.failed, total) || st.Policy.EffectiveOnFailure() == OnFailureContinue
		if mayContinue && !(p.cancelled > 0 && expired) {
			return StatusSucceededWithWarnings
		}
		return StatusFailed
	}
	return StatusCancelled
}
