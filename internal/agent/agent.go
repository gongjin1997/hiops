package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/rand/v2"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"hiops/internal/agent/enroll"
	"hiops/internal/agent/operation"
	"hiops/internal/agent/provision"
	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

type (
	Options           = transport.Options
	EnrollmentOptions = enroll.EnrollmentOptions
	SupervisorOptions = provision.SupervisorOptions
)

type agent struct {
	*transport.Client
	sw            *software.Manager
	op            *operation.Runner
	peerEndpoints map[peerEndpoint]bool
}

func Enroll(ctx context.Context, opts EnrollmentOptions, input io.Reader, output io.Writer) error {
	return enroll.Enroll(ctx, opts, input, output, Run)
}

func RunSupervisor(ctx context.Context, options SupervisorOptions) error {
	return provision.RunSupervisor(ctx, options)
}

func Run(ctx context.Context, opts Options) error {
	if os.Getenv(transport.ProvisionExecFD) == "3" && agentproto.ValidProvisionDigest(os.Getenv(transport.ProvisionBootNonce)) {
		syscall.CloseOnExec(3)
	}
	var enrolled enroll.Profile
	if opts.EnrollmentDir != "" {
		var err error
		enrolled, err = enroll.ApplyProfile(&opts)
		if err != nil {
			return err
		}
	}
	a, err := newAgent(opts)
	if err != nil {
		return err
	}
	lock, err := transport.LockRoot(a.Opts.Root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := a.sw.RecoverActivation(ctx); err != nil {
		return fmt.Errorf("节点服务激活需要恢复: %w", err)
	}
	if err := provision.ReportBoot(ctx, a.Client); err != nil {
		return fmt.Errorf("节点启动回执失败: %w", err)
	}
	if opts.EnrollmentDir != "" {
		if err = enroll.Confirm(ctx, opts.EnrollmentDir, enrolled); err != nil {
			return err
		}
	}
	// Start at a random point within one poll interval, so nodes that restart together
	// (for example after a platform upgrade) do not all reach the server at the same moment.
	cleanup := time.NewTimer(time.Duration(rand.Float64() * float64(a.Opts.PollInterval)))
	defer cleanup.Stop()
	failures := 0
	var receiptPending bool
	// N-02: one operation (an install, a large file, a script) can keep the loop below from
	// polling for many minutes. A separate goroutine sends a heartbeat whenever the loop has
	// not polled for a heartbeat interval, so the node stays online meanwhile.
	var lastPoll atomic.Int64
	lastPoll.Store(time.Now().UnixNano())
	heartbeatCtx, stopHeartbeat := context.WithCancel(ctx)
	defer stopHeartbeat()
	go a.keepHeartbeat(heartbeatCtx, &lastPoll)
	reportInventory := true
	if opts.ReportInventory != nil {
		reportInventory = *opts.ReportInventory
	} else if raw := strings.TrimSpace(os.Getenv("HIOPS_AGENT_REPORT_INVENTORY")); raw != "" {
		// 独立节点进程选项回退：cmd/hiops-agent 默认经 internal/conf 注入 opts.ReportInventory；
		// 仅当外部调用方直接构造 agent.Options 未显式赋值时回退到节点环境变量。
		reportInventory = raw == "1" || strings.EqualFold(raw, "true")
	}
	inventoryInterval := opts.InventoryInterval
	if inventoryInterval <= 0 {
		inventoryInterval = 5 * time.Minute
	}
	scriptSyncInterval := a.Opts.PollInterval * 4
	if scriptSyncInterval < 100*time.Millisecond {
		scriptSyncInterval = 100 * time.Millisecond
	}
	if scriptSyncInterval > 30*time.Second {
		scriptSyncInterval = 30 * time.Second
	}
	installedLifecycle := a.sw.HasInstalledServicePolicies()
	localLifecycle := a.sw.HasServicePolicies()
	var nextInventoryReport time.Time
	var nextScriptSync time.Time
	idleRounds := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-cleanup.C:
		}
		if err := a.op.ReplayIACScriptReceipt(ctx); err != nil && ctx.Err() == nil {
			if !receiptPending {
				log.Printf("hiops-agent: IaC 脚本回执待确认: %v", err)
			}
			receiptPending = true
		} else {
			receiptPending = false
		}
		if reportInventory && !time.Now().Before(nextInventoryReport) {
			nextInventoryReport = time.Now().Add(inventoryInterval)
			if err := a.reportLocalAssets(ctx); err != nil && ctx.Err() == nil {
				log.Printf("hiops-agent: 资产上报失败: %v", err)
			}
		}
		lastPoll.Store(time.Now().UnixNano())
		w, err := a.Claim(ctx)
		if err != nil && ctx.Err() == nil {
			failures++
			if failures == 1 || failures%10 == 0 {
				log.Printf("hiops-agent: 领取失败: %v", err)
			}
		} else {
			failures = 0
			// N-03: ask the other claim paths only for work the server says
			// is waiting, with a full round now and then for stale leases.
			idleRounds++
			full := !a.PendingKnown || idleRounds%agentproto.FullPollEvery == 0
			wants := func(kind string) bool { return full || a.Pending[kind] }
			if w == nil && installedLifecycle && wants(agentproto.PendingInstalledServices) {
				if err := a.sw.ServeInstalledServiceOnce(ctx); err != nil && ctx.Err() == nil {
					log.Printf("hiops-agent: 已安装服务控制: %v", err)
				}
			}
			if w == nil && localLifecycle && wants(agentproto.PendingLifecycle) {
				if err := a.sw.ServeLifecycleOnce(ctx); err != nil && ctx.Err() == nil {
					log.Printf("hiops-agent: 本地服务控制: %v", err)
				}
			}
			if w == nil && len(a.peerEndpoints) > 0 && wants(agentproto.PendingPeerProbes) {
				if err := a.servePeerProbe(ctx); err != nil && ctx.Err() == nil {
					log.Printf("hiops-agent: 节点连接回执: %v", err)
				}
			}
			if w == nil && (a.Operations || a.op.HasPendingModelFile()) {
				if a.Operations && !time.Now().Before(nextScriptSync) {
					nextScriptSync = time.Now().Add(scriptSyncInterval)
					if err := a.op.SyncScriptRegistry(ctx); err != nil && ctx.Err() == nil {
						log.Printf("hiops-agent: 同步脚本登记: %v", err)
					}
				}
				if err := a.op.ServeBasicOperation(ctx); err != nil && ctx.Err() == nil {
					log.Printf("hiops-agent: 基础运维作业: %v", err)
				}
			}
			if w != nil {
				a.sw.Handle(ctx, w)
				if _, err := os.Lstat(a.sw.PendingPath()); !errors.Is(err, fs.ErrNotExist) {
					return errors.New(software.ActivationUnconfirmed)
				}
			}
		}
		delay := PollDelay(a.Opts.PollInterval, failures, rand.Float64())
		cleanup.Reset(delay)
	}
}

