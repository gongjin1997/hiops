package workflow_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"

	"github.com/lib/pq"
	"github.com/xuri/excelize/v2"
)

func readyAcceptance(t *testing.T, h *sampleproduct.ClusterHarness, name string) (string, string) {
	t.Helper()
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	var p workflow.Project
	h.API(http.MethodPost, base, map[string]any{"name": name, "scenario": workflow.ScenarioDialingTest, "product": "sample"}, 201, &p)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='pending_acceptance', current_step='accept',
 plan_digest='plan-fixture' WHERE environment_id=$1 AND id=$2`, h.EnvID, p.ID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,check_status)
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
 FROM delivery_acceptance_reports WHERE environment_id=$1 AND project_id=$2`, h.EnvID, id).Scan(&signer, &signedAt, &note, &digest); err != nil {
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
			defer testkit.SkipWrite(t, h.DB, tc.op, tc.table)()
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
	svc := h.Server.Workflows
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
 WHERE environment_id=$1 AND action='delivery.report.signoff' AND resource_id=$2 AND actor_id=$3 AND detail->>'signedBy'=$3`, h.EnvID, id, first.signer).Scan(&matches); err != nil || matches != 1 || countProjectAudit(t, h.DB, h.EnvID, "delivery.report.signoff") != 1 {
		t.Fatalf("audit attribution mismatch: matches=%d err=%v", matches, err)
	}
}

func TestDeliveryAcceptanceWithoutExecutionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	planExec(t, h.DB, `INSERT INTO delivery_site_param_values(id,environment_id,product,scope,param_key,value_text)
 VALUES ('new-plan',$1,'sample','environment','FEATURE','changed after planning')`, h.EnvID)
	id, path := readyAcceptance(t, h, "无执行项")
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET action='skip',execution_status='skipped' WHERE project_id=$1`, id)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='planned' WHERE id=$1`, id)
	var report workflow.AcceptanceReport
	h.API(http.MethodPost, path+"/actions/accept", map[string]any{}, 200, &report)
	if len(report.Snapshot.RedactedParams) != 0 {
		t.Fatalf("report copied %d current site values without executing", len(report.Snapshot.RedactedParams))
	}
	frozen, frozenPath := readyAcceptance(t, h, "冻结后丢失快照")
	planExec(t, h.DB, "UPDATE delivery_v2_projects SET plan_frozen=true WHERE id=$1", frozen)
	resp := h.DoRaw(http.MethodPost, frozenPath+"/actions/accept", map[string]any{}, nil)
	resp.Body.Close()
	if resp.StatusCode != 422 {
		t.Fatalf("frozen project returned %d", resp.StatusCode)
	}
	checkProjectClosure(t, h, frozen, workflow.StatusPendingAcceptance)
	orphan, orphanPath := readyAcceptance(t, h, "项目缺失关联执行")
	planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET execution_id='old-run' WHERE project_id=$1", orphan)
	var project workflow.Project
	h.API("GET", orphanPath, nil, 200, &project)
	if project.Summary == nil || project.Summary.CanAccept || !strings.Contains(project.Summary.AcceptBlocker, "参数快照") {
		t.Fatalf("unexpected snapshot gate: %+v", project.Summary)
	}
	h.API("POST", orphanPath+"/actions/accept", map[string]any{}, 422, nil)
	checkProjectClosure(t, h, orphan, workflow.StatusPendingAcceptance)
}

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

func TestDeliveryAcceptanceVersionProtectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id, path := readyAcceptance(t, h, "验收参数按计划版本编号脱敏")
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status) VALUES
 ('target','sample','2.0',repeat('2',64),'ready'),
 ('alternate','sample','1.0',repeat('1',64),'ready'),
 ('other','sample','9.0',repeat('3',64),'ready'),
 ('catalog','catalog','1.0',repeat('4',64),'ready');
 UPDATE delivery_product_versions SET manifest_json=jsonb_build_object('product',product,'version',version,'formatVersion',2) WHERE id='target'`)
	planExec(t, h.DB, `INSERT INTO delivery_version_params(id,version_id,param_key,scope,service_name,param_type,sensitive) VALUES
 ('a','target','ENV','environment','','string',true),
 ('b','alternate','LOCAL','service','web',' Secret ',false),
 ('c','other','VISIBLE','environment','','secret',true),
 ('d','catalog','VISIBLE','environment','','secret',true)`)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET target_version_id='target',target_version='2.0',param_snapshot_id=$1 WHERE id=$1`, id)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET to_version='1.0' WHERE id=$1`, id)
	planExec(t, h.DB, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
 VALUES($1,$1,'snapshot-digest','','[
 {"scope":"environment","key":"ENV","value":"older"},
 {"scope":"service","serviceName":"web","key":"LOCAL","value":"prior"},
 {"scope":"environment","key":"LOCAL","value":"env"},
 {"scope":"environment","key":"VISIBLE","value":"visible"}]')`, id)
	// 仅有标签无法准确选择保护规则。补齐计划项编号后再验收。
	h.API(http.MethodPost, path+"/actions/accept", map[string]any{}, http.StatusUnprocessableEntity, nil)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET to_version_id='alternate' WHERE id=$1`, id)
	var report workflow.AcceptanceReport
	h.API(http.MethodPost, path+"/actions/accept", map[string]any{}, 200, &report)
	got := report.Snapshot.RedactedParams
	if len(got) != 4 || !got[0].Sensitive || got[0].Value != "已设置" || !got[1].Sensitive || got[1].Value != "已设置" ||
		got[2].Sensitive || got[2].Value != "env" || got[3].Sensitive || got[3].Value != "visible" {
		t.Error("acceptance must use the target and planned version IDs within the same product")
	}
}

func TestDeliveryAcceptanceVersionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status) VALUES
 ('ready','sample','1.0',repeat('1',64),'ready'),
 ('disabled','sample','2.0',repeat('2',64),'ready'),
 ('alternate','sample','3.0',repeat('3',64),'ready'),
 ('different','catalog','4.0',repeat('4',64),'ready'),
 ('pending','sample','5.0',repeat('5',64),'importing'),
 ('other','different-product','6.0',repeat('6',64),'ready'),
 ('incomplete','sample','7.0','','ready')`)
	planExec(t, h.DB, `UPDATE delivery_product_versions SET disabled_at=now() WHERE id='disabled';
 INSERT INTO artifact_files(id,owner_id,purpose,size_bytes,sha256,sha512,sealed_at,published_at) VALUES
 ('fixture','admin','product-version',100,repeat('a',64),repeat('0',128),now(),now());
 INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,name,service_name,artifact_version,rel_path,file_id)
 SELECT id,id,'component','订单组件','web',version,'component.zip','fixture' FROM delivery_product_versions
 WHERE id IN ('ready','disabled','alternate','other','different');
 UPDATE delivery_product_versions SET manifest_json=jsonb_build_object('product',product,'version',version,'formatVersion',2,
 'artifactory',jsonb_build_array(jsonb_build_object('id','component','name','订单组件','service_name','web','version',version,'checksum_sha256',repeat('a',64))))
 WHERE id IN ('ready','disabled','alternate','other','different')`)
	for _, tc := range []struct {
		id, ver  string
		accepted bool
	}{
		{"missing", "0.1", false}, {"ready", "wrong", false}, {"different", "4.0", false},
		{"pending", "5.0", false}, {"other", "6.0", false}, {"incomplete", "7.0", false},
		{"ready", "1.0", true}, {"disabled", "2.0", true}, {"alternate", "3.0", true},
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

func TestReportArtifactEvidencePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id, path := readyAcceptance(t, h, "核验制品后验收")
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status,manifest_json)
 VALUES('target','sample','1.0',repeat('2',64),'ready',jsonb_build_object('product','sample','version','1.0','formatVersion',2,
 'artifactory',jsonb_build_array(jsonb_build_object('id','file','name','文件','service_name',' web ','version','1.0','checksum_sha256',repeat('A',64)))))`)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET target_version_id='target',target_version='1.0' WHERE id=$1`, id)
	expectRefusal := func() {
		t.Helper()
		resp := h.DoRaw(http.MethodPost, path+"/actions/accept", map[string]any{}, nil)
		resp.Body.Close()
		if resp.StatusCode != 422 {
			t.Fatalf("status=%d, want 422", resp.StatusCode)
		}
		checkProjectClosure(t, h, id, workflow.StatusPendingAcceptance)
	}
	expectRefusal() // 尚无制品
	planExec(t, h.DB, `INSERT INTO artifact_files(id,owner_id,purpose,size_bytes,sha256,sha512,sealed_at,published_at) VALUES
 ('fixture','admin','product-version',100,repeat('a',64),repeat('0',128),now(),now());
 INSERT INTO delivery_version_artifacts(id,version_id,artifact_id,name,service_name,artifact_version,rel_path,file_id)
 SELECT x,'target',x,'文件','web','1.0','file','fixture' FROM unnest(ARRAY['file','extra']) x`)
	expectRefusal() // 不在清单中的额外记录
	planExec(t, h.DB, `DELETE FROM delivery_version_artifacts WHERE id='extra'`)
	for _, invalid := range []string{"size_bytes=-1", "sha256='malformed'"} {
		_, err := h.DB.ExecContext(t.Context(), "UPDATE artifact_files SET "+invalid+" WHERE id='fixture'")
		var dbErr *pq.Error
		if !errors.As(err, &dbErr) || dbErr.Code != "23514" {
			t.Fatalf("artifact %s: %v", invalid, err)
		}
	}
	planExec(t, h.DB, `UPDATE artifact_files SET sha256=repeat('b',64) WHERE id='fixture'`)
	expectRefusal()
	planExec(t, h.DB, `UPDATE artifact_files SET sha256=repeat('a',64) WHERE id='fixture'`)
	for _, change := range []string{"name='其他'", "service_name='api'", "artifact_version='2.0'", "artifact_id='other'"} {
		planExec(t, h.DB, "UPDATE delivery_version_artifacts SET "+change+" WHERE id='file'")
		expectRefusal()
		planExec(t, h.DB, `UPDATE delivery_version_artifacts SET artifact_id='file',name='文件',service_name='web',artifact_version='1.0' WHERE id='file'`)
	}
	var report workflow.AcceptanceReport
	h.API(http.MethodPost, path+"/actions/accept", map[string]any{}, 200, &report)
	if len(report.Snapshot.Artifacts) != 1 || report.Snapshot.Artifacts[0].Size != 100 {
		t.Fatal("missing verified artifact")
	}
	checkProjectClosure(t, h, id, workflow.StatusAccepted)
}

func TestDeliveryReportFormatPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id, path := readyAcceptance(t, h, "验收报告格式")
	var report workflow.AcceptanceReport
	h.API("POST", path+"/actions/accept", map[string]any{}, 200, &report)
	for _, suffix := range []string{"", "?format=json"} {
		var got workflow.AcceptanceReport
		h.API("GET", path+"/acceptance-report"+suffix, nil, 200, &got)
		if got.ID == "" || got.ID != report.ID || got.ProjectID != id {
			t.Fatal("wrong report")
		}
	}
	for _, query := range []string{"format=excel", "format=bad", "format=PDF", "format=%20json", "format=", "format=xlsx&format=pdf", "format=json&other=1", "format=%ZZ"} {
		t.Run(query, func(t *testing.T) {
			resp := h.DoRaw("GET", path+"/acceptance-report?"+query, nil, nil)
			defer resp.Body.Close()
			if resp.StatusCode != 400 || resp.Header.Get("Content-Disposition") != "" {
				t.Fatalf("invalid export status %d", resp.StatusCode)
			}
		})
	}
	id, path = readyAcceptance(t, h, "超长验收凭据")
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET waive_reason=repeat('🟢',16384) WHERE project_id=$1`, id)
	h.API("POST", path+"/actions/accept", map[string]any{}, 200, nil)
	resp := h.DoRaw("GET", path+"/acceptance-report?format=xlsx", nil, nil)
	defer resp.Body.Close()
	var failure struct{ Error struct{ Message string } }
	if resp.StatusCode != 422 || resp.Header.Get("Content-Disposition") != "" || json.NewDecoder(resp.Body).Decode(&failure) != nil || !strings.Contains(failure.Error.Message, "JSON") {
		t.Fatalf("truncated receipt: status=%d", resp.StatusCode)
	}
	h.API("GET", path+"/acceptance-report?format=json", nil, 200, &report)
	if report.ProjectID != id || report.Snapshot.Items[0].WaiveReason != strings.Repeat("🟢", 16384) {
		t.Fatal("JSON lost the original evidence")
	}
}

func TestReportWorkbookCellLimit(t *testing.T) {
	for _, prefix := range []string{strings.Repeat("项", 32766), strings.Repeat("🟢", 16383)} {
		var r workflow.AcceptanceReport
		r.Snapshot.ProjectName = prefix + "尾"
		data, err := workflow.RenderReportXLSX(r)
		if err != nil {
			t.Fatal(err)
		}
		f, err := excelize.OpenReader(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		name, err := f.GetCellValue("交付总览", "B3")
		f.Close()
		if err != nil || name != r.Snapshot.ProjectName {
			t.Fatal("exact cell limit did not round trip")
		}
		r.Snapshot.ProjectName += "超"
		if data, err = workflow.RenderReportXLSX(r); !errors.Is(err, excelize.ErrCellCharsLength) || data != nil {
			t.Errorf("overlong value returned %d bytes, err=%v", len(data), err)
		}
	}
}
