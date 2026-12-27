package workflow_test

import (
	"net/http"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// Closing a project is a single transition. A receipt, a final event or an
// audit entry on its own would give different answers to different readers.
func checkProjectClosure(t *testing.T, h *sampleproduct.ClusterHarness, id, want string) {
	t.Helper()
	var status string
	var finished bool
	var reports, accepted, abandoned, acceptAudits, abandonAudits int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT status, finished_at IS NOT NULL,
  (SELECT count(*) FROM delivery_acceptance_reports WHERE project_id=p.id AND env_id=p.env_id),
  (SELECT count(*) FROM delivery_v2_events WHERE project_id=p.id AND env_id=p.env_id AND event_type='project.accepted'),
  (SELECT count(*) FROM delivery_v2_events WHERE project_id=p.id AND env_id=p.env_id AND event_type='project.abandoned'),
  (SELECT count(*) FROM audit_env_events WHERE project_id=p.env_id AND resource_id=p.id AND action='delivery.project.accept'),
  (SELECT count(*) FROM audit_env_events WHERE project_id=p.env_id AND resource_id=p.id AND action='delivery.project.abandon')
 FROM delivery_v2_projects p WHERE env_id=$1 AND id=$2`, h.EnvID, id).Scan(&status, &finished, &reports, &accepted, &abandoned, &acceptAudits, &abandonAudits); err != nil {
		t.Fatal(err)
	}
	var sealed, discarded int
	switch want {
	case workflow.StatusAccepted:
		sealed = 1
	case workflow.StatusAbandoned:
		discarded = 1
	case workflow.StatusPendingAcceptance:
	default:
		t.Fatal("unknown expected status")
	}
	if status != want || finished != (sealed+discarded == 1) || reports != sealed || accepted != sealed || abandoned != discarded || acceptAudits != sealed || abandonAudits != discarded {
		t.Fatalf("want=%s got=%s finished=%t reports=%d events=[%d %d] audits=[%d %d]", want, status, finished, reports, accepted, abandoned, acceptAudits, abandonAudits)
	}
}

func TestDeliveryProjectClosureAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, action := range []string{"accept", "abandon"} {
		for _, target := range []struct{ op, table string }{
			{"UPDATE", "delivery_v2_projects"}, {"INSERT", "delivery_acceptance_reports"}, {"INSERT", "delivery_v2_events"}, {"INSERT", "audit_env_events"},
		} {
			if action == "abandon" && target.table == "delivery_acceptance_reports" {
				continue
			}
			t.Run(action+"/"+target.table, func(t *testing.T) {
				id, path := readyAcceptance(t, h, action+"-"+target.table)
				defer omitProjectWrite(t, h.DB, target.op, target.table)()
				body := map[string]string{}
				if action == "abandon" {
					body["reason"] = "调测计划变更"
				}
				resp := h.DoRaw(http.MethodPost, path+"/actions/"+action, body, nil)
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusInternalServerError {
					t.Errorf("status=%d", resp.StatusCode)
				}
				checkProjectClosure(t, h, id, workflow.StatusPendingAcceptance)
			})
		}
	}
	id, path := readyAcceptance(t, h, "验收后回读")
	var a, b workflow.AcceptanceReport
	h.API("POST", path+"/actions/accept", map[string]any{}, 200, &a)
	h.API("POST", path+"/actions/accept", map[string]any{}, 200, &b)
	if a.ID == "" || a.ID != b.ID || !a.AcceptedAt.Equal(b.AcceptedAt) || a.ReportDigest != b.ReportDigest || a.ProjectID != id || a.AcceptedBy == "" {
		t.Fatal("repeated acceptance returned different reports")
	}
	checkProjectClosure(t, h, id, workflow.StatusAccepted)
	id, path = readyAcceptance(t, h, "主动放弃")
	var p workflow.Project
	h.API("POST", path+"/actions/cancel", map[string]any{"reason": "调测计划变更"}, 200, &p)
	if p.Status != workflow.StatusAbandoned || p.ID != id {
		t.Fatal("abandon response did not match project")
	}
	checkProjectClosure(t, h, id, workflow.StatusAbandoned)
}

func TestConcurrentProjectClosurePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.WorkflowService()
	for _, other := range []string{"accept", "abandon"} {
		t.Run(other, func(t *testing.T) {
			id, _ := readyAcceptance(t, h, "并发验收-"+other)
			type result struct {
				action string
				report workflow.AcceptanceReport
				err    error
			}
			start := make(chan struct{})
			responses := make(chan result, 2)
			for i, action := range []string{"accept", other} {
				go func() {
					<-start
					name := []string{"甲", "乙"}[i]
					if action == "accept" {
						report, err := svc.AcceptProject(t.Context(), h.EnvID, id, name, name, "user")
						responses <- result{action, report, err}
					} else {
						_, err := svc.CancelProject(t.Context(), h.EnvID, id, "不再交付", name, name, "user")
						responses <- result{action: action, err: err}
					}
				}()
			}
			close(start)
			a, b := <-responses, <-responses
			if a.err != nil {
				a, b = b, a
			}
			if a.err != nil {
				t.Fatalf("both failed: %v, %v", a.err, b.err)
			}
			if other == "accept" {
				if b.err != nil || a.report.ID == "" || a.report.ID != b.report.ID || a.report.AcceptedBy != b.report.AcceptedBy || a.report.ReportDigest != b.report.ReportDigest {
					t.Fatal("concurrent acceptance did not share one immutable report")
				}
			} else if b.err == nil {
				t.Fatal("accepted and abandoned together")
			}
			if a.action == "accept" {
				checkProjectClosure(t, h, id, workflow.StatusAccepted)
			} else {
				checkProjectClosure(t, h, id, workflow.StatusAbandoned)
			}
		})
	}
}
