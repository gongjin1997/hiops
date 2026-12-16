package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"hiops/internal/observe"
	"hiops/internal/store"
)

type MemberResult struct {
	MemberID   string `json:"memberId"`
	TargetHost string `json:"targetHost"`
	CheckID    string `json:"checkId"`
	CheckName  string `json:"checkName"`
	CheckType  string `json:"checkType"`
	Verdict    string `json:"verdict"`
	CheckedAt  string `json:"checkedAt,omitempty"`
}

// Internal state is merged into the original document while its row is
// locked. Both HTTP entry points share the same sequence and ownership test.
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
	return b.Legacy == cur.Legacy && b.Binding == cur.Binding && cur.State.Sequence == b.State.Sequence &&
		cur.State.Token == b.State.Token && cur.State.Status == "running" &&
		cur.State.Binding == b.State.Binding && cur.State.Stamp == b.State.Stamp
}

func (b *OpsBinding) save(ctx context.Context, tx *sql.Tx, prior string) error {
	out := map[string]any{"opsCheck": b.State}
	if b.Legacy {
		service, running := "unknown", "unknown"
		switch b.State.Verdict {
		case "passed":
			service, running = "normal", "running"
		case "failed", "timeout":
			service, running = "abnormal", "abnormal"
		}
		out["serviceStatus"], out["runningStatus"] = service, running
		out["lastStatusCheckAt"], out["statusCheckResults"] = b.State.Finished, b.State.Results
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	query := "UPDATE deploy_stacks SET payload=payload||$3::jsonb WHERE family='dp_stack_v1' AND "
	if b.Legacy {
		query = "UPDATE deploy_stack_entries SET payload=payload||$3::jsonb WHERE "
	}
	r, err := tx.ExecContext(ctx, query+`id=$1 AND payload->>'appId'=$2 AND coalesce(payload#>>'{opsCheck,token}','')=$4`, b.ID, b.App, string(raw), prior)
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
	b, err := s.Read(ctx, tx, true)
	if err != nil {
		return nil, err
	}
	if err = s.Authorize(ctx, tx, true); err != nil {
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
	b.State.Verdict = observe.EvaluateRun(statuses, 100).Verdict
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
	cur, err := b.CheckScope.Read(ctx, tx, true)
	if err != nil {
		return err
	}
	if !b.current(cur) {
		return ErrCheckChanged
	}
	if time.Now().After(b.State.Deadline) {
		runErr = ErrCheckChanged
	}
	if err = b.Authorize(ctx, tx, true); err == nil {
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
	if state.Binding == "" && b.Legacy && b.Binding != "" && b.Doc["statusCheckResults"] != nil && len(b.Config.StatusChecks) > 0 {
		// Pre-sequence legacy rows may only establish results that still
		// match the current member, check ID and check metadata.
		var prior []observe.CheckResult
		raw, _ := json.Marshal(b.Doc["statusCheckResults"])
		if json.Unmarshal(raw, &prior) == nil && len(prior) > 0 {
			copy := *b
			copy.project(prior, false)
			// Only show a timestamp attributable to a projected check.
			copy.State.Finished = ""
			var last time.Time
			for _, r := range copy.State.Results {
				if at, e := time.Parse(time.RFC3339Nano, r.CheckedAt); e == nil && at.After(last) {
					copy.State.Finished = r.CheckedAt
					last = at
				}
			}
			return copy.State
		}
	}
	if state.Binding == "" || state.Binding != b.Binding {
		return CheckState{Sequence: state.Sequence, Status: "none", Results: []MemberResult{}}
	}
	if state.Status == "running" && time.Now().After(state.Deadline) {
		state.Status = "unknown"
	}
	return state
}
