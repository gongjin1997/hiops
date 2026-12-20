package software

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"hiops/internal/agent/transport"
)

const (
	ActivationUnconfirmed = activationUnconfirmed
	SoftwareElasticTar    = softwareElasticTar
	SoftwareExecutable    = softwareExecutable
)

var (
	ErrSoftwarePolicy = errSoftwarePolicy
	ErrSoftwareTree   = errSoftwareTree
)

type (
	Manager               = agent
	Manifest              = manifest
	ServiceKey            = serviceKey
	ServicePolicy         = servicePolicy
	UnitController        = unitController
	SystemdController     = systemdController
	InstalledUnitState    = installedUnitState
	SoftwarePackagePolicy = softwarePackagePolicy
	ElasticPackage        = elasticPackage
	ActivationResult      = activationResult
	ActivationReceipt     = activationReceipt
	ActivationJournal     = activationJournal
)

type agent struct {
	*transport.Client
	Services            map[serviceKey]servicePolicy
	Units               unitController
	Health              *http.Client
	ActivationHeartbeat time.Duration
}

func NewManager(client *transport.Client, servicesFile string) (*Manager, error) {
	services, err := ReadServicePolicies(servicesFile)
	if err != nil {
		return nil, err
	}
	units, err := localSystemd()
	if err != nil {
		return nil, err
	}
	return &agent{
		Client:   client,
		Services: services,
		Units:    units,
		Health:   LocalHealthClient(),
	}, nil
}

func NewManagerForTest(opts transport.Options, base string, httpClient *http.Client, services map[ServiceKey]ServicePolicy, units UnitController, health *http.Client) *Manager {
	if health == nil {
		health = LocalHealthClient()
	}
	return &agent{
		Client:   &transport.Client{Base: base, Opts: opts, HTTP: httpClient},
		Services: services,
		Units:    units,
		Health:   health,
	}
}

func NewSystemdController(scope string, run func(context.Context, ...string) ([]byte, error)) SystemdController {
	return systemdController{scope: scope, run: run}
}

func (a *agent) Handle(ctx context.Context, w *transport.Work) {
	if err := ValidateWork(w); err != nil {
		if transport.SafeComponent(w.TaskID, 128) && len(w.LeaseToken) == 64 {
			a.Terminal(ctx, w, "failed", 0, "节点拒绝格式无效的任务")
		}
		return
	}
	current, err := a.VerifyCurrent(w)
	if err != nil {
		a.Terminal(ctx, w, "failed", 0, "本地安装状态无法验证")
		return
	}
	policy, activeService := a.Services[serviceKey{w.Application, w.Environment}]
	if a.ReflectActivation(ctx, w, current) {
		return
	}
	if current {
		if activeService {
			a.Terminal(ctx, w, "failed", 0, "当前文件已切换，缺少服务激活确认")
		} else {
			a.Terminal(ctx, w, "succeeded", 100, "已确认此前安装成功")
		}
		return
	}
	if w.Cancel {
		a.Terminal(ctx, w, "cancelled", 0, "安装前收到取消请求")
		return
	}
	if w.Reconcile {
		a.Terminal(ctx, w, "failed", 0, "已核对，未切换至目标版本")
		return
	}
	// N-05: a re-attempt with no activation receipt and no unfinished
	// activation journal never reached the service switch (download, staging
	// or the lease itself failed), so it is installed again under the
	// release's retry policy. Only an unresolved journal still refuses.
	if activeService && w.Attempt > 1 {
		if _, err := os.Lstat(a.PendingPath()); !errors.Is(err, fs.ErrNotExist) {
			a.Terminal(ctx, w, "failed", 0, "此前激活记录尚未恢复，未重新安装")
			return
		}
	}
	reply, err := a.Report(ctx, w, "running", 5, "准备安装")
	if err != nil {
		return
	}
	if reply.Cancel {
		a.Terminal(ctx, w, "cancelled", 5, "安装前收到取消请求")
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
		dir, err := a.Stage(stageCtx, w)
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
			beat, heartbeatErr := a.Report(stageCtx, w, "running", 15, "正在接收及校验制品")
			if heartbeatErr != nil || beat.Cancel {
				stop()
				stage = <-result
				if stage.dir != "" {
					os.RemoveAll(stage.dir)
				}
				if heartbeatErr == nil {
					a.Terminal(ctx, w, "cancelled", 15, "安装前收到取消请求")
				}
				return
			}
		}
	}
staged:
	if stage.err != nil {
		var respErr *transport.ResponseError
		if errors.As(stage.err, &respErr) && respErr.Code == http.StatusConflict {
			if beat, berr := a.Report(ctx, w, "running", 15, "核对取消状态"); berr == nil && beat.Cancel {
				a.Terminal(ctx, w, "cancelled", 15, "安装前收到取消请求")
				return
			}
		}
		if isTemporaryStageErr(stage.err) {
			return
		}
		a.Terminal(ctx, w, "failed", 15, "制品校验或本地准备失败")
		return
	}
	defer os.RemoveAll(stage.dir)
	started := time.Now()
	prepared, err := a.Report(ctx, w, "running", 90, "制品及配置已校验，待原子切换")
	if err != nil {
		return
	}
	if prepared.Cancel {
		a.Terminal(ctx, w, "cancelled", 90, "切换前收到取消请求")
		return
	}
	if prepared.LeaseSeconds <= 0 || ctx.Err() != nil {
		return
	}
	deadline := started.Add(time.Duration(prepared.LeaseSeconds)*time.Second - time.Second)
	if activeService {
		res := a.ActivateService(ctx, deadline, w, stage.dir, policy)
		if res.Status != "" {
			progress := 90
			if res.Status == "succeeded" {
				progress = 100
			}
			a.Terminal(ctx, w, res.Status, progress, res.Message)
		}
		return
	}
	activate, finishActivation := context.WithDeadline(ctx, deadline)
	defer finishActivation()
	if err := a.Install(activate, w, stage.dir); err != nil {
		return
	}
	a.Terminal(ctx, w, "succeeded", 100, "制品及配置安装成功")
}

func isTemporaryStageErr(err error) bool {
	var response *transport.ResponseError
	if errors.As(err, &response) {
		return response.Temporary() || response.Code == http.StatusConflict || response.Code == http.StatusUnauthorized || response.Code == http.StatusForbidden
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	// Do not match bare net.Error on filesystem errors: Go's syscall.Errno implements
	// net.Error (even when Timeout() and Temporary() are both false), which previously
	// misclassified local EACCES/ENOSPC/EROFS stage failures as transient network errors.
	var urlErr *url.Error
	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.As(err, &urlErr) || errors.As(err, &opErr) || errors.As(err, &dnsErr) {
		return true
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return false
	}
	var network net.Error
	return errors.As(err, &network) && (network.Timeout() || network.Temporary())
}
