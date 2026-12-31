package k8s_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/environment"
	"hiops/internal/testkit/sampleproduct"
)

func ownedWorkload(name string) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{
			"name": name, "namespace": "lab",
			"labels":      map[string]any{k8s.LabelManagedBy: "hiops", k8s.LabelEnv: "lab", k8s.LabelService: "api"},
			"annotations": map[string]any{k8s.AnnotationProduct: "orders"},
		},
		"spec": map[string]any{"replicas": 2},
	}
}

func TestWorkloadUpdateConflict(t *testing.T) {
	for _, tc := range []struct {
		change        string
		reads, writes int32
		wantErr       string
	}{
		{"status", 2, 2, ""}, {"rollback", 2, 2, ""},
		{"noStatusChange", 2, 1, "409"}, {"sameVersion", 2, 1, "409"},
		{"replacement", 2, 1, "409"}, {"owner", 2, 1, "归属"}, {"missing", 2, 1, "409"},
		{"deleting", 2, 1, "409"}, {"generation", 2, 1, "409"},
		{"spec", 2, 1, "409"}, {"annotation", 2, 1, "409"}, {"fieldOwner", 2, 1, "409"},
		{"conflictAgain", 2, 2, "409"}, {"forbidden", 1, 1, "403"},
		{"create", 1, 1, "409"},
	} {
		t.Run(tc.change, func(t *testing.T) {
			docs := []map[string]any{ownedWorkload("orders")}
			before, _ := json.Marshal(docs)
			var reads, writes atomic.Int32
			var seeding atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				live := ownedWorkload("orders")
				meta := live["metadata"].(map[string]any)
				meta["uid"], meta["resourceVersion"], meta["generation"] = "uid-a", "v1", 1
				manager := map[string]any{"manager": "hiops", "operation": "Apply"}
				meta["managedFields"] = []any{manager}
				live["spec"].(map[string]any)["activeDeadlineSeconds"] = int64(9007199254740992)
				live["status"] = map[string]any{"readyReplicas": 0}
				if seeding.Load() {
					if err := json.NewEncoder(w).Encode(live); err != nil {
						t.Error(err)
					}
					return
				}
				if r.Method == http.MethodGet {
					newer := reads.Add(1) > 1
					if tc.change == "create" || newer && tc.change == "missing" {
						w.WriteHeader(404)
						return
					}
					if newer {
						meta["resourceVersion"] = "v2"
						if tc.change != "noStatusChange" {
							live["status"] = map[string]any{"readyReplicas": 1}
						}
						meta["managedFields"] = []any{manager, map[string]any{"manager": "controller", "subresource": "status"}}
						switch tc.change {
						case "sameVersion":
							meta["resourceVersion"] = "v1"
						case "replacement":
							meta["uid"] = "uid-b"
						case "owner":
							meta["labels"].(map[string]any)[k8s.LabelEnv] = "other"
						case "deleting":
							meta["deletionTimestamp"] = "2026-12-31T12:00:00Z"
						case "generation":
							meta["generation"] = 2
						case "spec":
							live["spec"].(map[string]any)["activeDeadlineSeconds"] = int64(9007199254740993)
						case "annotation":
							meta["annotations"].(map[string]any)["another"] = "value"
						case "fieldOwner":
							manager["manager"] = "other"
						}
					}
				} else {
					n := writes.Add(1)
					if tc.change == "create" {
						if r.Method != http.MethodPost {
							t.Error("create used", r.Method)
						}
					} else {
						var patch map[string]any
						if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
							t.Error(err)
						}
						m, _ := patch["metadata"].(map[string]any)
						if r.Method != http.MethodPatch || m["resourceVersion"] != fmt.Sprintf("v%d", n) || m["uid"] != "uid-a" || patch["status"] != nil || m["managedFields"] != nil {
							t.Errorf("unexpected %s %#v", r.Method, patch)
						}
					}
					if tc.change == "forbidden" {
						w.WriteHeader(403)
						return
					}
					if n == 1 || tc.change == "conflictAgain" {
						w.WriteHeader(409)
						return
					}
					meta["resourceVersion"], meta["generation"] = "v3", 3
				}
				if err := json.NewEncoder(w).Encode(live); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			cluster := environment.ResolvedK8sCluster{APIServer: server.URL}
			var err error
			if tc.change == "rollback" {
				seeding.Store(true)
				previous, _, _, seedErr := k8s.ApplyRenderedObjects(t.Context(), cluster, docs, nil, "lab")
				seeding.Store(false)
				if seedErr != nil {
					t.Fatal(seedErr)
				}
				var ok bool
				ok, err = k8s.RollbackServiceObjects(t.Context(), cluster, docs, docs, previous, "lab")
				if !ok {
					t.Error("rollback incomplete")
				}
			} else {
				var result []k8s.TrackedWorkload
				_, result, _, err = k8s.ApplyRenderedObjects(t.Context(), cluster, docs, nil, "lab")
				if tc.wantErr == "" && (len(result) != 1 || result[0].UID != "uid-a" || result[0].ExpectedGeneration != 3 || result[0].DesiredReplicas != 2) {
					t.Error("workload", result)
				}
			}
			if (tc.wantErr == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.wantErr) || reads.Load() != tc.reads || writes.Load() != tc.writes {
				t.Errorf("reads=%d writes=%d err=%v", reads.Load(), writes.Load(), err)
			}
			if after, _ := json.Marshal(docs); string(after) != string(before) {
				t.Error("modified rendered snapshot")
			}
		})
	}
}

