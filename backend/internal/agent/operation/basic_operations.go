package operation

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func (a *Runner) ServeBasicOperation(ctx context.Context) error {
	claim, cancel := context.WithTimeout(ctx, 8*time.Second)
	headers := CollectionHeaders()
	if a.HasSignedScriptCache() {
		headers.Set(agentproto.ScriptRegistryHeader, agentproto.ScriptRegistryVersion)
	}
	resp, e := a.RequestHeaders(claim, "POST", agentproto.OperationPrefix+"claim", "", nil, headers)
	if e != nil {
		cancel()
		return e
	}
	w, e := DecodeBasicOperationClaim(io.LimitReader(resp.Body, 32<<10))
	resp.Body.Close()
	cancel()
	if e != nil || w == nil {
		return e
	}
	streaming := w.Kind == "sendfile" && w.Timeout == 0
	if !transport.SafeComponent(w.ID, 128) || len(w.Lease) != 64 || (!streaming && w.Timeout < 1) || w.Timeout > agentproto.MaxOperationTimeoutSeconds {
		return errors.New("节点作业格式无效")
	}
	var run context.Context
	var stop context.CancelFunc
	var renew *time.Timer
	headers = nil
	timeout := time.Duration(w.Timeout) * time.Second
	if w.Kind == agentproto.CollectionKind || streaming {
		run, stop = context.WithCancel(ctx)
		if streaming {
			timeout = time.Duration(agentproto.TransferLeaseSeconds-30) * time.Second
		} else {
			headers = collectionHeaders(w.User)
		}
		renew = time.AfterFunc(timeout, stop)
		defer renew.Stop()
	} else {
		run, stop = context.WithTimeout(ctx, timeout)
	}
	defer stop()
	var canceledByServer atomic.Bool
	var hbDone chan struct{}
	if a.Base != "" && a.HTTP != nil {
		hbDone = make(chan struct{})
		go func() {
			defer close(hbDone)
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-run.Done():
					return
				case <-ticker.C:
					hbCtx, hbCancel := context.WithTimeout(run, 4*time.Second)
					hresp, herr := a.RequestHeaders(hbCtx, "POST", agentproto.OperationPrefix+w.ID+"/heartbeat", w.Lease, nil, headers)
					if herr == nil {
						var hb agentproto.OperationHeartbeatResponse
						_ = json.NewDecoder(io.LimitReader(hresp.Body, 4<<10)).Decode(&hb)
						hresp.Body.Close()
						hbCancel()
						if hb.Status == "canceled" {
							canceledByServer.Store(true)
							stop()
							return
						}
						if renew != nil {
							if hb.Status != "running" || (!streaming && hb.CollectionBinding != agentproto.CollectionReadBinding(w.ID, w.Environment, w.User, w.Path, w.Collection)) {
								stop()
								return
							}
							renew.Reset(timeout)
						}

					} else {
						hbCancel()
						var status *transport.ResponseError
						if renew != nil && errors.As(herr, &status) && !status.Temporary() {
							stop()
							return
						}
					}
				}
			}
		}()
	}
	out, uploaded := a.ApplyBasicOperation(run, w)
	stop()
	if hbDone != nil {
		<-hbDone
	}
	if !out.Success && canceledByServer.Load() {
		out.Canceled = true
		if strings.TrimSpace(out.Message) == "" || out.Message == "节点未完成作业" {
			out.Message = "节点作业已取消"
		}
	}
	if uploaded {
		return nil
	}
	body, e := json.Marshal(out)
	if e != nil {
		return e
	}
	for attempt := 0; attempt < 3; attempt++ {
		attemptCtx, done := context.WithTimeout(ctx, 8*time.Second)
		resp, e = a.Request(attemptCtx, "POST", agentproto.OperationPrefix+w.ID+"/result", w.Lease, bytes.NewReader(body))
		if e == nil {
			resp.Body.Close()
			done()
			return nil
		}
		done()
		var response *transport.ResponseError
		if errors.As(e, &response) && !response.Temporary() {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return e
}

// DecodeBasicOperationClaim reads the claimed job. Jobs that read files or run
// checks may carry only the fields this program knows.
func DecodeBasicOperationClaim(reader io.Reader) (*agentproto.OperationWork, error) {
	var envelope struct {
		Work json.RawMessage `json:"work"`
	}
	if err := json.NewDecoder(reader).Decode(&envelope); err != nil || len(envelope.Work) == 0 {
		return nil, err
	}
	var w *agentproto.OperationWork
	if err := json.Unmarshal(envelope.Work, &w); err != nil || w == nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Work, &fields); err != nil {
		return nil, err
	}
	if w.Kind == agentproto.CollectionKind {
		d := json.NewDecoder(bytes.NewReader(fields["collection"]))
		d.DisallowUnknownFields()
		var opt agentproto.CollectionOptions
		if d.Decode(&opt) != nil || w.Collection == nil || opt != *w.Collection {
			return nil, errCollectionScope
		}
		if !validCollectionWork(w) {
			return nil, errCollectionScope
		}
		for field := range fields {
			switch field {
			case "collection", "id", "lease", "kind", "environment", "user", "path", "timeout":
			default:
				return nil, errCollectionScope
			}
		}
		return w, nil
	}
	if (w.Kind == agentproto.CheckKind) != (w.ServiceCheck != nil) {
		return nil, errors.New("检查类型和任务内容不一致")
	}
	for key := range fields {
		if strings.EqualFold(key, "serviceCheck") && (w.ServiceCheck == nil || !validServiceCheckWireFields(fields)) {
			return nil, errors.New("服务检查任务包含不受支持的字段")
		}
	}
	return w, nil
}

