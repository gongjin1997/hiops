package workflow_test

import (
	"net/http"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

func TestDeliveryAcceptanceParametersPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	original, _ := readyAcceptance(t, h, "快照归属")
	for _, tc := range []struct{ name, data string }{
		{"missing", ""}, {"other project", "[]"}, {"empty digest", "[]"}, {"null", "null"}, {"bad shape", "{}"}, {"no key", "[{}]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, path := readyAcceptance(t, h, "快照-"+tc.name)
			owner, digest := id, "snapshot-digest"
			if tc.name == "other project" {
				owner = original
			}
			if tc.name == "empty digest" {
				digest = "  "
			}
			if tc.data != "" {
				planExec(t, h.DB, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
       VALUES($1,$2,$3,'',$4)`, id, owner, digest, tc.data)
			}
			planExec(t, h.DB, `UPDATE delivery_v2_projects SET param_snapshot_id=$1 WHERE id=$1`, id)
			resp := h.DoRaw(http.MethodPost, path+"/actions/accept", map[string]any{}, nil)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("accept status=%d", resp.StatusCode)
			}
			checkProjectClosure(t, h, id, workflow.StatusPendingAcceptance)
		})
	}
	for _, data := range []string{"[]", `[{"key":"mode","scope":"site","value":"on"},{"key":"private","scope":"site","sensitive":true,"value":"test-marker"}]`} {
		id, path := readyAcceptance(t, h, "参数快照-"+data[:2])
		planExec(t, h.DB, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
    VALUES($1,$1,'snapshot-digest','',$2)`, id, data)
		planExec(t, h.DB, `UPDATE delivery_v2_projects SET param_snapshot_id=$1 WHERE id=$1`, id)
		var report workflow.AcceptanceReport
		h.API(http.MethodPost, path+"/actions/accept", map[string]any{}, 200, &report)
		params := report.Snapshot.RedactedParams
		if data == "[]" {
			if len(params) != 0 {
				t.Fatal("empty frozen snapshot must stay empty")
			}
		} else if len(params) != 2 || params[0].Value != "on" || !params[1].Sensitive || params[1].Value != "已设置" {
			t.Fatal("report did not use the frozen, redacted parameters")
		}
		checkProjectClosure(t, h, id, workflow.StatusAccepted)
	}
}
