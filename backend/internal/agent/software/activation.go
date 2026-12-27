package software

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/agent/transport"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const pendingActivationName = ".relay-activation-pending.json"
const activationOutcomesName = ".relay-activation-outcomes"

const activationInterrupted = "激活期间租约中断或节点代理停止"
const activationCancelled = "激活期间收到取消意图"
const activationRecovered = "节点代理重启，未确认该版本激活"
const ActivationUnconfirmed = "先前安装恢复尚未确认，节点暂停继续派工"

var errActivationCancelled = errors.New(activationCancelled)
var errActivationInterrupted = errors.New(activationInterrupted)

type ActivationResult struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

type activationJournal struct {
	Version     int              `json:"version"`
	Application string           `json:"application"`
	Environment string           `json:"environment"`
	Policy      string           `json:"policySha256"`
	Task        Manifest         `json:"task"`
	Previous    *Manifest        `json:"previous,omitempty"`
	Phase       string           `json:"phase"`
	Failure     ActivationResult `json:"failure,omitempty"`
}

type ActivationReceipt struct {
	Task           Manifest         `json:"task"`
	PreviousTaskID string           `json:"previousTaskId,omitempty"`
	Policy         string           `json:"policySha256"`
	Result         ActivationResult `json:"result"`
	CompletedAt    time.Time        `json:"completedAt"`
}

func PolicyHash(p ServicePolicy) string {
	raw, _ := json.Marshal(p)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (a *Manager) PendingPath() string { return filepath.Join(a.Opts.Root, pendingActivationName) }

func (a *Manager) ReadPending() (activationJournal, error) {
	var j activationJournal
	err := transport.ReadJSON(a.PendingPath(), &j)
	if err != nil {
		return j, err
	}
	if j.Version != 1 || !transport.ApplicationPattern.MatchString(j.Application) || !transport.SafeComponent(j.Environment, 80) ||
		!transport.LowercaseDigest(j.Policy) || !validInstallManifest(j.Task) ||
		j.Previous != nil && (!validInstallManifest(*j.Previous) || j.Previous.TaskID == j.Task.TaskID) ||
		j.Phase != "prepared" && j.Phase != "installed" && j.Phase != "restoring" ||
		j.Phase == "restoring" && (j.Failure.Status != "failed" && j.Failure.Status != "cancelled" || j.Failure.Message == "") {
		return j, errors.New("未完成的服务激活记录无效")
	}
	return j, nil
}

func (a *Manager) clearPending() error {
	if err := os.Remove(a.PendingPath()); err != nil {
		return err
	}
	return transport.SyncDirectory(a.Opts.Root)
}

func ActivationReceiptPath(env, task string, create bool) (string, error) {
	dir := filepath.Join(env, activationOutcomesName)
	if create {
		if _, err := transport.ManagedDirectory(env, activationOutcomesName); err != nil {
			return "", err
		}
	} else {
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return "", errors.New("服务激活回执目录无效")
		}
	}
	return filepath.Join(dir, task+".json"), nil
}

func readActivationReceipt(env string, task Manifest) (ActivationReceipt, error) {
	var receipt ActivationReceipt
	path, err := ActivationReceiptPath(env, task.TaskID, false)
	if err != nil {
		return receipt, err
	}
	if err := transport.ReadJSON(path, &receipt); err != nil {
		return receipt, err
	}
	if receipt.Task != task || !transport.LowercaseDigest(receipt.Policy) || receipt.CompletedAt.IsZero() || receipt.Result.Message == "" ||
		receipt.Result.Status != "succeeded" && receipt.Result.Status != "failed" && receipt.Result.Status != "cancelled" {
		return receipt, errors.New("服务激活回执与当前任务不匹配")
	}
	return receipt, nil
}

func (a *Manager) finishActivation(env string, j activationJournal, result ActivationResult) error {
	path, err := ActivationReceiptPath(env, j.Task.TaskID, true)
	if err != nil {
		return err
	}
	receipt := ActivationReceipt{Task: j.Task, Policy: j.Policy, Result: result, CompletedAt: time.Now().UTC()}
	if j.Previous != nil {
		receipt.PreviousTaskID = j.Previous.TaskID
	}
	if err := transport.WriteJSON(path, receipt); err != nil {
		return err
	}
	return a.clearPending()
}

