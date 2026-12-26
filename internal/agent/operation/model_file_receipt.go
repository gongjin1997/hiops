package operation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	ModelFileDirectory = ".hiops-model-file"
	modelFileRecord    = "pending.json"
	modelFileMaxRecord = 16 << 10
)

var errModelFileRetry = errors.New("节点模型文件传输暂缓")

type PendingModelFile struct {
	Binding  string                      `json:"binding"`
	Work     agentproto.OperationWork    `json:"work"`
	Prepared bool                        `json:"prepared,omitempty"`
	Result   *agentproto.OperationResult `json:"result,omitempty"`
}

func validModelFileWork(w *agentproto.OperationWork) bool {
	return w.ModelFile != nil && validIACScriptReceiptLease(w.Lease, w.ModelFile.Deadline) &&
		transport.SafeComponent(w.ID, 128) && transport.SafeComponent(w.Application, 128) && transport.SafeComponent(w.Environment, 128) &&
		w.Kind == "sendfile" && agentproto.ValidOperationPath(w.Path) && transport.LowercaseDigest(w.SHA256) && w.Size >= 0 && w.Size <= (1<<30)-1 &&
		w.Mode <= 0777 && w.User != "" && w.Group == "" && w.OwnerPrimaryGroup && !w.Backup &&
		w.IACScript == nil && w.StackStatus == nil && w.ScriptDigest == "" && w.ScriptType == "" && w.Check == "" && len(w.Parameters) == 0
}

func (a *Runner) modelFileBinding() string {
	sum := sha256.Sum256([]byte("model-file-v1\x00" + a.iacScriptReceiptBinding()))
	return hex.EncodeToString(sum[:])
}

func (a *Runner) HasPendingModelFile() bool {
	_, err := os.Lstat(filepath.Join(a.Opts.Root, ModelFileDirectory, modelFileRecord))
	return err == nil
}

func (a *Runner) LoadPendingModelFile(dir string) (*PendingModelFile, error) {
	path := filepath.Join(dir, modelFileRecord)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || !iacScriptReceiptOwned(info, 0600) || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errIACScriptReceiptPrivate
	}
	raw, err := transport.ReadManagedFile(path, modelFileMaxRecord)
	var record PendingModelFile
	if err != nil || len(raw) > modelFileMaxRecord || json.Unmarshal(raw, &record) != nil || !validModelFileWork(&record.Work) ||
		!transport.LowercaseDigest(record.Binding) || record.Result != nil &&
		(record.Result.IACScript != nil || record.Result.StackStatus != nil || record.Result.Success &&
			(!record.Prepared || !record.Result.Equal(ModelFileSuccess(&record.Work)))) {
		return nil, errors.New("节点模型文件待确认记录格式无效")
	}
	return &record, nil
}

func (a *Runner) resumeModelFile(ctx context.Context) (bool, error) {
	dir, err := a.privateAgentWorkDirectory(ModelFileDirectory, true)
	if err != nil {
		// Old BASIC operations keep working on installations without this slot.
		return false, nil
	}
	record, err := a.LoadPendingModelFile(dir)
	if err != nil || record == nil {
		return err == nil, nil
	}
	// A replacement credential cannot recover the old lease or its result.
	if record.Binding != a.modelFileBinding() || !time.Now().Before(record.Work.ModelFile.Deadline) {
		return false, removePendingModelFile(dir)
	}
	return false, a.continueModelFile(ctx, dir, record)
}

func (a *Runner) acceptModelFile(ctx context.Context, w *agentproto.OperationWork) error {
	dir, err := a.privateAgentWorkDirectory(ModelFileDirectory, false)
	if err != nil {
		return err
	}
	if existing, err := a.LoadPendingModelFile(dir); err != nil || existing != nil {
		return errors.New("节点仍有未确认的模型文件租约")
	}
	items, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, item := range items {
		if strings.HasPrefix(item.Name(), ".activation-write-") && item.Type().IsRegular() {
			if err := os.Remove(filepath.Join(dir, item.Name())); err != nil {
				return err
			}
		}
	}
	record := &PendingModelFile{Binding: a.modelFileBinding(), Work: *w}
	if err := SavePendingModelFile(dir, record); err != nil {
		return err
	}
	return a.continueModelFile(ctx, dir, record)
}

