package workflow_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func readyAcceptance(t *testing.T, h *sampleproduct.ClusterHarness, name string) (string, string) {
	t.Helper()
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	var p workflow.Project
	h.API(http.MethodPost, base, map[string]any{"name": name, "scenario": workflow.ScenarioDialingTest, "product": "sample"}, 201, &p)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='pending_acceptance', current_step='accept',
 plan_digest='plan-fixture' WHERE env_id=$1 AND id=$2`, h.EnvID, p.ID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,action,check_status)
 VALUES($1,$1,$2,'web','target','check','passed')`, p.ID, h.EnvID)
	return p.ID, base + "/" + p.ID
}

func TestDeliveryReportSignoffPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id, path := readyAcceptance(t, h, "客户签收")
	var report workflow.AcceptanceReport
	h.API("POST", path+"/actions/accept", map[string]any{}, 200, &report)
	if report.ID == "" || report.ProjectID != id || len(report.Snapshot.Items) != 1 {
		t.Fatal("missing acceptance evidence")
	}
	url := path + "/acceptance-report/signoff"
	count := func() int { return countProjectAudit(t, h.DB, h.EnvID, "delivery.report.signoff") }
	check := func(t *testing.T, signed bool) {
		t.Helper()
		var signer, note, digest string
		var signedAt bool
		if err := h.DB.QueryRowContext(t.Context(), `SELECT signed_by,signed_at IS NOT NULL,signoff_note,report_digest
 FROM delivery_acceptance_reports WHERE env_id=$1 AND project_id=$2`, h.EnvID, id).Scan(&signer, &signedAt, &note, &digest); err != nil {
			t.Fatal(err)
		}
		if digest != report.ReportDigest || signedAt != signed || (signer != "") != signed || (note != "") != signed || count() != map[bool]int{false: 0, true: 1}[signed] {
			t.Fatalf("partial signoff: signed=%t audit count=%d", signedAt, count())
		}
	}
	post := func(t *testing.T, data any, want int, field string) {
		t.Helper()
		resp := h.DoRaw("POST", url, data, nil)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("signoff status=%d want=%d", resp.StatusCode, want)
		}
		if field != "" {
			var out struct {
				Error struct {
					Details struct{ Fields []httpx.FieldError }
				}
			}
			if json.NewDecoder(resp.Body).Decode(&out) != nil || len(out.Error.Details.Fields) != 1 || out.Error.Details.Fields[0].Field != field {
				t.Fatalf("missing field error %s", field)
			}
		}
	}
	for _, tc := range []struct {
		name, field string
		body        map[string]any
	}{
		{"name", "signedBy", map[string]any{"signedBy": "   "}},
		{"length", "signedBy", map[string]any{"signedBy": strings.Repeat("人", 129)}},
		{"wrong key", "note", map[string]any{"signedBy": "客户甲", "note": "验收通过"}},
		{"note", "signoffNote", map[string]any{"signedBy": "客户甲", "signoffNote": strings.Repeat("验", 501)}},
		{"type", "signoffNote", map[string]any{"signedBy": "客户甲", "signoffNote": 12}},
	} {
		t.Run(tc.name, func(t *testing.T) { post(t, tc.body, 422, tc.field); check(t, false) })
	}
	body := map[string]string{"signedBy": "  " + strings.Repeat("甲", 128) + " ", "signoffNote": " " + strings.Repeat("验", 500) + " "}
	for _, tc := range []struct{ op, table string }{{"UPDATE", "delivery_acceptance_reports"}, {"INSERT", "audit_env_events"}} {
		t.Run(tc.table, func(t *testing.T) {
			defer omitProjectWrite(t, h.DB, tc.op, tc.table)()
			post(t, body, 500, "")
			check(t, false)
		})
	}
	var signed workflow.AcceptanceReport
	h.API("POST", url, body, 200, &signed)
	check(t, true)
	post(t, map[string]string{"signedBy": "乙"}, 422, "")
	check(t, true)
	var read workflow.AcceptanceReport
	h.API("GET", path+"/acceptance-report", nil, 200, &read)
	for _, r := range []workflow.AcceptanceReport{signed, read} {
		if r.SignedAt == nil || r.SignedBy != strings.TrimSpace(body["signedBy"]) || r.SignoffNote != strings.TrimSpace(body["signoffNote"]) || r.ReportDigest != report.ReportDigest || r.ID != report.ID || len(r.Snapshot.Items) != 1 {
			t.Fatal("signature metadata or sealed snapshot lost")
		}
	}
}

func TestConcurrentReportSignoffPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id, path := readyAcceptance(t, h, "签收竞争")
	var original workflow.AcceptanceReport
	h.API("POST", path+"/actions/accept", map[string]any{}, 200, &original)
	svc := h.Server.WorkflowService()
	type result struct {
		signer string
		report workflow.AcceptanceReport
		err    error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, who := range []string{"客户甲", "客户乙"} {
		go func() {
			<-start
			r, err := svc.RecordReportSignoff(t.Context(), h.EnvID, id, workflow.SignoffRequest{SignedBy: who, SignoffNote: "已核对 " + who}, who, who, "user")
			results <- result{who, r, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || second.err == nil || !strings.Contains(second.err.Error(), "已完成客户签收") {
		t.Fatalf("expected one signer and one rejection: %v, %v", first.err, second.err)
	}
	var read workflow.AcceptanceReport
	h.API("GET", path+"/acceptance-report", nil, 200, &read)
	for _, r := range []workflow.AcceptanceReport{first.report, read} {
		if r.SignedBy != first.signer || r.SignoffNote != "已核对 "+first.signer || r.SignedAt == nil || r.ReportDigest != original.ReportDigest {
			t.Fatal("concurrent signers overwrote the receipt")
		}
	}
	var matches int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events
 WHERE project_id=$1 AND action='delivery.report.signoff' AND resource_id=$2 AND actor_id=$3 AND detail->>'signedBy'=$3`, h.EnvID, id, first.signer).Scan(&matches); err != nil || matches != 1 || countProjectAudit(t, h.DB, h.EnvID, "delivery.report.signoff") != 1 {
		t.Fatalf("audit attribution mismatch: matches=%d err=%v", matches, err)
	}
}