func (a *Manager) ReflectActivation(ctx context.Context, w *transport.Work, current bool) bool {
	env, _, err := a.Locations(w)
	if err != nil {
		a.Terminal(ctx, w, "failed", 0, "本地安装状态无法验证")
		return true
	}
	receipt, err := readActivationReceipt(env, workManifest(w))
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil || receipt.Result.Status == "succeeded" && !current {
		a.Terminal(ctx, w, "failed", 0, "服务激活回执无法与当前安装核对")
		return true
	}
	progress := 90
	if receipt.Result.Status == "succeeded" {
		progress = 100
	}
	a.Terminal(ctx, w, receipt.Result.Status, progress, receipt.Result.Message)
	return true
}

func (a *Manager) PrepareActivation(ctx context.Context, policy ServicePolicy, w *transport.Work) (activationJournal, error) {
	j := activationJournal{Version: 1, Application: w.Application, Environment: w.Environment, Policy: PolicyHash(policy), Task: workManifest(w), Phase: "prepared"}
	env, versions, err := a.Locations(w)
	if err != nil {
		return j, err
	}
	key, err := CurrentInstallKey(env)
	if err != nil {
		return j, err
	}
	if key != "" {
		path := filepath.Join(versions, key)
		previous, err := versionManifest(path)
		if err != nil || verifyVersionFiles(path, previous) != nil {
			return j, errors.New("先前安装版本无法核验，文件与服务均未切换")
		}
		j.Previous = &previous
	}
	state, err := a.Units.state(ctx, policy.Unit)
	if err != nil {
		return j, err
	}
	if j.Previous == nil && state != "inactive" && state != "failed" {
		return j, errors.New("服务正在运行且没有受控的先前版本，已拒绝首次接管")
	}
	if ctx.Err() != nil {
		return j, errActivationInterrupted
	}
	return j, transport.WriteJSON(a.PendingPath(), j)
}

func activationFailure(err error) ActivationResult {
	reason := activationInterrupted
	if errors.Is(err, errActivationCancelled) {
		return ActivationResult{"cancelled", activationCancelled}
	}
	if errors.Is(err, errServiceRestart) || errors.Is(err, errServiceHealth) {
		reason = err.Error()
	}
	return ActivationResult{"failed", reason}
}

func (a *Manager) ActivateService(ctx context.Context, deadline time.Time, w *transport.Work, staged string, policy ServicePolicy) ActivationResult {
	activation, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	j, err := a.PrepareActivation(activation, policy, w)
	if err != nil {
		return ActivationResult{"failed", "服务激活预检未通过：" + safePreparationMessage(err)}
	}
	env, versions, err := a.Locations(w)
	if err != nil {
		return ActivationResult{"failed", ActivationUnconfirmed}
	}
	if err := a.activationCheckpoint(activation, w, 90, "服务与先前版本已核对，等待文件切换"); err != nil {
		return a.compensate(ctx, policy, env, versions, j, activationFailure(err))
	}
	if err := a.Install(activation, w, staged); err != nil {
		return a.compensate(ctx, policy, env, versions, j, ActivationResult{"failed", "文件切换未确认"})
	}
	j.Phase = "installed"
	if err := transport.WriteJSON(a.PendingPath(), j); err != nil {
		return a.compensate(ctx, policy, env, versions, j, ActivationResult{"failed", "无法登记已切换文件"})
	}
	if err := a.runServiceActivation(activation, w, policy); err != nil {
		return a.compensate(ctx, policy, env, versions, j, activationFailure(err))
	}
	result := ActivationResult{"succeeded", "制品和配置已安装，服务已重启并通过业务健康检查"}
	if err := a.finishActivation(env, j, result); err != nil {
		// Do not accept a confirmed result until its durable receipt is readable.
		return ActivationResult{}
	}
	return result
}

func safePreparationMessage(err error) string {
	switch err.Error() {
	case "先前安装版本无法核验，文件与服务均未切换", "所配置的本地服务单元不可用", "读取本地服务状态失败", "服务正在运行且没有受控的先前版本，已拒绝首次接管":
		return err.Error()
	default:
		return "代理无法安全建立激活记录"
	}
}

func (a *Manager) activationCheckpoint(ctx context.Context, w *transport.Work, progress int, message string) error {
	result, err := a.Report(ctx, w, "running", progress, message)
	if err != nil || ctx.Err() != nil {
		return errActivationInterrupted
	}
	if result.Cancel {
		return errActivationCancelled
	}
	if result.LeaseSeconds <= 1 {
		return errActivationInterrupted
	}
	return nil
}

