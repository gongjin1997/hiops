package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"hiops/internal/agent"
	"hiops/internal/conf"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) > 1 && os.Args[1] == "enroll" {
		if err := enroll(ctx, os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}

	var configPath string
	for i := 1; i < len(os.Args); i++ {
		if os.Args[i] == "-config" || os.Args[i] == "--config" {
			if i+1 < len(os.Args) {
				configPath = os.Args[i+1]
			}
		}
	}
	cfg, sec, err := conf.LoadDefault(configPath)
	if err != nil {
		log.Fatal(err)
	}

	reportInventory := cfg.Agent.ReportInventory
	options := agent.Options{
		Token:             sec.AgentToken,
		AllowInsecureHTTP: cfg.Agent.AllowHTTP,
		ReportInventory:   &reportInventory,
	}
	flag.StringVar(&configPath, "config", configPath, "hiops.yaml configuration file path")
	flag.StringVar(&options.EnrollmentDir, "enrollment-state", cfg.Agent.EnrollmentState, "load locally enrolled node identity from this private directory")
	flag.StringVar(&options.ServerURL, "server", cfg.Agent.Server, "hiops server URL")
	flag.StringVar(&options.NodeID, "node", cfg.Agent.NodeID, "assigned node ID")
	flag.StringVar(&options.Root, "root", cfg.Agent.Root, "dedicated local installation root")
	flag.StringVar(&options.ServicesFile, "services-file", cfg.Agent.ServicesFile, "local service allowlist file")
	flag.StringVar(&options.ExchangeRoot, "exchange-root", cfg.Agent.ExchangeRoot, "local directory for environment-scoped file exchange")
	flag.StringVar(&options.ExchangePrefix, "exchange-prefix", cfg.Agent.ExchangePrefix, "absolute task path mapped to the file exchange directory")
	flag.StringVar(&options.PeerChecksFile, "peer-checks-file", cfg.Agent.PeerChecksFile, "local list of registered peer nodes and service ports")
	flag.StringVar(&options.OperationsFile, "operations-file", cfg.Agent.OperationsFile, "local approved operational scripts and parameter definitions")
	flag.StringVar(&options.IACOperationsFile, "iac-operations-file", "", "local approved IaC scripts and public outputs")
	flag.StringVar(&options.StackStatusFile, "stack-status-file", cfg.Agent.StackStatusFile, "trusted local stack service status registrations")
	flag.BoolVar(&options.AllowInsecureHTTP, "allow-http", cfg.Agent.AllowHTTP, "allow HTTP to a trusted non-loopback development server")
	flag.DurationVar(&options.PollInterval, "poll", 0, "optional poll interval override for agent heartbeats and task claiming")
	var tokenFile string
	flag.StringVar(&tokenFile, "token-file", cfg.Agent.TokenFile, "file containing the node agent token")
	var supervisor agent.SupervisorOptions
	flag.StringVar(&supervisor.StateDir, "supervisor-state", cfg.Agent.SupervisorState, "private directory for locally approved node Agent releases")
	flag.StringVar(&supervisor.ReleasesDir, "supervisor-releases", cfg.Agent.SupervisorReleases, "directory of local candidate releases")
	flag.StringVar(&supervisor.TrustFile, "supervisor-trust", cfg.Agent.SupervisorTrust, "local version to SHA-256 approval file")
	flag.Parse()

	if tokenFile != "" && tokenFile != cfg.Agent.TokenFile {
		tok, err := conf.ReadSecretFile("agent.token_file", tokenFile)
		if err != nil {
			log.Fatal(err)
		}
		options.Token = tok
	}

	if supervisor.StateDir != "" {
		supervisor.Agent = options
		if err := agent.RunSupervisor(ctx, supervisor); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := agent.Run(ctx, options); err != nil {
		log.Fatal(err)
	}
}

func enroll(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("hiops-agent enroll", flag.ContinueOnError)
	var opt agent.EnrollmentOptions
	flags.StringVar(&opt.StateDir, "state-dir", "", "private directory for this host identity, installed Agent and release state")
	flags.StringVar(&opt.TicketFile, "ticket-file", "", "private enrollment JSON (0600); omit or use - for piped stdin")
	flags.BoolVar(&opt.AllowHTTP, "allow-http", false, "allow HTTP on a trusted private network")
	flags.BoolVar(&opt.Foreground, "foreground", false, "run the enrolled Agent in the foreground")
	flags.BoolVar(&opt.System, "system", false, "install a system-level unit as root; default installs a user unit")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("enroll 只接受命名选项，凭证不能作为位置参数")
	}
	if opt.StateDir == "" {
		if opt.System {
			opt.StateDir = "/var/lib/hiops-agent/enrollment"
		} else {
			data := os.Getenv("XDG_DATA_HOME")
			if data == "" {
				home, err := os.UserHomeDir()
				if err != nil {
					return err
				}
				data = filepath.Join(home, ".local", "share")
			}
			opt.StateDir = filepath.Join(data, "hiops-agent", "enrollment")
		}
	}
	return agent.Enroll(ctx, opt, os.Stdin, os.Stdout)
}
