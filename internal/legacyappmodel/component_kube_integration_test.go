//go:build kubeintegration

package legacyappmodel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

type componentFixtureTransport func(*http.Request) (*http.Response, error)

func (f componentFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestComponentKubeRealK3S(t *testing.T) {
	endpoint := os.Getenv("LIVEOPS_COMPONENT_KUBE_TEST_ENDPOINT")
	if endpoint == "" {
		t.Fatal("set the dedicated Kubernetes integration fixture variables before running the integration suite")
	}
	namespace, container := os.Getenv("LIVEOPS_COMPONENT_KUBE_TEST_NAMESPACE"), os.Getenv("LIVEOPS_COMPONENT_KUBE_TEST_CONTAINER")
	if !strings.HasPrefix(namespace, "liveops-fixture-") || !strings.HasPrefix(container, "liveops-component-k3s-") {
		t.Fatal("isolated component fixture namespace and container are required")
	}
	cfg := ComponentKubeConfig{Endpoint: endpoint, Namespace: namespace, Authorization: "Bearer " + os.Getenv("LIVEOPS_COMPONENT_KUBE_TEST_TOKEN"),
		CAPEM: os.Getenv("LIVEOPS_COMPONENT_KUBE_TEST_CA"), ImagePrefixes: []string{"fixture.local/component/"},
		ServicePorts: []ComponentPort{{Name: "http", Port: 8080, TargetPort: 8080}}}
	base, err := newComponentKube(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if _, code := base.request(ctx, http.MethodGet, "/api/v1/namespaces/default/services", "kubernetes", nil, http.StatusOK); code != http.StatusForbidden {
		t.Fatalf("fixture credential did not enforce namespace boundary: HTTP %d", code)
	}
	kubectl := func(t *testing.T, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", container, "kubectl", "-n", namespace}, args...)...)
		stdout, err := cmd.Output()
		if err != nil {
			t.Fatalf("isolated Kubernetes fixture inspection failed: %v", err)
		}
		return stdout
	}
	for _, kind := range []string{"deployment", "statefulSet"} {
		t.Run(kind, func(t *testing.T) {
			spec := componentKubeFixtureSpec(kind, "fixture-"+strings.ToLower(kind))
			if kind == "statefulSet" {
				spec.MinReadySeconds = new(4)
			}
			spec.CPU = new(0.01)
			spec.Memory = new(16)
			attempt := componentFixtureAttempt
			if kind == "statefulSet" {
				attempt = componentFixtureOtherAttempt
			}
			k, err := newComponentKube(cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			// Test a real successful API write whose reply never reaches the
			// adapter. All later reads use the original server and RBAC.
			transport := k.client.Transport
			createCalls := map[string]int{}
			k.client.Transport = componentFixtureTransport(func(req *http.Request) (*http.Response, error) {
				response, err := transport.RoundTrip(req)
				if req.Method == http.MethodPost {
					createCalls[req.URL.Path]++
					if err == nil && response.StatusCode == http.StatusCreated && kind == "deployment" &&
						(req.URL.Path == k.workload(spec, attempt).collection || req.URL.Path == "/api/v1/namespaces/"+namespace+"/services") {
						_ = response.Body.Close()
						return nil, io.ErrUnexpectedEOF
					}
				}
				return response, err
			})
			var permitted bool
			first, err := k.submit(ctx, spec, attempt, func(context.Context) (bool, error) {
				permitted = true
				return true, nil
			})
			if !permitted || err != nil {
				t.Fatalf("workload durable handoff failed: %+v %v", first, err)
			}
			id := first.ID
			wantInitial := CSBStackAccepted
			if kind == "deployment" {
				wantInitial = CSBStackUnknown
				var ok bool
				id, ok, err = k.recover(ctx, spec, attempt)
				if !ok || err != nil {
					t.Fatalf("original workload could not be recovered: %t %v", ok, err)
				}
			}
			if first.Outcome != wantInitial || !componentUID.MatchString(id) {
				t.Fatalf("Kubernetes did not accept or return an exact workload: %+v %q", first, id)
			}
			_, found, err := k.recover(ctx, spec, "a59350484e6a48728fb273c938db8841")
			if found || err != nil {
				t.Fatalf("Kubernetes object was found for an unrelated attempt: %t %v", found, err)
			}
			paused, err := k.observe(ctx, spec, attempt, id, nil, nil)
			if paused.Outcome != CSBStackWaiting || len(paused.ComponentServices) != 0 || err != nil {
				t.Fatalf("paused job tried to publish services: %+v %v", paused, err)
			}
			permissions, seen := map[string]bool{}, map[string]string{}
			grant := func(_ context.Context, name string) (bool, error) {
				if permissions[name] {
					t.Errorf("a durable service create permission was requested twice for %q", name)
					return false, nil
				}
				permissions[name] = true
				return true, nil
			}
			states := []CSBStackOutcome{paused.Outcome}
			for {
				receipt, err := k.observe(ctx, spec, attempt, id, seen, grant)
				if err != nil || receipt.ID != id || receipt.Outcome != CSBStackSucceeded && receipt.Outcome != CSBStackWaiting && receipt.Outcome != CSBStackUnknown {
					t.Fatalf("registered workload observation failed: %+v %v", receipt, err)
				}
				for name, uid := range receipt.ComponentServices {
					seen[name] = uid
				}
				if receipt.Outcome != states[len(states)-1] {
					states = append(states, receipt.Outcome)
				}
				if receipt.Outcome == CSBStackSucceeded {
					break
				}
				select {
				case <-time.After(300 * time.Millisecond):
				case <-ctx.Done():
					workload := k.workload(spec, attempt)
					exact, _ := base.request(context.Background(), http.MethodGet, workload.collection, workload.name, nil, http.StatusOK)
					t.Fatalf("real workload readiness timed out; conditions=%v", exact.componentObject("status"))
				}
			}
			mustServices := k.services(spec, attempt)
			if len(seen) != len(mustServices) || len(permissions) != len(mustServices) ||
				createCalls[k.workload(spec, attempt).collection] != 1 ||
				createCalls["/api/v1/namespaces/"+namespace+"/services"] != len(mustServices) {
				t.Fatalf("unexpected create count or unknown service receipts: creates=%v services=%v", createCalls, seen)
			}
			if kind == "deployment" && !slices.Contains(states, CSBStackUnknown) {
				t.Fatal("lost first service response was never seen")
			}
			var pods document
			json.Unmarshal(kubectl(t, "get", "pods", "-l", componentPodLabelKey+"="+attempt, "-o", "json"), &pods)
			podItems := pods.componentObjects("items")
			if len(podItems) != spec.Instances {
				t.Fatalf("controller did not create two real Pods: %d", len(podItems))
			}
			for _, pod := range podItems {
				status := pod.componentObject("status")
				if status.string("phase") != "Running" || len(status.componentObjects("containerStatuses")) != 1 ||
					status.componentObjects("containerStatuses")[0]["ready"] != true {
					t.Fatalf("reported workload is missing a live ready container: %v", status)
				}
			}
			service, code := base.request(ctx, http.MethodGet, mustServices[0].collection, spec.Name, nil, http.StatusOK)
			ip := service.componentObject("spec").string("clusterIP")
			if code != 200 || ip == "" || ip == "None" {
				t.Fatal("published service did not receive a live cluster IP")
			}
			var endpoints document
			json.Unmarshal(kubectl(t, "get", "endpointslice", "-l", "kubernetes.io/service-name="+spec.Name, "-o", "json"), &endpoints)
			var readyEndpoints int
			for _, slice := range endpoints.componentObjects("items") {
				for _, endpoint := range slice.componentObjects("endpoints") {
					conds := endpoint.componentObject("conditions")
					if conds["ready"] == true {
						readyEndpoints++
					}
				}
			}
			if readyEndpoints != spec.Instances {
				t.Fatalf("service has %d ready endpoints, expected %d", readyEndpoints, spec.Instances)
			}
			podName := podItems[0].componentObject("metadata").string("name")
			probeCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
			defer cancel()
			for {
				cmd := exec.CommandContext(probeCtx, "docker", "exec", container, "kubectl", "-n", namespace,
					"exec", podName, "--", "wget", "-T", "3", "-qO-", "http://"+ip+":8080/fixture")
				file, err := cmd.Output()
				if err == nil && strings.TrimSpace(string(file)) == "liveops-component-fixture" {
					break
				}
				select {
				case <-time.After(400 * time.Millisecond):
				case <-probeCtx.Done():
					t.Fatal("published service did not return the synthetic server's local content")
				}
			}
			t.Logf("type=%s workloadUID=%s observedStates=%v realRunningPods=%d readyEndpoints=%d serviceUIDs=%v workloadPOST=1 servicesPOST=%d httpReply=verified", kind, id, states, len(podItems), readyEndpoints, seen, len(mustServices))
		})
	}
}
