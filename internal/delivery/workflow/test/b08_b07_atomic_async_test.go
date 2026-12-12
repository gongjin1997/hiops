package workflow_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB08AtomicInventoryCallbackRollbackAndConsistentReadPostgres verifies B08:
// - Injecting an error into SiteService.RecordExecutionSuccessTx rolls back the kernel target commit;
// - A concurrent reader goroutine NEVER observes plan_item='succeeded' without a matching live inventory row;
// - The subsequent advance succeeds and commits both plan_item and live inventory atomically.
func TestB08AtomicInventoryCallbackRollbackAndConsistentReadPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	artBody := "b08-atomic-payload\n"
	scBody := "#!/bin/sh\nset -eu\necho b08-ok\n"
	rel := writeManifestFixture(t, h.KitRoot, "b08/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b08-prod",
		"name":          "原子台账测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "svc.conf", "service_name": "svc-atom", "version": "1.0.0",
			"path": "/svc.conf", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "svc-atom", "app": "b08-prod", "tier": "M3", "deployMode": "release",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "svc-atom-install", "service": "svc-atom", "action": "install", "type": "shell",
			"path": "/install.sh", "sha256": sha256Hex(scBody),
		}},
	}, map[string]string{"/svc.conf": artBody, "/install.sh": scBody})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b08-prod", "versionId": ver.ID,
		"bindings": []map[string]any{{"serviceName": "svc-atom", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b08-atomic-proj", "product": "b08-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)

	// Inject a one-shot error inside RecordExecutionSuccessTx!
	var failOnce atomic.Int32
	h.Server.SiteService().OnBeforeRecordInventoryTx = func(_ context.Context, _ *sql.Tx, entry site.LiveInventoryEntry) error {
		if entry.ServiceName == "svc-atom" && failOnce.Add(1) == 1 {
			return errors.New("模拟现网台账写入故障（应触发内核事务回滚）")
		}
		return nil
	}
	defer func() { h.Server.SiteService().OnBeforeRecordInventoryTx = nil }()

	// Concurrent reader continuously asserts atomicity: NEVER plan_item=succeeded without live inventory row!
	stopReader := make(chan struct{})
	var inconsistent atomic.Int64
	var reads atomic.Int64
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			select {
			case <-stopReader:
				return
			default:
			}
			var gap int
			if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_plan_items pi
WHERE pi.project_id=$1 AND pi.execution_status='succeeded'
  AND NOT EXISTS (
    SELECT 1 FROM delivery_live_inventory inv
    WHERE inv.env_id=pi.env_id AND inv.service_name=pi.service_name AND inv.target_key=pi.target_key
  )`, proj.ID).Scan(&gap); err == nil {
				reads.Add(1)
				if gap > 0 {
					inconsistent.Add(int64(gap))
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	settled := waitProjectSettled(t, h, proj.ID, 45*time.Second)

	close(stopReader)
	<-readerDone

	if failOnce.Load() < 2 {
		t.Fatalf("expected inventory callback to fail once and succeed on retry, calls=%d", failOnce.Load())
	}
	if inconsistent.Load() != 0 {
		t.Fatalf("observed %d inconsistent snapshots (plan_item=succeeded without live inventory) across %d reads", inconsistent.Load(), reads.Load())
	}
	if settled.Status != workflow.StatusPendingAcceptance || len(settled.PlanItems) != 1 || settled.PlanItems[0].ExecutionStatus != "succeeded" {
		t.Fatalf("expected settled project pending_acceptance with succeeded item, got status=%s items=%+v", settled.Status, settled.PlanItems)
	}
	var invVer, invSnapDigest string
	if err := h.DB.QueryRowContext(ctx, `SELECT version, param_snapshot_digest FROM delivery_live_inventory WHERE env_id=$1 AND service_name='svc-atom' AND target_key=$2`,
		h.EnvID, nodeName).Scan(&invVer, &invSnapDigest); err != nil {
		t.Fatalf("expected live inventory row after atomic commit: %v", err)
	}
	if invVer != "1.0.0" || invSnapDigest == "" {
		t.Fatalf("unexpected live inventory entry: version=%q paramSnapshotDigest=%q", invVer, invSnapDigest)
	}
}
