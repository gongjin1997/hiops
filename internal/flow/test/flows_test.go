package flow_test

import (
	"hiops/internal/flow"
	"testing"
)

func TestFlowGraph(t *testing.T) {
	tests := []struct {
		name  string
		nodes []flow.FlowNode
		valid bool
	}{
		{"independent roots and fan-in", []flow.FlowNode{{Key: "a", Kind: "checkpoint"}, {Key: "b", Kind: "checkpoint"}, {Key: "c", Kind: "checkpoint", After: []string{"a", "b"}}}, true},
		{"duplicate identifier", []flow.FlowNode{{Key: "a", Kind: "checkpoint"}, {Key: "a", Kind: "checkpoint"}}, false},
		{"missing predecessor", []flow.FlowNode{{Key: "b", Kind: "checkpoint", After: []string{"a"}}}, false},
		{"dependency cycle", []flow.FlowNode{{Key: "a", Kind: "checkpoint", After: []string{"b"}}, {Key: "b", Kind: "checkpoint", After: []string{"a"}}}, false},
		{"duplicate dependency", []flow.FlowNode{{Key: "a", Kind: "checkpoint"}, {Key: "b", Kind: "checkpoint", After: []string{"a", "a"}}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := flow.FlowSpec{Name: "交付", Steps: tc.nodes}
			if got := s.NormalizeForTest() == nil; got != tc.valid {
				t.Fatalf("valid=%v want %v", got, tc.valid)
			}
		})
	}
}
