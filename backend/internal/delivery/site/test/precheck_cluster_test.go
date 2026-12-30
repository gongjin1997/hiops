package site_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

// An operator changes cluster configuration or adopts a proposal while
// the API server is responding. The report must cover the inputs it read.
func TestPrecheckClusterSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	ctx := t.Context()
	s := h.Server.Sites
	edits := make(chan func(context.Context) error, 1)
	results := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case edit := <-edits:
			timeout, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			results <- edit(timeout)
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/integrations/k8s_cluster", map[string]any{
		"enabled": true, "config": map[string]any{"apiServer": server.URL, "namespace": "original"},
		"credentials": map[string]any{"bearerToken": "fixture"},
	}, http.StatusOK, nil)
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_product_versions(id,product,version,status,manifest_sha256)
 VALUES('v','shop','1','ready',repeat('a',64)),('v2','another','1','ready',repeat('b',64));
 INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode,container_manifest)
 VALUES('web-1','v','web','container','web.yaml'),('other-1','v2','unrelated','container','other.yaml');
 INSERT INTO delivery_version_files(id,version_id,service_name,kind,rel_path,sha256,content)
 VALUES('f','v','web','container_manifest','web.yaml',encode(sha256('kind: ConfigMap'::bytea),'hex'),'kind: ConfigMap')`); err != nil {
		t.Fatal(err)
	}
	content := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web}\ndata: {mode: original}\n"
	if _, err := k8s.CreateManualRevision(ctx, h.DB, h.EnvID, "web", content, "original", httpx.Actor{ID: "actor"}); err != nil {
		t.Fatal(err)
	}
	proposal := sampleproduct.SeedManifestProposal(t, h, h.EnvID, "web", "v", "1", content+"# next\n", "actor")
	// The probe callback needs this very connection. No open transaction
	// should be waiting for a network response.
	previous := s.DB.Stats().MaxOpenConnections
	s.DB.SetMaxOpenConns(1)
	defer s.DB.SetMaxOpenConns(previous)
	check := func(edit func(context.Context) error, active, pending int) {
		t.Helper()
		before, err := s.PrecheckInputDigestForTest(ctx, h.EnvID, "v")
		if err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			edits <- edit
		}
		run, err := s.RunProjectPrecheck(ctx, h.EnvID, "v", "", "actor", "operator", "user")
		if err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			select {
			case err := <-results:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("cluster not probed")
			}
		}
		if !run.GateSatisfied {
			t.Fatal("fixture should pass with at most a proposal warning")
		}
		if run.InputDigest != before {
			t.Error("a later edit was covered by an earlier probe")
		}
		found := 0
		for _, item := range run.Items {
			if item.Category != "k8s_manifest" {
				continue
			}
			found++
			var details struct{ ActiveRevision, PendingCount int }
			if err := json.Unmarshal(item.Details, &details); err != nil || details.ActiveRevision != active || details.PendingCount != pending ||
				(pending > 0 && item.Status != site.PrecheckWarning) || (pending == 0 && item.Status != site.PrecheckPassed) {
				t.Errorf("manifest status=%s revision=%d pending=%d want %d/%d", item.Status, details.ActiveRevision, details.PendingCount, active, pending)
			}
		}
		if found != 1 {
			t.Fatalf("manifest checks=%d", found)
		}
		ok, issues := s.CheckServicesPrecheckGate(ctx, h.EnvID, "v", []string{"web"})
		if edit != nil && (ok || len(issues) != 1 || issues[0].Code != "precheck_stale") {
			t.Errorf("edit during probe must require a new precheck, ok=%t issues=%v", ok, issues)
		}
		if edit == nil && (!ok || len(issues) != 0) {
			t.Errorf("stable snapshot rejected: %v", issues)
		}
	}
	check(func(ctx context.Context) error {
		_, err := s.DB.ExecContext(ctx, `UPDATE env_integrations SET config=jsonb_set(config,'{namespace}','"changed"')
 WHERE kind='k8s_cluster' AND scope=$1`, h.EnvID)
		return err
	}, 1, 1)
	check(func(ctx context.Context) error {
		_, err := k8s.DecideRevision(ctx, s.DB, h.EnvID, "web", proposal.ID, k8s.RevisionStatusActive, httpx.Actor{ID: "actor"})
		return err
	}, 1, 1)
	check(nil, 2, 0)
	// 一个新提议在采用前不改变执行输入。
	sampleproduct.SeedManifestProposal(t, h, h.EnvID, "web", "v", "1", content+"# review only\n", "actor")
	if ok, issues := s.CheckServicesPrecheckGate(ctx, h.EnvID, "v", []string{"web"}); !ok || len(issues) > 0 {
		t.Errorf("unadopted proposal invalidated the active manifest: %v", issues)
	}
	check(nil, 2, 1)
	if _, err := k8s.CreateManualRevision(ctx, h.DB, h.EnvID, "unrelated", content, "not in v", httpx.Actor{ID: "actor"}); err != nil {
		t.Fatal(err)
	}
	if ok, issues := s.CheckServicesPrecheckGate(ctx, h.EnvID, "v", []string{"web"}); !ok || len(issues) > 0 {
		t.Errorf("unrelated manifest invalidated container precheck: %v", issues)
	}
	// 集群连接按当前环境编号读取。另一个环境的变动不应让本次预检失效。
	other := "env:" + h.EnvID
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO env_environments(id,name) VALUES ($1,'another')`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO env_integrations(scope,kind,enabled,config) VALUES ($1,'k8s_cluster',true,'{}')`, other); err != nil {
		t.Fatal(err)
	}
	if ok, issues := s.CheckServicesPrecheckGate(ctx, h.EnvID, "v", []string{"web"}); !ok || len(issues) > 0 {
		t.Errorf("another environment changed local precheck: %v", issues)
	}
	// 容器项目必须能读到修订。查询失败时不能沿用上一次通过的结果。
	if _, err := h.DB.ExecContext(ctx, `ALTER TABLE delivery_k8s_manifest_revisions RENAME TO failed_manifest_read`); err != nil {
		t.Fatal(err)
	}
	if ok, issues := s.CheckServicesPrecheckGate(ctx, h.EnvID, "v", []string{"web"}); ok || len(issues) != 1 || issues[0].Code != "PRECHECK_DIGEST_ERROR" {
		t.Errorf("manifest read error admitted: ok=%t issues=%v", ok, issues)
	}
}
