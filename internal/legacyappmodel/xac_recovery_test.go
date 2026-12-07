package legacyappmodel

import (
	"fmt"
	"net/http"
	"testing"
)

func TestXACRecoverOriginalRequestPostgres(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("ended-%t", ended), func(t *testing.T) {
			f := newXACFlowFixture(t)
			f.drop.Store(!ended)
			f.missingID.Store(ended)
			job, task, tail := f.requests("repair", 90)
			f.tickUntil(func() bool { return f.writes.Load() == 1 })
			if ended {
				f.tickUntil(func() bool { return f.state(job) == "fail" })
			}
			proof := f.correlation.Load().(string)
			if proof == "" {
				t.Fatal("no sent handoff")
			}
			verify := func(id, app, code string) document {
				return f.call(http.MethodPost, ReconcileXACReceiptPath, app, fmt.Sprintf("{\"jobId\":%q,\"taskId\":%q,\"thirdJobId\":%q}", job, task, id), code)
			}
			before := f.reads.Load()
			verify("accepted-1", "foreign", "201")
			if f.reads.Load() != before {
				t.Fatal("foreign caller reached the XAC site")
			}
			f.proofs.Store("accepted-1", "aabbccddaabbccddaabbccddaabbccdd")
			verify("accepted-1", f.spec.App, "201")
			var known bool
			if err := f.s.db.QueryRow("SELECT remote_id IS NOT NULL FROM liveops_appmodel_csb_stack_receipt WHERE task_id=$1", task).Scan(&known); err != nil || known {
				t.Fatal("unmatched attempt changed the reservation", known, err)
			}
			f.proofs.Store("accepted-1", proof)
			f.status.Store(3)
			result := verify("accepted-1", f.spec.App, "200")
			if objectField(result, "data").string("thirdJobId") != "accepted-1" {
				t.Fatal(result)
			}
			if ended {
				if f.state(job) != "fail" || f.work(job).pendingTask.Valid {
					t.Fatal("terminal job was reopened or not reconciled")
				}
				f.checkNoOutput(job, tail)
			} else {
				f.tickUntil(func() bool { return f.state(job) == "success" })
				f.checkPrivateOutput(job)
				if f.state(tail) != "success" {
					t.Fatal("live job did not finish its successor")
				}
			}
			before = f.reads.Load()
			verify("accepted-1", f.spec.App, "200")
			verify("accepted-2", f.spec.App, "201")
			if f.writes.Load() != 1 || f.reads.Load() != before {
				t.Fatal("settled retry issued a new request")
			}
			var keys int
			if err := f.s.db.QueryRow("SELECT count(*) FROM liveops_elb_resource_owner").Scan(&keys); err != nil || keys != 1 {
				t.Fatal("stack or ID claim after terminal", keys, err)
			}
		})
	}
}