func (a *agent) keepHeartbeat(ctx context.Context, lastPoll *atomic.Int64) {
	interval := a.Opts.HeartbeatInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval / 2)
	defer ticker.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if time.Since(time.Unix(0, lastPoll.Load())) < interval {
			continue
		}
		if err := a.Heartbeat(ctx); err != nil && ctx.Err() == nil {
			if !failing {
				log.Printf("hiops-agent: 心跳失败: %v", err)
			}
			failing = true
		} else {
			failing = false
		}
	}
}

// PollDelay is how long the node waits before its next poll: the poll interval, doubled
// for each consecutive failure up to 16 times and capped at 30 seconds, then spread by up
// to 20 percent either way using rnd in [0, 1). The spread keeps many nodes from polling
// in lockstep.
func PollDelay(interval time.Duration, failures int, rnd float64) time.Duration {
	delay := interval
	if failures > 0 {
		shift := min(failures, 4)
		delay *= time.Duration(1 << shift)
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
	}
	return time.Duration(float64(delay) * (0.8 + 0.4*rnd))
}

func newAgent(opts Options) (*agent, error) {
	client, err := transport.NewClient(opts)
	if err != nil {
		return nil, err
	}
	sw, err := software.NewManager(client, opts.ServicesFile)
	if err != nil {
		return nil, err
	}
	peers, err := readPeerEndpoints(opts.PeerChecksFile)
	if err != nil {
		return nil, err
	}
	return &agent{
		Client:        client,
		sw:            sw,
		op:            operation.NewRunner(client),
		peerEndpoints: peers,
	}, nil
}
