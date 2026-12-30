package cli_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"hiops/cmd/hiops-agent/cli"
	"hiops/internal/agent/enroll"
	"hiops/internal/agent/provision"
	"hiops/internal/agent/transport"
	"hiops/internal/conf"
	"hiops/internal/httpx"
)

func forbidSideEffects(t *testing.T) cli.Runners {
	t.Helper()
	return cli.Runners{
		LoadConfig: func(string) (conf.Config, conf.Secrets, error) {
			t.Fatal("unexpected LoadConfig call during offline CLI invocation")
			return conf.Config{}, conf.Secrets{}, errors.New("unexpected LoadConfig")
		},
		ReadSecret: func(string, string) (string, error) {
			t.Fatal("unexpected ReadSecret call during offline CLI invocation")
			return "", errors.New("unexpected ReadSecret")
		},
		RunAgent: func(context.Context, transport.Options) error {
			t.Fatal("unexpected RunAgent call during offline CLI invocation")
			return errors.New("unexpected RunAgent")
		},
		RunSupervisor: func(context.Context, provision.SupervisorOptions) error {
			t.Fatal("unexpected RunSupervisor call during offline CLI invocation")
			return errors.New("unexpected RunSupervisor")
		},
		Enroll: func(context.Context, enroll.EnrollmentOptions, io.Reader, io.Writer) error {
			t.Fatal("unexpected Enroll call during offline CLI invocation")
			return errors.New("unexpected Enroll")
		},
	}
}

func poisonOfflineEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HIOPS_DATABASE_URL_FILE", "/nonexistent/hiops-db.url")
	t.Setenv("HIOPS_AGENT_TOKEN_FILE", "/nonexistent/hiops-agent.token")
	t.Setenv("HIOPS_CONFIG_FILE", "/nonexistent/hiops.yaml")
}

func assertExitCode(t *testing.T, err error, wantCode int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with exit code %d, got nil", wantCode)
	}
	var exitErr *cli.ExitError
	if wantCode == 1 {
		if errors.As(err, &exitErr) && exitErr.Code != 1 {
			t.Fatalf("expected default exit code 1, got ExitError code %d (%v)", exitErr.Code, err)
		}
		return
	}
	if !errors.As(err, &exitErr) || exitErr.Code != wantCode {
		t.Fatalf("expected ExitError code %d, got %T (%v)", wantCode, err, err)
	}
}

func TestOfflineVersionAndFlags(t *testing.T) {
	poisonOfflineEnv(t)
	origVer, origTime := httpx.BuildVersion, httpx.BuildTime
	defer func() {
		httpx.BuildVersion = origVer
		httpx.BuildTime = origTime
	}()
	httpx.BuildVersion = "1.9.0-test"
	httpx.BuildTime = "2026-12-13T19:00:00Z"

	cases := [][]string{
		{"version"},
		{"--version"},
		{"-version"},
		{"--config", "/nonexistent/hiops.yaml", "--version"},
		{"--config=/nonexistent/hiops.yaml", "--version"},
	}
	wantPlatform := runtime.GOOS + "/" + runtime.GOARCH
	for _, args := range cases {
		var out bytes.Buffer
		err := cli.RunWith(context.Background(), args, strings.NewReader(""), &out, forbidSideEffects(t))
		if err != nil {
			t.Fatalf("hiops-agent %v returned error: %v", args, err)
		}
		got := out.String()
		for _, want := range []string{
			"Hand Infra OPS 节点代理（hiops-agent）",
			"程序版本: 1.9.0-test",
			"构建时间: 2026-12-13T19:00:00Z",
			"代码提交:",
			"运行环境: " + runtime.Version() + " (" + wantPlatform + ")",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("hiops-agent %v output missing %q:\n%s", args, want, got)
			}
		}
	}

	// Empty BuildVersion/BuildTime falls back cleanly without failing.
	httpx.BuildVersion = ""
	httpx.BuildTime = ""
	var fallback bytes.Buffer
	if err := cli.RunWith(context.Background(), []string{"version"}, strings.NewReader(""), &fallback, forbidSideEffects(t)); err != nil {
		t.Fatalf("fallback version returned error: %v", err)
	}
	if !strings.Contains(fallback.String(), "程序版本: dev") {
		t.Fatalf("expected dev fallback in version output:\n%s", fallback.String())
	}

	// version help subcommands work offline.
	for _, args := range [][]string{{"version", "--help"}, {"version", "-h"}, {"help", "version"}} {
		var out bytes.Buffer
		if err := cli.RunWith(context.Background(), args, strings.NewReader(""), &out, forbidSideEffects(t)); err != nil {
			t.Fatalf("hiops-agent %v returned error: %v", args, err)
		}
		if !strings.Contains(out.String(), "hiops-agent version") || !strings.Contains(out.String(), "离线") {
			t.Errorf("hiops-agent %v missing expected Chinese version help:\n%s", args, out.String())
		}
	}

	// Unexpected arguments/flags to version fail cleanly offline without echoing input.
	for _, args := range [][]string{{"version", "SECRET_VER_ARG"}, {"version", "--SECRET_VER_FLAG"}} {
		var out bytes.Buffer
		err := cli.RunWith(context.Background(), args, strings.NewReader(""), &out, forbidSideEffects(t))
		assertExitCode(t, err, 2)
		if !strings.Contains(err.Error(), "hiops-agent version --help") {
			t.Errorf("hiops-agent %v error missing guidance: %v", args, err)
		}
		if strings.Contains(err.Error(), "SECRET_VER_") {
			t.Errorf("hiops-agent %v error must not echo user input: %v", args, err)
		}
	}
}

