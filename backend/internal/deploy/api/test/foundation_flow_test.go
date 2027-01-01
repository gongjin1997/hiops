package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/api"
	"hiops/internal/deploy/flow"
	"hiops/internal/deploy/foundation"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

type softwareFlow struct {
	*sampleproduct.ClusterHarness
	route, workspace, template, run string
	plan                            foundation.FoundationPlan
	spec                            flow.FlowTemplateSpec
}

func flowLab(t *testing.T) *softwareFlow {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 2)
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") != "" {
		h.UseArtifactMinIO()
	}
	f := &softwareFlow{ClusterHarness: h, route: "/api/v1/environments/" + h.EnvID + "/workflows", workspace: t.TempDir()}
	user := softwareAccount(t, h)
	base := configURL(h) + "/foundations"
	install := saveSoftwareScript(h, "offline-setup", `set -eu
test "$(cat "$HIOPS_ARTIFACT_DIR/release.txt")" = v1
if [ "$PORT" = 1112 ];then test -e "$AREA/ready-1111";fi
echo "$HIOPS_HOST" >> "$AREA/install-$PORT"
`, map[string]string{"HIOPS_HOST": ".+", "HIOPS_ARTIFACT_DIR": "/.+", "PORT": "[0-9]{4}", "AREA": "/.+"})
	check := saveSoftwareScript(h, "offline-ready", `set -eu
test -e "$AREA/install-$PORT"
if [ "$PORT" = 1113 ];then test -e "$AREA/resume";fi
echo "$HIOPS_HOST" >> "$AREA/ready-$PORT"
`, map[string]string{"AREA": "/.+", "PORT": "[0-9]{4}", "HIOPS_HOST": ".+"})
	h.API("POST", base, foundation.FoundationSetup{Name: "离线软件", Version: "1.0", LocalOnly: true, ExecuteUser: user, InstallScriptID: install.ID, InstallRevision: install.Revision, CheckScriptID: check.ID, CheckRevision: check.Revision, Outputs: []string{"PORT"}}, 201, &f.plan)
	waitForSoftware(t, h, install.ID, check.ID)
	distribution := agentproto.LocalLinuxRelease(os.DirFS("/"))
	if distribution == nil {
		t.Fatal("missing host distribution")
	}
	pkg := packageFile(t, h, "release.txt", []byte("v1"))
	var m foundation.FoundationMedia
	in := foundation.FoundationMediaInput{Arch: runtime.GOARCH, Distribution: *distribution, Files: []foundation.FoundationFile{pkg}}
	h.API("POST", base+"/"+f.plan.ID+"/media", in, 201, &m)
	f.plan.Media = []foundation.FoundationMedia{m}
	f.spec.Name = "准备交付环境"
	return f
}

func (f *softwareFlow) resource(name string, index int, port string, after ...string) flow.FlowStepSpec {
	return flow.FlowStepSpec{Key: name, Kind: "foundation", After: after, Foundation: &foundation.FoundationDeclaration{
		Template: f.plan.Name, Version: f.plan.Version, Host: f.AgentNames()[index], Instance: name, Action: "install", Parameters: map[string]string{"AREA": f.workspace, "PORT": port},
	}}
}

func (f *softwareFlow) preview() flow.WorkflowPreview {
	f.T.Helper()
	var out flow.WorkflowPreview
	f.API("POST", f.route+"/preview", f.spec, 200, &out)
	if out.Digest == "" || len(out.Targets) == 0 {
		f.T.Fatal("missing review")
	}
	return out
}
func (f *softwareFlow) save() {
	f.T.Helper()
	var row struct{ ID string }
	f.API("POST", f.route+"/templates", flow.FlowTemplateSaveRequest{Spec: f.spec}, 201, &row)
	f.template = row.ID
}
func (f *softwareFlow) start(digest, key string, status int) string {
	f.T.Helper()
	resp := f.DoRaw("POST", f.route+"/runs", flow.FlowRunStartRequest{Template: f.template, Revision: 1, PreviewDigest: digest}, map[string]string{httpx.IdempotencyKeyHeader: key})
	defer resp.Body.Close()
	if resp.StatusCode != status {
		data, _ := io.ReadAll(resp.Body)
		f.T.Fatalf("start: %d, want %d: %.512s", resp.StatusCode, status, data)
	}
	if status >= 400 {
		return ""
	}
	var out flow.WorkflowRunID
	if json.NewDecoder(resp.Body).Decode(&out) != nil || out.ID == "" {
		f.T.Fatal("missing flow id")
	}
	f.run = out.ID
	return out.ID
}
func (f *softwareFlow) advance(state string) map[string]flow.WorkflowStep {
	f.T.Helper()
	if err := f.Server.FlowService().AdvanceFlow(f.T.Context(), f.EnvID, f.run); err != nil {
		f.T.Fatal(err)
	}
	var out flow.WorkflowRunDetail
	f.API("GET", f.route+"/runs/"+f.run, nil, 200, &out)
	if out.Run.State != state {
		f.T.Fatalf("expected workflow %s, got %s: %+v", state, out.Run.State, out.Steps)
	}
	steps := make(map[string]flow.WorkflowStep)
	if len(out.Steps) != len(out.Run.Spec.Steps) {
		f.T.Fatal("different numbers of steps in run and revision")
	}
	for i, r := range out.Steps {
		if r.Key != out.Run.Spec.Steps[i].Key {
			f.T.Fatalf("workflow detail must preserve revision order at %d, got %q", i, r.Key)
		}
		steps[r.Key] = r
	}
	return steps
}
func (f *softwareFlow) job(step flow.WorkflowStep, status string) string {
	f.T.Helper()
	if step.StackID == nil || step.Target == nil || step.State != "running" {
		f.T.Fatalf("missing accepted step %+v", step)
	}
	var stack api.StackRecord
	f.API("GET", configURL(f.ClusterHarness)+"/stacks/"+*step.StackID, nil, 200, &stack)
	if j := f.WaitJob(stack.ExecutionRunID); j.Status != status {
		f.T.Fatalf("job %s, want %s", j.Status, status)
	}
	return *step.StackID
}
func (f *softwareFlow) marker(phase, port string, node, count int) {
	f.T.Helper()
	b, err := os.ReadFile(filepath.Join(f.workspace, phase+"-"+port))
	if err != nil || string(b) != strings.Repeat(f.AgentNames()[node]+"\n", count) {
		f.T.Fatalf("%s %s: expected %d executions on node %d, got %q (%v)", phase, port, count, node, b, err)
	}
}

