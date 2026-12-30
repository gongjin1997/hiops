package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"hiops/internal/agent"
	"hiops/internal/agent/enroll"
	"hiops/internal/agent/provision"
	"hiops/internal/agent/transport"
	"hiops/internal/conf"
)

// ExitError associates a CLI failure with a specific process exit status.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Runners allows tests to substitute runtime side effects while keeping CLI flag parsing identical.
type Runners struct {
	LoadConfig    func(configPath string) (conf.Config, conf.Secrets, error)
	ReadSecret    func(name, path string) (string, error)
	RunAgent      func(ctx context.Context, opts transport.Options) error
	RunSupervisor func(ctx context.Context, opts provision.SupervisorOptions) error
	Enroll        func(ctx context.Context, opts enroll.EnrollmentOptions, stdin io.Reader, stdout io.Writer) error
}

// Run executes the hiops-agent CLI using production loaders and runtime runners.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	runners := Runners{
		LoadConfig:    conf.LoadDefault,
		ReadSecret:    conf.ReadSecretFile,
		RunAgent:      agent.Run,
		RunSupervisor: provision.RunSupervisor,
		Enroll:        agent.Enroll,
	}
	return RunWith(ctx, args, stdin, stdout, runners)
}

// RunWith executes the hiops-agent CLI with optional runner overrides for isolated testing.
func RunWith(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, runners Runners) error {
	if runners.LoadConfig == nil {
		runners.LoadConfig = conf.LoadDefault
	}
	if runners.ReadSecret == nil {
		runners.ReadSecret = conf.ReadSecretFile
	}
	if runners.RunAgent == nil {
		runners.RunAgent = agent.Run
	}
	if runners.RunSupervisor == nil {
		runners.RunSupervisor = provision.RunSupervisor
	}
	if runners.Enroll == nil {
		runners.Enroll = agent.Enroll
	}

	if len(args) > 0 {
		switch args[0] {
		case "enroll":
			return runEnroll(ctx, args[1:], stdin, stdout, runners)
		case "version":
			return runVersion(args[1:], stdout)
		case "help":
			return runHelp(args[1:], stdout)
		default:
			if !strings.HasPrefix(args[0], "-") {
				return &ExitError{
					Code: 2,
					Err:  errors.New("不支持的子命令；用法：hiops-agent [enroll|version|help] [选项]（运行 hiops-agent --help 查看说明）"),
				}
			}
		}
	}

	var options transport.Options
	var supervisor provision.SupervisorOptions
	var tokenFile string
	var cfg conf.Config
	fs := flag.NewFlagSet("hiops-agent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", "", "hiops.yaml 配置文件路径")
	showVersion := fs.Bool("version", false, "离线显示程序版本信息并退出")
	fs.DurationVar(&options.PollInterval, "poll", 0, "心跳与任务领取轮询间隔覆盖")
	fs.BoolVar(&options.AllowInsecureHTTP, "allow-http", false, "允许以明文 HTTP 连接非回环平台地址（危险，仅限可信内网）")
	paths := []struct {
		name          string
		dst, fallback *string
		help          string
	}{
		{"enrollment-state", &options.EnrollmentDir, &cfg.Agent.EnrollmentState, "已完成接入的本机节点私有状态目录"},
		{"server", &options.ServerURL, &cfg.Agent.Server, "平台服务地址"},
		{"node", &options.NodeID, &cfg.Agent.NodeID, "平台分配的节点编号"},
		{"root", &options.Root, &cfg.Agent.Root, "节点本地受管安装根目录"},
		{"services-file", &options.ServicesFile, &cfg.Agent.ServicesFile, "本地服务白名单文件"},
		{"exchange-root", &options.ExchangeRoot, &cfg.Agent.ExchangeRoot, "环境级文件交换本地根目录"},
		{"exchange-prefix", &options.ExchangePrefix, &cfg.Agent.ExchangePrefix, "映射到文件交换目录的绝对路径前缀"},
		{"peer-checks-file", &options.PeerChecksFile, &cfg.Agent.PeerChecksFile, "本地对等节点与服务端口检查清单"},
		{"token-file", &tokenFile, &cfg.Agent.TokenFile, "节点认证令牌文件路径"},
		{"supervisor-state", &supervisor.StateDir, &cfg.Agent.SupervisorState, "本地监督器与已批准发行的私有状态目录"},
		{"supervisor-releases", &supervisor.ReleasesDir, &cfg.Agent.SupervisorReleases, "本地候选发行版本目录"},
		{"supervisor-trust", &supervisor.TrustFile, &cfg.Agent.SupervisorTrust, "本地版本号到 SHA-256 摘要的批准清单文件"},
	}
	for _, p := range paths {
		fs.StringVar(p.dst, p.name, "", p.help)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeRootHelp(stdout)
		}
		return &ExitError{Code: 2, Err: sanitizeFlagError("", "hiops-agent --help", fs, err)}
	}
	if *showVersion {
		return writeVersionInfo(stdout)
	}
	if fs.NArg() != 0 {
		return &ExitError{
			Code: 2,
			Err:  errors.New("不接受位置参数；请使用命名选项，或运行 hiops-agent --help 查看用法"),
		}
	}

	// 只解析一次命令行。未指定的选项从配置读取，显式空串和 false 保留。
	cfg, sec, err := runners.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	provided := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	for _, p := range paths {
		if !provided[p.name] {
			*p.dst = *p.fallback
		}
	}
	if !provided["allow-http"] {
		options.AllowInsecureHTTP = cfg.Agent.AllowHTTP
	}
	build := readBuildMetadata()
	options.BuildVersion, options.BuildRevision = build.Version, build.ReportRevision
	options.Token = sec.AgentToken
	options.ReportInventory = &cfg.Agent.ReportInventory
	if tokenFile != "" && tokenFile != cfg.Agent.TokenFile {
		tok, err := runners.ReadSecret("agent.token_file", tokenFile)
		if err != nil {
			return err
		}
		options.Token = tok
	}

	if supervisor.StateDir != "" {
		supervisor.Agent = options
		return runners.RunSupervisor(ctx, supervisor)
	}
	return runners.RunAgent(ctx, options)
}