func (a *Runner) ApplyBasicOperation(ctx context.Context, w *agentproto.OperationWork) (agentproto.OperationResult, bool) {
	if w.Kind == agentproto.CollectionKind {
		err := a.collectScopedFile(ctx, w)
		if err == nil || errors.Is(err, errBasicReceiptUnknown) {
			return agentproto.OperationResult{}, true
		}
		return agentproto.OperationResult{Message: err.Error()}, false
	}
	if w.ServiceCheck != nil {
		return a.RunServiceCheck(ctx, w), false
	}
	var out agentproto.OperationResult
	var err error
	switch w.Kind {
	case "runscript":
		out.Message, out.ExitCode, err = a.runRegisteredOperation(ctx, w)
	case "sendfile":
		out, err = a.deliverFile(ctx, w)
	default:
		err = basicFileError("节点作业类型无效")
	}
	if err != nil {
		if errors.Is(err, errBasicOperationCanceled) || w.Kind == "sendfile" && errors.Is(ctx.Err(), context.Canceled) {
			out.Canceled = true
			out.ExitCode = nil
			if strings.TrimSpace(out.Message) == "" {
				out.Message = "节点作业已取消"
			}
			return out, false
		}
		if w.Kind == "sendfile" {
			err = deliveryError(err, w.StageArtifact != nil)
		}
		// File-system errors can contain the private local installation root.
		out.Message = "节点未完成作业"
		var rejected basicFileError
		if errors.As(err, &rejected) {
			out.Message = rejected.Error()
		}
	} else {
		out.Success = true
	}
	return out, false
}

// deliverFile writes one distributed file to its place on this host.
func (a *Runner) deliverFile(ctx context.Context, w *agentproto.OperationWork) (agentproto.OperationResult, error) {
	if w.StageArtifact != nil {
		return a.stageArtifact(ctx, w)
	}
	if !transport.LowercaseDigest(w.SHA256) || w.Size < 0 || w.Mode > 0777 {
		return agentproto.OperationResult{}, basicFileError("源文件元数据无效")
	}
	root, file, err := a.basicExchange(w)
	if err != nil {
		return agentproto.OperationResult{}, err
	}
	defer root.Close()
	if err := a.receiveBasicFile(ctx, root, file, w, 0700); err != nil {
		return agentproto.OperationResult{}, err
	}
	out := agentproto.OperationResult{SHA256: w.SHA256, Message: w.Path}
	if w.Backup {
		_, missing := root.Lstat(file + agentproto.BackupSuffix(w.ID))
		out.Message += "；" + agentproto.BackupNote(w.ID, missing == nil)
	}
	return out, nil
}

type basicFileError string

func (e basicFileError) Error() string { return string(e) }

var errBasicReceiptUnknown = errors.New("服务器的文件接收结果未知")
var errBasicOperationCanceled = errors.New("节点作业已取消")

// exchangeLocation 返回文件收发目录对外的路径前缀和它在本机的真实位置。
func (a *Runner) exchangeLocation() (prefix, base string, err error) {
	prefix, base = a.Opts.ExchangePrefix, a.Opts.ExchangeRoot
	if prefix == "" {
		prefix = "/opt/hiops/files"
	}
	if !agentproto.ValidOperationPath(prefix) {
		return "", "", basicFileError("节点的文件收发目录前缀无效")
	}
	if base == "" {
		base = filepath.Join(a.Opts.Root, "exchange")
	}
	if !filepath.IsAbs(base) {
		return "", "", basicFileError("节点的文件收发目录必须为绝对路径")
	}
	return prefix, base, nil
}

func (a *Runner) basicExchange(w *agentproto.OperationWork) (*os.Root, string, error) {
	if !transport.SafeComponent(w.Environment, 128) || !agentproto.ValidOperationPath(w.Path) {
		return nil, "", basicFileError("环境或节点文件路径无效")
	}
	prefix, base, err := a.exchangeLocation()
	if err != nil {
		return nil, "", err
	}
	if !strings.HasPrefix(w.Path, prefix+"/") {
		if w.Path != prefix {
			return openDeliveryParent(w.Path)
		}
		return nil, "", basicFileError("路径超出本节点的文件收发目录")
	}
	if e := os.MkdirAll(base, 0700); e != nil {
		return nil, "", e
	}
	store, e := os.OpenRoot(base)
	if e != nil {
		return nil, "", e
	}
	defer store.Close()
	if e = store.MkdirAll(w.Environment, 0700); e != nil {
		return nil, "", e
	}
	sub, e := store.OpenRoot(w.Environment)
	return sub, filepath.FromSlash(strings.TrimPrefix(w.Path, prefix+"/")), e
}

