package software_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/agent/software"
	"hiops/internal/agentproto"
)

func TestLifecycleTransportReportsLocalServiceResult(t *testing.T) {
	const localUnit = "fixture-service.service"
	const token = "fixture-only-lifecycle-token"
	const taskID = "fixture-task"
	const action = "reload"
	lease := strings.Repeat("a", 64)
	receipts := make(chan agentproto.LifecycleResult, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("X-Node-ID") != "fixture-node" ||
			r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case agentproto.LifecycleClaimPath:
			_ = json.NewEncoder(w).Encode(struct {
				Work agentproto.LifecycleWork `json:"work"`
			}{agentproto.LifecycleWork{ID: taskID, Lease: lease, Action: action, Application: "fixture", Environment: "staging"}})
		case agentproto.LifecycleResultPath + taskID:
			var receipt agentproto.LifecycleResult
			if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			receipts <- receipt
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	reloads := 0
	rejectAfterDispatch := false
	controller := newSystemd("", func(_ context.Context, args ...string) ([]byte, error) {
		if args[len(args)-1] != localUnit {
			return nil, fmt.Errorf("unexpected service unit: %v", args)
		}
		switch args[3] {
		case "show":
			return []byte(fmt.Sprintf("Id=%s\nLoadState=loaded\nActiveState=active\n", localUnit)), nil
		case action:
			reloads++
			if rejectAfterDispatch {
				return nil, fmt.Errorf("fixture: control result unobserved")
			}
			return nil, nil
		default:
			return nil, fmt.Errorf("unexpected local action: %v", args)
		}
	})
	key := serviceKey{Application: "fixture", Environment: "staging"}
	client := software.NewManagerForTest(
		Options{NodeID: "fixture-node", Token: token},
		server.URL, server.Client(),
		map[serviceKey]servicePolicy{key: {Unit: localUnit, RestartSeconds: 1}},
		controller, nil,
	)
	cases := []struct {
		name                string
		controls            map[serviceKey]servicePolicy
		rejectAfterDispatch bool
		want                agentproto.LifecycleResult
	}{
		{"local reload succeeds", client.Services, false, agentproto.LifecycleResult{Lease: lease, State: "active", Success: true}},
		{"missing policy fails before dispatch", nil, false, agentproto.LifecycleResult{Lease: lease}},
		{"reload error after dispatch leaves unknown", client.Services, true, agentproto.LifecycleResult{Lease: lease, Uncertain: true}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			client.Services = test.controls
			rejectAfterDispatch = test.rejectAfterDispatch
			if err := client.ServeLifecycleOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			select {
			case receipt := <-receipts:
				if receipt != test.want {
					t.Fatalf("received %+v, want %+v", receipt, test.want)
				}
			default:
				t.Fatal("node did not report its service action")
			}
		})
	}
	if reloads != 2 {
		t.Fatalf("expected only two dispatches, got %d", reloads)
	}

}
