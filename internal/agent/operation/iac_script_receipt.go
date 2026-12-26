package operation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	IACScriptReceiptDir  = ".hiops-iac-script-receipt"
	IACScriptReceiptName = "pending.json"
	iacScriptReceiptMax  = 512 << 10
)

var errIACScriptReceiptPrivate = errors.New("节点 IaC 回执目录或文件不是专用私有存储")
var ErrIACScriptReceiptBinding = errors.New("节点 IaC 回执属于另一安装或登记身份")

// Run holds the installation flock for the lifetime of this single slot.
// A saved result is the only restart record. Recovery never executes scripts.
type pendingIACScriptReceipt struct {
	Version  int                        `json:"version"`
	Binding  string                     `json:"binding"`
	Target   string                     `json:"target"`
	Lease    string                     `json:"lease"`
	Deadline time.Time                  `json:"deadline"`
	Names    []string                   `json:"names,omitempty"`
	Result   agentproto.OperationResult `json:"result"`
}

func (a *Runner) iacScriptReceiptBinding() string {
	token := sha256.Sum256([]byte(a.Opts.Token))
	bound := sha256.Sum256([]byte(strings.Join([]string{"iac-script-receipt-v1", a.Opts.Root, a.Base, a.Opts.NodeID, hex.EncodeToString(token[:])}, "\x00")))
	return hex.EncodeToString(bound[:])
}

func validIACScriptReceiptLease(lease string, deadline time.Time) bool {
	return transport.LowercaseDigest(lease) && !deadline.IsZero() && !deadline.After(time.Now().Add(7*24*time.Hour+time.Minute))
}

func (a *Runner) iacScriptReceiptDirectory(create bool) (string, error) {
	return a.privateAgentWorkDirectory(IACScriptReceiptDir, create)
}

func (a *Runner) privateAgentWorkDirectory(name string, create bool) (string, error) {
	if !filepath.IsAbs(a.Opts.Root) {
		return "", errIACScriptReceiptPrivate
	}
	dir := filepath.Join(a.Opts.Root, name)
	if create {
		if err := os.Mkdir(dir, 0700); err == nil {
			if err := transport.SyncDirectory(a.Opts.Root); err != nil {
				return "", errIACScriptReceiptPrivate
			}
		} else if !errors.Is(err, os.ErrExist) {
			return "", errIACScriptReceiptPrivate
		}
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", os.ErrNotExist
	}
	if err != nil || !info.IsDir() || !iacScriptReceiptOwned(info, 0700) {
		return "", errIACScriptReceiptPrivate
	}
	return dir, nil
}

func iacScriptReceiptOwned(info os.FileInfo, mode os.FileMode) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm() == mode
}

func loadIACScriptReceipt(dir string) (*pendingIACScriptReceipt, error) {
	path := filepath.Join(dir, IACScriptReceiptName)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || !iacScriptReceiptOwned(info, 0600) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errIACScriptReceiptPrivate
	}
	raw, err := transport.ReadManagedFile(path, iacScriptReceiptMax)
	var receipt pendingIACScriptReceipt
	if err != nil || len(raw) > iacScriptReceiptMax || json.Unmarshal(raw, &receipt) != nil || receipt.Version != 1 || !transport.LowercaseDigest(receipt.Binding) ||
		!transport.SafeComponent(receipt.Target, 128) || !validIACScriptReceiptLease(receipt.Lease, receipt.Deadline) ||
		receipt.Result.IACScript == nil || !receipt.Result.IACScript.ValidFor(receipt.Result.IACScript.Digest, receipt.Result.IACScript.User, receipt.Names, receipt.Result.Success) {
		return nil, errors.New("节点 IaC 待确认回执格式无效")
	}
	return &receipt, nil
}

func (a *Runner) IACScriptReceiptAvailable() bool {
	dir, err := a.iacScriptReceiptDirectory(true)
	if err != nil {
		return false
	}
	receipt, err := loadIACScriptReceipt(dir)
	return err == nil && receipt == nil
}

func (a *Runner) SaveIACScriptReceipt(w *agentproto.OperationWork, result agentproto.OperationResult) error {
	dir, err := a.iacScriptReceiptDirectory(false)
	if err != nil {
		return errIACScriptReceiptPrivate
	}
	if existing, err := loadIACScriptReceipt(dir); err != nil || existing != nil {
		return errors.New("节点仍有未确认的 IaC 脚本回执")
	}
	// Temporary files from an interrupted atomic write have no committed
	// receipt. Remove them before allocating the single next pending record.
	files, err := os.ReadDir(dir)
	if err != nil {
		return errIACScriptReceiptPrivate
	}
	for _, item := range files {
		if strings.HasPrefix(item.Name(), ".activation-write-") && item.Type().IsRegular() {
			if err := os.Remove(filepath.Join(dir, item.Name())); err != nil {
				return errIACScriptReceiptPrivate
			}
		}
	}
	receipt := pendingIACScriptReceipt{Version: 1, Binding: a.iacScriptReceiptBinding(), Target: w.ID, Lease: w.Lease,
		Deadline: w.IACScript.Deadline.UTC(), Names: w.IACScript.Outputs, Result: result}
	if err := transport.WriteJSON(filepath.Join(dir, IACScriptReceiptName), receipt); err != nil {
		return errors.New("无法持久保存节点 IaC 脚本回执")
	}
	return nil
}

func removeIACScriptReceipt(dir string) error {
	if err := os.Remove(filepath.Join(dir, IACScriptReceiptName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errIACScriptReceiptPrivate
	}
	if err := transport.SyncDirectory(dir); err != nil {
		return errIACScriptReceiptPrivate
	}
	return nil
}

func (a *Runner) ReplayIACScriptReceipt(ctx context.Context) error {
	dir, err := a.iacScriptReceiptDirectory(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	receipt, err := loadIACScriptReceipt(dir)
	if err != nil || receipt == nil {
		return err
	}
	if !time.Now().Before(receipt.Deadline) {
		return removeIACScriptReceipt(dir)
	}
	if receipt.Binding != a.iacScriptReceiptBinding() {
		return ErrIACScriptReceiptBinding
	}
	if err := transport.SyncDirectory(dir); err != nil {
		return errIACScriptReceiptPrivate
	}
	if err := transport.SyncDirectory(a.Opts.Root); err != nil {
		return errIACScriptReceiptPrivate
	}
	body, err := json.Marshal(receipt.Result)
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, min(2*time.Second, time.Until(receipt.Deadline)))
	defer cancel()
	response, err := a.Request(call, http.MethodPost, agentproto.OperationPrefix+receipt.Target+"/result", receipt.Lease, bytes.NewReader(body))
	if err != nil {
		var status *transport.ResponseError
		if errors.As(err, &status) && status.Code == http.StatusConflict {
			// 409 is the existing endpoint's final state: this lease ended or
			// its terminal result differs. A matching duplicate returns 200.
			return removeIACScriptReceipt(dir)
		}
		return err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, iacScriptReceiptMax+1))
	var confirmed agentproto.OperationResult
	if err != nil || len(raw) > iacScriptReceiptMax || json.Unmarshal(raw, &confirmed) != nil || !receipt.Result.Equal(confirmed) {
		return errors.New("节点 IaC 脚本回执尚未收到一致确认")
	}
	return removeIACScriptReceipt(dir)
}
