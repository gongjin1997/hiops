package exec

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestRouterMixedAgentAndSaltBatchPreservesOrder(t *testing.T) {
	var agentHosts, saltHosts []string
	exitZero := 0
	router := Router{
		Resolve: func(_ context.Context, targets []Target, _ Work) ([]Target, error) {
			out := make([]Target, len(targets))
			for i, tgt := range targets {
				out[i] = tgt
				if tgt.HostName == "salt-node-1" || tgt.HostName == "salt-node-2" {
					out[i].Channel = ChannelSalt
					out[i].SaltMinion = tgt.HostName
				} else {
					out[i].Channel = ChannelAgent
					out[i].NodeID = "node-" + tgt.HostName
				}
			}
			return out, nil
		},
		Agent: func(_ context.Context, targets []Target, work Work) ([]Receipt, error) {
			receipts := make([]Receipt, len(targets))
			for i, tgt := range targets {
				agentHosts = append(agentHosts, tgt.HostName)
				receipts[i] = Receipt{
					HostName: tgt.HostName,
					TargetID: "agent-target-" + tgt.HostName,
					JobID:    work.ID,
					Status:   "queued",
					ExitCode: &exitZero,
					Message:  "agent dispatched",
				}
			}
			return receipts, nil
		},
		Salt: func(_ context.Context, targets []Target, work Work) ([]Receipt, error) {
			receipts := make([]Receipt, len(targets))
			for i, tgt := range targets {
				saltHosts = append(saltHosts, tgt.HostName)
				receipts[i] = Receipt{
					HostName: tgt.HostName,
					TargetID: "salt-target-" + tgt.HostName,
					JobID:    work.ID,
					Status:   "queued",
					Message:  "salt dispatched",
				}
			}
			return receipts, nil
		},
	}

	targets := []Target{
		{HostName: "agent-node-1", Address: "10.0.0.1"},
		{HostName: "salt-node-1", Address: "10.0.0.2"},
		{HostName: "agent-node-2", Address: "10.0.0.3"},
		{HostName: "salt-node-2", Address: "10.0.0.4"},
	}
	receipts, err := router.Dispatch(t.Context(), targets, Work{
		ID:            "job-mixed-1",
		Environment:   "main",
		Kind:          WorkScript,
		ScriptContent: "echo ok",
		AllowSalt:     true,
	})
	if err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if len(receipts) != 4 {
		t.Fatalf("expected 4 receipts, got %d", len(receipts))
	}
	wantChannels := []Channel{ChannelAgent, ChannelSalt, ChannelAgent, ChannelSalt}
	for i, rec := range receipts {
		if rec.HostName != targets[i].HostName || rec.Address != targets[i].Address || rec.Channel != wantChannels[i] || rec.JobID != "job-mixed-1" {
			t.Fatalf("receipt[%d] mismatch: %+v", i, rec)
		}
	}
	if len(agentHosts) != 2 || len(saltHosts) != 2 {
		t.Fatalf("expected 2 agent + 2 salt hosts, got agent=%v salt=%v", agentHosts, saltHosts)
	}
}

func TestTxRouterMixedChannelsAndErrors(t *testing.T) {
	txRouter := TxRouter{
		Agent: func(_ context.Context, _ *sql.Tx, targets []Target, work Work) ([]Receipt, error) {
			out := make([]Receipt, len(targets))
			for i, tgt := range targets {
				out[i] = Receipt{TargetID: "a-" + tgt.HostName, JobID: work.ID, Status: "queued"}
			}
			return out, nil
		},
		Salt: func(_ context.Context, _ *sql.Tx, targets []Target, work Work) ([]Receipt, error) {
			out := make([]Receipt, len(targets))
			for i, tgt := range targets {
				out[i] = Receipt{TargetID: "s-" + tgt.HostName, JobID: work.ID, Status: "queued"}
			}
			return out, nil
		},
	}

	if _, err := txRouter.DispatchTx(t.Context(), nil, nil, Work{Kind: WorkFile}); !errors.Is(err, ErrEmptyTargets) {
		t.Fatalf("expected ErrEmptyTargets, got %v", err)
	}
	if _, err := txRouter.DispatchTx(t.Context(), nil, []Target{{HostName: "h1", Channel: ChannelAgent}}, Work{Kind: "bogus"}); !errors.Is(err, ErrUnsupportedWork) {
		t.Fatalf("expected ErrUnsupportedWork, got %v", err)
	}
	if _, err := txRouter.DispatchTx(t.Context(), nil, []Target{{HostName: "h1", Channel: "ssh"}}, Work{Kind: WorkScript}); !errors.Is(err, ErrUnsupportedChannel) {
		t.Fatalf("expected ErrUnsupportedChannel, got %v", err)
	}
	receipts, err := txRouter.DispatchTx(t.Context(), nil, []Target{
		{HostName: "h-salt", Address: "10.0.1.2", Channel: ChannelSalt},
		{HostName: "h-agent", Address: "10.0.1.1", Channel: ChannelAgent},
	}, Work{ID: "job-tx-1", Kind: WorkFile})
	if err != nil {
		t.Fatalf("DispatchTx failed: %v", err)
	}
	if len(receipts) != 2 || receipts[0].Channel != ChannelSalt || receipts[0].TargetID != "s-h-salt" ||
		receipts[1].Channel != ChannelAgent || receipts[1].TargetID != "a-h-agent" {
		t.Fatalf("unexpected receipts: %+v", receipts)
	}
}
