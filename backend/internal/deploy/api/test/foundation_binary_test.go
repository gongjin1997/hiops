package api_test

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

type binaryFixture struct {
	t         *testing.T
	dir, port string
	start     func()
}

func (f binaryFixture) command(name string, args ...string) *exec.Cmd {
	f.t.Helper()
	relative, err := os.ReadFile(filepath.Join(f.dir, "bindir"))
	if err != nil {
		f.t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(f.dir, "program", string(relative), name), args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + f.dir, "LD_LIBRARY_PATH=" + filepath.Join(f.dir, "program", "lib")}
	return cmd
}

// Every built-in runs through the same environment, real Agent and catalog.
// An offline bundle enables the engine-specific data and restart probes.
func testBinary(t *testing.T, code, script, prefix string, exercise func(binaryFixture) func()) {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 1)
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") != "" {
		h.UseArtifactMinIO()
	}
	user := softwareAccount(t, h)
	base := configURL(h) + "/foundations"
	var p foundation.FoundationPlan
	h.API("POST", base, foundation.FoundationSetup{Preset: code, ExecuteUser: user}, 201, &p)
	hostKey, portKey := prefix+"_HOST", prefix+"_PORT"
	if !p.Available || !p.RequiresMedia || !p.LocalOnly || !slices.Equal(p.Outputs, []string{hostKey, portKey}) {
		t.Fatal(p)
	}
	for _, field := range p.InstallInputs {
		if field.Label == "" || field.Required == (field.Key == "SERVICE_DIR") {
			t.Fatalf("invalid %s input", field.Key)
		}
	}
	foundationScripts(t, h, "hiops."+script+".install", "hiops."+script+".check")
	root := filepath.Join(t.TempDir(), "db")
	port := binaryPort(t)
	request := foundation.FoundationStart{PlanID: p.ID, Action: foundation.Install, Host: h.AgentNames()[0], Name: code, Parameters: map[string]string{portKey: port, "SERVICE_DIR": root}}
	h.API("POST", base+"/instances", request, 422, nil)
	if len(softwareCatalog(h).Instances) != 0 {
		t.Fatal("accepted missing package")
	}
	bundle := os.Getenv("HIOPS_TEST_" + prefix + "_BINARY_BUNDLE")
	if bundle == "" {
		t.Log("no local " + prefix + " bundle, validated preset and missing package only")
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
	run := func(req foundation.FoundationStart, count int) api.StackRecord {
		t.Helper()
		var stack api.StackRecord
		h.API("POST", base+"/instances", req, 202, &stack)
		r := h.WaitJobWithin(stack.ExecutionRunID, 3*time.Minute)
		if r.Status != execution.StatusSucceeded || len(r.Steps) != count {
			t.Fatalf("%s run %s, expected %d steps: %+v", code, r.Status, count, r.Steps)
		}
		return stack
	}
	var stack api.StackRecord
	fixture := binaryFixture{t: t, dir: filepath.Join(root, "instance"), port: port, start: func() { stack = run(request, 3) }}
	readback := exercise(fixture)
	latest := run(foundation.FoundationStart{PlanID: p.ID, Action: foundation.Recheck, PreviousStackID: stack.ID}, 1)
	readback()
	h.API("DELETE", base+"/instances/"+latest.ID, nil, 200, nil)
	request.Action, request.MediaID = foundation.Existing, ""
	run(request, 1)
	items := softwareCatalog(h).Instances
	if len(items) != 1 || items[0].CheckedAt == "" || items[0].Values[hostKey] != "127.0.0.1" || items[0].Values[portKey] != port || len(items[0].Values) != 2 {
		t.Fatal("existing instance is not reusable")
	}
	readback()
	t.Log(prefix, "installation, login, write, restart, recheck, archive and adoption verified")
}

func TestFoundationPostgreSQLPresetPostgres(t *testing.T) {
	testBinary(t, "postgresql-local-16", "pg16", "PG", func(f binaryFixture) func() {
		ctl := func(args ...string) error {
			return f.command("pg_ctl", append([]string{"-D", filepath.Join(f.dir, "data"), "-w", "-m", "fast"}, args...)...).Run()
		}
		t.Cleanup(func() {
			if _, err := os.Stat(filepath.Join(f.dir, "data", "postmaster.pid")); err == nil {
				if err := ctl("stop"); err != nil {
					t.Errorf("stopping test cluster: %v", err)
				}
			}
		})
		f.start()
		sql := func(query string) string {
			t.Helper()
			cmd := f.command("psql", "-h", "127.0.0.1", "-p", f.port, "-U", "postgres", "-d", "postgres", "-XAtqw", "-v", "ON_ERROR_STOP=1", "-c", query)
			cmd.Env = append(cmd.Env, "PGPASSFILE="+filepath.Join(f.dir, "pgpass"))
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			return string(out)
		}
		sql("CREATE TABLE delivery_probe(v int); INSERT INTO delivery_probe VALUES (42)")
		if err := ctl("-l", filepath.Join(f.dir, "postgres.log"), "restart"); err != nil {
			t.Fatal(err)
		}
		return func() {
			if sql("SELECT v FROM delivery_probe") != "42\n" {
				t.Fatal("restart lost data")
			}
		}
	})
}

