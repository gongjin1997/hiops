//go:build capiintegration

package legacyappmodel

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"
)

type eksCAPIIntegrationTransport struct {
	base               http.RoundTripper
	dropNextCreate     bool
	posts, gets, other int
}

func (t *eksCAPIIntegrationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(req)
	switch req.Method {
	case http.MethodPost:
		t.posts++
		if err == nil && t.dropNextCreate && res.StatusCode == http.StatusCreated {
			t.dropNextCreate = false
			res.Body.Close()
			return nil, errors.New("fixture dropped the API's recorded HTTP 201")
		}
	case http.MethodGet:
		t.gets++
	default:
		t.other++
	}
	return res, err
}

func TestEKSCAPIIsolatedManagementCluster(t *testing.T) {
	cfg, plan := eksCAPIExample()
	cfg.URL = os.Getenv("LIVEOPS_EKS_CAPI_TEST_URL")
	cfg.Namespace = os.Getenv("LIVEOPS_EKS_CAPI_TEST_NAMESPACE")
	cfg.BearerToken = os.Getenv("LIVEOPS_EKS_CAPI_TEST_TOKEN")
	cfg.CAPEM = os.Getenv("LIVEOPS_EKS_CAPI_TEST_CA")
	cfg.ClusterClass = "in-memory"
	cfg.Version = "v1.32.4"
	cfg.VariableMappings = nil
	cfg.StaticVariables = nil
	plan["buyNum"] = "1"
	cfg.PlanConstants["regionCode"] = plan["regionCode"]
	cfg.PlanConstants["isSupportStorage"] = plan["isSupportStorage"]
	mode := os.Getenv("LIVEOPS_EKS_CAPI_TEST_MODE")
	if !componentDNSLabel.MatchString(cfg.Namespace) || cfg.CAPEM == "" || (mode != "schema" && mode != "reconciled") {
		t.Fatal("set all isolated fixture variables and choose schema or reconciled mode")
	}
	k, err := newEKSCAPI(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tracking := &eksCAPIIntegrationTransport{base: k.client.Transport, dropNextCreate: true}
	k.client.Transport = tracking
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	permit := func(context.Context) (bool, error) { return true, nil }
	receipt, err := k.submit(ctx, plan, eksCAPITestAttempt, permit)
	if err != nil || receipt.Outcome != CSBStackUnknown || tracking.dropNextCreate || tracking.posts != 1 {
		t.Fatalf("write then drop the real API response: %+v %v (%d writes)", receipt, err, tracking.posts)
	}
	uid, found, err := k.recover(ctx, plan, eksCAPITestAttempt)
	if err != nil || !found || !componentUID.MatchString(uid) || tracking.posts != 1 {
		t.Fatalf("recover real API UID %q, found=%t, err=%v", uid, found, err)
	}
	if other, found, err := k.recover(ctx, plan, eksCAPIWrongAttempt); err != nil || found || other != "" {
		t.Fatalf("adopted a Cluster from another attempt: %s %t %v", other, found, err)
	}
	duplicate, err := k.submit(ctx, plan, eksCAPIWrongAttempt, permit)
	if err != nil || duplicate.Outcome != CSBStackRejected || duplicate.Status != "cluster-conflict" || tracking.posts != 2 {
		t.Fatalf("duplicate name receipt: %+v %v (%d writes)", duplicate, err, tracking.posts)
	}
	if r, err := k.observe(ctx, plan, eksCAPITestAttempt, eksCAPIWrongUID); err != nil || r.Outcome != CSBStackFailed {
		t.Fatalf("expected unrelated UID to fail: %+v %v", r, err)
	}
	for {
		r, err := k.observe(ctx, plan, eksCAPITestAttempt, uid)
		if err != nil || tracking.posts != 2 || tracking.other != 0 {
			t.Fatalf("observation wrote to Kubernetes: %+v %v", r, err)
		}
		if mode == "schema" {
			if r.Outcome != CSBStackWaiting || r.Terminal {
				t.Fatalf("a stored Cluster without controller status must still be waiting: %+v", r)
			}
			t.Logf("K3s persisted Cluster UID %s. This mode exercises the upstream CRD schema and leaves the Cluster waiting.", uid)
			break
		}
		if r.Outcome == CSBStackSucceeded && r.Terminal && r.Status == "2" && r.ID == uid {
			t.Logf("upstream controllers reconciled Cluster UID %s to status 2", uid)
			break
		}
		if r.Terminal {
			t.Fatalf("Cluster stopped before readiness: %+v", r)
		}
		select {
		case <-ctx.Done():
			out, status := k.clusterRequest(t.Context(), http.MethodGet, plan["clusterName"], nil, http.StatusOK)
			t.Fatalf("Cluster readiness timeout: HTTP %d generation=%v phase=%s conditions=%v", status,
				out.componentObject("metadata")["generation"], out.componentObject("status").string("phase"), out.componentObject("status")["conditions"])
		case <-time.After(2 * time.Second):
		}
	}
	t.Logf("HTTP writes=%d (one real create and one intentional conflict), reads=%d, other verbs=%d", tracking.posts, tracking.gets, tracking.other)
}
