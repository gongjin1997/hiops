package api_test

import (
	"net/http"
	"testing"

	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

// TestW05StepTypesAvailabilityAndLibraryFilteringPostgres verifies W05 Step 1 / G02:
//   - GET /deploy/step-types excludes unimplemented step types and deprecated "common"
//   - Every returned step type carries available, unavailableReason, fixPath, deprecated, requires
//   - On a fresh environment with no online agent/Salt/scripts/K8s cluster, host/script/container steps
//     are marked available=false with Chinese unavailableReason and fixPath pointing to where to configure them.
func TestW05StepTypesAvailabilityAndLibraryFilteringPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)

	var resp struct {
		Items []execution.ExecutorDescriptor `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/step-types", nil, http.StatusOK, &resp)

	byType := map[string]execution.ExecutorDescriptor{}
	for _, it := range resp.Items {
		byType[it.Type] = it
	}

	// Deprecated "common" and unimplemented/internal types must NOT appear in template step library.
	for _, excluded := range []string{"common", "fileOps", "userOps", "updateConfig", "sendAPI", "createStack", "installMinion", "app", "releaseInstall", "serviceCheck"} {
		if _, found := byType[excluded]; found {
			t.Fatalf("step type %q must not appear in template step library before implementation / when deprecated", excluded)
		}
	}

	// Implemented control steps should be present and available.
	for _, want := range []string{"startStep", "sleepStep"} {
		d, ok := byType[want]
		if !ok {
			t.Fatalf("expected implemented step type %q in step-types, got %+v", want, resp.Items)
		}
		if !d.Available {
			t.Fatalf("expected %q to be available=true, got %+v", want, d)
		}
		if d.Deprecated {
			t.Fatalf("expected %q deprecated=false", want)
		}
	}

	// Implemented host/container steps without environment prerequisites must be listed as available=false with reason + fixPath.
	for _, wantUnavail := range []string{"script", "sendFile", "containerDeploy", "sqlTool", "copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions", "addGroup", "delGroup", "addUser", "delUser", "updateUser"} {
		d, ok := byType[wantUnavail]
		if !ok {
			t.Fatalf("expected implemented step type %q in step-types, got %+v", wantUnavail, resp.Items)
		}
		if d.Available {
			t.Fatalf("expected %q to be available=false on bare env without nodes/k8s, got %+v", wantUnavail, d)
		}
		if d.UnavailableReason == "" || d.FixPath == "" {
			t.Fatalf("expected %q to include non-empty unavailableReason and fixPath, got %+v", wantUnavail, d)
		}
	}
}
