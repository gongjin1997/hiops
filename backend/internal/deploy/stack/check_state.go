package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/audit"
	"time"

	"hiops/internal/observe"
	"hiops/internal/store"
)

type MemberResult struct {
	MemberID   string `json:"memberId" label:"成员编号"`
	TargetHost string `json:"targetHost" label:"主机名"`
	CheckID    string `json:"checkId" label:"检查编号"`
	CheckName  string `json:"checkName" label:"状态检查名称"`
	CheckType  string `json:"checkType" label:"检查类型"`
	Verdict    string `json:"verdict" label:"结论" enum:"passed,failed,timeout,unknown"`
	CheckedAt  string `json:"checkedAt,omitempty" label:"检查时间"`
}

// CheckState is the last check of the stack, kept in deploy_stacks.ops_check.
type CheckState struct {
	Sequence int64          `json:"sequence"`
	Token    string         `json:"token"`
	Binding  string         `json:"binding"`
	Stamp    string         `json:"stamp"`
	Status   string         `json:"status"`
	Deadline time.Time      `json:"deadline"`
	Finished string         `json:"finished,omitempty"`
	Verdict  string         `json:"verdict,omitempty"`
	Results  []MemberResult `json:"results"`
}

func (b *OpsBinding) current(cur *OpsBinding) bool {
	return b.Binding == cur.Binding && cur.State.Sequence == b.State.Sequence &&
		cur.State.Token == b.State.Token && cur.State.Status == "running" &&
		cur.State.Binding == b.State.Binding && cur.State.Stamp == b.State.Stamp
}

func (b *OpsBinding) save(ctx context.Context, tx *sql.Tx, prior string) error {
	raw, err := json.Marshal(b.State)
	if err != nil {
		return err
	}
	r, err := tx.ExecContext(ctx, `UPDATE deploy_stacks SET ops_check=$3 WHERE environment_id=$1 AND id=$2 AND coalesce(ops_check->>'token','')=$4`, b.Env, b.ID, string(raw), prior)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrCheckChanged
	}
	return nil
}

func (s CheckScope) Start(ctx context.Context, db *sql.DB, expected string, expectedSequence *int64) (*OpsBinding, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	b, err := s.Read(ctx, tx, runChecks)
	if err != nil {
		return nil, err
	}
	if err = s.Authorize(ctx, tx, runChecks); err != nil {
		return nil, err
	}
	if expected != "" && expected != b.Binding || expectedSequence != nil && *expectedSequence != b.State.Sequence {
		return nil, ErrCheckChanged
	}
	stamp, err := b.prepare(ctx, tx)
	if err != nil {
		return nil, err
	}
	var timeout time.Duration
	for _, chk := range b.Config.StatusChecks {
		timeout += time.Duration(chk.TimeoutSeconds+30) * time.Second
	}
	prior := b.State.Token
	b.State = CheckState{Sequence: b.State.Sequence + 1, Token: store.UID(), Binding: b.Binding, Stamp: stamp, Status: "running",
		Deadline: time.Now().UTC().Add(timeout), Results: []MemberResult{}}
	if err = b.save(ctx, tx, prior); err != nil {
		return nil, err
	}
	if err = audit.Record(ctx, tx, b.Env, b.Actor, "deploy.stack.status.check", b.ID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return b, nil
}

// Project only terminal facts from the selected check on this member. No
// service message, target address, command arguments or raw detail travels
// through the stack document or either response.
func (b *OpsBinding) project(results []observe.CheckResult, failed bool) {
	type key struct{ host, id string }
	seen := map[key]observe.CheckResult{}
	duplicate := map[key]bool{}
	for _, r := range results {
		k := key{r.TargetHost, r.CheckID}
		if _, ok := seen[k]; ok {
			duplicate[k] = true
		}
		seen[k] = r
	}
	b.State.Results = []MemberResult{}
	b.State.Status = "complete"
	statuses := []string{}
	now := time.Now().UTC()
	for _, m := range b.Members {
		for _, c := range b.Config.StatusChecks {
			k := key{m.HostName, c.ID}
			r, ok := seen[k]
			row := MemberResult{MemberID: m.MemberID, TargetHost: m.HostName, CheckID: c.ID, CheckName: c.Name, CheckType: c.CheckType, Verdict: "unknown"}
			if !failed && ok && !duplicate[k] && r.Executor == observe.ExecutorNode && r.CheckName == c.Name && r.CheckType == c.CheckType &&
				!r.CheckedAt.IsZero() && !r.CheckedAt.After(now.Add(time.Minute)) {
				switch r.Verdict {
				case "passed", "failed", "timeout":
					row.Verdict = r.Verdict
					row.CheckedAt = r.CheckedAt.UTC().Format(time.RFC3339Nano)
				}
			}
			if row.Verdict == "unknown" {
				b.State.Status = "unknown"
			}
			statuses = append(statuses, row.Verdict)
			b.State.Results = append(b.State.Results, row)
		}
	}
	b.State.Finished = now.Format(time.RFC3339Nano)
	b.State.Verdict = observe.EvaluateRun(statuses).Verdict
	if b.State.Status == "unknown" {
		b.State.Verdict = "unknown"
	}
}

func (b *OpsBinding) Finish(ctx context.Context, db *sql.DB, results []observe.CheckResult, runErr error) error {
	// The caller can disconnect after admission. Close only our own pending
	// sequence, with a bounded cleanup context independent of that request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cur, err := b.CheckScope.Read(ctx, tx, runChecks)
	if err != nil {
		return err
	}
	if !b.current(cur) {
		return ErrCheckChanged
	}
	if time.Now().After(b.State.Deadline) {
		runErr = ErrCheckChanged
	}
	if err = b.Authorize(ctx, tx, runChecks); err == nil {
		var stamp string
		stamp, err = cur.prepare(ctx, tx)
		if err == nil && stamp != b.State.Stamp {
			err = ErrCheckChanged
		}
	}
	if err != nil {
		runErr = err
	}
	b.project(results, runErr != nil)
	if err = b.save(ctx, tx, b.State.Token); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return runErr
}

func (b *OpsBinding) VisibleState() CheckState {
	state := b.State
	if state.Binding == "" || state.Binding != b.Binding {
		return CheckState{Sequence: state.Sequence, Status: "none", Results: []MemberResult{}}
	}
	if state.Status == "running" && time.Now().After(state.Deadline) {
		state.Status = "unknown"
	}
	return state
}