func TestFoundationWorkflowPostgres(t *testing.T) {
	f := flowLab(t)
	first := f.resource("first", 0, "1111")
	second := f.resource("second", 1, "1112", "first")
	f.spec.Steps = []flow.FlowStepSpec{second, first}
	f.save()
	review := f.preview()
	if review.Digest != f.preview().Digest || len(review.Targets) != 2 || review.Targets["first"].Media.ID != f.plan.Media[0].ID || len(softwareCatalog(f.ClusterHarness).Instances) > 0 {
		t.Fatal("preview wrote to target or returned unstable input")
	}
	f.start("", "no-proof", 409)
	f.start(strings.Repeat("0", 64), "changed", 409)
	id := f.start(review.Digest, "submit", 201)
	if id != f.start(review.Digest, "submit", 200) {
		t.Fatal("duplicate submission")
	}
	steps := f.advance("running")
	if steps["second"].State != "pending" || steps["second"].StackID != nil {
		t.Fatal("dependency bypass")
	}
	before := f.job(steps["first"], "succeeded")
	f.job(f.advance("running")["second"], "succeeded")
	f.advance("succeeded")
	f.start(review.Digest, "stale", 409)
	reviewed := f.preview()
	if v := reviewed.Targets["first"]; v.PreviousStackID != before || v.Action != "recheck" || v.Media != nil {
		t.Fatal("repeated install did not become a recheck")
	}
	f.start(reviewed.Digest, "repeat", 201)
	f.job(f.advance("running")["first"], "succeeded")
	f.job(f.advance("running")["second"], "succeeded")
	f.advance("succeeded")
	for i := range 2 {
		port := fmt.Sprint(1111 + i)
		f.marker("install", port, i, 1)
		f.marker("ready", port, i, 2)
	}
	if len(softwareCatalog(f.ClusterHarness).Instances) != 2 {
		t.Fatal("duplicate instance")
	}
}

