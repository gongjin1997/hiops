package flow

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/audit"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type flowStatus struct {
	state, release, project, reason string
	software                        foundationStatus
}

// An unsuccessful deployment can be recovered in its own project. Only
// acceptance opens this gate. No workflow action may approve it.
func acceptanceState(project string) (state, reason string) {
	switch project {
	case "accepted":
		return "succeeded", "交付工程已验收"
	case "abandoned":
		return "failed", "交付工程已放弃"
	case "":
		return "failed", "关联的交付工程已不存在"
	case "failed":
		return "waiting", "部署失败，请在交付工程中重试或放弃"
	case "verify_failed":
		return "waiting", "调测失败，请在交付工程中处理"
	case "stopped":
		return "waiting", "工程已停止，请在交付工程中处理"
	case "pending_verification":
		return "waiting", "请在交付工程中完成调测"
	case "pending_acceptance":
		return "waiting", "请在交付工程中验收"
	default:
		return "waiting", "等待工程验收"
	}
}

func (s *Service) AdvanceFlow(ctx context.Context, p, id string) error {
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, p); e != nil {
		return e
	}
	var state, owner string
	var spec FlowTemplateSpec
	e = tx.QueryRowContext(ctx, "SELECT r.state,r.owner_id,"+runSpecSQL+` WHERE r.environment_id=$1 AND r.id=$2 FOR UPDATE OF r`, p, id).Scan(&state, &owner, &spec)
	if e != nil {
		return e
	}
	if state != "running" && state != "cancelling" {
		return nil
	}
	m := make(map[string]flowStatus, len(spec.Steps))
	if e = store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var k string
		var v flowStatus
		if err := rows.Scan(&k, &v.state, &v.release, &v.project, &v.reason, &v.software.stack, &v.software.run, &v.software.status, &v.software.target); err != nil {
			return err
		}
		m[k] = v
		return nil
	}, `SELECT s.key,s.state,COALESCE(r.status,''),COALESCE(d.status,''),s.reason,
 coalesce(b.id,''),coalesce(x.id,''),coalesce(x.status,''),s.foundation_target
 FROM flow_steps s
 LEFT JOIN deploy_stacks b ON b.environment_id=s.environment_id AND b.id=s.stack_id AND b.template_id=s.foundation_target->>'planId'
 LEFT JOIN exec_runs x ON x.environment_id=b.environment_id AND x.id=b.execution_run_id AND x.kind='template' AND x.actor=b.created_by
 LEFT JOIN release_records r ON r.environment_id=s.environment_id AND r.id=s.release_id
 LEFT JOIN delivery_v2_projects d ON d.environment_id=s.environment_id AND d.id=s.delivery_project_id
 WHERE s.environment_id=$1 AND s.run_id=$2`, p, id); e != nil {
		return e
	}
	set := func(k, newState, release, reason string) error {
		x := store.RequireOne(tx.ExecContext(ctx, `UPDATE flow_steps
 SET state=$4, release_id=COALESCE(NULLIF($5,''),release_id), reason=$6,
     started_at=CASE WHEN state='pending' AND $4='skipped' THEN NULL
                     ELSE COALESCE(started_at,statement_timestamp()) END,
     ended_at=CASE WHEN $4 IN ('succeeded','failed','skipped')
                    AND NOT (state='pending' AND $4='skipped') THEN statement_timestamp() END
 WHERE environment_id=$1 AND run_id=$2 AND key=$3`, p, id, k, newState, release, reason))
		if x == nil {
			x = flowEvent(ctx, tx, p, id, k, newState, "worker", reason)
		}
		v := m[k]
		v.state = newState
		v.reason = reason
		m[k] = v
		return x
	}
	checkAcceptance := func(key string, v flowStatus) error {
		next, reason := acceptanceState(v.project)
		if next == v.state && reason == v.reason {
			return nil
		}
		return set(key, next, "", reason)
	}
	for _, n := range spec.Steps {
		v := m[n.Key]
		if v.state == "running" && n.Kind == "foundation" {
			next, reason, err := v.software.result(ctx, tx, p, state == "cancelling")
			if err != nil {
				return err
			}
			if next != v.state || reason != v.reason {
				e = set(n.Key, next, "", reason)
			}
		} else if v.state == "running" {
			switch v.release {
			case "succeeded":
				e = set(n.Key, "succeeded", "", "节点执行已确认")
			case "cancelled":
				if state == "cancelling" {
					// R-03: the workflow cancel stopped this release; the step is not a failure.
					e = set(n.Key, "skipped", "", "编排已取消，发布已停止")
				} else {
					e = set(n.Key, "failed", "", "发布未成功")
				}
			case "failed":
				e = set(n.Key, "failed", "", "发布未成功")
			}
		} else if state != "cancelling" && v.state == "waiting" && n.Kind == "wait_acceptance" {
			e = checkAcceptance(n.Key, v)
		}
		if e != nil {
			return e
		}
	}
	deps := dependencies(spec)
	// Issue 30b: branch failure isolation — only skip steps whose upstream dependency failed/skipped
	// (or when cancelling). Unrelated parallel branches continue and finish normally!
	for _, n := range spec.Steps {
		v := m[n.Key]
		if state == "cancelling" && (v.state == "pending" || v.state == "waiting") {
			if e = set(n.Key, "skipped", "", "编排已取消，停止放行后续步骤"); e != nil {
				return e
			}
			continue
		}
		if v.state != "pending" {
			continue
		}
		depFailed := false
		ready := true
		for _, k := range n.After {
			ds := m[k].state
			if ds == "failed" || ds == "skipped" {
				depFailed = true
				break
			}
			if ds != "succeeded" {
				ready = false
			}
		}
		if depFailed {
			if e = set(n.Key, "skipped", "", "前置依赖步骤未成功，已跳过本分支后续步骤"); e != nil {
				return e
			}
			continue
		}
		if !ready {
			continue
		}
		if n.Kind == "foundation" || n.Kind == "deploy" {
			reason, err := deps.verify(ctx, tx, p, id, n.Key)
			if err != nil {
				return err
			}
			if reason != "" {
				if e = set(n.Key, "failed", "", reason); e != nil {
					return e
				}
				continue
			}
		}
		if n.Kind == "foundation" {
			next, reason, err := s.startResource(ctx, tx, p, owner, id, n, v.software)
			if err != nil {
				return err
			}
			if err = set(n.Key, next, "", reason); err != nil {
				return err
			}
			continue
		}
		if n.Kind == "checkpoint" {
			if e = set(n.Key, "waiting", "", "等待人工确认"); e != nil {
				return e
			}
			continue
		}
		if n.Kind == "wait_acceptance" {
			if e = checkAcceptance(n.Key, v); e != nil {
				return e
			}
			continue
		}
		if n.Kind != "deploy" || n.Release == nil {
			if e = set(n.Key, "failed", "", "步骤类型或部署参数无效"); e != nil {
				return e
			}
			continue
		}
		input := *n.Release
		if e = httpx.AuthorizeChange(ctx, tx, p, owner, perm.LevelOperate); e != nil {
			var r *httpx.ReleaseError
			if errors.Is(e, sql.ErrNoRows) || errors.As(e, &r) {
				if e = set(n.Key, "failed", "", "运行发起人的环境权限已撤销"); e != nil {
					return e
				}
				continue
			}
			return e
		}
		payload, targets, err := release.ResolveRelease(ctx, tx, p, input, s.credentialKey())
		if err != nil {
			var business *httpx.ReleaseError
			if !errors.As(err, &business) {
				return err
			}
			if e = set(n.Key, "failed", "", business.Message); e != nil {
				return e
			}
			continue
		}
		payload.FlowRunID = id
		key := store.UID()
		rid, err := s.Releases.InsertRelease(ctx, tx, p, owner, key, store.SHA256Hex([]byte(key)), "deploy", "", input, payload, targets)
		if err != nil {
			var b *httpx.ReleaseError
			if !errors.As(err, &b) {
				return err
			}
			if e = set(n.Key, "failed", "", b.Message); e != nil {
				return e
			}
			continue
		}
		if e = set(n.Key, "running", rid, "已受理节点发布"); e != nil {
			return e
		}
	}
	terminal, failed := true, false
	for _, x := range m {
		if x.state == "pending" || x.state == "waiting" || x.state == "running" {
			terminal = false
		}
		if x.state == "failed" {
			failed = true
		}
	}
	if terminal {
		next := "succeeded"
		if state == "cancelling" {
			next = "cancelled"
		}
		if failed {
			next = "failed"
		}
		if e = store.RequireOne(tx.ExecContext(ctx, "UPDATE flow_runs SET state=$3,ended_at=statement_timestamp() WHERE environment_id=$1 AND id=$2", p, id, next)); e != nil {
			return e
		}
		if e = flowEvent(ctx, tx, p, id, "", next, "worker", "编排已终结"); e != nil {
			return e
		}
		if e = audit.RecordEnv(ctx, tx, audit.Event{
			ProjectID:    p,
			ActorType:    "system",
			ActorID:      "worker",
			ActorName:    "系统调度",
			Action:       "workflow." + next,
			ResourceType: audit.InferResourceType("workflow." + next),
			ResourceID:   id,
			Outcome:      "success",
			Detail:       map[string]any{"state": next},
		}); e != nil {
			return e
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if state == "cancelling" && !terminal {
		return s.stopResources(ctx, p, id, m)
	}
	return nil
}