func (a *Runner) receiveBasicFile(ctx context.Context, root *os.Root, name string, w *agentproto.OperationWork, dirMode os.FileMode) error {
	dir := filepath.Dir(name)
	if e := root.MkdirAll(dir, dirMode); e != nil {
		return e
	}
	tmp := filepath.Join(dir, ".hiops-"+rand.Text())
	f, e := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer root.Remove(tmp)
	if err := a.Download(ctx, agentproto.OperationPrefix+w.ID+"/file", w.Lease, f, w.Size, w.SHA256); err != nil {
		f.Close()
		if errors.Is(err, transport.ErrDownloadDigest) || errors.Is(err, transport.ErrDownloadLength) {
			return basicFileError(err.Error())
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return basicFileError("无法获取已登记的源文件，下载已中断")
	}
	if w.User != "" || w.Group != "" {
		uid, gid, e := fileOwnership(w.User, w.Group)
		if e == nil {
			e = f.Chown(uid, gid)
		}
		if e != nil {
			f.Close()
			return basicFileError("无法按请求设置目标文件的本地账号或用户组")
		}
	}
	if e = f.Chmod(os.FileMode(w.Mode)); e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	info, e := root.Lstat(name)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if e == nil {
		if !info.Mode().IsRegular() {
			return basicFileError("目标路径已被非普通文件占用")
		}
		if w.Backup {
			// 作业编号只用一次。备份已经在，说明这是同一作业重试，保留最早那份。
			backup := name + agentproto.BackupSuffix(w.ID)
			if e = root.Link(name, backup); errors.Is(e, os.ErrExist) {
				var kept os.FileInfo
				if kept, e = root.Lstat(backup); e == nil && !kept.Mode().IsRegular() {
					e = basicFileError("备份路径已被非普通文件占用")
				}
			}
			if e != nil {
				return e
			}
		}
	}
	if e = root.Rename(tmp, name); e != nil {
		return e
	}
	d, e := root.Open(dir)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}

func fileOwnership(account, group string) (int, int, error) {
	uid, gid := -1, -1
	var err error
	if account != "" {
		var owner *user.User
		if _, e := strconv.ParseUint(account, 10, 32); e == nil {
			owner, err = user.LookupId(account)
		} else {
			owner, err = user.Lookup(account)
		}
		if err != nil {
			return uid, gid, err
		}
		uid, err = strconv.Atoi(owner.Uid)
		if err != nil {
			return -1, -1, err
		}
	}
	if group != "" {
		var entry *user.Group
		if _, e := strconv.ParseUint(group, 10, 32); e == nil {
			entry, err = user.LookupGroupId(group)
		} else {
			entry, err = user.LookupGroup(group)
		}
		if err != nil {
			return uid, gid, err
		}
		gid, err = strconv.Atoi(entry.Gid)
	}
	return uid, gid, err
}

// 产品制品只落入指定暂存目录，复用文件分发的下载校验和原子替换。重试前先核对本地副本。
func (a *Runner) stageArtifact(ctx context.Context, w *agentproto.OperationWork) (out agentproto.OperationResult, err error) {
	stage := w.StageArtifact
	if !transport.LowercaseDigest(w.SHA256) || w.Size < 0 {
		return out, basicFileError("制品下发元数据无效")
	}
	if !agentproto.ValidStageRoot(stage.StageRoot) {
		return out, basicFileError("制品暂存根目录无效")
	}
	if stage.RelPath == "." || !fs.ValidPath(stage.RelPath) || strings.ContainsAny(stage.RelPath, "\\\x00\r\n") {
		return out, basicFileError("制品相对路径无效")
	}
	if err = ctx.Err(); err != nil {
		return out, err
	}
	if err = os.MkdirAll(stage.StageRoot, 0755); err != nil {
		return out, err
	}
	root, err := os.OpenRoot(stage.StageRoot)
	if err != nil {
		return out, err
	}
	defer root.Close()
	name := filepath.FromSlash(stage.RelPath)
	if info, e := root.Lstat(name); e == nil && info.Mode().IsRegular() && info.Size() == w.Size {
		if f, e := root.Open(name); e == nil {
			n, digest, readErr := agentproto.CopyPayload(ctx, io.Discard, f, w.Size, nil)
			f.Close()
			if readErr == nil && n == w.Size && digest == w.SHA256 {
				return agentproto.OperationResult{StageArtifactSkipped: true, SHA256: w.SHA256, Message: "制品已存在且摘要一致，跳过下载"}, nil
			}
		}
	}
	file := agentproto.OperationWork{ID: w.ID, Lease: w.Lease, Size: w.Size, SHA256: w.SHA256, Mode: 0644}
	if err = a.receiveBasicFile(ctx, root, name, &file, 0755); err != nil {
		return out, err
	}
	return agentproto.OperationResult{SHA256: w.SHA256, Message: filepath.Join(stage.StageRoot, name)}, nil
}