func TestOfflineRootHelpChineseAndComplete(t *testing.T) {
	poisonOfflineEnv(t)
	cases := [][]string{
		{"--help"},
		{"-h"},
		{"-help"},
		{"help"},
		{"help", "help"},
		{"help", "--help"},
		{"--config", "/nonexistent/hiops.yaml", "--help"},
		{"--config=/nonexistent/hiops.yaml", "--help"},
		{"-server", "https://example.invalid", "-h"},
	}

	requiredTokens := []string{
		"用法:",
		"子命令:",
		"enroll",
		"version",
		"help",
		"--enrollment-state",
		"--config",
		"--config /etc/hiops/hiops.yaml", "--config=/etc/hiops/hiops.yaml",
		"--server",
		"--node",
		"--token-file",
		"--root",
		"--poll",
		"--version",
		"--services-file",
		"--exchange-root",
		"--exchange-prefix",
		"--peer-checks-file",
		"--supervisor-state",
		"--supervisor-releases",
		"--supervisor-trust",
		"--allow-http",
		"危险选项",
		"明文传输",
		"中间人",
		"注意事项:",
		"常用示例:",
	}

	for _, args := range cases {
		var out bytes.Buffer
		err := cli.RunWith(context.Background(), args, strings.NewReader(""), &out, forbidSideEffects(t))
		if err != nil {
			t.Fatalf("hiops-agent %v returned error: %v", args, err)
		}
		got := out.String()
		if strings.Contains(got, "flag: help requested") || strings.Contains(got, "Usage of ") {
			t.Errorf("hiops-agent %v leaked raw English flag output:\n%s", args, got)
		}
		for _, tok := range requiredTokens {
			if !strings.Contains(got, tok) {
				t.Errorf("hiops-agent %v root help missing %q", args, tok)
			}
		}
	}
}

