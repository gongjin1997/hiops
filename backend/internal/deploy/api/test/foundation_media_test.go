package api_test

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/api"
	"hiops/internal/deploy/foundation"
	"hiops/internal/deploy/release"
	"hiops/internal/execution"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func packageFile(t *testing.T, h *sampleproduct.ClusterHarness, name string, data []byte) foundation.FoundationFile {
	t.Helper()
	id := testkit.RegisterSoftware(t, h.DoRaw, h.EnvID, name, "1.0", name, data)
	return foundation.FoundationFile{ID: id, SHA256: store.SHA256Hex(data)}
}

func TestFoundationMediaPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") != "" {
		h.UseArtifactMinIO()
	}
	user := softwareAccount(t, h)
	route := configURL(h) + "/foundations"
	install := saveSoftwareScript(h, "install-archive", `set -eu
cd "$HIOPS_ARTIFACT_DIR"
test "$(wc -c < offline.tar)" = 4194311
test "$(cat release.txt)" = "v1"
test "$(sha256sum offline.tar release.txt | sha256sum | cut -d ' ' -f 1)" = "${PWD##*/}"
`, map[string]string{"HIOPS_ARTIFACT_DIR": `/.+`})
	check := saveSoftwareScript(h, "check-local", "test \"$DB_PORT\" = 19090", map[string]string{"DB_PORT": "[0-9]+"})
	setup := foundation.FoundationSetup{Name: "Offline", Version: "1.0", ExecuteUser: user, InstallScriptID: install.ID, InstallRevision: install.Revision, CheckScriptID: check.ID, CheckRevision: check.Revision, Outputs: []string{"DB_PORT"}}
	var plan foundation.FoundationPlan
	h.API("POST", route, setup, 201, &plan)
	if !plan.RequiresMedia || len(plan.InstallInputs) != 1 {
		t.Fatalf("unexpected installer inputs: %+v", plan)
	}
	waitForSoftware(t, h, install.ID, check.ID)
	first := foundation.FoundationStart{Action: foundation.Install, Name: "office", Host: h.AgentNames()[0], PlanID: plan.ID, Parameters: map[string]string{"DB_PORT": "19090"}}
	h.API("POST", route+"/instances", first, 422, nil)
	ref := packageFile(t, h, "offline.tar", []byte(strings.Repeat("a", 4194311)))
	dep := packageFile(t, h, "release.txt", []byte("v1"))
	release := agentproto.LocalLinuxRelease(os.DirFS("/"))
	if release == nil {
		t.Fatal("missing local release")
	}
	var observed bool
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if err := h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_reports WHERE node_id=$1 AND distribution->>'id'=$2 AND arch=$3)`, h.Agents[0].NodeID, release.ID, runtime.GOARCH).Scan(&observed); err != nil {
			t.Fatal(err)
		}
		if observed {
			break
		}
	}
	if !observed {
		t.Fatal("node did not report platform")
	}
	path := route + "/" + plan.ID + "/media"
	tagged := platformPackage(t, h, *release)
	if tagged.SHA256 != ref.SHA256 {
		t.Fatal("incorrect platform digest")
	}
	ref = tagged
	media := foundation.FoundationMediaInput{Distribution: *release, Arch: runtime.GOARCH, Files: []foundation.FoundationFile{ref, dep}}
	bad := media
	bad.ImageRef = "unexpected"
	h.API("POST", path, bad, 422, nil)
	bad = media
	bad.Files = []foundation.FoundationFile{ref, ref}
	h.API("POST", path, bad, 422, nil)
	bad.Files = []foundation.FoundationFile{{ID: ref.ID, SHA256: dep.SHA256}}
	h.API("POST", path, bad, 409, nil)
	other := media
	other.Arch = "arm64"
	if runtime.GOARCH == "arm64" {
		other.Arch = "amd64"
	}
	var wrong, correct foundation.FoundationMedia
	if runtime.GOARCH == "arm64" {
		media.Arch = "aarch64"
	} else {
		media.Arch = "x86_64"
	}
	h.API("POST", path, other, 422, nil)
	other.Files = []foundation.FoundationFile{dep}
	h.API("POST", path, other, 201, &wrong)
	first.MediaID = wrong.ID
	h.API("POST", route+"/instances", first, 422, nil)
	h.API("POST", path, media, 201, &correct)
	if correct.Arch != runtime.GOARCH || correct.ID == "" || len(correct.Files) != 2 || correct.Files[0].SHA256 != ref.SHA256 {
		t.Fatal(correct)
	}
	bad = media
	bad.Distribution.Variant, bad.Distribution.Build = "", ""
	h.API("POST", path, bad, 409, nil)
	h.API("POST", route+"/instances", first, 409, nil)
	catalog := softwareCatalog(h)
	if len(catalog.Plans) != 1 || len(catalog.Plans[0].Media) != 2 || len(catalog.Instances) != 0 {
		t.Fatalf("admission leaked: %+v", catalog)
	}
	first.MediaID = correct.ID
	existing := first
	existing.Action = foundation.Existing
	h.API("POST", route+"/instances", existing, 422, nil)
	first.Parameters["HIOPS_ARTIFACT_DIR"] = "/arbitrary"
	h.API("POST", route+"/instances", first, 422, nil)
	delete(first.Parameters, "HIOPS_ARTIFACT_DIR")
	var stack api.StackRecord
	h.API("POST", route+"/instances", first, 202, &stack)
	run := h.WaitJob(stack.ExecutionRunID)
	if len(run.Steps) != 4 || run.Status != execution.StatusSucceeded {
		t.Fatalf("media deployment %s: %+v", run.Status, run.Steps)
	}
	if list := softwareCatalog(h); len(list.Instances) != 1 || list.Instances[0].CheckedAt == "" || list.Instances[0].StackID != stack.ID {
		t.Fatal("install did not publish a reusable instance")
	}
	if err := foundation.CheckRun(t.Context(), h.DB, h.EnvID, run.ID, h.Agents[0].NodeID); err != nil {
		t.Fatal(err)
	}
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE node_reports SET arch=$2 WHERE node_id=$1`, h.Agents[0].NodeID, other.Arch); err != nil {
		t.Fatal(err)
	}
	if err := foundation.CheckRun(t.Context(), tx, h.EnvID, run.ID, ""); err == nil {
		t.Fatal("platform drift did not block retry")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	h.API("DELETE", path+"/"+correct.ID, nil, 200, nil)
	if err := foundation.CheckRun(t.Context(), h.DB, h.EnvID, run.ID, ""); err == nil {
		t.Fatal("archived media permitted retry")
	}
	h.API("POST", route+"/instances", foundation.FoundationStart{PlanID: plan.ID, Action: foundation.Recheck, PreviousStackID: stack.ID}, 202, &stack)
	run = h.WaitJob(stack.ExecutionRunID)
	if len(run.Steps) != 1 || run.Status != execution.StatusSucceeded || run.Steps[0].StepKey != "check" {
		t.Fatalf("recheck reinstalled: %+v", run.Steps)
	}
	if list := softwareCatalog(h); len(list.Instances) != 1 || list.Instances[0].CheckedAt == "" || len(list.Plans[0].Media) != 1 {
		t.Fatal("lost rechecked instance")
	}
}

