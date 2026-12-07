package platform

import (
	"encoding/json"
	"testing"
)

func TestReleaseAggregate(t *testing.T) {
	cases := []struct {
		current                                              string
		cancel                                               bool
		total, queued, running, succeeded, failed, cancelled int
		want                                                 string
	}{
		{"queued", false, 2, 2, 0, 0, 0, 0, "queued"},
		{"running", false, 2, 2, 0, 0, 0, 0, "running"},
		{"queued", false, 2, 1, 1, 0, 0, 0, "running"},
		{"running", true, 2, 0, 0, 2, 0, 0, "succeeded"},
		{"running", true, 2, 0, 0, 1, 0, 1, "cancelled"},
		{"running", true, 2, 0, 0, 0, 1, 1, "failed"},
	}
	for _, tc := range cases {
		got := releaseAggregate(tc.current, tc.cancel, tc.total, tc.queued, tc.running, tc.succeeded, tc.failed, tc.cancelled)
		if got != tc.want {
			t.Errorf("aggregate %v=%s", tc, got)
		}
	}
}

func TestReleaseIntentCanonicalTargetOrder(t *testing.T) {
	input := releaseInput{Name: "sample", Application: "demo", Environment: "staging", ArtifactID: "a1", ConfigVersionID: "v1", NodeIDs: []string{"b", "a"}}
	if err := normalizeReleaseInput(&input); err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(input)
	input.NodeIDs = []string{"a", "b"}
	if err := normalizeReleaseInput(&input); err != nil {
		t.Fatal(err)
	}
	second, _ := json.Marshal(input)
	if releaseHash(first) != releaseHash(second) {
		t.Fatal("equivalent node selection hashes differently")
	}
	input.NodeIDs = []string{"a", "a"}
	if err := normalizeReleaseInput(&input); err == nil {
		t.Fatal("duplicated node was accepted")
	}
}
