package deploy

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"strings"
	"time"
)

func findRunForMember(ctx context.Context, tx *sql.Tx, app string, job document) (document, error) {
	group := job.string("groupId")
	if group == "" || job.string("parentId") != "" {
		return nil, nil
	}
	// Native runs link by id. Historical deployments link by the group's jobName.
	var id string
	var raw []byte
	err := tx.QueryRowContext(ctx, `WITH candidates AS (
 SELECT id,payload,id=$3 AS exact FROM `+store.LegacyTablePrefix+`deployment_doc
 WHERE family=$1 AND payload->>'appId'=$2 AND (id=$3 OR payload->>'jobName'=$3)
 AND EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(payload->'groupMembers')='array'
   THEN payload->'groupMembers' ELSE '[]'::jsonb END) AS member
  WHERE member->>'jobId'=$4 OR (coalesce(member->>'jobId','')='' AND $5<>'' AND member->>'jobName'=$5))
), resolved AS (
 SELECT id,payload,exact,count(*) OVER () AS matches FROM candidates
)
SELECT id,payload FROM resolved WHERE exact OR matches=1 ORDER BY exact DESC LIMIT 1`,
		modelGroupJobFamily, app, group, job.string("jobId"), job.string("jobName")).Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	run, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	run["id"] = id
	return run, nil
}

func updateRunFromMember(ctx context.Context, tx *sql.Tx, app string, job document, now string) (document, error) {
	if !terminalJob(job.string("status")) || job.string("stopScope") == "scheduler" {
		return nil, nil
	}
	run, err := findRunForMember(ctx, tx, app, job)
	if err != nil || run == nil || terminalJob(run.string("status")) {
		return run, err
	}
	if mergeGroupMemberReceipt(run, job, now) {
		reduceGroupOutcome(run, now)
		return run, saveDocument(ctx, tx, modelGroupJobFamily, run.string("id"), run)
	}
	return run, nil
}

func mergeGroupMemberReceipt(run, job document, now string) bool {
	var target document
	for _, member := range run.objects("groupMembers") {
		if member.string("jobId") != job.string("jobId") && (member.string("jobId") != "" ||
			job.string("jobName") == "" || member.string("jobName") != job.string("jobName")) {
			continue
		}
		if target != nil || member.string("amId") != "" && member.string("amId") != job.string("amId") {
			return false
		}
		target = member
	}
	if target == nil || terminalJob(target.string("status")) {
		return false
	}
	stamp := fieldAlias(job, "endDate", "endTime")
	if stamp == "" {
		stamp = now
	}
	target["jobId"], target["status"], target["endTime"] = job["jobId"], job["status"], stamp
	return true
}

func reduceGroupOutcome(run document, now string) {
	result := "success"
	for _, member := range run.objects("groupMembers") {
		switch strings.ToLower(member.string("status")) {
		case "fail", "timeout":
			result = "fail"
		case "stop":
			if result == "success" {
				result = "stop"
			}
		case "success":
		default:
			run["status"] = "running"
			delete(run, "endTime")
			delete(run, "endDate")
			return
		}
	}
	run["status"], run["endDate"], run["endTime"] = result, now, now
}

// Reconcile historical imports and interrupted transitions using owned jobs
// already committed by the job runner. Reconciliation only reads receipts.
func (s service) reconcileGroupOutcome(ctx context.Context, app, id string) error {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run, err := findDocument(ctx, tx, modelGroupJobFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if terminalJob(run.string("status")) || run.string("stopScope") == "scheduler" {
		return nil
	}
	members := run.objects("groupMembers")
	if len(members) == 0 {
		return nil
	}
	now := time.Now().Format(timeFormat)
	changed, allVerified := false, true
	seen := make(map[string]bool, len(members))
	for _, member := range members {
		job, err := resolveRunMember(ctx, tx, app, run, member)
		var invalid modelError
		if errors.As(err, &invalid) {
			allVerified = false
			continue
		}
		if err != nil {
			return err
		}
		jobID := job.string("jobId")
		if seen[jobID] || !terminalJob(job.string("status")) || job.string("stopScope") == "scheduler" {
			allVerified = false
			continue
		}
		seen[jobID] = true
		resolved, err := findRunForMember(ctx, tx, app, job)
		if err != nil {
			return err
		}
		if resolved == nil || resolved.string("id") != id {
			allVerified = false
			continue
		}
		memberStatus := member.string("status")
		if terminalJob(memberStatus) {
			// A terminal snapshot counts only when the owned job confirms it.
			memberName, jobName := member.string("jobName"), job.string("jobName")
			if !strings.EqualFold(memberStatus, job.string("status")) ||
				memberName != "" && jobName != "" && memberName != jobName {
				allVerified = false
			}
		} else if mergeGroupMemberReceipt(run, job, now) {
			changed = true
		} else {
			allVerified = false
		}
	}
	if allVerified {
		reduceGroupOutcome(run, now)
	} else if !changed {
		return nil
	} else {
		run["status"] = "running"
		delete(run, "endTime")
		delete(run, "endDate")
	}
	if err := saveDocument(ctx, tx, modelGroupJobFamily, id, run); err != nil {
		return err
	}
	return tx.Commit()
}
