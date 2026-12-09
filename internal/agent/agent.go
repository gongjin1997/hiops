package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agentproto"
)

type Options struct {
	EnrollmentDir     string
	ServerURL         string
	NodeID            string
	Token             string
	Root              string
	ServicesFile      string
	ExchangeRoot      string
	ExchangePrefix    string
	OperationsFile    string
	IACOperationsFile string
	StackStatusFile   string
	PeerChecksFile    string
	PollInterval      time.Duration
	InventoryInterval time.Duration
	ReportInventory   *bool
	AllowInsecureHTTP bool
}

type work struct {
	PackageFormat string `json:"packageFormat,omitempty"`
	ReleaseID     string `json:"releaseId"`
	TaskID        string `json:"taskId"`
	Attempt       int    `json:"attempt"`
	LeaseToken    string `json:"leaseToken"`
	LeaseSeconds  int    `json:"leaseSeconds"`
	Application   string `json:"application"`
	Environment   string `json:"environment"`
	ArtifactID    string `json:"artifactId"`
	Filename      string `json:"filename"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
	Config        string `json:"config"`
	ConfigSHA256  string `json:"configSha256"`
	InstallKey    string `json:"installKey"`
	Cancel        bool   `json:"cancelRequested"`
	Reconcile     bool   `json:"reconcileOnly"`
}

type agent struct {
	base                string
	opts                Options
	http                *http.Client
	services            map[serviceKey]servicePolicy
	units               unitController
	health              *http.Client
	activationHeartbeat time.Duration
	operations          bool
	peerEndpoints       map[peerEndpoint]bool
}

type responseError struct{ code int }

func (err *responseError) Error() string { return fmt.Sprintf("节点 API 返回 HTTP %d", err.code) }

func (err *responseError) temporary() bool {
	return err.code >= 500 || err.code == http.StatusTooManyRequests || err.code == http.StatusRequestTimeout
}

func Run(ctx context.Context, opts Options) error {
	if os.Getenv(provisionExecFD) == "3" && agentproto.ValidProvisionDigest(os.Getenv(provisionBootNonce)) {
		syscall.CloseOnExec(3)
	}
	var enrolled enrollmentProfile
	if opts.EnrollmentDir != "" {
		var err error
		enrolled, err = applyEnrollmentProfile(&opts)
		if err != nil {
			return err
		}
	}
	a, err := newAgent(opts)
	if err != nil {
		return err
	}
	lock, err := lockRoot(a.opts.Root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := a.recoverActivation(ctx); err != nil {
		return fmt.Errorf("节点服务激活需要恢复: %w", err)
	}
	if err := a.reportProvisionBoot(ctx); err != nil {
		return fmt.Errorf("节点启动回执失败: %w", err)
	}
	if opts.EnrollmentDir != "" {
		if err = confirmEnrollment(ctx, opts.EnrollmentDir, enrolled); err != nil {
			return err
		}
	}
	cleanup := time.NewTimer(0)
	defer cleanup.Stop()
	failures := 0
	var receiptPending bool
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
	scriptSyncInterval := a.opts.PollInterval * 4
	if scriptSyncInterval < 100*time.Millisecond {
		scriptSyncInterval = 100 * time.Millisecond
	}
	if scriptSyncInterval > 30*time.Second {
		scriptSyncInterval = 30 * time.Second
	}
	installedLifecycle := a.hasInstalledServicePolicies()
	var nextInventoryReport time.Time
	var nextScriptSync time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-cleanup.C:
		}
		if err := a.replayIACScriptReceipt(ctx); err != nil && ctx.Err() == nil {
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
		w, err := a.claim(ctx)
		if err != nil && ctx.Err() == nil {
			failures++
			if failures == 1 || failures%10 == 0 {
				log.Printf("hiops-agent: 领取失败: %v", err)
			}
		} else {
			failures = 0
			if w == nil && installedLifecycle {
				if err := a.serveInstalledServiceOnce(ctx); err != nil && ctx.Err() == nil {
					log.Printf("hiops-agent: 已安装服务控制: %v", err)
				}
			}
			if w == nil && len(a.peerEndpoints) > 0 {
				if err := a.servePeerProbe(ctx); err != nil && ctx.Err() == nil {
					log.Printf("hiops-agent: 节点连接回执: %v", err)
				}
			}
			if w == nil && (a.operations || a.hasPendingModelFile()) {
				if a.operations && a.opts.OperationsFile == "" && a.opts.IACOperationsFile == "" && !time.Now().Before(nextScriptSync) {
					nextScriptSync = time.Now().Add(scriptSyncInterval)
					if err := a.syncScriptRegistry(ctx); err != nil && ctx.Err() == nil {
						log.Printf("hiops-agent: 同步已批准脚本登记: %v", err)
					}
				}
				if err := a.serveBasicOperation(ctx); err != nil && ctx.Err() == nil {
					log.Printf("hiops-agent: 基础运维作业: %v", err)
				}
			}
			if w != nil {
				a.handle(ctx, w)
				if _, err := os.Lstat(a.pendingPath()); !errors.Is(err, fs.ErrNotExist) {
					return errors.New(activationUnconfirmed)
				}
			}
		}
		delay := a.opts.PollInterval
		if failures > 0 {
			shift := failures
			if shift > 4 {
				shift = 4
			}
			delay *= time.Duration(1 << shift)
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
		}
		cleanup.Reset(delay)
	}
}

func newAgent(opts Options) (*agent, error) {
	u, err := url.Parse(strings.TrimSpace(opts.ServerURL))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("服务器地址无效")
	}
	if u.Scheme == "http" && !opts.AllowInsecureHTTP {
		host := u.Hostname()
		if address := net.ParseIP(host); host != "localhost" && (address == nil || !address.IsLoopback()) {
			return nil, errors.New("非回环服务器地址需要 HTTPS")
		}
	}
	if opts.NodeID == "" || !safeComponent(opts.NodeID, 128) || opts.Token == "" || len(opts.Token) > 1024 || len(strings.Fields(opts.Token)) != 1 || strings.TrimSpace(opts.Token) != opts.Token || opts.Root == "" {
		return nil, errors.New("节点标识、令牌和本地安装目录均必填")
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 3 * time.Second
	}
	services, err := readServicePolicies(opts.ServicesFile)
	if err != nil {
		return nil, err
	}
	peers, err := readPeerEndpoints(opts.PeerChecksFile)
	if err != nil {
		return nil, err
	}
	root, err := ensureRoot(opts.Root)
	if err != nil {
		return nil, err
	}
	opts.Root = root
	units, err := localSystemd()
	if err != nil {
		return nil, err
	}
	return &agent{base: strings.TrimRight(u.String(), "/"), opts: opts, services: services, peerEndpoints: peers, units: units, health: localHealthClient(), http: &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (a *agent) request(ctx context.Context, method, path, lease string, body io.Reader) (*http.Response, error) {
	return a.requestHeaders(ctx, method, path, lease, body, nil)
}

func (a *agent) requestHeaders(ctx context.Context, method, path, lease string, body io.Reader, headers http.Header) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Authorization", "Bearer "+a.opts.Token)
	r.Header.Set("X-Node-ID", a.opts.NodeID)
	if lease != "" {
		r.Header.Set("X-Lease-Token", lease)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for key, values := range headers {
		for _, v := range values {
			r.Header.Set(key, v)
		}
	}
	if path == "/agent/v1/claim" {
		r.Header.Set("X-HiOPS-Software-Install", "1")
	}
	res, err := a.http.Do(r)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		return nil, &responseError{res.StatusCode}
	}
	return res, nil
}

func (a *agent) claim(ctx context.Context) (*work, error) {
	call, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	res, err := a.request(call, http.MethodPost, "/agent/v1/claim", "", nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var result struct {
		Work       *work `json:"work"`
		Operations bool  `json:"operations"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&result); err != nil {
		return nil, err
	}
	a.operations = result.Operations
	return result.Work, nil
}

