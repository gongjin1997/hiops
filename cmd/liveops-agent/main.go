package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"liveops/internal/nodeagent"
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
	insecure, _ := strconv.ParseBool(os.Getenv("LIVEOPS_AGENT_ALLOW_HTTP"))
	options := nodeagent.Options{Token: os.Getenv("LIVEOPS_AGENT_TOKEN")}
	flag.StringVar(&options.EnrollmentDir, "enrollment-state", os.Getenv("LIVEOPS_AGENT_ENROLLMENT_STATE"), "load locally enrolled node identity from this private directory")
	flag.StringVar(&options.ServerURL, "server", os.Getenv("LIVEOPS_AGENT_SERVER"), "LiveOps server URL")
	flag.StringVar(&options.NodeID, "node", os.Getenv("LIVEOPS_AGENT_NODE_ID"), "assigned node ID")
	flag.StringVar(&options.Root, "root", os.Getenv("LIVEOPS_AGENT_ROOT"), "dedicated local installation root")
	flag.StringVar(&options.ServicesFile, "services-file", os.Getenv("LIVEOPS_AGENT_SERVICES_FILE"), "local service allowlist file")
	flag.StringVar(&options.ExchangeRoot, "exchange-root", os.Getenv("LIVEOPS_AGENT_EXCHANGE_ROOT"), "local directory for environment-scoped file exchange")
	flag.StringVar(&options.ExchangePrefix, "exchange-prefix", os.Getenv("LIVEOPS_AGENT_EXCHANGE_PREFIX"), "absolute task path mapped to the file exchange directory")
	flag.StringVar(&options.PeerChecksFile, "peer-checks-file", os.Getenv("LIVEOPS_AGENT_PEER_CHECKS_FILE"), "local list of registered peer nodes and service ports")
	flag.StringVar(&options.OperationsFile, "operations-file", os.Getenv("LIVEOPS_AGENT_OPERATIONS_FILE"), "local approved operational scripts and parameter definitions")
	flag.StringVar(&options.IACOperationsFile, "iac-operations-file", os.Getenv("LIVEOPS_AGENT_IAC_OPERATIONS_FILE"), "local approved IaC scripts and public outputs")
	flag.StringVar(&options.StackStatusFile, "stack-status-file", os.Getenv("LIVEOPS_AGENT_STACK_STATUS_FILE"), "trusted local stack service status registrations")
	flag.BoolVar(&options.AllowInsecureHTTP, "allow-http", insecure, "allow HTTP to a trusted non-loopback development server")
	var supervisor nodeagent.SupervisorOptions
	flag.StringVar(&supervisor.StateDir, "supervisor-state", os.Getenv("LIVEOPS_AGENT_SUPERVISOR_STATE"), "private directory for locally approved node Agent releases")
	flag.StringVar(&supervisor.ReleasesDir, "supervisor-releases", os.Getenv("LIVEOPS_AGENT_SUPERVISOR_RELEASES"), "directory of local candidate releases")
	flag.StringVar(&supervisor.TrustFile, "supervisor-trust", os.Getenv("LIVEOPS_AGENT_SUPERVISOR_TRUST"), "local version to SHA-256 approval file")
	flag.StringVar(&supervisor.Role, "supervisor-role", os.Getenv("LIVEOPS_AGENT_SUPERVISOR_ROLE"), "approved lifecycle role: agent, master, or router")
	flag.StringVar(&supervisor.RoleConfigFile, "supervisor-role-config", os.Getenv("LIVEOPS_AGENT_SUPERVISOR_ROLE_CONFIG"), "local topology permission for a master or router role")
	flag.Parse()
	if supervisor.StateDir != "" {
		supervisor.Agent = options
		if err := nodeagent.RunSupervisor(ctx, supervisor); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := nodeagent.Run(ctx, options); err != nil {
		log.Fatal(err)
	}
}

func enroll(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("liveops-agent enroll", flag.ContinueOnError)
	var opt nodeagent.EnrollmentOptions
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
			opt.StateDir = "/var/lib/liveops-agent/enrollment"
		} else {
			data := os.Getenv("XDG_DATA_HOME")
			if data == "" {
				home, err := os.UserHomeDir()
				if err != nil {
					return err
				}
				data = filepath.Join(home, ".local", "share")
			}
			opt.StateDir = filepath.Join(data, "liveops-agent", "enrollment")
		}
	}
	return nodeagent.Enroll(ctx, opt, os.Stdin, os.Stdout)
}
