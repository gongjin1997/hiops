package software

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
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
	Options               = transport.Options
	Work                  = transport.Work
	ReportReply           = transport.ReportReply
	responseError         = transport.ResponseError
	work                  = transport.Work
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
	services, err := readServicePolicies(servicesFile)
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
		Health:   localHealthClient(),
	}, nil
}

func NewManagerForTest(opts Options, base string, httpClient *http.Client, services map[ServiceKey]ServicePolicy, units UnitController, health *http.Client) *Manager {
	if health == nil {
		health = localHealthClient()
	}
	return &agent{
		Client:   &transport.Client{Base: base, Opts: opts, HTTP: httpClient},
		Services: services,
		Units:    units,
		Health:   health,
	}
}

func (p ServicePolicy) Key() ServiceKey { return p.key() }

func (a *agent) RecoverActivation(ctx context.Context) error { return a.recoverActivation(ctx) }
func (a *agent) HasInstalledServicePolicies() bool           { return a.hasInstalledServicePolicies() }
func (a *agent) ServeInstalledServiceOnce(ctx context.Context) error {
	return a.serveInstalledServiceOnce(ctx)
}
func (a *agent) ServeLifecycleOnce(ctx context.Context) error { return a.serveLifecycleOnce(ctx) }
func (a *agent) LocalManagedFiles() []agentproto.ManagedFiles {
	return a.localManagedFiles()
}
func (a *agent) PendingPath() string                     { return a.pendingPath() }
func (a *agent) ReadPending() (ActivationJournal, error) { return a.readPending() }
func (a *agent) VerifyCurrent(w *Work) (bool, error)     { return a.verifyCurrent(w) }
func (a *agent) ReflectActivation(ctx context.Context, w *Work, current bool) bool {
	return a.reflectActivation(ctx, w, current)
}
func (a *agent) Stage(ctx context.Context, w *Work) (string, error) { return a.stage(ctx, w) }
func (a *agent) Install(ctx context.Context, w *Work, staged string) error {
	return a.install(ctx, w, staged)
}
func (a *agent) ActivateService(ctx context.Context, deadline time.Time, w *Work, staged string, policy ServicePolicy) ActivationResult {
	return a.activateService(ctx, deadline, w, staged, policy)
}
func (a *agent) PrepareActivation(ctx context.Context, policy ServicePolicy, w *Work) (ActivationJournal, error) {
	return a.prepareActivation(ctx, policy, w)
}
func (a *agent) Locations(w *Work) (string, string, error) { return a.locations(w) }
func (a *agent) SoftwarePolicyFor(w *Work) (*SoftwarePackagePolicy, error) {
	return a.softwarePolicyFor(w)
}
func (a *agent) ApplyLifecycle(ctx context.Context, application, environment, action string) (string, error) {
	return a.applyLifecycle(ctx, application, environment, action)
}
func (a *agent) ApplyInstalledService(ctx context.Context, item *agentproto.LifecycleWork) agentproto.LifecycleResult {
	return a.applyInstalledService(ctx, item)
}
func (a *agent) HealthProbeClient(policy ServicePolicy) (*http.Client, string, error) {
	return a.healthProbeClient(policy)
}
func (a *agent) RestartAndCheck(ctx context.Context, policy ServicePolicy) error {
	return a.restartAndCheck(ctx, policy)
}