type reportReply struct {
	Accepted     bool `json:"accepted"`
	Cancel       bool `json:"cancelRequested"`
	LeaseSeconds int  `json:"leaseSeconds"`
}

func (a *agent) report(ctx context.Context, w *work, status string, progress int, message string) (reportReply, error) {
	request := struct {
		LeaseToken string `json:"leaseToken"`
		Status     string `json:"status"`
		Progress   int    `json:"progress"`
		Message    string `json:"message"`
	}{w.LeaseToken, status, progress, message}
	raw, err := json.Marshal(request)
	var answer reportReply
	if err != nil {
		return answer, err
	}
	call, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	res, err := a.request(call, http.MethodPost, "/agent/v1/tasks/"+url.PathEscape(w.TaskID)+"/report", "", bytes.NewReader(raw))
	if err != nil {
		return answer, err
	}
	defer res.Body.Close()
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&answer); err != nil {
		return answer, err
	}
	if !answer.Accepted {
		return answer, errors.New("回报未确认")
	}
	return answer, nil
}

func (a *agent) terminal(ctx context.Context, w *work, status string, progress int, message string) {
	limit, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	for limit.Err() == nil {
		_, err := a.report(limit, w, status, progress, message)
		if err == nil {
			return
		}
		var response *responseError
		if errors.As(err, &response) && !response.temporary() {
			return
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-limit.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (a *agent) handle(ctx context.Context, w *work) {
	if err := validateWork(w); err != nil {
		if safeComponent(w.TaskID, 128) && len(w.LeaseToken) == 64 {
			a.terminal(ctx, w, "failed", 0, "节点拒绝格式无效的任务")
		}
		return
	}
	current, err := a.verifyCurrent(w)
	if err != nil {
		a.terminal(ctx, w, "failed", 0, "本地安装状态无法验证")
		return
	}
	policy, activeService := a.services[serviceKey{w.Application, w.Environment}]
	if a.reflectActivation(ctx, w, current) {
		return
	}
	if current {
		if activeService {
			a.terminal(ctx, w, "failed", 0, "当前文件已切换，缺少服务激活确认")
		} else {
			a.terminal(ctx, w, "succeeded", 100, "已确认此前安装成功")
		}
		return
	}
	if w.Cancel {
		a.terminal(ctx, w, "cancelled", 0, "安装前收到取消请求")
		return
	}
	if w.Reconcile {
		a.terminal(ctx, w, "failed", 0, "已核对，未切换至目标版本")
		return
	}
	if activeService && w.Attempt > 1 {
		a.terminal(ctx, w, "failed", 0, "此前租约已结束且无成功激活记录，未重新安装")
		return
	}
	reply, err := a.report(ctx, w, "running", 5, "准备安装")
	if err != nil {
		return
	}
	if reply.Cancel {
		a.terminal(ctx, w, "cancelled", 5, "安装前收到取消请求")
		return
	}
	stageTimeout := 6 * time.Minute
	if w.PackageFormat != "" {
		stageTimeout = 24 * time.Minute
	}
	stageCtx, stop := context.WithTimeout(ctx, stageTimeout)
	defer stop()
	type stageResult struct {
		dir string
		err error
	}
	result := make(chan stageResult, 1)
	go func() {
		dir, err := a.stage(stageCtx, w)
		result <- stageResult{dir, err}
	}()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var stage stageResult
	for {
		select {
		case stage = <-result:
			goto staged
		case <-stageCtx.Done():
			stop()
			stage = <-result
			if stage.dir != "" {
				os.RemoveAll(stage.dir)
			}
			return
		case <-ticker.C:
			beat, heartbeatErr := a.report(stageCtx, w, "running", 15, "正在接收及校验制品")
			if heartbeatErr != nil || beat.Cancel {
				stop()
				stage = <-result
				if stage.dir != "" {
					os.RemoveAll(stage.dir)
				}
				if heartbeatErr == nil {
					a.terminal(ctx, w, "cancelled", 15, "安装前收到取消请求")
				}
				return
			}
		}
	}
staged:
	if stage.err != nil {
		var response *responseError
		if errors.As(stage.err, &response) {
			if response.temporary() || response.code == http.StatusConflict || response.code == http.StatusUnauthorized || response.code == http.StatusForbidden {
				return
			}
		} else if errors.Is(stage.err, context.Canceled) || errors.Is(stage.err, context.DeadlineExceeded) {
			return
		} else {
			var network net.Error
			if errors.As(stage.err, &network) || errors.Is(stage.err, io.ErrUnexpectedEOF) {
				return
			}
		}
		a.terminal(ctx, w, "failed", 15, "制品校验或本地准备失败")
		return
	}
	defer os.RemoveAll(stage.dir)
	started := time.Now()
	prepared, err := a.report(ctx, w, "running", 90, "制品及配置已校验，待原子切换")
	if err != nil {
		return
	}
	if prepared.Cancel {
		a.terminal(ctx, w, "cancelled", 90, "切换前收到取消请求")
		return
	}
	if prepared.LeaseSeconds <= 0 || ctx.Err() != nil {
		return
	}
	deadline := started.Add(time.Duration(prepared.LeaseSeconds)*time.Second - time.Second)
	if activeService {
		result := a.activateService(ctx, deadline, w, stage.dir, policy)
		if result.Status != "" {
			progress := 90
			if result.Status == "succeeded" {
				progress = 100
			}
			a.terminal(ctx, w, result.Status, progress, result.Message)
		}
		return
	}
	activate, finishActivation := context.WithDeadline(ctx, deadline)
	defer finishActivation()
	if err := a.install(activate, w, stage.dir); err != nil {
		// The directory or pointer may have been committed. Let the next attempt
		// verify the manifest and current pointer before reaching a terminal state.
		log.Print("hiops-agent: 本地切换需要核对")
		return
	}
	a.terminal(ctx, w, "succeeded", 100, "制品及配置安装成功")
}