func TestOfflineEnrollHelpOrderingAndWarnings(t *testing.T) {
	poisonOfflineEnv(t)
	cases := [][]string{
		{"enroll", "--help"},
		{"enroll", "-h"},
		{"enroll", "-help"},
		{"enroll", "help"},
		{"help", "enroll"},
		{"enroll", "--ticket-file", "/nonexistent/ticket.json", "--help"},
	}

	for _, args := range cases {
		var out bytes.Buffer
		err := cli.RunWith(context.Background(), args, strings.NewReader(""), &out, forbidSideEffects(t))
		if err != nil {
			t.Fatalf("hiops-agent %v returned error: %v", args, err)
		}
		got := out.String()
		if strings.Contains(got, "flag: help requested") || strings.Contains(got, "Usage of ") {
			t.Errorf("hiops-agent %v leaked raw English flag output:\n%s", args, got)
		}

		// Verify all 5 real enroll flags exist and required --ticket-file precedes optional/dangerous flags.
		idxTicket := strings.Index(got, "--ticket-file")
		idxState := strings.Index(got, "--state-dir")
		idxSystem := strings.Index(got, "--system")
		idxForeground := strings.Index(got, "--foreground")
		idxAllowHTTP := strings.Index(got, "--allow-http")
		if idxTicket < 0 || idxState < 0 || idxSystem < 0 || idxForeground < 0 || idxAllowHTTP < 0 {
			t.Fatalf("hiops-agent %v enroll help missing one of the 5 real flags:\n%s", args, got)
		}
		if !(idxTicket < idxState && idxState < idxSystem && idxSystem < idxForeground && idxForeground < idxAllowHTTP) {
			t.Errorf("hiops-agent %v enroll help flag order invalid: ticket=%d state=%d system=%d foreground=%d allowHTTP=%d",
				args, idxTicket, idxState, idxSystem, idxForeground, idxAllowHTTP)
		}

		for _, want := range []string{
			"必填输入选项",
			"常用可选选项",
			"危险选项",
			"chmod 600",
			"不可与 --foreground 同时使用",
			"不可与 --system 同时使用",
			"明文传输",
			"中间人",
			"位置参数",
			"注意事项:",
			"常用示例:",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("hiops-agent %v enroll help missing %q", args, want)
			}
		}

		// Do not advertise unsupported flags on enroll.
		for _, unsupported := range []string{"--token-file", "--target"} {
			if strings.Contains(got, unsupported) {
				t.Errorf("hiops-agent %v enroll help must not claim unsupported flag %q", args, unsupported)
			}
		}
	}
}

func TestConfigPathPrecedence(t *testing.T) {
	const path = "arg.yaml"
	cases := []struct {
		name           string
		args           []string
		wantConfigPath string
	}{
		{"default", nil, ""},
		{"single dash", []string{"-config", path}, path},
		{"double dash", []string{"--config", path}, path},
		{"equals", []string{"--config=" + path}, path},
		{"single equals", []string{"-config=" + path}, path},
		{"last wins", []string{"--config", "unused.yaml", "-config=" + path}, path},
		{"flag as a value", []string{"-node", "--config", "-config=" + path}, path},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotConfigPath string
			var gotOpts transport.Options
			runners := cli.Runners{
				LoadConfig: func(path string) (conf.Config, conf.Secrets, error) {
					gotConfigPath = path
					return conf.Config{Agent: conf.AgentConfig{Server: "https://loaded.example"}}, conf.Secrets{}, nil
				},
				RunAgent: func(_ context.Context, opts transport.Options) error {
					gotOpts = opts
					return nil
				},
			}
			var out bytes.Buffer
			if err := cli.RunWith(context.Background(), tc.args, strings.NewReader(""), &out, runners); err != nil {
				t.Fatalf("RunWith(%v) returned error: %v", tc.args, err)
			}
			if gotConfigPath != tc.wantConfigPath {
				t.Fatalf("LoadConfig path = %q, want %q", gotConfigPath, tc.wantConfigPath)
			}
			if gotOpts.ServerURL != "https://loaded.example" {
				t.Fatalf("ServerURL = %q, want https://loaded.example", gotOpts.ServerURL)
			}
		})
	}
}

