package scheduler_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hiops/internal/scheduler"
)

func TestTaskFailureTextPostgres(t *testing.T) {
	db := setupSchedulerDB(t)
	ctx := t.Context()
	for _, tc := range []struct{ action, reason, wantState, want string }{
		{"fail", strings.Repeat("配置异常", 100), "failed", strings.Repeat("配置异常", 83) + "..."},
		{"boundary", strings.Repeat("a", 997) + "中", "failed", strings.Repeat("a", 997) + "中"},
		{"retry", "  节点\x00响应\xff异常  ", "queued", "节点�响应�异常"},
		{"retry-clear", strings.Repeat("b", 996) + "🏠详情", "queued", strings.Repeat("b", 996) + "..."},
		{"reconcile", "\x00上游\xff\xfe未响应", "reconcile", "�上游�未响应"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			kind := scheduler.Kind{Name: "error." + tc.action, Lease: time.Minute}
			id, created, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: kind.Name})
			if err != nil || !created {
				t.Fatalf("enqueue: %v %v", created, err)
			}
			task, err := scheduler.Claim(ctx, db, kind, "runner")
			if err != nil || task == nil || task.ID != id {
				t.Fatalf("claim: %+v %v", task, err)
			}
			wantRef := "request"
			if err = task.StartExternal(ctx, db, wantRef); err != nil {
				t.Fatal(err)
			}
			cause := errors.New(tc.reason)
			switch tc.action {
			case "retry":
				err = task.Retry(ctx, db, time.Minute, cause)
			case "retry-clear":
				err = task.RetryClearExternal(ctx, db, time.Minute, cause)
				wantRef = ""
			case "reconcile":
				err = task.Reconcile(ctx, db, tc.reason)
			default:
				err = task.Fail(ctx, db, cause)
			}
			if err != nil {
				t.Fatalf("persist task outcome: %v", err)
			}
			var state, msg, ref string
			if err = db.QueryRowContext(ctx, `SELECT state,last_error,COALESCE(external_ref,'') FROM scheduler_tasks WHERE id=$1`, id).Scan(&state, &msg, &ref); err != nil {
				t.Fatal(err)
			}
			if !task.Settled() || state != tc.wantState || msg != tc.want || ref != wantRef {
				t.Fatalf("settled=%t state=%q message bytes=%d want=%d ref=%q", task.Settled(), state, len(msg), len(tc.want), ref)
			}
		})
	}
}
