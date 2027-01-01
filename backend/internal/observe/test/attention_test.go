package observe_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/workflow"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

const attentionSuffix = "/overview/attention"

func attentionPage(t *testing.T, h *sampleproduct.ClusterHarness, env, query string, manifests, removals int64) observe.OverviewAttention {
	t.Helper()
	resp, b := doReq(t, h, http.MethodGet, "/api/v1/environments/"+env+attentionSuffix+query, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("attention HTTP %d or cache", resp.StatusCode)
	}
	var result observe.OverviewAttention
	if err := json.Unmarshal(b, &result); err != nil {
		t.Fatal(err)
	}
	if result.EnvID != env || result.Total != manifests+removals || result.CountsByType.ManifestRevision != manifests ||
		result.CountsByType.ManualRemoval != removals || result.Items == nil {
		t.Fatalf("total=%d counts=%+v for %s", result.Total, result.CountsByType, env)
	}
	for _, v := range []string{"fixture-private", "stringData", "contentSha256", "targetURL", "detailPath", "lastError"} {
		if bytes.Contains(b, []byte(v)) {
			t.Fatal("unexpected detail in overview")
		}
	}
	for _, x := range result.Items {
		if x.At.IsZero() || x.Title == "" || x.SourceLabel == "" || x.StatusLabel == "" || x.ServiceName == "" || !strings.Contains(x.Title, x.ServiceName) {
			t.Fatal("missing presentation fields")
		}
		switch x.Type {
		case "manifest_revision":
			if x.RevisionID == "" || x.Revision < 1 || x.SourceLabel != "容器清单" || x.StatusLabel != "待确认修订" || x.PlanItemID != "" || x.Key != x.Type+":"+x.RevisionID {
				t.Fatal("bad manifest reference")
			}
		case "manual_removal":
			if x.ProjectID == "" || x.ProjectName == "" || x.PlanItemID == "" || x.Step != "deploy_run" || x.TargetKey == "" ||
				x.SourceLabel != "交付工程" || x.StatusLabel != "待人工确认下线" || x.RevisionID != "" || x.Key != x.Type+":"+x.PlanItemID {
				t.Fatal("bad removal reference")
			}
		default:
			t.Fatal("unexpected source")
		}
	}
	return result
}

func seedRemoval(t *testing.T, h *sampleproduct.ClusterHarness, env, project, id, host string) {
	t.Helper()
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,plan_frozen)
 VALUES($1,$2,'工程 '||$1,'sample','deploy','running','deploy_run',true) ON CONFLICT(id) DO NOTHING`, project, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items
 (id,project_id,environment_id,service_name,target_key,action,execution_status,from_version,to_version,to_version_id,artifact_digest,last_error,reason)
 VALUES($1,$2,$3,'web',$4,'remove','pending_manual_confirm','1.0','1.0','v1','hash','fixture-private','fixture-private')`, id, project, env, host)
	u01Exec(t, h.DB, `INSERT INTO delivery_live_inventory
 (environment_id,service_name,target_key,product,version,version_id,artifact_digest) VALUES($1,'web',$2,'sample','1.0','v1','hash')`, env, host)
}

func enableOverviewCluster(t *testing.T, h *sampleproduct.ClusterHarness, env string) {
	t.Helper()
	u01Exec(t, h.DB, `INSERT INTO env_integrations(scope,kind,enabled,config,last_test_status)
 VALUES($1,'k8s_cluster',true,'{"apiServer":"https://cluster.invalid","namespace":"sample"}','failed')
 ON CONFLICT(scope,kind) DO UPDATE SET enabled=true`, env)
}

