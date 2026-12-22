package release_test

import (
	"encoding/json"
	"hiops/internal/release"
	"strings"
	"testing"
	"unicode/utf8"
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
		got := release.ReleaseAggregate(tc.current, tc.cancel, tc.total, tc.queued, tc.running, tc.succeeded, tc.failed, tc.cancelled)
		if got != tc.want {
			t.Errorf("aggregate %v=%s", tc, got)
		}
	}
}

func TestReleaseIntentCanonicalTargetOrder(t *testing.T) {
	input := release.ReleaseInput{Name: "sample", Application: "demo", Environment: "staging", ArtifactID: "a1", ConfigVersionID: "v1", NodeIDs: []string{"b", "a"}}
	if err := release.NormalizeReleaseInput(&input); err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(input)
	input.NodeIDs = []string{"a", "b"}
	if err := release.NormalizeReleaseInput(&input); err != nil {
		t.Fatal(err)
	}
	second, _ := json.Marshal(input)
	if release.ReleaseHash(first) != release.ReleaseHash(second) {
		t.Fatal("equivalent node selection hashes differently")
	}
	input.NodeIDs = []string{"b", " a", "a", "", "b"}
	if err := release.NormalizeReleaseInput(&input); err != nil {
		t.Fatalf("repeated and blank nodes should be dropped, got %v", err)
	}
	third, _ := json.Marshal(input)
	if release.ReleaseHash(first) != release.ReleaseHash(third) {
		t.Fatalf("repeated node selection hashes differently: %v", input.NodeIDs)
	}
	input.NodeIDs = []string{" ", ""}
	if err := release.NormalizeReleaseInput(&input); err == nil {
		t.Fatal("empty node selection was accepted")
	}
}

func TestReleaseInputNamesTheInvalidField(t *testing.T) {
	base := release.ReleaseInput{Name: "sample", Application: "demo", Environment: "staging", ArtifactID: "a1", ConfigVersionID: "v1", NodeIDs: []string{"a"}}
	cases := []struct {
		edit func(*release.ReleaseInput)
		want string
	}{
		{func(in *release.ReleaseInput) { in.Name = "a\x01" }, "发布名称"},
		{func(in *release.ReleaseInput) { in.Application = "-bad" }, "应用标识"},
		{func(in *release.ReleaseInput) { in.Environment = "a/b" }, "部署目标环境"},
		{func(in *release.ReleaseInput) { in.ArtifactID = "" }, "制品"},
		{func(in *release.ReleaseInput) { in.ConfigVersionID = "v\x01" }, "配置版本"},
		// Agents have no installer for this format (D79).
		{func(in *release.ReleaseInput) { in.PackageFormat = "generic-tar" }, "软件包格式"},
	}
	for _, tc := range cases {
		input := base
		input.NodeIDs = append([]string(nil), base.NodeIDs...)
		tc.edit(&input)
		err := release.NormalizeReleaseInput(&input)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want error naming %q, got %v", tc.want, err)
		}
	}
}

// R-10: the name and the config version may be left out.
func TestReleaseInputNameAndConfigOptional(t *testing.T) {
	input := release.ReleaseInput{Name: " ", Application: "demo", Environment: "staging", ArtifactID: "a1", ConfigVersionID: " ", NodeIDs: []string{"a"}}
	if err := release.NormalizeReleaseInput(&input); err != nil {
		t.Fatalf("blank name and config should be accepted: %v", err)
	}
	if input.Name != "" || input.ConfigVersionID != "" {
		t.Fatalf("blank values not trimmed: %+v", input)
	}
}

func TestConciseReleaseMessageKeepsReportsAcceptable(t *testing.T) {
	if got := release.ConciseReleaseMessage("  安装失败:\n\texit status 1\r\n  "); got != "安装失败: exit status 1" {
		t.Fatalf("multi-line message not folded: %q", got)
	}
	if got := release.ConciseReleaseMessage("\n\t "); got != "节点已上报状态" {
		t.Fatalf("blank message not replaced: %q", got)
	}
	long := strings.Repeat("错误", 300)
	got := release.ConciseReleaseMessage(long)
	if len(got) > 400 || !utf8.ValidString(got) || !strings.HasSuffix(got, "…") {
		t.Fatalf("long message not cut cleanly: %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
	if !release.ValidReleaseText(release.ConciseReleaseMessage("bad\xffbyte\x00end"), 400) {
		t.Fatal("tidied message still fails release text validation")
	}
}