func TestRootFlagPreservationAndDefaults(t *testing.T) {
	t.Run("defaults from config without re-reading unchanged token file", func(t *testing.T) {
		var gotConfigPath string
		var gotOpts transport.Options
		readSecretCalled := false
		runAgentCalled := false

		baseCfg := conf.Config{
			Agent: conf.AgentConfig{
				EnrollmentState: "/var/lib/hiops/enrolled",
				Server:          "https://ops.example.internal",
				NodeID:          "node-01",
				Root:            "/opt/hiops/node",
				ServicesFile:    "/etc/hiops/services.json",
				ExchangeRoot:    "/var/lib/hiops/exchange",
				ExchangePrefix:  "/opt/hiops/files",
				PeerChecksFile:  "/etc/hiops/peers.json",
				AllowHTTP:       true,
				TokenFile:       "/etc/hiops/agent.token",
				ReportInventory: true,
			},
		}
		runners := cli.Runners{
			LoadConfig: func(path string) (conf.Config, conf.Secrets, error) {
				gotConfigPath = path
				return baseCfg, conf.Secrets{AgentToken: "secret-from-config"}, nil
			},
			ReadSecret: func(name, path string) (string, error) {
				readSecretCalled = true
				return "override", nil
			},
			RunAgent: func(_ context.Context, opts transport.Options) error {
				runAgentCalled = true
				gotOpts = opts
				return nil
			},
			RunSupervisor: func(context.Context, provision.SupervisorOptions) error {
				t.Fatal("unexpected RunSupervisor call when supervisor-state is empty")
				return nil
			},
		}

		var out bytes.Buffer
		if err := cli.RunWith(context.Background(), []string{"--config", "/etc/hiops/custom.yaml"}, strings.NewReader(""), &out, runners); err != nil {
			t.Fatalf("RunWith returned error: %v", err)
		}
		if gotConfigPath != "/etc/hiops/custom.yaml" {
			t.Fatalf("LoadConfig path = %q, want %q", gotConfigPath, "/etc/hiops/custom.yaml")
		}
		if readSecretCalled {
			t.Fatal("ReadSecret should not be called when --token-file matches cfg.Agent.TokenFile")
		}
		if !runAgentCalled {
			t.Fatal("expected RunAgent to be called")
		}
		if gotOpts.EnrollmentDir != baseCfg.Agent.EnrollmentState ||
			gotOpts.ServerURL != baseCfg.Agent.Server ||
			gotOpts.NodeID != baseCfg.Agent.NodeID ||
			gotOpts.Root != baseCfg.Agent.Root ||
			gotOpts.ServicesFile != baseCfg.Agent.ServicesFile ||
			gotOpts.ExchangeRoot != baseCfg.Agent.ExchangeRoot ||
			gotOpts.ExchangePrefix != baseCfg.Agent.ExchangePrefix ||
			gotOpts.PeerChecksFile != baseCfg.Agent.PeerChecksFile ||
			!gotOpts.AllowInsecureHTTP ||
			gotOpts.PollInterval != 0 ||
			gotOpts.Token != "secret-from-config" ||
			gotOpts.SkipInventory {
			t.Fatalf("unexpected default transport.Options: %+v", gotOpts)
		}
	})

	t.Run("all root flags override defaults and route to supervisor when supervisor-state set", func(t *testing.T) {
		var gotSecretName, gotSecretPath string
		var gotSup provision.SupervisorOptions
		runSupCalled := false

		runners := cli.Runners{
			LoadConfig: func(string) (conf.Config, conf.Secrets, error) {
				return conf.Config{
					Agent: conf.AgentConfig{
						AllowHTTP:       true,
						TokenFile:       "/old/token",
						ReportInventory: false,
					},
				}, conf.Secrets{AgentToken: "old-token"}, nil
			},
			ReadSecret: func(name, path string) (string, error) {
				gotSecretName, gotSecretPath = name, path
				return "new-token", nil
			},
			RunAgent: func(context.Context, transport.Options) error {
				t.Fatal("unexpected RunAgent call when supervisor-state is set")
				return nil
			},
			RunSupervisor: func(_ context.Context, opts provision.SupervisorOptions) error {
				runSupCalled = true
				gotSup = opts
				return nil
			},
		}

		args := []string{
			"-config", "/tmp/hiops.yaml",
			"--enrollment-state", "/tmp/enroll",
			"-server", "https://new.example",
			"-node", "node-99",
			"-root", "/tmp/root",
			"-services-file", "/tmp/services.json",
			"-exchange-root", "/tmp/exchange",
			"-exchange-prefix", "/srv/files",
			"-peer-checks-file", "/tmp/peers.json",
			"-allow-http=false",
			"-poll", "250ms",
			"-token-file", "/tmp/new.token",
			"-supervisor-state", "/tmp/sup-state",
			"-supervisor-releases", "/tmp/sup-rel",
			"-supervisor-trust", "/tmp/sup-trust.json",
		}
		var out bytes.Buffer
		if err := cli.RunWith(context.Background(), args, strings.NewReader(""), &out, runners); err != nil {
			t.Fatalf("RunWith returned error: %v", err)
		}
		if !runSupCalled {
			t.Fatal("expected RunSupervisor to be called")
		}
		if gotSecretName != "agent.token_file" || gotSecretPath != "/tmp/new.token" {
			t.Fatalf("ReadSecret = (%q, %q), want (agent.token_file, /tmp/new.token)", gotSecretName, gotSecretPath)
		}
		if gotSup.StateDir != "/tmp/sup-state" || gotSup.ReleasesDir != "/tmp/sup-rel" || gotSup.TrustFile != "/tmp/sup-trust.json" {
			t.Fatalf("unexpected supervisor paths: %+v", gotSup)
		}
		o := gotSup.Agent
		if o.EnrollmentDir != "/tmp/enroll" ||
			o.ServerURL != "https://new.example" ||
			o.NodeID != "node-99" ||
			o.Root != "/tmp/root" ||
			o.ServicesFile != "/tmp/services.json" ||
			o.ExchangeRoot != "/tmp/exchange" ||
			o.ExchangePrefix != "/srv/files" ||
			o.PeerChecksFile != "/tmp/peers.json" ||
			o.AllowInsecureHTTP ||
			o.PollInterval != 250*time.Millisecond ||
			o.Token != "new-token" ||
			!o.SkipInventory {
			t.Fatalf("unexpected overridden agent options: %+v", o)
		}
	})

	t.Run("root parse errors exit 2 and never echo user input or secrets", func(t *testing.T) {
		runners := cli.Runners{
			LoadConfig: func(string) (conf.Config, conf.Secrets, error) {
				return conf.Config{}, conf.Secrets{}, nil
			},
			RunAgent: func(context.Context, transport.Options) error {
				t.Fatal("unexpected RunAgent on invalid root arguments")
				return nil
			},
			RunSupervisor: func(context.Context, provision.SupervisorOptions) error {
				t.Fatal("unexpected RunSupervisor on invalid root arguments")
				return nil
			},
		}

		cases := []struct {
			name        string
			args        []string
			wantContain string
			forbid      []string
		}{
			{name: "removed operations file", args: []string{"--operations-file", "unused/path"}, wantContain: "存在不支持的选项", forbid: []string{"unused/path"}},
			{name: "removed iac file", args: []string{"--iac-operations-file", "unused/path"}, wantContain: "存在不支持的选项", forbid: []string{"unused/path"}},
			{name: "removed status file", args: []string{"--stack-status-file", "unused/path"}, wantContain: "存在不支持的选项", forbid: []string{"unused/path"}},
			{
				name:        "invalid poll duration",
				args:        []string{"--poll=TOPSECRET_DURATION_9988"},
				wantContain: "选项 --poll 参数值无效",
				forbid:      []string{"TOPSECRET_DURATION_9988"},
			},
			{
				name:        "invalid boolean with spoofed flag text in quotes",
				args:        []string{`--allow-http=SECRET_BOOL" for flag -poll: x`},
				wantContain: "选项 --allow-http 参数值无效",
				forbid:      []string{"SECRET_BOOL", "--poll"},
			},
			{
				name:        "missing argument for known flag",
				args:        []string{"--server"},
				wantContain: "选项 --server 缺少参数值",
			},
			{
				name:        "unknown root flag hides user text",
				args:        []string{"--SECRET_FLAG_55=TOPSECRET_VAL_77"},
				wantContain: "存在不支持的选项",
				forbid:      []string{"SECRET_FLAG_55", "TOPSECRET_VAL_77"},
			},
			{
				name:        "bad flag syntax hides user text",
				args:        []string{"---SECRET_SYNTAX_44"},
				wantContain: "命令行选项语法无效",
				forbid:      []string{"SECRET_SYNTAX_44"},
			},
			{
				name:        "unknown subcommand hides user text",
				args:        []string{"SECRET_SUBCMD_33"},
				wantContain: "不支持的子命令",
				forbid:      []string{"SECRET_SUBCMD_33"},
			},
			{
				name:        "root positional arg hides user text",
				args:        []string{"--server", "https://example.invalid", "SECRET_POS_22"},
				wantContain: "不接受位置参数",
				forbid:      []string{"SECRET_POS_22"},
			},
			{
				name:        "unknown help topic hides user text",
				args:        []string{"help", "SECRET_TOPIC_11"},
				wantContain: "未知帮助主题",
				forbid:      []string{"SECRET_TOPIC_11"},
			},
			{
				name:        "help with too many args",
				args:        []string{"help", "enroll", "SECRET_EXTRA_10"},
				wantContain: "help 最多接受一个子命令名",
				forbid:      []string{"SECRET_EXTRA_10"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var out bytes.Buffer
				err := cli.RunWith(context.Background(), tc.args, strings.NewReader(""), &out, runners)
				assertExitCode(t, err, 2)
				if !strings.Contains(err.Error(), tc.wantContain) {
					t.Errorf("error %q missing %q", err.Error(), tc.wantContain)
				}
				for _, secret := range tc.forbid {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("error %q leaked forbidden token %q", err.Error(), secret)
					}
				}
			})
		}
	})
}