func propose(t *testing.T, h *sampleproduct.ClusterHarness, env, ver string) k8s.ManifestRevision {
	t.Helper()
	u01Exec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)VALUES($1,'example',$1,'fixture') ON CONFLICT DO NOTHING`, ver)
	source := "apiVersion: v1\nkind: Secret\nmetadata: {name: sample}\nstringData: {example: fixture-private-" + ver + "}\n"
	rev := sampleproduct.SeedManifestProposal(t, h, env, "网关-a", ver, ver, source, "initial-admin")
	return rev
}

func TestOverviewAttentionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	path := "/api/v1/environments/" + env
	empty := attentionPage(t, h, env, "", 0, 0)
	if len(empty.Items) != 0 || empty.NextCursor != "" {
		t.Fatal("nonempty state")
	}
	enableOverviewCluster(t, h, "main")
	first := propose(t, h, env, "1.0")
	duplicate := propose(t, h, env, "1.0")
	if first.ID != duplicate.ID {
		t.Fatal("proposal must deduplicate")
	}
	second := propose(t, h, env, "2.0")
	propose(t, h, "main", "other")
	seedRemoval(t, h, "main", "other-project", "other-item", "other-host")
	seedRemoval(t, h, env, "delivery", "retire-host", "node-1")
	// Project state can be updated after its frozen snapshot. The task
	// should retain its earlier time and never expose the stored parameters.
	snapshotAt := u01DBTodayDate(t, h.DB, "UTC").Add(-time.Hour)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_param_snapshots(id,project_id,created_at,digest,values_enc)
 VALUES('snapshot','delivery',$1,'hash','fixture-private')`, snapshotAt)
	u01Exec(t, h.DB, `UPDATE delivery_v2_projects SET param_snapshot_id='snapshot' WHERE id='delivery'`)
	// A foreign cluster cannot enable the local manifest action.
	attentionPage(t, h, env, "", 0, 1)
	enableOverviewCluster(t, h, env)
	result := attentionPage(t, h, env, "", 2, 1)
	if len(result.Items) != 3 || result.NextCursor != "" {
		t.Fatal("expected 3 unique actions")
	}
	if last := result.Items[2]; last.PlanItemID != "retire-host" || !last.At.Equal(snapshotAt) {
		t.Fatal("wrong task ordering or snapshot time")
	}
	seen := map[string]bool{}
	for _, x := range result.Items {
		if seen[x.Key] {
			t.Fatal("duplicate identity")
		}
		seen[x.Key] = true
		if x.Type == "manifest_revision" {
			if x.RevisionID != first.ID && x.RevisionID != second.ID {
				t.Fatal("foreign manifest")
			}
			var detail struct{ Items []k8s.ManifestRevision }
			h.API("GET", path+"/k8s/manifests/example/"+url.PathEscape(x.ServiceName)+"/revisions", nil, 200, &detail)
			found := false
			for _, row := range detail.Items {
				if row.ID == x.RevisionID && row.Revision == x.Revision && row.Status == "pending" {
					found = true
				}
			}
			if !found {
				t.Fatal("unresolvable manifest")
			}
		} else {
			var detail workflow.Project
			h.API("GET", path+"/delivery/projects/"+x.ProjectID, nil, 200, &detail)
			if detail.ReadOnly || len(detail.PlanItems) != 1 || detail.PlanItems[0].ID != x.PlanItemID || detail.PlanItems[0].TargetKey != x.TargetKey ||
				detail.PlanItems[0].ExecutionStatus != workflow.ExecStatusPendingManualConfirm {
				t.Fatal("unresolvable plan item")
			}
		}
	}
	// A GET must never adopt, ignore, confirm, or set a new workflow state.
	repeat := attentionPage(t, h, env, "", 2, 1)
	if !reflect.DeepEqual(result, repeat) {
		t.Fatal("read changed pending queue")
	}
	h.API("POST", path+"/k8s/manifests/example/"+url.PathEscape(first.ServiceName)+"/revisions/"+first.ID+"/adopt", map[string]any{}, 200, nil)
	attentionPage(t, h, env, "", 1, 1)
	h.API("POST", path+"/k8s/manifests/example/"+url.PathEscape(second.ServiceName)+"/revisions/"+second.ID+"/ignore", map[string]any{}, 200, nil)
	pending := attentionPage(t, h, env, "", 0, 1)
	x := pending.Items[0]
	action := path + "/delivery/projects/" + x.ProjectID + "/actions/confirm-removed"
	// The reason is optional: confirming without one still resolves the item.
	h.API("POST", action, map[string]string{"planItemId": x.PlanItemID, "reason": ""}, 200, nil)
	attentionPage(t, h, env, "", 0, 0)
	attentionPage(t, h, "main", "", 1, 1)
	t.Log("two distinct revisions, repeated proposal once, one manual-only item with no run. Detail resolution, adoption, ignore and confirmation 3 -> 2 -> 1 -> 0. Other environment remains 2")
}

func TestOverviewAttentionPagingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	enableOverviewCluster(t, h, env)
	at := u01DBTodayDate(t, h.DB, "UTC").Add(-time.Hour + 123456*time.Microsecond)
	u01Exec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)VALUES('v','example','1','fixture')`)
	for i := 1; i <= 4; i++ {
		id := fmt.Sprintf("id%d", i)
		seedRemoval(t, h, env, "project", id, "host-"+id)
		// Reuse the same identifier in both domains and force timestamp ties.
		u01Exec(t, h.DB, `INSERT INTO delivery_k8s_manifest_revisions(product,source_version_id,id,environment_id,service_name,revision,status,file_id,source_kind,created_at)
   VALUES('example','v',$1,$2,'shared',$3,'pending',$5,'version_baseline',$4)`, id, env, i, at, testkit.ManifestFile(t, h.DB, "", "fixture-private").ID)
	}
	u01Exec(t, h.DB, `UPDATE delivery_v2_projects SET updated_at=$1 WHERE id='project'`, at)
	head := attentionPage(t, h, env, "", 4, 4)
	if len(head.Items) != 5 || head.NextCursor == "" {
		t.Fatal("default page size")
	}
	all := attentionPage(t, h, env, "?limit=200", 4, 4)
	if len(all.Items) != 8 || all.NextCursor != "" || !reflect.DeepEqual(head.Items, all.Items[:5]) {
		t.Fatal("full page")
	}
	p := attentionPage(t, h, env, "?limit=2", 4, 4)
	seen := map[string]bool{}
	var cursor string
	for i := 0; i < 4; i++ {
		if !reflect.DeepEqual(p.Items, all.Items[2*i:2*i+2]) {
			t.Fatal("page order differs from full result")
		}
		for _, x := range p.Items {
			if seen[x.Key] || !x.At.Equal(at) {
				t.Fatal("duplicate or unstable key")
			}
			seen[x.Key] = true
		}
		if i == 3 {
			break
		}
		cursor = p.NextCursor
		if cursor == "" {
			t.Fatal("missing cursor")
		}
		if i == 0 {
			propose(t, h, env, "later")
		}
		p = attentionPage(t, h, env, "?limit=2&cursor="+url.QueryEscape(cursor), 5, 4)
	}
	if len(seen) != 8 || p.NextCursor != "" {
		t.Fatal("skipped rows or spurious cursor")
	}
	// Resolve the actual last page. The two tables deliberately reuse IDs,
	// and the tie order of their type strings depends on DB collation.
	manifests, removals := int64(5), int64(4)
	for _, x := range p.Items {
		switch x.Type {
		case "manifest_revision":
			u01Exec(t, h.DB, `UPDATE delivery_k8s_manifest_revisions SET status='ignored' WHERE id=$1`, x.RevisionID)
			manifests--
		case "manual_removal":
			u01Exec(t, h.DB, `UPDATE delivery_v2_plan_items SET waived=true WHERE id=$1`, x.PlanItemID)
			removals--
		}
	}
	t.Logf("resolved last page %s, %s", p.Items[0].Key, p.Items[1].Key)
	tail := attentionPage(t, h, env, "?limit=2&cursor="+url.QueryEscape(cursor), manifests, removals)
	if len(tail.Items) != 0 || tail.NextCursor != "" {
		t.Fatal("stale page should retain counts, not rows")
	}
	route := "/api/v1/environments/" + env + attentionSuffix
	for _, q := range []string{"?cursor=a&cursor=b", "?cursor=&cursor=invalid", "?before=wrong", "?q=ignored", "?limit=1&limit=2", "?cursor=%zz", "?cursor=+" + url.QueryEscape(head.NextCursor), "?limit=201", "?limit=0", "?limit=x", "?cursor=invalid", "?cursor=" + httpx.EncodeCursor(map[string]string{"kind": "other"})} {
		h.API("GET", route+q, nil, 400, nil)
	}
	h.API("GET", "/api/v1/environments/main"+attentionSuffix+"?cursor="+url.QueryEscape(head.NextCursor), nil, 400, nil)
	t.Log("8 tied timestamps, 4 pairs of reused IDs, default 5, 4 pages of 2, insertion before cursor, final empty page retained total=7")
}

// Verify changes in membership against the same signed-in reader. Neither
// an old page nor an old cursor is evidence of current handling privileges.
func TestOverviewAttentionAccessPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	enableOverviewCluster(t, h, env)
	rev := propose(t, h, env, "v1")
	seedRemoval(t, h, env, "plan", "manual", "host")
	var who struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]string{"username": "attention-reader", "name": "待办样例"}, 201, &who)
	setLevel := func(level string) {
		t.Helper()
		h.API("PUT", "/api/v1/system/environments/"+env+"/members/"+who.Account.ID, map[string]string{"level": level}, 200, nil)
	}
	setLevel("read")
	member := *h
	login := func(password string) {
		t.Helper()
		member.AdminCookie, member.CSRFCookie = nil, nil
		resp := member.DoRaw("POST", "/api/v1/login", map[string]string{"username": "attention-reader", "password": password}, nil)
		defer resp.Body.Close()
		for _, cookie := range resp.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = cookie
			case httpx.CSRFCookieName:
				member.CSRFCookie = cookie
			}
		}
		if resp.StatusCode != 200 || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatal("test login", resp.StatusCode)
		}
	}
	member.AdminCookie, member.CSRFCookie = nil, nil
	base := "/api/v1/environments/" + env
	member.API("GET", base+attentionSuffix, nil, 401, nil)
	login(who.TemporaryPassword)
	pass := "Read!9" + store.UID()[:15]
	member.API("POST", "/api/v1/me/password", map[string]string{"current": who.TemporaryPassword, "new": pass}, 200, nil)
	login(pass)
	member.API("GET", "/api/v1/environments/main"+attentionSuffix, nil, 404, nil)
	h.API("GET", "/api/v1/environments/absent"+attentionSuffix, nil, 404, nil)
	if p := attentionPage(t, &member, env, "", 0, 0); len(p.Items) > 0 || p.NextCursor != "" {
		t.Fatal("readonly exposed handleable items")
	}
	member.API("POST", base+"/k8s/manifests/example/"+url.PathEscape(rev.ServiceName)+"/revisions/"+rev.ID+"/ignore", map[string]any{}, 403, nil)
	member.API("POST", base+"/delivery/projects/plan/actions/confirm-removed", map[string]string{"planItemId": "manual", "reason": "已下线"}, 403, nil)
	setLevel("operate")
	page := attentionPage(t, &member, env, "?limit=1", 1, 1)
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatal("operator expected a second page")
	}
	h.API("GET", base+attentionSuffix+"?cursor="+url.QueryEscape(page.NextCursor), nil, 400, nil)
	member.API("GET", base+"/k8s/manifests/example/"+url.PathEscape(rev.ServiceName)+"/revisions", nil, 200, nil)
	member.API("GET", base+"/delivery/projects/plan", nil, 200, nil)
	setLevel("read")
	if p := attentionPage(t, &member, env, "?cursor="+url.QueryEscape(page.NextCursor), 0, 0); len(p.Items) != 0 {
		t.Fatal("stale access")
	}
	setLevel("manage")
	attentionPage(t, &member, env, "", 1, 1)
	attentionPage(t, h, env, "", 1, 1)
	t.Log("anonymous 401, missing or nonmember environment 404, read-only 0 with both writes 403, operator 2 with both detail reads 200, downgrade with old cursor 0, manager and admin 2")
}

func TestOverviewAttentionFiltersPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	for _, id := range []string{"take", "waived", "accepted", "abandoned", "other-action", "automatic", "not-yet", "gone", "stale-id", "stale-version", "stale-digest", "unconfirmed", "container", "other-product", "moved", "other-kind"} {
		seedRemoval(t, h, env, "p-"+id, id, id)
	}
	seedRemoval(t, h, "main", "p-wrong-env", "wrong-env", "wrong-env")
	u01Exec(t, h.DB, `UPDATE delivery_v2_projects SET status='accepted' WHERE id='p-accepted';
 UPDATE delivery_v2_projects SET status='abandoned' WHERE id='p-abandoned';
 UPDATE delivery_v2_plan_items SET waived=true WHERE id='waived';
 UPDATE delivery_v2_plan_items SET action='install' WHERE id='other-action';
 UPDATE delivery_v2_plan_items SET script_name='uninstall' WHERE id='automatic';
 UPDATE delivery_v2_plan_items SET execution_status='pending' WHERE id='not-yet';
 UPDATE delivery_v2_plan_items SET execution_status='unconfirmed' WHERE id='unconfirmed';
 UPDATE delivery_v2_plan_items SET target_kind='container' WHERE id='other-kind';
 UPDATE delivery_v2_plan_items SET to_version='2.0' WHERE id='stale-version';
 UPDATE delivery_live_inventory SET target_kind='container' WHERE target_key='container';
 UPDATE delivery_live_inventory SET version_id='v2' WHERE target_key='stale-id';
 UPDATE delivery_live_inventory SET artifact_digest='other' WHERE target_key='stale-digest';
 UPDATE delivery_live_inventory SET product='other' WHERE target_key='other-product';
 UPDATE delivery_live_inventory SET environment_id='main' WHERE target_key='moved';
 DELETE FROM delivery_live_inventory WHERE target_key='gone'`)
	// Repeated source events must not multiply one live item.
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_events(project_id,environment_id,event_type) SELECT 'p-take',$1,'execution.started' FROM generate_series(1,3)`, env)
	u01SeedExecRun(t, h.DB, env, "other-run", "delivery_plan", "p-take", "manual_intervention", time.Now())
	if p := attentionPage(t, h, env, "", 0, 1); len(p.Items) != 1 || p.Items[0].PlanItemID != "take" {
		t.Fatal("ineligible/stale record")
	}
	enableOverviewCluster(t, h, env)
	propose(t, h, env, "v1")
	attentionPage(t, h, env, "", 1, 1)
	u01Exec(t, h.DB, `UPDATE env_integrations SET enabled=false WHERE scope=$1 AND kind='k8s_cluster'`, env)
	attentionPage(t, h, env, "", 0, 1)
	// This feed must not change or fold rows into existing business counters.
	var old observe.BusinessMetricsReport
	h.API("GET", "/api/v1/environments/"+env+"/metrics/business", nil, 200, &old)
	if old.ManualInterventionCount != 1 {
		t.Fatal("old execution metric changed")
	}
	t.Log("17 exclusions, one actionable plan item despite repeated events, cluster disable excludes manifest only, legacy manualInterventionCount unchanged")
}

func TestOverviewAttentionContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	offline := app.CollectOpenAPIDocument()
	const opPath = "/environments/{environment}/overview/attention"
	var actual map[string]any
	h.API("GET", "/api/v1/openapi.json", nil, 200, &actual)
	raw, err := json.Marshal(offline.Paths[opPath])
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]any
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatal(err)
	}
	online := actual["paths"].(map[string]any)[opPath]
	if len(expected) != 1 || !reflect.DeepEqual(expected, online) {
		t.Fatal("offline and live operation mismatch")
	}
	op := expected["get"].(map[string]any)
	if op["operationId"] != "getEnvironmentOverviewAttention" || op["x-hiops-scope"] != "environment" || !reflect.DeepEqual(op["x-hiops-permissions"], []any{"observe.metric:read"}) {
		t.Fatal("operation metadata")
	}
	for _, v := range []string{"limit", "cursor", "OverviewAttention"} {
		if !bytes.Contains(raw, []byte(v)) {
			t.Fatal("missing declaration", v)
		}
	}
	for _, v := range []string{"AttentionItem", "OverviewAttention", "AttentionCounts"} {
		if offline.Components.Schemas[v] == nil {
			t.Fatal("missing response", v)
		}
	}
}