func (a *agent) Handle(ctx context.Context, w *Work) {
	if err := validateWork(w); err != nil {
		if safeComponent(w.TaskID, 128) && len(w.LeaseToken) == 64 {
			a.Terminal(ctx, w, "failed", 0, "节点拒绝格式无效的任务")
		}
		return
	}
	current, err := a.verifyCurrent(w)
	if err != nil {
		a.Terminal(ctx, w, "failed", 0, "本地安装状态无法验证")
		return
	}
	policy, activeService := a.Services[serviceKey{w.Application, w.Environment}]
	if a.reflectActivation(ctx, w, current) {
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
	if activeService && w.Attempt > 1 {
		a.Terminal(ctx, w, "failed", 0, "此前租约已结束且无成功激活记录，未重新安装")
		return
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
		res := a.activateService(ctx, deadline, w, stage.dir, policy)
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
	if err := a.install(activate, w, stage.dir); err != nil {
		return
	}
	a.Terminal(ctx, w, "succeeded", 100, "制品及配置安装成功")
}

func isTemporaryStageErr(err error) bool {
	var response *responseError
	if errors.As(err, &response) {
		return response.Temporary() || response.Code == http.StatusConflict || response.Code == http.StatusUnauthorized || response.Code == http.StatusForbidden
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, io.ErrUnexpectedEOF)
}

// Exported package helpers for black-box tests.
func ValidateWork(w *Work) error { return validateWork(w) }
func SavePayload(path string, reader io.Reader, size int64, expect string) error {
	return savePayload(path, reader, size, expect)
}
func CurrentInstallKey(env string) (string, error) { return currentInstallKey(env) }
func SwitchCurrent(ctx context.Context, env, key string) error {
	return switchCurrent(ctx, env, key)
}
func ReadServicePolicies(file string) (map[ServiceKey]ServicePolicy, error) {
	return readServicePolicies(file)
}
func ValidateServicePolicy(p *ServicePolicy) error { return validateServicePolicy(p) }
func LocalHealthClient() *http.Client              { return localHealthClient() }
func PolicyHash(p ServicePolicy) string            { return policyHash(p) }
func ActivationReceiptPath(env, task string, create bool) (string, error) {
	return activationReceiptPath(env, task, create)
}
func ManagedFileStatus(root string, key ServiceKey) agentproto.ManagedFiles {
	return managedFileStatus(root, key)
}
func StageSoftwarePackage(ctx context.Context, dir string, policy *SoftwarePackagePolicy) error {
	return stageSoftwarePackage(ctx, dir, policy)
}
func VerifySoftwarePackage(dir string, policy *SoftwarePackagePolicy) error {
	return verifySoftwarePackage(dir, policy)
}
func StageElasticConfiguration(ctx context.Context, dir, raw string) error {
	return stageElasticConfiguration(ctx, dir, raw)
}
func SoftwareExecutablePaths(format string) []string { return softwareExecutablePaths(format) }
func SystemdLaunchEnvironment(getenv func(string) string) (string, []string, error) {
	return systemdLaunchEnvironment(getenv)
}
func UnconfirmedInstalledService(lease string) agentproto.LifecycleResult {
	return unconfirmedInstalledService(lease)
}
func NewSystemdController(scope string, run func(context.Context, ...string) ([]byte, error)) SystemdController {
	return systemdController{scope: scope, run: run}
}
func (s SystemdController) Restart(ctx context.Context, unit string) error {
	return s.restart(ctx, unit)
}

// Shims to agent/transport.
const (
	maxArtifact = transport.MaxArtifact
	maxConfig   = transport.MaxConfig
)

var applicationPattern = transport.ApplicationPattern

func safeComponent(v string, limit int) bool              { return transport.SafeComponent(v, limit) }
func lowercaseDigest(v string) bool                       { return transport.LowercaseDigest(v) }
func managedDirectory(p, c string) (string, error)        { return transport.ManagedDirectory(p, c) }
func openManagedFile(p string, m int64) (*os.File, error) { return transport.OpenManagedFile(p, m) }
func readManagedFile(p string, m int64) ([]byte, error)   { return transport.ReadManagedFile(p, m) }
func writeFileSynced(p string, d []byte) error            { return transport.WriteFileSynced(p, d) }
func syncDirectory(p string) error                        { return transport.SyncDirectory(p) }
func readActivationJSON(p string, into any) error         { return transport.ReadJSON(p, into) }
func writeActivationJSON(p string, data any) error        { return transport.WriteJSON(p, data) }