func TestEnrollFlagPreservationAndValidation(t *testing.T) {
	t.Run("invalid foreground inventory switch fails before reading the ticket", func(t *testing.T) {
		t.Setenv("HIOPS_AGENT_REPORT_INVENTORY", "invalid")
		runners := forbidSideEffects(t)
		err := cli.RunWith(t.Context(), []string{"enroll", "--foreground", "--state-dir", t.TempDir()}, strings.NewReader(""), io.Discard, runners)
		if err == nil || !strings.Contains(err.Error(), "HIOPS_AGENT_REPORT_INVENTORY") {
			t.Fatal("missing configuration error", err)
		}
	})
	t.Run("default state-dir for system mode", func(t *testing.T) {
		var got enroll.EnrollmentOptions
		runners := forbidSideEffects(t)
		runners.Enroll = func(_ context.Context, opts enroll.EnrollmentOptions, _ io.Reader, _ io.Writer) error {
			got = opts
			return nil
		}
		var out bytes.Buffer
		if err := cli.RunWith(context.Background(), []string{"enroll", "--ticket-file", "/tmp/t.json", "--system"}, strings.NewReader(""), &out, runners); err != nil {
			t.Fatalf("enroll --system returned error: %v", err)
		}
		if got.TicketFile != "/tmp/t.json" || !got.System || got.Foreground || got.AllowHTTP || got.StateDir != "/var/lib/hiops-agent/enrollment" {
			t.Fatalf("unexpected system EnrollmentOptions: %+v", got)
		}
	})

	t.Run("default state-dir uses XDG_DATA_HOME when set", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", "/tmp/xdg-data")
		t.Setenv("HIOPS_AGENT_REPORT_INVENTORY", "0")
		var got enroll.EnrollmentOptions
		runners := forbidSideEffects(t)
		runners.Enroll = func(_ context.Context, opts enroll.EnrollmentOptions, _ io.Reader, _ io.Writer) error {
			got = opts
			return nil
		}
		var out bytes.Buffer
		if err := cli.RunWith(context.Background(), []string{"enroll", "--ticket-file", "-", "--foreground", "--allow-http"}, strings.NewReader("{}"), &out, runners); err != nil {
			t.Fatalf("enroll user XDG returned error: %v", err)
		}
		wantDir := filepath.Join("/tmp/xdg-data", "hiops-agent", "enrollment")
		if !got.SkipInventory || got.StateDir != wantDir || got.TicketFile != "-" || !got.Foreground || !got.AllowHTTP || got.System {
			t.Fatalf("unexpected XDG EnrollmentOptions: %+v (want StateDir=%q)", got, wantDir)
		}
	})

	t.Run("default state-dir falls back to HOME/.local/share when XDG_DATA_HOME empty", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", "")
		t.Setenv("HOME", fakeHome)
		var got enroll.EnrollmentOptions
		runners := forbidSideEffects(t)
		runners.Enroll = func(_ context.Context, opts enroll.EnrollmentOptions, _ io.Reader, _ io.Writer) error {
			got = opts
			return nil
		}
		var out bytes.Buffer
		if err := cli.RunWith(context.Background(), []string{"enroll"}, strings.NewReader(""), &out, runners); err != nil {
			t.Fatalf("enroll default HOME returned error: %v", err)
		}
		wantDir := filepath.Join(fakeHome, ".local", "share", "hiops-agent", "enrollment")
		if got.StateDir != wantDir {
			t.Fatalf("StateDir = %q, want %q", got.StateDir, wantDir)
		}
	})

	t.Run("explicit state-dir preserved", func(t *testing.T) {
		var got enroll.EnrollmentOptions
		runners := forbidSideEffects(t)
		runners.Enroll = func(_ context.Context, opts enroll.EnrollmentOptions, _ io.Reader, _ io.Writer) error {
			got = opts
			return nil
		}
		var out bytes.Buffer
		if err := cli.RunWith(context.Background(), []string{"enroll", "--state-dir", "/var/lib/custom-agent", "--ticket-file", "/tmp/ticket.json"}, strings.NewReader(""), &out, runners); err != nil {
			t.Fatalf("enroll explicit state-dir returned error: %v", err)
		}
		if got.StateDir != "/var/lib/custom-agent" || got.TicketFile != "/tmp/ticket.json" {
			t.Fatalf("unexpected explicit EnrollmentOptions: %+v", got)
		}
	})

	t.Run("positional arguments rejected with original Chinese error and exit 1", func(t *testing.T) {
		var out bytes.Buffer
		err := cli.RunWith(context.Background(), []string{"enroll", "--ticket-file", "/tmp/t.json", "LEAKED_SECRET_POS"}, strings.NewReader(""), &out, forbidSideEffects(t))
		assertExitCode(t, err, 1)
		if err.Error() != "enroll 只接受命名选项，凭证不能作为位置参数" {
			t.Fatalf("unexpected positional arg error: %v", err)
		}
	})

	t.Run("unsupported or invalid flags on enroll fail with exit 1 and no input echo", func(t *testing.T) {
		cases := []struct {
			args   []string
			forbid string
		}{
			{[]string{"enroll", "--server", "https://SECRET_HOST.invalid"}, "SECRET_HOST"},
			{[]string{"enroll", "--token-file", "./SECRET_TOKEN.txt"}, "SECRET_TOKEN"},
			{[]string{"enroll", "--target", "SECRET_TARGET"}, "SECRET_TARGET"},
			{[]string{"enroll", "--allow-http=SECRET_BOOL_VAL"}, "SECRET_BOOL_VAL"},
			{[]string{"enroll", "--SECRET_UNKNOWN_FLAG"}, "SECRET_UNKNOWN_FLAG"},
		}
		for _, tc := range cases {
			var out bytes.Buffer
			err := cli.RunWith(context.Background(), tc.args, strings.NewReader(""), &out, forbidSideEffects(t))
			assertExitCode(t, err, 1)
			if !strings.Contains(err.Error(), "hiops-agent enroll --help") {
				t.Errorf("hiops-agent %v error missing Chinese help guidance: %v", tc.args, err)
			}
			if strings.Contains(err.Error(), tc.forbid) {
				t.Errorf("hiops-agent %v error leaked %q: %v", tc.args, tc.forbid, err)
			}
		}
	})
}

