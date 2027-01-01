package api_test

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/api"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/testkit/sampleproduct"
)

func foundationScripts(t *testing.T, h *sampleproduct.ClusterHarness, names ...string) {
	t.Helper()
	ids := make([]string, 0, len(names))
	for _, name := range names {
		var id string
		if err := h.DB.QueryRow(`SELECT id FROM ops_scripts WHERE environment_id=$1 AND script_name=$2`, h.EnvID, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	waitForSoftware(t, h, ids...)
}

func binaryPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

func TestFoundationPostgreSQLPresetPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") != "" {
		h.UseArtifactMinIO()
	}
	user := softwareAccount(t, h)
	base := configURL(h) + "/foundations"
	var p foundation.FoundationPlan
	h.API("POST", base, foundation.FoundationSetup{Preset: "postgresql-local-16", ExecuteUser: user}, 201, &p)
	if !p.Available || !p.RequiresMedia || !p.LocalOnly || !slices.Equal(p.Outputs, []string{"PG_HOST", "PG_PORT"}) {
		t.Fatal(p)
	}
	for _, field := range p.InstallInputs {
		if field.Label == "" || field.Required == (field.Key == "SERVICE_DIR") {
			t.Fatalf("invalid %s input", field.Key)
		}
	}
	foundationScripts(t, h, "hiops.pg16.install", "hiops.pg16.check")
	root := filepath.Join(t.TempDir(), "pg")
	port := binaryPort(t)
	request := foundation.FoundationStart{PlanID: p.ID, Action: foundation.Install, Host: h.AgentNames()[0], Name: "orders-db", Parameters: map[string]string{"PG_PORT": port, "SERVICE_DIR": root}}
	h.API("POST", base+"/instances", request, 422, nil)
	if len(softwareCatalog(h).Instances) != 0 {
		t.Fatal("accepted missing package")
	}
	// Exercise a real local installation when the matching offline bundle is available.
	bundle := os.Getenv("HIOPS_TEST_PG_BINARY_BUNDLE")
	if bundle == "" {
		t.Log("no local PostgreSQL bundle, validated preset and missing package only")
		return
	}
	source, err := os.ReadFile(bundle)
	if err != nil {
		t.Fatal(err)
	}
	file := packageFile(t, h, filepath.Base(bundle), source)
	distro := agentproto.LocalLinuxRelease(os.DirFS("/"))
	if distro == nil {
		t.Fatal("missing distribution")
	}
	var media foundation.FoundationMedia
	h.API("POST", base+"/"+p.ID+"/media", foundation.FoundationMediaInput{Distribution: *distro, Arch: runtime.GOARCH, Files: []foundation.FoundationFile{file}}, 201, &media)
	request.MediaID = media.ID
	dir := filepath.Join(root, "instance")
	ctl := func(name string, args ...string) *exec.Cmd {
		relative, _ := os.ReadFile(filepath.Join(dir, "bindir"))
		cmd := exec.Command(filepath.Join(dir, "program", string(relative), name), args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "PGPASSFILE=" + filepath.Join(dir, "pgpass"), "LD_LIBRARY_PATH=" + filepath.Join(dir, "program", "lib")}
		return cmd
	}
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(dir, "data", "postmaster.pid")); err == nil {
			if err := ctl("pg_ctl", "-D", filepath.Join(dir, "data"), "-m", "fast", "-w", "stop").Run(); err != nil {
				t.Errorf("stopping test cluster: %v", err)
			}
		}
	})
	start := func(req foundation.FoundationStart, count int) api.StackRecord {
		t.Helper()
		var stack api.StackRecord
		h.API("POST", base+"/instances", req, 202, &stack)
		run := h.WaitJob(stack.ExecutionRunID)
		if run.Status != execution.StatusSucceeded || len(run.Steps) != count {
			t.Fatalf("postgresql run %s, expected %d steps: %+v", run.Status, count, run.Steps)
		}
		return stack
	}
	stack := start(request, 3)
	sql := func(query string) string {
		t.Helper()
		out, err := ctl("psql", "-h", "127.0.0.1", "-p", port, "-U", "postgres", "-d", "postgres", "-XAtqw", "-v", "ON_ERROR_STOP=1", "-c", query).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	sql("CREATE TABLE delivery_probe(v int); INSERT INTO delivery_probe VALUES (42)")
	if err := ctl("pg_ctl", "-D", filepath.Join(dir, "data"), "-w", "-m", "fast", "-l", filepath.Join(dir, "postgres.log"), "restart").Run(); err != nil {
		t.Fatal(err)
	}
	if sql("SELECT v FROM delivery_probe") != "42\n" {
		t.Fatal("restart lost data")
	}
	latest := start(foundation.FoundationStart{PlanID: p.ID, Action: foundation.Recheck, PreviousStackID: stack.ID}, 1)
	h.API("DELETE", base+"/instances/"+latest.ID, nil, 200, nil)
	request.Action, request.MediaID = foundation.Existing, ""
	start(request, 1)
	items := softwareCatalog(h).Instances
	if len(items) != 1 || items[0].CheckedAt == "" || items[0].Values["PG_HOST"] != "127.0.0.1" || items[0].Values["PG_PORT"] != port || len(items[0].Values) != 2 || sql("SELECT v FROM delivery_probe") != "42\n" {
		t.Fatal("existing instance is not reusable")
	}
	t.Log("PostgreSQL installation, login, write, restart, recheck, archive and adoption verified")
}
