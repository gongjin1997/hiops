package nodeagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
const activationUnconfirmed = "先前安装恢复尚未确认，节点暂停继续派工"

var errActivationCancelled = errors.New(activationCancelled)
var errActivationInterrupted = errors.New(activationInterrupted)

type activationResult struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

type activationJournal struct {
	Version     int              `json:"version"`
	Application string           `json:"application"`
	Environment string           `json:"environment"`
	Policy      string           `json:"policySha256"`
	Task        manifest         `json:"task"`
	Previous    *manifest        `json:"previous,omitempty"`
	Phase       string           `json:"phase"`
	Failure     activationResult `json:"failure,omitempty"`
}

type activationReceipt struct {
	Task           manifest         `json:"task"`
	PreviousTaskID string           `json:"previousTaskId,omitempty"`
	Policy         string           `json:"policySha256"`
	Result         activationResult `json:"result"`
	CompletedAt    time.Time        `json:"completedAt"`
}

func policyHash(p servicePolicy) string {
	raw, _ := json.Marshal(p)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func readActivationJSON(path string, into any) error {
	raw, err := readManagedFile(path, 8<<10)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

func writeActivationJSON(path string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".activation-write-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(raw)
	if err == nil {
		err = temp.Sync()
	}
	closed := temp.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func (a *agent) pendingPath() string { return filepath.Join(a.opts.Root, pendingActivationName) }

func (a *agent) readPending() (activationJournal, error) {
	var j activationJournal
	err := readActivationJSON(a.pendingPath(), &j)
	if err != nil {
		return j, err
	}
	if j.Version != 1 || !applicationPattern.MatchString(j.Application) || !safeComponent(j.Environment, 80) ||
		!lowercaseDigest(j.Policy) || !validInstallManifest(j.Task) ||
		j.Previous != nil && (!validInstallManifest(*j.Previous) || j.Previous.TaskID == j.Task.TaskID) ||
		j.Phase != "prepared" && j.Phase != "installed" && j.Phase != "restoring" ||
		j.Phase == "restoring" && (j.Failure.Status != "failed" && j.Failure.Status != "cancelled" || j.Failure.Message == "") {
		return j, errors.New("未完成的服务激活记录无效")
	}
	return j, nil
}

func (a *agent) clearPending() error {
	if err := os.Remove(a.pendingPath()); err != nil {
		return err
	}
	return syncDirectory(a.opts.Root)
}

func activationReceiptPath(env, task string, create bool) (string, error) {
	dir := filepath.Join(env, activationOutcomesName)
	if create {
		if _, err := managedDirectory(env, activationOutcomesName); err != nil {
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

func readActivationReceipt(env string, task manifest) (activationReceipt, error) {
	var receipt activationReceipt
	path, err := activationReceiptPath(env, task.TaskID, false)
	if err != nil {
		return receipt, err
	}
	if err := readActivationJSON(path, &receipt); err != nil {
		return receipt, err
	}
	if receipt.Task != task || !lowercaseDigest(receipt.Policy) || receipt.CompletedAt.IsZero() || receipt.Result.Message == "" ||
		receipt.Result.Status != "succeeded" && receipt.Result.Status != "failed" && receipt.Result.Status != "cancelled" {
		return receipt, errors.New("服务激活回执与当前任务不匹配")
	}
	return receipt, nil
}

func (a *agent) finishActivation(env string, j activationJournal, result activationResult) error {
	path, err := activationReceiptPath(env, j.Task.TaskID, true)
	if err != nil {
		return err
	}
	receipt := activationReceipt{Task: j.Task, Policy: j.Policy, Result: result, CompletedAt: time.Now().UTC()}
	if j.Previous != nil {
		receipt.PreviousTaskID = j.Previous.TaskID
	}
	if err := writeActivationJSON(path, receipt); err != nil {
		return err
	}
	return a.clearPending()
}

func (a *agent) reflectActivation(ctx context.Context, w *work, current bool) bool {
	env, _, err := a.locations(w)
	if err != nil {
		a.terminal(ctx, w, "failed", 0, "本地安装状态无法验证")
		return true
	}
	receipt, err := readActivationReceipt(env, workManifest(w))
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil || receipt.Result.Status == "succeeded" && !current {
		a.terminal(ctx, w, "failed", 0, "服务激活回执无法与当前安装核对")
		return true
	}
	progress := 90
	if receipt.Result.Status == "succeeded" {
		progress = 100
	}
	a.terminal(ctx, w, receipt.Result.Status, progress, receipt.Result.Message)
	return true
}

func (a *agent) prepareActivation(ctx context.Context, policy servicePolicy, w *work) (activationJournal, error) {
	j := activationJournal{Version: 1, Application: w.Application, Environment: w.Environment, Policy: policyHash(policy), Task: workManifest(w), Phase: "prepared"}
	env, versions, err := a.locations(w)
	if err != nil {
		return j, err
	}
	key, err := currentInstallKey(env)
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
	state, err := a.units.state(ctx, policy.Unit)
	if err != nil {
		return j, err
	}
	if j.Previous == nil && state != "inactive" && state != "failed" {
		return j, errors.New("服务正在运行且没有受控的先前版本，已拒绝首次接管")
	}
	if ctx.Err() != nil {
		return j, errActivationInterrupted
	}
	return j, writeActivationJSON(a.pendingPath(), j)
}

func activationFailure(err error) activationResult {
	reason := activationInterrupted
	if errors.Is(err, errActivationCancelled) {
		return activationResult{"cancelled", activationCancelled}
	}
	if errors.Is(err, errServiceRestart) || errors.Is(err, errServiceHealth) {
		reason = err.Error()
	}
	return activationResult{"failed", reason}
}

func (a *agent) activateService(ctx context.Context, deadline time.Time, w *work, staged string, policy servicePolicy) activationResult {
	activation, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	j, err := a.prepareActivation(activation, policy, w)
	if err != nil {
		return activationResult{"failed", "服务激活预检未通过：" + safePreparationMessage(err)}
	}
	env, versions, err := a.locations(w)
	if err != nil {
		return activationResult{"failed", activationUnconfirmed}
	}
	if err := a.activationCheckpoint(activation, w, 90, "服务与先前版本已核对，等待文件切换"); err != nil {
		return a.compensate(ctx, policy, env, versions, j, activationFailure(err))
	}
	if err := a.install(activation, w, staged); err != nil {
		return a.compensate(ctx, policy, env, versions, j, activationResult{"failed", "文件切换未确认"})
	}
	j.Phase = "installed"
	if err := writeActivationJSON(a.pendingPath(), j); err != nil {
		return a.compensate(ctx, policy, env, versions, j, activationResult{"failed", "无法登记已切换文件"})
	}
	if err := a.runServiceActivation(activation, w, policy); err != nil {
		return a.compensate(ctx, policy, env, versions, j, activationFailure(err))
	}
	result := activationResult{"succeeded", "制品和配置已安装，服务已重启并通过业务健康检查"}
	if err := a.finishActivation(env, j, result); err != nil {
		// Do not accept a confirmed result until its durable receipt is readable.
		return activationResult{}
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

func (a *agent) activationCheckpoint(ctx context.Context, w *work, progress int, message string) error {
	result, err := a.report(ctx, w, "running", progress, message)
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

func (a *agent) runServiceActivation(ctx context.Context, w *work, policy servicePolicy) error {
	if err := a.activationCheckpoint(ctx, w, 92, "文件已切换，正在启动固定服务"); err != nil {
		return err
	}
	active, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		interval := a.activationHeartbeat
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
	localErr := a.restartAndCheck(active, policy)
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

func (a *agent) compensate(ctx context.Context, policy servicePolicy, env, versions string, j activationJournal, result activationResult) activationResult {
	current, err := currentInstallKey(env)
	if err != nil {
		return activationResult{"failed", result.Message + "；" + activationUnconfirmed}
	}
	previous := ""
	if j.Previous != nil {
		previous = j.Previous.TaskID
	}
	if current != j.Task.TaskID && current != previous {
		return activationResult{"failed", result.Message + "；当前指针已改变，节点暂停继续派工"}
	}
	if j.Phase == "prepared" && current == previous {
		result.Message += "；未切换文件或服务"
	} else {
		j.Phase, j.Failure = "restoring", result
		if err := writeActivationJSON(a.pendingPath(), j); err != nil {
			return activationResult{"failed", result.Message + "；" + activationUnconfirmed}
		}
		budget := policy.restartTimeout() + policy.healthTimeout() + 10*time.Second
		rollback, done := context.WithTimeout(context.WithoutCancel(ctx), budget)
		err := a.restoreActivation(rollback, policy, env, versions, j.Previous)
		done()
		if err != nil {
			return activationResult{"failed", result.Message + "；" + activationUnconfirmed}
		}
		if j.Previous == nil {
			result.Message += "；首次安装无先前版本，已移除当前指针并确认服务停止"
		} else {
			result.Message += "；已还原先前版本，服务重启和业务健康检查均通过"
		}
	}
	if err := a.finishActivation(env, j, result); err != nil {
		return activationResult{}
	}
	return result
}

func (a *agent) restoreActivation(ctx context.Context, policy servicePolicy, env, versions string, previous *manifest) error {
	if previous != nil {
		path := filepath.Join(versions, previous.TaskID)
		if err := verifyKnownVersion(path, *previous); err != nil {
			return errors.New("无法核对先前版本内容")
		}
		if err := switchCurrent(ctx, env, previous.TaskID); err != nil {
			return err
		}
		return a.restartAndCheck(ctx, policy)
	}
	stopping, cancel := context.WithTimeout(ctx, policy.restartTimeout())
	err := a.units.stop(stopping, policy.Unit)
	cancel()
	if err != nil {
		return err
	}
	if state, err := a.units.state(ctx, policy.Unit); err != nil || state != "inactive" {
		return errors.New("未确认首次安装的候选服务已停止")
	}
	return switchCurrent(ctx, env, "")
}

func (a *agent) recoverActivation(ctx context.Context) error {
	j, err := a.readPending()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	policy, ok := a.services[serviceKey{j.Application, j.Environment}]
	if !ok || j.Policy != policyHash(policy) {
		return errors.New("恢复激活前须提供原本地服务策略")
	}
	env, versions, err := a.locations(&work{Application: j.Application, Environment: j.Environment})
	if err != nil {
		return err
	}
	if receipt, err := readActivationReceipt(env, j.Task); err == nil {
		if receipt.Policy != j.Policy {
			return errors.New("激活回执策略与未完成记录不一致")
		}
		if receipt.Result.Status == "succeeded" {
			key, err := currentInstallKey(env)
			if err != nil || key != j.Task.TaskID || verifyKnownVersion(filepath.Join(versions, key), j.Task) != nil {
				return errors.New("激活回执无法与当前安装核对")
			}
		}
		if err := syncDirectory(filepath.Join(env, activationOutcomesName)); err != nil {
			return err
		}
		return a.clearPending()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	result := j.Failure
	if j.Phase != "restoring" {
		result = activationResult{"failed", activationRecovered}
	}
	a.compensate(ctx, policy, env, versions, j, result)
	if _, err := os.Lstat(a.pendingPath()); !errors.Is(err, fs.ErrNotExist) {
		return errors.New(activationUnconfirmed)
	}
	return nil
}