func runVersion(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hiops-agent version", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeVersionHelp(stdout)
		}
		return &ExitError{
			Code: 2,
			Err:  sanitizeFlagError("version", "hiops-agent version --help", fs, err),
		}
	}
	if fs.NArg() != 0 {
		return &ExitError{
			Code: 2,
			Err:  errors.New("version 子命令不接受额外参数；请运行 hiops-agent version --help 查看用法"),
		}
	}
	return writeVersionInfo(stdout)
}

func runHelp(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return writeRootHelp(stdout)
	}
	if len(args) > 1 {
		return &ExitError{
			Code: 2,
			Err:  errors.New("help 最多接受一个子命令名；用法：hiops-agent help [enroll|version]"),
		}
	}
	switch args[0] {
	case "-h", "--help", "-help", "help":
		return writeRootHelp(stdout)
	case "enroll":
		return writeEnrollHelp(stdout)
	case "version":
		return writeVersionHelp(stdout)
	default:
		return &ExitError{
			Code: 2,
			Err:  errors.New("未知帮助主题；可用子命令：enroll、version、help"),
		}
	}
}

func runEnroll(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, runners Runners) error {
	if len(args) == 1 && args[0] == "help" {
		return writeEnrollHelp(stdout)
	}
	flags := flag.NewFlagSet("hiops-agent enroll", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opt enroll.EnrollmentOptions
	flags.StringVar(&opt.TicketFile, "ticket-file", "", "私密接入票据 JSON 文件路径（0600）；省略或传 - 时从标准输入管道读取")
	flags.StringVar(&opt.StateDir, "state-dir", "", "保存本机节点身份、代理程序与运行状态的私有目录")
	flags.BoolVar(&opt.System, "system", false, "以 root 安装系统级 systemd 单元（默认安装用户单元，不可与 --foreground 合用）")
	flags.BoolVar(&opt.Foreground, "foreground", false, "接入完成后直接在前台运行代理（不可与 --system 合用）")
	flags.BoolVar(&opt.AllowHTTP, "allow-http", false, "允许明文 HTTP 连接非回环平台地址（危险，仅限可信内网）")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeEnrollHelp(stdout)
		}
		return sanitizeFlagError("enroll", "hiops-agent enroll --help", flags, err)
	}
	if flags.NArg() != 0 {
		return errors.New("enroll 只接受命名选项，凭证不能作为位置参数")
	}
	if opt.StateDir == "" {
		dir, err := defaultEnrollStateDir(opt.System)
		if err != nil {
			return err
		}
		opt.StateDir = dir
	}
	return runners.Enroll(ctx, opt, stdin, stdout)
}

func sanitizeFlagError(scope, helpCmd string, fs *flag.FlagSet, err error) error {
	prefix := ""
	if scope != "" {
		prefix = scope + " "
	}
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "flag needs an argument: -"):
		name := strings.TrimPrefix(msg, "flag needs an argument: -")
		if fs.Lookup(name) != nil {
			return fmt.Errorf("%s选项 --%s 缺少参数值；请运行 %s 查看用法", prefix, name, helpCmd)
		}
	case strings.HasPrefix(msg, "invalid value "), strings.HasPrefix(msg, "invalid boolean value "), strings.HasPrefix(msg, "invalid boolean flag "):
		if name, ok := extractDefinedFlagName(fs, msg); ok {
			return fmt.Errorf("%s选项 --%s 参数值无效；请运行 %s 查看用法", prefix, name, helpCmd)
		}
		return fmt.Errorf("%s选项参数值无效；请运行 %s 查看用法", prefix, helpCmd)
	case strings.HasPrefix(msg, "flag provided but not defined:"):
		return fmt.Errorf("%s存在不支持的选项；请运行 %s 查看用法", prefix, helpCmd)
	case strings.HasPrefix(msg, "bad flag syntax:"):
		return fmt.Errorf("%s命令行选项语法无效；请运行 %s 查看用法", prefix, helpCmd)
	}
	return fmt.Errorf("%s参数解析失败；请运行 %s 查看用法", prefix, helpCmd)
}

func extractDefinedFlagName(fs *flag.FlagSet, msg string) (string, bool) {
	if rest, ok := strings.CutPrefix(msg, "invalid boolean flag "); ok {
		name, _, found := strings.Cut(rest, ":")
		if found && fs.Lookup(name) != nil {
			return name, true
		}
		return "", false
	}
	start := strings.IndexByte(msg, '"')
	if start < 0 {
		return "", false
	}
	end := -1
	escaped := false
	for i := start + 1; i < len(msg); i++ {
		if escaped {
			escaped = false
			continue
		}
		if msg[i] == '\\' {
			escaped = true
			continue
		}
		if msg[i] == '"' {
			end = i
			break
		}
	}
	if end < 0 {
		return "", false
	}
	tail := msg[end+1:]
	for _, marker := range []string{" for flag -", " for -"} {
		if after, ok := strings.CutPrefix(tail, marker); ok {
			name, _, found := strings.Cut(after, ":")
			if found && fs.Lookup(name) != nil {
				return name, true
			}
		}
	}
	return "", false
}

func defaultEnrollStateDir(system bool) (string, error) {
	if system {
		return "/var/lib/hiops-agent/enrollment", nil
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "hiops-agent", "enrollment"), nil
}
