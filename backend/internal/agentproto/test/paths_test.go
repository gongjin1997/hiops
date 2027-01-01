package agentproto_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"hiops/internal/agentproto"
)

func TestAgentV1Paths(t *testing.T) {
	for want, got := range map[string]string{
		"/agent/v1/claim":                    agentproto.ReleaseClaimPath,
		"/agent/v1/inventory":                agentproto.InventoryPath,
		"/agent/v1/heartbeat":                agentproto.HeartbeatPath,
		"/agent/v1/enrollment/claim":         agentproto.EnrollClaimPath,
		"/agent/v1/enrollment/observe":       agentproto.EnrollObservePath,
		"/agent/v1/provision/claim":          agentproto.ProvisionClaimPath,
		"/agent/v1/operations/":              agentproto.OperationPrefix,
		"/agent/v1/lifecycle/claim":          agentproto.LifecycleClaimPath,
		"/agent/v1/installed-services/claim": agentproto.InstalledServicesClaimPath,
		"/agent/v1/peer-probes/claim":        agentproto.PeerProbeClaimPath,
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	for want, suffix := range map[string]string{
		"/artifact":         agentproto.TaskArtifact,
		"/config":           agentproto.TaskConfig,
		"/software-package": agentproto.TaskSoftwarePackage,
		"/report":           agentproto.TaskReport,
	} {
		mux := http.NewServeMux()
		mux.HandleFunc(agentproto.TaskPattern+suffix, func(w http.ResponseWriter, r *http.Request) {
			if got := r.PathValue("task"); got != "a/b?#" {
				t.Errorf("task ID %q", got)
			}
			w.WriteHeader(http.StatusNoContent)
		})
		path := agentproto.TaskPath("a/b?#") + suffix
		if path != "/agent/v1/tasks/a%2Fb%3F%23"+want {
			t.Errorf("task path %q", path)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusNoContent {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}