func TestPartialApplyPreservesConcurrentEdit(t *testing.T) {
	for _, change := range []string{"conflict", "alreadyApplied", "created"} {
		t.Run(change, func(t *testing.T) {
			fake := sampleproduct.NewKubernetes(t, "")
			var intercept atomic.Bool
			mutate := func(name string) {
				fake.MutateObject("StatefulSet", "lab", name, func(live map[string]any) {
					live["metadata"].(map[string]any)["resourceVersion"] = "newer"
					live["spec"].(map[string]any)["replicas"] = 7
				})
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/conflict") && !intercept.Swap(true) {
					mutate("conflict")
					if change == "alreadyApplied" {
						mutate("first")
					}
					if change == "created" {
						mutate("extra")
					}
				}
				fake.ServeHTTP(w, r)
			}))
			defer server.Close()
			cluster := environment.ResolvedK8sCluster{APIServer: server.URL}
			prev := []map[string]any{ownedWorkload("first"), ownedWorkload("conflict"), ownedWorkload("last")}
			if _, _, _, err := k8s.ApplyRenderedObjects(t.Context(), cluster, prev, nil, "lab"); err != nil {
				t.Fatal(err)
			}
			untouched, _ := fake.Object("StatefulSet", "lab", "last")
			current := []map[string]any{ownedWorkload("first"), ownedWorkload("extra"), ownedWorkload("conflict"), ownedWorkload("last")}
			for _, doc := range current {
				doc["spec"].(map[string]any)["replicas"] = 4
			}
			written, _, restored, err := k8s.ApplyRenderedObjects(t.Context(), cluster, current, prev, "lab")
			if err == nil || !strings.Contains(err.Error(), "409") || len(written) != 2 || restored != (change == "conflict") {
				t.Errorf("written=%v rollback=%v err=%v", written, restored, err)
			}
			expect := map[string]int{"first": 2, "conflict": 7, "last": 2}
			if change == "alreadyApplied" {
				expect["first"] = 7
			}
			if change == "created" {
				expect["extra"] = 7
			} else if _, exists := fake.Object("StatefulSet", "lab", "extra"); exists {
				t.Error("new object not removed")
			}
			for name, replicas := range expect {
				live, exists := fake.Object("StatefulSet", "lab", name)
				if !exists || live["spec"].(map[string]any)["replicas"] != float64(replicas) {
					t.Errorf("expected %d replicas on %s, got %v", replicas, name, live["spec"])
				}
			}
			last, _ := fake.Object("StatefulSet", "lab", "last")
			if last["metadata"].(map[string]any)["resourceVersion"] != untouched["metadata"].(map[string]any)["resourceVersion"] {
				t.Error("rollback rewrote an object never submitted by this attempt")
			}
		})
	}
}

func TestClusterWriteRequiresMatchingReply(t *testing.T) {
	reply := ownedWorkload("orders")
	meta := reply["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "uid-a", "v1"
	data, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body, detail string }{
		{"wrongObject", strings.Replace(string(data), `"name":"orders"`, `"name":"different"`, 1), "不一致"},
		{"extraObject", string(data) + "{}", "多余"},
		{"overLimit", string(data) + strings.Repeat(" ", 4<<20), "4 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var creates atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.WriteHeader(404)
					return
				}
				if r.Method != http.MethodPost || r.URL.Query().Get("fieldManager") != "hiops" {
					t.Error("unexpected request", r.Method)
				}
				creates.Add(1)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer s.Close()
			sent, tracked, rolledBack, err := k8s.ApplyRenderedObjects(t.Context(), environment.ResolvedK8sCluster{APIServer: s.URL}, []map[string]any{ownedWorkload("orders")}, nil, "lab")
			if creates.Load() != 1 || len(sent) != 0 || len(tracked) != 0 || rolledBack || err == nil || !strings.Contains(err.Error(), tc.detail) {
				t.Fatalf("creates=%d submitted=%d tracked=%d rollback=%v err=%v", creates.Load(), len(sent), len(tracked), rolledBack, err)
			}
		})
	}
}
