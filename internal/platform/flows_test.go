package platform

import "testing"

func TestFlowGraph(t *testing.T) {
	tests := []struct {
		name  string
		nodes []flowNode
		valid bool
	}{
		{"independent roots and fan-in", []flowNode{{Key: "a", Kind: "checkpoint"}, {Key: "b", Kind: "checkpoint"}, {Key: "c", Kind: "checkpoint", After: []string{"a", "b"}}}, true},
		{"duplicate identifier", []flowNode{{Key: "a", Kind: "checkpoint"}, {Key: "a", Kind: "checkpoint"}}, false},
		{"missing predecessor", []flowNode{{Key: "b", Kind: "checkpoint", After: []string{"a"}}}, false},
		{"dependency cycle", []flowNode{{Key: "a", Kind: "checkpoint", After: []string{"b"}}, {Key: "b", Kind: "checkpoint", After: []string{"a"}}}, false},
		{"duplicate dependency", []flowNode{{Key: "a", Kind: "checkpoint"}, {Key: "b", Kind: "checkpoint", After: []string{"a", "a"}}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := flowSpec{Name: "交付", Steps: tc.nodes}
			if got := s.normalize() == nil; got != tc.valid {
				t.Fatalf("valid=%v want %v", got, tc.valid)
			}
		})
	}
}