func SavePendingModelFile(dir string, record *PendingModelFile) error {
	if err := transport.WriteJSON(filepath.Join(dir, modelFileRecord), record); err != nil {
		return errors.New("无法保存节点模型文件租约或回执")
	}
	return nil
}

func removePendingModelFile(dir string) error {
	if err := os.Remove(filepath.Join(dir, modelFileRecord)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errIACScriptReceiptPrivate
	}
	if err := transport.SyncDirectory(dir); err != nil {
		return errIACScriptReceiptPrivate
	}
	return nil
}

func ModelFileSuccess(w *agentproto.OperationWork) agentproto.OperationResult {
	return agentproto.OperationResult{Success: true, Message: w.Path, SHA256: w.SHA256, FileMode: fmt.Sprintf("%04o", w.Mode),
		FileUser: w.User, OwnerPrimaryGroup: true}
}

func (a *Runner) continueModelFile(ctx context.Context, dir string, record *PendingModelFile) error {
	w := &record.Work
	run, cancel := context.WithDeadline(ctx, w.ModelFile.Deadline)
	defer cancel()
	if record.Result == nil {
		out := ModelFileSuccess(w)
		err := a.installModelFile(run, dir, record)
		if errors.Is(err, errModelFileRetry) || run.Err() != nil {
			return nil
		}
		if err != nil {
			out = agentproto.OperationResult{Message: "节点未完成登记的模型文件分发"}
			var rejected basicFileError
			if errors.As(deliveryError(err), &rejected) {
				out.Message = rejected.Error()
			}
		}
		record.Result = &out
		if err := SavePendingModelFile(dir, record); err != nil {
			return err
		}
	}
	body, err := json.Marshal(record.Result)
	if err != nil {
		return err
	}
	call, done := context.WithTimeout(run, 8*time.Second)
	defer done()
	response, err := a.Request(call, http.MethodPost, agentproto.OperationPrefix+w.ID+"/result", w.Lease, bytes.NewReader(body))
	if err != nil {
		var response *transport.ResponseError
		if errors.As(err, &response) && !response.Temporary() {
			return removePendingModelFile(dir)
		}
		return nil
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, modelFileMaxRecord+1))
	var confirmed agentproto.OperationResult
	if err != nil || len(raw) > modelFileMaxRecord || json.Unmarshal(raw, &confirmed) != nil || !record.Result.Equal(confirmed) {
		return errors.New("节点模型文件回执尚未收到一致确认")
	}
	return removePendingModelFile(dir)
}

func (a *Runner) installModelFile(ctx context.Context, dir string, record *PendingModelFile) error {
	w := &record.Work
	root, name, err := a.basicExchange(w)
	if err != nil {
		return err
	}
	defer root.Close()
	if record.Prepared && matchesInstalledModelFile(root, name, w) {
		directory, err := root.Open(filepath.Dir(name))
		if err != nil {
			return err
		}
		defer directory.Close()
		return directory.Sync()
	}
	return a.receiveBasicFile(ctx, root, name, w, func() error {
		record.Prepared = true
		if err := SavePendingModelFile(dir, record); err != nil {
			return errModelFileRetry
		}
		return nil
	})
}

func matchesInstalledModelFile(root *os.Root, name string, w *agentproto.OperationWork) bool {
	entry, err := root.Lstat(name)
	if err != nil || !entry.Mode().IsRegular() || entry.Mode().Perm() != os.FileMode(w.Mode) || entry.Size() != w.Size {
		return false
	}
	uid, _, err := fileOwnership(w.User, "")
	if err != nil {
		return false
	}
	account, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return false
	}
	gid, err := strconv.Atoi(account.Gid)
	identity, ok := entry.Sys().(*syscall.Stat_t)
	if err != nil || !ok || int(identity.Uid) != uid || int(identity.Gid) != gid {
		return false
	}
	f, err := root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(entry, info) {
		return false
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, w.Size+1))
	current, statErr := root.Lstat(name)
	return err == nil && statErr == nil && os.SameFile(entry, current) &&
		current.ModTime().Equal(entry.ModTime()) && n == w.Size && hex.EncodeToString(hash.Sum(nil)) == w.SHA256
}