func TestCompiledBinaryOfflineCLIAndConfig(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	binDir := t.TempDir()
	defaultBin := filepath.Join(binDir, "hiops-agent-default")
	stampedBin := filepath.Join(binDir, "hiops-agent-stamped")

	buildBinary := func(outputPath string, extraArgs ...string) {
		t.Helper()
		args := append([]string{"build", "-mod=readonly"}, extraArgs...)
		args = append(args, "-o", outputPath, "./cmd/hiops-agent")
		cmd := exec.Command("go", args...)
		cmd.Dir = repoRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v failed: %v\n%s", args, err, string(out))
		}
	}

	buildBinary(defaultBin)
	buildBinary(stampedBin, "-buildvcs=false", "-ldflags", "-X hiops/internal/httpx.BuildVersion=2.4.6 -X hiops/internal/httpx.BuildTime=2026-12-13T19:30:00Z")

	isolatedDir := t.TempDir()
	runBinWithEnv := func(bin string, extraEnv []string, args ...string) (string, string, int) {
		cmd := exec.Command(bin, args...)
		cmd.Dir = isolatedDir
		env := []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + isolatedDir,
		}
		env = append(env, extraEnv...)
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			return stdout.String(), stderr.String(), 0
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return stdout.String(), stderr.String(), exitErr.ExitCode()
		}
		t.Fatalf("unexpected exec error running %s %v: %v", bin, args, err)
		return "", "", -1
	}

	brokenEnv := []string{
		"HIOPS_DATABASE_URL_FILE=/nonexistent/db.url",
		"HIOPS_AGENT_TOKEN_FILE=/nonexistent/agent.token",
		"HIOPS_CONFIG_FILE=/nonexistent/hiops.yaml",
	}

	// Default build offline commands exit 0 with empty stderr even under broken env.
	for _, args := range [][]string{{"version"}, {"--version"}, {"--help"}, {"-h"}, {"help"}, {"enroll", "--help"}, {"help", "enroll"}} {
		stdout, stderr, code := runBinWithEnv(defaultBin, brokenEnv, args...)
		if code != 0 {
			t.Fatalf("default binary %v exit=%d want 0\nstdout=%s\nstderr=%s", args, code, stdout, stderr)
		}
		if stderr != "" {
			t.Errorf("default binary %v unexpected stderr: %q", args, stderr)
		}
		if strings.TrimSpace(stdout) == "" {
			t.Errorf("default binary %v produced empty stdout", args)
		}
	}

	// Stamped release-style build reports injected version and build time offline.
	for _, args := range [][]string{{"version"}, {"--version"}} {
		stdout, stderr, code := runBinWithEnv(stampedBin, brokenEnv, args...)
		if code != 0 {
			t.Fatalf("stamped binary %v exit=%d want 0\nstderr=%s", args, code, stderr)
		}
		if stderr != "" {
			t.Errorf("stamped binary %v unexpected stderr: %q", args, stderr)
		}
		for _, want := range []string{
			"程序版本: 2.4.6",
			"构建时间: 2026-12-13T19:30:00Z",
			"代码提交: 未记录",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("stamped binary %v missing %q:\n%s", args, want, stdout)
			}
		}
	}

	// 两种参数写法都以命令行指定的文件为准。
	configEnv := []string{"HIOPS_CONFIG_FILE=env-absent.yaml"}
	configCases := []struct {
		args       []string
		wantInErr  string
		wantAbsent string
	}{
		{[]string{"--config", "arg-absent.yaml"}, "arg-absent.yaml", "env-absent.yaml"},
		{[]string{"-config", "arg-absent.yaml"}, "arg-absent.yaml", "env-absent.yaml"},
		{[]string{"--config=arg-absent.yaml"}, "arg-absent.yaml", "env-absent.yaml"},
		{[]string{"-config=arg-absent.yaml"}, "arg-absent.yaml", "env-absent.yaml"},
	}
	for _, tc := range configCases {
		_, stderr, code := runBinWithEnv(stampedBin, configEnv, tc.args...)
		if code != 1 {
			t.Fatalf("config case %v exit=%d want 1, stderr=%q", tc.args, code, stderr)
		}
		if !strings.Contains(stderr, tc.wantInErr) || strings.Contains(stderr, tc.wantAbsent) {
			t.Errorf("config case %v stderr=%q, want %q and not %q", tc.args, stderr, tc.wantInErr, tc.wantAbsent)
		}
	}

	// Root flag parse errors exit 2 and never echo user input.
	for _, tc := range []struct {
		args   []string
		forbid string
	}{
		{[]string{"--poll=SECRET_BAD_POLL"}, "SECRET_BAD_POLL"},
		{[]string{"--SECRET_UNKNOWN_ROOT"}, "SECRET_UNKNOWN_ROOT"},
		{[]string{"SECRET_SUBCMD_ROOT"}, "SECRET_SUBCMD_ROOT"},
	} {
		_, stderr, code := runBinWithEnv(stampedBin, nil, tc.args...)
		if code != 2 {
			t.Fatalf("root invalid %v exit=%d want 2, stderr=%q", tc.args, code, stderr)
		}
		if strings.Contains(stderr, tc.forbid) {
			t.Errorf("root invalid %v stderr leaked %q: %q", tc.args, tc.forbid, stderr)
		}
	}

	// Enroll parse & positional errors exit 1 and never echo user input.
	for _, tc := range []struct {
		args   []string
		forbid string
	}{
		{[]string{"enroll", "--server", "https://SECRET_ENROLL.invalid"}, "SECRET_ENROLL"},
		{[]string{"enroll", "SECRET_ENROLL_POS"}, "SECRET_ENROLL_POS"},
	} {
		_, stderr, code := runBinWithEnv(stampedBin, nil, tc.args...)
		if code != 1 {
			t.Fatalf("enroll invalid %v exit=%d want 1, stderr=%q", tc.args, code, stderr)
		}
		if strings.Contains(stderr, tc.forbid) {
			t.Errorf("enroll invalid %v stderr leaked %q: %q", tc.args, tc.forbid, stderr)
		}
	}
}