func TestFoundationRedisBinaryPostgres(t *testing.T) {
	testBinary(t, "redis-local-binary-7.4", "redis74bin", "REDIS", func(f binaryFixture) func() {
		call := func(auth bool, args ...string) string {
			t.Helper()
			cmd := f.command("redis-cli", append([]string{"-h", "127.0.0.1", "-p", f.port, "--raw"}, args...)...)
			if auth {
				data, err := os.ReadFile(filepath.Join(f.dir, "redis.auth"))
				if err != nil {
					t.Fatal(err)
				}
				key := strings.TrimPrefix(strings.TrimSpace(string(data)), "requirepass ")
				cmd.Env = append(cmd.Env, "REDISCLI_AUTH="+key)
			}
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			return strings.TrimSpace(string(out))
		}
		stop := func() { call(true, "shutdown", "nosave") }
		t.Cleanup(func() {
			if _, err := os.Stat(filepath.Join(f.dir, "redis.pid")); err == nil {
				stop()
			}
		})
		f.start()
		if !strings.Contains(call(false, "ping"), "NOAUTH") || call(true, "ping") != "PONG" || call(true, "set", "probe", "42") != "OK" {
			t.Fatal("expected authenticated Redis")
		}
		stop()
		if err := f.command("redis-server", filepath.Join(f.dir, "redis.conf"), "--daemonize", "yes").Run(); err != nil {
			t.Fatal(err)
		}
		return func() {
			if call(true, "get", "probe") != "42" {
				t.Fatal("redis restart lost AOF data")
			}
		}
	})
}

func TestFoundationRabbitMQBinaryPostgres(t *testing.T) {
	testBinary(t, "rabbitmq-local-4.4", "rabbit44", "RABBITMQ", func(f binaryFixture) func() {
		probe := func(action string) {
			t.Helper()
			cmd := exec.Command("/usr/bin/python3", "-I", "-B", "testdata/rabbitmq.py", f.dir, f.port, action)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
			if err := cmd.Run(); err != nil {
				t.Fatalf("RabbitMQ %s: %v", action, err)
			}
		}
		t.Cleanup(func() { probe("stop") })
		f.start()
		probe("restart")
		action := "requeue"
		return func() { probe(action); action = "receive" }
	})
}

func TestFoundationMySQLBinaryPostgres(t *testing.T) {
	testBinary(t, "mysql-local-8.4", "mysql84", "MYSQL", func(f binaryFixture) func() {
		return sqlRoundTrip(f, "mysql", "mysqladmin", "mysqld")
	})
}

func TestFoundationMariaDBBinaryPostgres(t *testing.T) {
	testBinary(t, "mariadb-local-11.8", "maria118", "MARIADB", func(f binaryFixture) func() {
		return sqlRoundTrip(f, "mariadb", "mariadb-admin", "mariadbd")
	})
}

func sqlRoundTrip(f binaryFixture, client, admin, server string) func() {
	t := f.t
	t.Helper()
	config := "--defaults-file=" + filepath.Join(f.dir, "client.cnf")
	serverConfig := "--defaults-file=" + filepath.Join(f.dir, "server.cnf")
	pid := filepath.Join(f.dir, "server.pid")
	stop := func() {
		t.Helper()
		if _, err := os.Stat(pid); os.IsNotExist(err) {
			return
		}
		if err := f.command(admin, config, "shutdown").Run(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if _, err := os.Stat(pid); os.IsNotExist(err) {
				return
			}
		}
		t.Fatal("pending database shutdown")
	}
	sql := func(query string) string {
		t.Helper()
		out, err := f.command(client, config, "--batch", "--skip-column-names", "--execute="+query).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(stop)
	f.start()
	for _, name := range []string{"init.sql", "init.log"} {
		if _, err := os.Stat(filepath.Join(f.dir, name)); !os.IsNotExist(err) {
			t.Fatal("retained bootstrap secret")
		}
	}
	sql("CREATE DATABASE test_hiops; CREATE TABLE test_hiops.probe(v int); INSERT INTO test_hiops.probe VALUES (42)")
	stop()
	cmd := f.command(server, serverConfig)
	if _, err := os.Stat(cmd.Path); os.IsNotExist(err) {
		cmd.Path = filepath.Join(filepath.Dir(cmd.Path), "..", "sbin", server)
	}
	cmd.Dir = f.dir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}()
		stop()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	})
	deadline := time.Now().Add(time.Minute)
	for f.command(admin, config, "--connect-timeout=2", "ping").Run() != nil {
		if time.Now().After(deadline) {
			t.Fatal("database did not start")
		}
		time.Sleep(150 * time.Millisecond)
	}
	return func() {
		if sql("SELECT v FROM test_hiops.probe") != "42" {
			t.Fatal("restart lost database contents")
		}
	}
}