func TestFoundationWorkflowRetryPostgres(t *testing.T) {
	f := flowLab(t)
	f.spec.Steps = []flow.FlowStepSpec{
		f.resource("database", 0, "1113"),
		f.resource("independent", 1, "1111"),
		f.resource("after", 1, "1112", "database", "independent"),
	}
	f.save()
	f.start(f.preview().Digest, "branch-retry", 201)
	steps := f.advance("running")
	failed := f.job(steps["database"], "failed")
	separate := f.job(steps["independent"], "succeeded")
	steps = f.advance("failed")
	if steps["after"].State != "skipped" || steps["after"].StackID != nil || steps["independent"].State != "succeeded" {
		t.Fatal("incorrect branch isolation")
	}
	if err := os.WriteFile(filepath.Join(f.workspace, "resume"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	retry := f.route + "/runs/" + f.run + "/actions/retry"
	f.API("POST", retry, flow.FlowRunActionRequest{Key: "after"}, 409, nil)
	f.API("POST", retry, flow.FlowRunActionRequest{Key: "database", Reason: "现场已确认"}, 200, nil)
	steps = f.advance("running")
	if *steps["independent"].StackID != separate || f.job(steps["database"], "succeeded") != failed {
		t.Fatal("retried the wrong stack")
	}
	f.job(f.advance("running")["after"], "succeeded")
	f.advance("succeeded")
	f.marker("install", "1113", 0, 1)
	f.marker("ready", "1113", 0, 1)
	f.marker("install", "1111", 1, 1)
	f.marker("ready", "1111", 1, 1)
}

func TestFoundationWorkflowGuardsPostgres(t *testing.T) {
	f := flowLab(t)
	base := configURL(f.ClusterHarness) + "/foundations"
	gate := flow.FlowStepSpec{Key: "observe", Kind: "checkpoint"}
	wait := f.resource("waiting", 1, "1111", "observe")
	f.spec.Steps = []flow.FlowStepSpec{gate, wait}
	f.save()
	review := f.preview()
	f.start(review.Digest, "updated-media", 201)
	steps := f.advance("running")
	if steps["observe"].State != "waiting" || steps["waiting"].StackID != nil {
		t.Fatal("precondition not observed")
	}
	f.API("DELETE", base+"/"+f.plan.ID+"/media/"+f.plan.Media[0].ID, nil, 200, nil)
	media := f.plan.Media[0]
	file := media.Files[0]
	f.API("POST", base+"/"+f.plan.ID+"/media", foundation.FoundationMediaInput{Distribution: media.Distribution, Arch: media.Arch, Files: []foundation.FoundationFile{{ID: file.ID, SHA256: file.SHA256}}}, 201, nil)
	f.API("POST", f.route+"/runs/"+f.run+"/actions/approve", flow.FlowRunActionRequest{Key: "observe", Reason: "prepare"}, 200, nil)
	steps = f.advance("failed")
	if steps["waiting"].StackID != nil || len(softwareCatalog(f.ClusterHarness).Instances) > 0 || steps["waiting"].Reason == "" {
		t.Fatal("retired media accepted after confirmation")
	}
	f.start(review.Digest, "again", 409)
	// Cancel an admitted but still queued installation. Never start its dependent.
	f.spec.Name = "撤销排队部署"
	f.spec.Steps = []flow.FlowStepSpec{f.resource("install", 0, "1111"), f.resource("consumer", 1, "1112", "install")}
	f.save()
	f.start(f.preview().Digest, "cancel", 201)
	steps = f.advance("running")
	if steps["install"].StackID == nil {
		t.Fatal("missing queued stack")
	}
	f.API("POST", f.route+"/runs/"+f.run+"/actions/cancel", flow.FlowRunActionRequest{Reason: "取消测试"}, 200, nil)
	f.advance("cancelling")
	steps = f.advance("cancelled")
	if steps["consumer"].StackID != nil || steps["consumer"].State != "skipped" || steps["install"].State != "skipped" {
		t.Fatal("cancellation leaked work")
	}
	if _, err := os.Stat(filepath.Join(f.workspace, "install-1111")); !os.IsNotExist(err) {
		t.Fatal("queued installation ran")
	}
}

func TestFoundationWorkflowValidation(t *testing.T) {
	for i, n := range []flow.FlowStepSpec{
		{Key: "bad", Kind: "foundation"},
		{Key: "bad", Kind: "checkpoint", Foundation: &foundation.FoundationDeclaration{}},
		{Key: "bad", Kind: "foundation", Foundation: &foundation.FoundationDeclaration{Template: "DB", Version: "1", Instance: "first", Action: "reuse", Host: "remote"}},
		{Key: "bad", Kind: "foundation", Foundation: &foundation.FoundationDeclaration{Template: "DB", Version: "1", Instance: "first", Action: "install", Host: "node", Parameters: map[string]string{"PASSWORD": "value"}}},
		{Key: "bad", Kind: "foundation", After: []string{"unknown"}, Foundation: &foundation.FoundationDeclaration{Template: "DB", Version: "1", Instance: "first", Action: "reuse"}},
	} {
		spec := flow.FlowTemplateSpec{Name: "negative", Steps: []flow.FlowStepSpec{n}}
		if spec.Normalize() == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
}

func TestFoundationWorkflowRemovedPrerequisitePostgres(t *testing.T) {
	f := flowLab(t)
	f.spec.Steps = []flow.FlowStepSpec{
		f.resource("database", 0, "1111"),
		{Key: "observe", Kind: "checkpoint", After: []string{"database"}},
		f.resource("consumer", 1, "1112", "observe"),
	}
	f.save()
	f.start(f.preview().Digest, "removed-db", 201)
	stack := f.job(f.advance("running")["database"], "succeeded")
	if s := f.advance("running"); s["observe"].State != "waiting" {
		t.Fatal("expected confirmation")
	}
	f.API("DELETE", configURL(f.ClusterHarness)+"/foundations/instances/"+stack, nil, 200, nil)
	f.API("POST", f.route+"/runs/"+f.run+"/actions/approve", flow.FlowRunActionRequest{Key: "observe", Reason: "现场已确认"}, 200, nil)
	steps := f.advance("failed")
	if v := steps["consumer"]; v.State != "failed" || v.StackID != nil || !strings.Contains(v.Reason, "database") {
		t.Fatalf("lost prerequisite did not stop dispatch: %+v", v)
	}
}
