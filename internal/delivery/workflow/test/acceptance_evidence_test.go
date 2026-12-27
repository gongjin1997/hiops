package workflow_test

import (
	"net/http"
	"strings"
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

func TestDeliveryAcceptanceVersionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,scope,env_id,format_version,status) VALUES
 ('ready','sample','1.0',repeat('1',64),'platform','',2,'ready'),
 ('disabled','sample','2.0',repeat('2',64),'platform','',2,'ready'),
 ('local','sample','3.0',repeat('3',64),'env_local',$1,1,'ready'),
 ('different','catalog','4.0',repeat('4',64),'platform','',2,'ready'),
 ('pending','sample','5.0',repeat('5',64),'platform','',2,'importing'),
 ('other','sample','6.0',repeat('6',64),'env_local','not-this-env',1,'ready'),
 ('incomplete','sample','7.0','','platform','',2,'ready')`, h.EnvID)
	planExec(t, h.DB, `UPDATE delivery_product_versions SET disabled_at=now() WHERE id='disabled';
 INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,name,service_name,artifact_version,rel_path,sha256,size_bytes)
 SELECT id,id,'component','订单组件','web',version,'component.zip',repeat('a',64),100 FROM delivery_product_versions
 WHERE id IN ('ready','disabled','local','other','different')`)
	for _, tc := range []struct {
		id, ver  string
		accepted bool
	}{
		{"missing", "0.1", false}, {"ready", "wrong", false}, {"different", "4.0", false},
		{"pending", "5.0", false}, {"other", "6.0", false}, {"incomplete", "7.0", false},
		{"ready", "1.0", true}, {"disabled", "2.0", true}, {"local", "3.0", true},
	} {
		t.Run(tc.id+"/"+tc.ver, func(t *testing.T) {
			id, path := readyAcceptance(t, h, "版本核对-"+tc.id+tc.ver)
			planExec(t, h.DB, `UPDATE delivery_v2_projects SET target_version_id=$2,target_version=$3 WHERE id=$1`, id, tc.id, tc.ver)
			if !tc.accepted {
				resp := h.DoRaw(http.MethodPost, path+"/actions/accept", map[string]any{}, nil)
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusUnprocessableEntity {
					t.Errorf("status=%d", resp.StatusCode)
				}
				checkProjectClosure(t, h, id, workflow.StatusPendingAcceptance)
				return
			}
			var r workflow.AcceptanceReport
			h.API(http.MethodPost, path+"/actions/accept", map[string]any{}, 200, &r)
			if r.Version != tc.ver || r.VersionID != tc.id || r.ManifestDigest != strings.Repeat(tc.ver[:1], 64) || r.ManifestDigest != r.Snapshot.ManifestDigest || len(r.Snapshot.Artifacts) != 1 {
				t.Fatal("report version and manifest did not match the project")
			}
			if a := r.Snapshot.Artifacts[0]; a.Name != "订单组件" || a.ServiceName != "web" || a.Version != tc.ver || a.SHA256 != strings.Repeat("a", 64) || a.Size != 100 {
				t.Fatal("incomplete artifact metadata")
			}
			checkProjectClosure(t, h, id, workflow.StatusAccepted)
		})
	}
}