func platformPackage(t *testing.T, h *sampleproduct.ClusterHarness, local agentproto.LinuxRelease) foundation.FoundationFile {
	t.Helper()
	url := "/api/v1/environments/" + h.EnvID + "/artifacts"
	target := software.TargetPlatform{Arch: runtime.GOARCH, Distribution: local}
	input := release.ReleaseRegistration{Name: "engine", Version: "2", Filename: "offline.tar", Platform: &target}
	var item release.CatalogArtifact
	data := []byte(strings.Repeat("a", 4194311))
	put := func(data []byte, code int) release.CatalogArtifact {
		input.UploadID = testkit.UploadFile(t, url+"/uploads", data, h.DoRaw)
		var got release.CatalogArtifact
		h.API("POST", url, input, code, &got)
		return got
	}
	item = put(data, 201)
	if item.Platform == nil || *item.Platform != target {
		t.Fatal("missing platform")
	}
	put([]byte("changed"), 409)
	input.Filename = "checksum.txt"
	sum := put([]byte("sha"), 201)
	input.Filename = "offline.tar"
	if runtime.GOARCH == "amd64" {
		target.Arch = "arm64"
	} else {
		target.Arch = "amd64"
	}
	other := put([]byte("different target"), 201)
	target.Arch = "cross-platform"
	put([]byte("unsupported"), 422)
	var list release.CatalogArtifactList
	h.API("GET", url, nil, 200, &list)
	seen := map[string]bool{}
	for _, r := range list.Items {
		if r.Name == "engine" && r.Platform != nil {
			seen[r.ID] = true
		}
	}
	if !seen[item.ID] || !seen[other.ID] || !seen[sum.ID] || len(seen) != 3 {
		t.Fatal("catalog lost platform or dependency")
	}
	return foundation.FoundationFile{ID: item.ID, SHA256: item.SHA256}
}

func TestFoundationImagesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") != "" {
		h.UseArtifactMinIO()
	}
	root := configURL(h) + "/foundations"
	h.API("POST", "/api/v1/environments/"+h.EnvID+"/ops/accounts", stepMap{"name": "节点安装", "username": "root"}, 201, nil)
	var p foundation.FoundationPlan
	h.API("POST", root, foundation.FoundationSetup{Preset: "oci-image", ExecuteUser: "root"}, 201, &p)
	if !p.Available || !p.LocalOnly || !p.RequiresMedia || len(p.InstallInputs) != 1 || len(p.CheckInputs) != 1 || p.InstallInputs[0].Key != "IMAGE_REF" || p.InstallInputs[0].Label != "镜像引用" {
		t.Fatalf("unexpected image installer %+v", p)
	}
	for _, name := range []string{"hiops.oci.install", "hiops.oci.check"} {
		var id string
		if err := h.DB.QueryRow(`SELECT id FROM ops_scripts WHERE environment_id=$1 AND script_name=$2`, h.EnvID, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		waitForSoftware(t, h, id)
	}
	release := agentproto.LocalLinuxRelease(os.DirFS("/"))
	if release == nil {
		t.Fatal("missing host distribution")
	}
	first := packageFile(t, h, "one.tar.gz", []byte("one"))
	second := packageFile(t, h, "two.tar", []byte("two"))
	path := root + "/" + p.ID + "/media"
	one := "registry.site:5000/products/register:1.0@sha256:" + strings.Repeat("1", 64)
	two := "registry.site:5000/products/gateway:2.0@sha256:" + strings.Repeat("2", 64)
	input := foundation.FoundationMediaInput{Distribution: *release, Arch: runtime.GOARCH, Files: []foundation.FoundationFile{first}}
	for _, ref := range []string{"", "register:1", one[:len(one)-1], strings.Replace(one, "5000", "99999", 1), strings.Replace(one, "registry.site:5000/", "", 1), strings.Replace(one, "/register", "/../test", 1)} {
		input.ImageRef = ref
		h.API("POST", path, input, 422, nil)
	}
	input.ImageRef = one
	var a, b foundation.FoundationMedia
	h.API("POST", path, input, 201, &a)
	input.ImageRef = one[:len(one)-1] + "2"
	h.API("POST", path, input, 409, nil)
	input.ImageRef = two
	input.Files = append(input.Files, second)
	h.API("POST", path, input, 422, nil)
	input.Files = input.Files[1:]
	h.API("POST", path, input, 201, &b)
	if a.ImageRef != one || b.ImageRef != two || len(softwareCatalog(h).Plans[0].Media) != 2 {
		t.Fatal("image variants missing")
	}
	in := foundation.FoundationStart{PlanID: p.ID, Action: foundation.Install, Host: h.AgentNames()[0], Name: "before", MediaID: b.ID, Parameters: map[string]string{"IMAGE_REF": one}}
	h.API("POST", root+"/instances", in, 409, nil)
	in.MediaID = a.ID
	aLaunch, err := foundation.Resolve(t.Context(), h.DB, h.EnvID, in)
	if err != nil || aLaunch.Installation.Files[0].ID != first.ID {
		t.Fatalf("wrong image selected: %v", err)
	}
	in.Parameters["IMAGE_REF"] = one[:len(one)-1] + "3"
	h.API("POST", root+"/instances", in, 422, nil)
	in.Parameters["IMAGE_REF"] = two
	d := foundation.FoundationDeclaration{Template: p.Name, Version: p.Version, Instance: "proof", Action: foundation.Install, Host: in.Host, Parameters: in.Parameters}
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, target, err := d.Resolve(t.Context(), tx, h.EnvID, foundation.ClaimSet{})
	if err != nil || target.Media == nil || target.Media.ID != b.ID || target.Media.Files[0].ID != second.ID || target.Media.ImageRef != two {
		t.Fatalf("declaration did not pin chosen image %+v: %v", target, err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if len(softwareCatalog(h).Instances) != 0 {
		t.Fatal("validation or preview launched installer")
	}
}
