package group

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

// Reconcile historical imports and interrupted transitions using owned jobs
// already committed by the job runner. Reconciliation only reads receipts.
func (s Service) ReconcileGroupOutcome(ctx context.Context, app, id string) error {
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run, err := contract.FindDocument(ctx, tx, contract.ModelGroupJobFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if contract.TerminalJob(run.String("status")) || run.String("stopScope") == "scheduler" {
		return nil
	}
	members := run.Objects("groupMembers")
	if len(members) == 0 {
		return nil
	}
	now := time.Now().Format(contract.TimeFormat)
	changed, allVerified := false, true
	seen := make(map[string]bool, len(members))
	for _, member := range members {
		job, err := resolveRunMember(ctx, tx, app, run, member)
		var invalid contract.ModelError
		if errors.As(err, &invalid) {
			allVerified = false
			continue
		}
		if err != nil {
			return err
		}
		jobID := job.String("jobId")
		if seen[jobID] || !contract.TerminalJob(job.String("status")) || job.String("stopScope") == "scheduler" {
			allVerified = false
			continue
		}
		seen[jobID] = true
		resolved, err := runconfig.FindRunForMember(ctx, tx, app, job)
		if err != nil {
			return err
		}
		if resolved == nil || resolved.String("id") != id {
			allVerified = false
			continue
		}
		memberStatus := member.String("status")
		if contract.TerminalJob(memberStatus) {
			// A terminal snapshot counts only when the owned job confirms it.
			memberName, jobName := member.String("jobName"), job.String("jobName")
			if !strings.EqualFold(memberStatus, job.String("status")) ||
				memberName != "" && jobName != "" && memberName != jobName {
				allVerified = false
			}
		} else if runconfig.MergeGroupMemberReceipt(run, job, now) {
			changed = true
		} else {
			allVerified = false
		}
	}
	if allVerified {
		runconfig.ReduceGroupOutcome(run, now)
	} else if !changed {
		return nil
	} else {
		run["status"] = "running"
		delete(run, "endTime")
		delete(run, "endDate")
	}
	if err := contract.SaveDocument(ctx, tx, contract.ModelGroupJobFamily, id, run); err != nil {
		return err
	}
	return tx.Commit()
}