func (a *Manager) runServiceActivation(ctx context.Context, w *transport.Work, policy ServicePolicy) error {
	if err := a.activationCheckpoint(ctx, w, 92, "文件已切换，正在启动固定服务"); err != nil {
		return err
	}
	active, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		interval := a.ActivationHeartbeat
		if interval <= 0 {
			interval = 3 * time.Second
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-active.Done():
				return
			case <-ticker.C:
				if err := a.activationCheckpoint(active, w, 95, "正在验证本地服务与业务健康"); err != nil {
					stop(err)
					return
				}
			}
		}
	}()
	localErr := a.RestartAndCheck(active, policy)
	cause := context.Cause(active)
	stop(nil)
	<-stopped
	if cause != nil {
		return cause
	}
	if localErr != nil {
		return localErr
	}
	return a.activationCheckpoint(ctx, w, 98, "服务运行且健康检查通过，正在登记激活回执")
}

func (a *Manager) compensate(ctx context.Context, policy ServicePolicy, env, versions string, j activationJournal, result ActivationResult) ActivationResult {
	current, err := CurrentInstallKey(env)
	if err != nil {
		return ActivationResult{"failed", result.Message + "；" + ActivationUnconfirmed}
	}
	previous := ""
	if j.Previous != nil {
		previous = j.Previous.TaskID
	}
	if current != j.Task.TaskID && current != previous {
		return ActivationResult{"failed", result.Message + "；当前指针已改变，节点暂停继续派工"}
	}
	if j.Phase == "prepared" && current == previous {
		result.Message += "；未切换文件或服务"
	} else {
		j.Phase, j.Failure = "restoring", result
		if err := transport.WriteJSON(a.PendingPath(), j); err != nil {
			return ActivationResult{"failed", result.Message + "；" + ActivationUnconfirmed}
		}
		budget := policy.restartTimeout() + policy.healthTimeout() + 10*time.Second
		rollback, done := context.WithTimeout(context.WithoutCancel(ctx), budget)
		err := a.restoreActivation(rollback, policy, env, versions, j.Previous)
		done()
		if err != nil {
			return ActivationResult{"failed", result.Message + "；" + ActivationUnconfirmed}
		}
		if j.Previous == nil {
			result.Message += "；首次安装无先前版本，已移除当前指针并确认服务停止"
		} else {
			result.Message += "；已还原先前版本，服务重启和业务健康检查均通过"
		}
	}
	if err := a.finishActivation(env, j, result); err != nil {
		return ActivationResult{}
	}
	return result
}

func (a *Manager) restoreActivation(ctx context.Context, policy ServicePolicy, env, versions string, previous *Manifest) error {
	if previous != nil {
		path := filepath.Join(versions, previous.TaskID)
		if err := verifyKnownVersion(path, *previous); err != nil {
			return errors.New("无法核对先前版本内容")
		}
		if err := SwitchCurrent(ctx, env, previous.TaskID); err != nil {
			return err
		}
		return a.RestartAndCheck(ctx, policy)
	}
	stopping, cancel := context.WithTimeout(ctx, policy.restartTimeout())
	err := a.Units.stop(stopping, policy.Unit)
	cancel()
	if err != nil {
		return err
	}
	if state, err := a.Units.state(ctx, policy.Unit); err != nil || state != "inactive" {
		return errors.New("未确认首次安装的候选服务已停止")
	}
	return SwitchCurrent(ctx, env, "")
}

func (a *Manager) RecoverActivation(ctx context.Context) error {
	j, err := a.ReadPending()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	policy, ok := a.Policies()[ServiceKey{j.Application, j.Environment}]
	if !ok || j.Policy != PolicyHash(policy) {
		return errors.New("恢复激活前须提供原本地服务策略")
	}
	env, versions, err := a.Locations(&transport.Work{Application: j.Application, Environment: j.Environment})
	if err != nil {
		return err
	}
	if receipt, err := readActivationReceipt(env, j.Task); err == nil {
		if receipt.Policy != j.Policy {
			return errors.New("激活回执策略与未完成记录不一致")
		}
		if receipt.Result.Status == "succeeded" {
			key, err := CurrentInstallKey(env)
			if err != nil || key != j.Task.TaskID || verifyKnownVersion(filepath.Join(versions, key), j.Task) != nil {
				return errors.New("激活回执无法与当前安装核对")
			}
		}
		if err := transport.SyncDirectory(filepath.Join(env, activationOutcomesName)); err != nil {
			return err
		}
		return a.clearPending()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	result := j.Failure
	if j.Phase != "restoring" {
		result = ActivationResult{"failed", activationRecovered}
	}
	a.compensate(ctx, policy, env, versions, j, result)
	if _, err := os.Lstat(a.PendingPath()); !errors.Is(err, fs.ErrNotExist) {
		return errors.New(ActivationUnconfirmed)
	}
	return nil
}
