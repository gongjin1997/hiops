package operation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func (a *agent) ServeBasicOperation(ctx context.Context) error {
	fileSlot, err := a.resumeModelFile(ctx)
	if err != nil {
		return err
	}
	claim, cancel := context.WithTimeout(ctx, 8*time.Second)
	headers := http.Header{
		agentproto.FileReceiptHeader:  {agentproto.FileReceiptVersion},
		agentproto.ServiceCheckHeader: {agentproto.ServiceCheckVersion},
	}
	a.advertiseCollection(headers)
	if fileSlot {
		headers.Set(agentproto.ModelFileHeader, agentproto.ModelFileVersion)
	}
	if filepath.IsAbs(a.Opts.StackStatusFile) {
		headers.Set(agentproto.StackStatusHeader, agentproto.StackStatusVersion)
	}
	var acceptScript bool
	if filepath.IsAbs(a.Opts.IACOperationsFile) || a.HasSignedScriptCache() {
		acceptScript = a.IACScriptReceiptAvailable()
	}
	if acceptScript {
		headers.Set(agentproto.ScriptReceiptHeader, agentproto.ScriptReceiptVersion)
	}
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
	longTimeout := w.Kind == "sendfile" && w.OwnerPrimaryGroup || w.Kind == "runscript" && w.IACScript != nil
	if !transport.SafeComponent(w.ID, 128) || len(w.Lease) != 64 || w.Timeout < 1 || (w.Timeout > 9999 && !(longTimeout && w.Timeout <= 604800)) {
		return errors.New("节点作业格式无效")
	}
	if w.IACScript != nil && (!acceptScript || !validIACScriptReceiptLease(w.Lease, w.IACScript.Deadline)) {
		return errors.New("节点无法保存此 IaC 脚本回执")
	}
	if w.ModelFile != nil {
		if !fileSlot || !validModelFileWork(w) {
			return errors.New("节点无法保存此模型文件租约")
		}
		return a.acceptModelFile(ctx, w)
	}
	run, stop := context.WithTimeout(ctx, time.Duration(w.Timeout)*time.Second)
	defer stop()
	var canceledByServer atomic.Bool
	hbDone := make(chan struct{})
	if a.Base != "" && a.HTTP != nil {
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-hbDone:
					return
				case <-run.Done():
					return
				case <-ticker.C:
					hbCtx, hbCancel := context.WithTimeout(ctx, 4*time.Second)
					hresp, herr := a.Request(hbCtx, "POST", agentproto.OperationPrefix+w.ID+"/heartbeat", w.Lease, nil)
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
					} else {
						hbCancel()
					}
				}
			}
		}()
	}
	out, uploaded := a.ApplyBasicOperation(run, w)
	close(hbDone)
	if !out.Success && canceledByServer.Load() {
		out.Canceled = true
		if strings.TrimSpace(out.Message) == "" || out.Message == "节点未完成作业" {
			out.Message = "节点作业已取消"
		}
	}
	if uploaded {
		return nil
	}
	if w.IACScript != nil {
		if err := a.SaveIACScriptReceipt(w, out); err != nil {
			return err
		}
		return a.ReplayIACScriptReceipt(ctx)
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

func (a *agent) ApplyBasicOperation(ctx context.Context, w *agentproto.OperationWork) (agentproto.OperationResult, bool) {
	if w.Kind == agentproto.CollectionKind || w.Kind == agentproto.ScopedCollectionKind {
		err := a.collectScopedFile(ctx, w)
		if err == nil || errors.Is(err, errBasicReceiptUnknown) {
			return agentproto.OperationResult{}, true
		}
		return agentproto.OperationResult{Message: err.Error()}, false
	}
	if w.ServiceCheck != nil {
		return a.RunServiceCheck(ctx, w), false
	}
	if w.StackStatus != nil {
		return a.checkStackStatus(ctx, w), false
	}
	if w.IACScript != nil {
		return a.RunIACScriptOperation(ctx, w), false
	}
	if w.Kind == "sendfile" && w.StageArtifact != nil {
		return a.receiveStageArtifact(ctx, w), false
	}
	var out agentproto.OperationResult
	var err error
	if w.Kind == "runscript" && w.ScriptDigest == "" {
		err = checkBasicFileIdentity(w.User, w.Group)
	}
	if err == nil {
		if w.Kind == "runscript" {
			if w.ScriptDigest != "" {
				out.Message, out.ExitCode, err = a.runRegisteredOperation(ctx, w)
			} else {
				out.Message, err = basicCheck(ctx, w.Check)
			}
		} else {
			var root *os.Root
			var file string
			root, file, err = a.basicExchange(w)
			if err == nil {
				defer root.Close()
				switch w.Kind {
				case "sendfile":
					err = a.receiveBasicFile(ctx, root, file, w)
					if err == nil {
						out.SHA256 = w.SHA256
						out.Message = w.Path
						if w.OwnerPrimaryGroup {
							out.FileMode = fmt.Sprintf("%04o", w.Mode)
							out.FileUser, out.OwnerPrimaryGroup = w.User, true
						}
					}
				case "pushfile":
					err = a.collectBasicFile(ctx, root, file, w)
					if err == nil {
						return out, true
					}
					// An unacknowledged PUT may already have committed the file.
					// Only a definitive rejection can be followed by a failure receipt.
					if errors.Is(err, errBasicReceiptUnknown) {
						return out, true
					}
				default:
					err = errors.New("节点作业类型无效")
				}
			}
		}
	}
	if err != nil {
		if errors.Is(err, errBasicOperationCanceled) {
			out.Canceled = true
			out.ExitCode = nil
			if strings.TrimSpace(out.Message) == "" {
				out.Message = "节点作业已取消"
			}
			return out, false
		}
		if w.Kind == "sendfile" {
			err = deliveryError(err)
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

type basicFileError string

func (e basicFileError) Error() string { return string(e) }

var errBasicReceiptUnknown = errors.New("服务器的文件接收结果未知")
var errBasicOperationCanceled = errors.New("节点作业已取消")

func checkBasicFileIdentity(account, group string) error {
	if account != "" {
		current, e := user.Current()
		if e != nil || account != current.Username && account != current.Uid {
			return basicFileError("请求的执行用户与当前节点服务账号不符")
		}
	}
	if group != "" {
		current, e := user.LookupGroupId(strconv.Itoa(os.Getegid()))
		if e != nil || group != current.Name && group != current.Gid {
			return basicFileError("请求的用户组与当前节点服务用户组不符")
		}
	}
	return nil
}

func (a *agent) basicExchange(w *agentproto.OperationWork) (*os.Root, string, error) {
	if !transport.SafeComponent(w.Application, 128) || !transport.SafeComponent(w.Environment, 128) || !agentproto.ValidOperationPath(w.Path) {
		return nil, "", basicFileError("环境或节点文件路径无效")
	}
	prefix := a.Opts.ExchangePrefix
	if prefix == "" {
		prefix = "/opt/hiops/files"
	}
	if !agentproto.ValidOperationPath(prefix) {
		return nil, "", basicFileError("节点的文件收发目录前缀无效")
	}
	if !strings.HasPrefix(w.Path, prefix+"/") {
		// Collection still has its own binding and must never follow this path.
		if w.Kind == "sendfile" && w.Path != prefix {
			return openDeliveryParent(w.Path)
		}
		return nil, "", basicFileError("路径超出本节点的文件收发目录")
	}
	base := a.Opts.ExchangeRoot
	if base == "" {
		base = filepath.Join(a.Opts.Root, "exchange")
	}
	if !filepath.IsAbs(base) {
		return nil, "", basicFileError("节点的文件收发目录必须为绝对路径")
	}
	if e := os.MkdirAll(base, 0700); e != nil {
		return nil, "", e
	}
	store, e := os.OpenRoot(base)
	if e != nil {
		return nil, "", e
	}
	defer store.Close()
	scope := filepath.Join(w.Application, w.Environment)
	if e = store.MkdirAll(scope, 0700); e != nil {
		return nil, "", e
	}
	sub, e := store.OpenRoot(scope)
	return sub, filepath.FromSlash(strings.TrimPrefix(w.Path, prefix+"/")), e
}

func (a *agent) receiveBasicFile(ctx context.Context, root *os.Root, name string, w *agentproto.OperationWork, prepared ...func() error) error {
	if len(w.SHA256) != 64 || w.Size < 0 || w.Size > (1<<30)-1 || w.Mode > 0777 {
		return basicFileError("源文件元数据无效")
	}
	res, e := a.Request(ctx, "GET", agentproto.OperationPrefix+w.ID+"/file", w.Lease, nil)
	if e != nil {
		if w.ModelFile != nil {
			var status *transport.ResponseError
			if !errors.As(e, &status) || status.Temporary() {
				return errModelFileRetry
			}
		}
		return basicFileError("无法获取已登记的源文件")
	}
	defer res.Body.Close()
	if res.ContentLength != w.Size {
		return basicFileError("源文件长度与快照不符")
	}
	dir := filepath.Dir(name)
	if e = root.MkdirAll(dir, 0700); e != nil {
		return e
	}
	tmp := filepath.Join(dir, ".hiops-"+rand.Text())
	f, e := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer root.Remove(tmp)
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, hash), io.LimitReader(res.Body, w.Size+1))
	if copyErr != nil || n != w.Size || hex.EncodeToString(hash.Sum(nil)) != w.SHA256 {
		f.Close()
		if copyErr != nil && w.ModelFile != nil {
			return errModelFileRetry
		}
		return basicFileError("下载内容与源快照不一致")
	}
	var uid, gid int
	if w.User != "" || w.Group != "" || w.OwnerPrimaryGroup {
		uid, gid, e = fileOwnership(w.User, w.Group)
		if e == nil && w.OwnerPrimaryGroup {
			if w.User == "" || w.Group != "" {
				f.Close()
				return basicFileError("文件属主登记无效")
			}
			var owner *user.User
			owner, e = user.LookupId(strconv.Itoa(uid))
			if e == nil {
				gid, e = strconv.Atoi(owner.Gid)
			}
		}
		if e == nil {
			e = f.Chown(uid, gid)
		}
		if e != nil {
			f.Close()
			return basicFileError("无法按请求设置目标文件的本地账号或用户组")
		}
	}
	if e = f.Chmod(os.FileMode(w.Mode)); e == nil && w.OwnerPrimaryGroup {
		var info os.FileInfo
		info, e = f.Stat()
		if e == nil {
			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != os.FileMode(w.Mode) || int(stat.Uid) != uid || int(stat.Gid) != gid {
				e = basicFileError("节点文件的属主、主组或权限不符")
			}
		}
	}
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if len(prepared) != 0 {
		if err := prepared[0](); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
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
			if e = root.Link(name, name+".backup-"+w.ID); e != nil {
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

func (a *agent) collectBasicFile(ctx context.Context, root *os.Root, name string, w *agentproto.OperationWork) error {
	info, e := root.Lstat(name)
	if e != nil || !info.Mode().IsRegular() {
		return basicFileError("指定的受管文件不存在或不是普通文件")
	}
	file, e := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if e != nil {
		return e
	}
	defer file.Close()
	return a.uploadBasicFile(ctx, file, w, make(http.Header), (1<<30)-1)
}

func (a *agent) uploadBasicFile(ctx context.Context, file *os.File, w *agentproto.OperationWork, headers http.Header, limit int64) error {
	info, e := file.Stat()
	if e != nil || !info.Mode().IsRegular() {
		return basicFileError("源文件类型或大小不支持")
	}
	offset, length := int64(0), info.Size()
	if w.Kind == agentproto.ScopedCollectionKind {
		if w.Collection == nil {
			return errCollectionScope
		}
		selected, ok := agentproto.CollectionWindow(length, w.Collection.TailBytes)
		if !ok {
			return errCollectionTooLarge
		}
		headers.Set(agentproto.CollectionSourceHeader, strconv.FormatInt(length, 10))
		offset, length = selected.Offset, selected.Length
	}
	if length > limit || w.Kind == agentproto.CollectionKind && length == 0 {
		return basicFileError("源文件类型或大小不支持")
	}
	hash := sha256.New()
	var source io.Reader = io.NewSectionReader(file, offset, length)
	if w.Kind == agentproto.CollectionKind || w.Kind == agentproto.ScopedCollectionKind {
		source = collectionSource{ctx, source}
	}
	n, e := io.Copy(hash, source)
	if e != nil || n != length {
		return basicFileError("未完整读取待收集的文件")
	}
	headers.Set("X-Content-Sha256", hex.EncodeToString(hash.Sum(nil)))
	headers.Set("Content-Type", "application/octet-stream")
	for attempt := 0; attempt < 3; attempt++ {
		response, e := a.RequestHeaders(ctx, "PUT", agentproto.OperationPrefix+w.ID+"/file", w.Lease, io.NewSectionReader(file, offset, length), headers)
		if e == nil {
			if headers.Get(agentproto.CollectionStreamHeader) != "" {
				var receipt agentproto.OperationResult
				err := json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&receipt)
				response.Body.Close()
				if err != nil || !receipt.Success || receipt.Canceled || receipt.FileUser != w.User || receipt.SHA256 != headers.Get("X-Content-Sha256") {
					continue
				}
				return nil
			}
			response.Body.Close()
			return nil
		}
		var remote *transport.ResponseError
		if errors.As(e, &remote) && !remote.Temporary() {
			return basicFileError("服务器拒绝文件或摘要未匹配")
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errBasicReceiptUnknown
}

func basicCheck(ctx context.Context, name string) (string, error) {
	var command *exec.Cmd
	switch name {
	case "hostname":
		return os.Hostname()
	case "uptime":
		command = exec.CommandContext(ctx, "/usr/bin/uptime")
	case "uname -m":
		command = exec.CommandContext(ctx, "/usr/bin/uname", "-m")
	case "uname -s":
		command = exec.CommandContext(ctx, "/usr/bin/uname", "-s")
	default:
		return "", basicFileError("节点未登记该检查")
	}
	command.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	data, e := command.Output()
	if e != nil {
		return "", basicFileError("节点检查未成功退出")
	}
	return strings.TrimSpace(string(data)), nil
}

// receiveStageArtifact handles B02 Step 2 delivery artifact staging:
// - Validates relative destination inside StageRoot (default /var/lib/hiops/stage);
// - Skips HTTP download completely if target file already exists with matching SHA-256 (idempotent);
// - Otherwise streams from GET /operations/{id}/file in O(1) RAM, verifies SHA-256, and atomically renames.
func (a *agent) receiveStageArtifact(ctx context.Context, w *agentproto.OperationWork) agentproto.OperationResult {
	var out agentproto.OperationResult
	if w.StageArtifact == nil || len(w.SHA256) != 64 || w.Size < 0 || w.Size > (1<<30)-1 {
		out.Message = "制品下发元数据无效"
		return out
	}
	stageRoot := strings.TrimSpace(w.StageArtifact.StageRoot)
	if stageRoot == "" {
		stageRoot = "/var/lib/hiops/stage"
	}
	if !filepath.IsAbs(stageRoot) || strings.Contains(stageRoot, "..") || strings.ContainsAny(stageRoot, "\x00") {
		out.Message = "制品暂存根目录无效"
		return out
	}
	rawRel := strings.TrimSpace(w.StageArtifact.RelPath)
	if rawRel == "" || strings.HasPrefix(rawRel, "/") || strings.ContainsAny(rawRel, "\\\x00") {
		out.Message = "制品相对路径无效"
		return out
	}
	cleanRel := filepath.Clean(filepath.FromSlash(rawRel))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) || filepath.IsAbs(cleanRel) {
		out.Message = "制品相对路径越界"
		return out
	}
	if err := os.MkdirAll(stageRoot, 0o755); err != nil {
		out.Message = StageFailure("创建制品暂存目录失败", stageRoot, err)
		return out
	}
	root, err := os.OpenRoot(stageRoot)
	if err != nil {
		out.Message = StageFailure("打开制品暂存目录失败", stageRoot, err)
		return out
	}
	defer root.Close()

	// 1. Idempotency check BEFORE opening any HTTP download stream.
	if existing, openErr := root.Open(cleanRel); openErr == nil {
		info, statErr := existing.Stat()
		if statErr == nil && info.Mode().IsRegular() && info.Size() == w.Size {
			h := sha256.New()
			buf := make([]byte, 256<<10)
			_, copyErr := io.CopyBuffer(h, existing, buf)
			_ = existing.Close()
			if copyErr == nil && strings.EqualFold(hex.EncodeToString(h.Sum(nil)), w.SHA256) {
				return agentproto.OperationResult{
					Success:              true,
					SHA256:               w.SHA256,
					StageArtifactSkipped: true,
					Message:              "制品已存在且摘要一致，跳过下载",
				}
			}
		} else {
			_ = existing.Close()
		}
	}

	// 2. Stream artifact from platform using lease-authenticated GET /operations/{id}/file.
	res, err := a.Request(ctx, "GET", agentproto.OperationPrefix+w.ID+"/file", w.Lease, nil)
	if err != nil {
		out.Message = "无法从平台下载制品"
		return out
	}
	defer res.Body.Close()

	dir := filepath.Dir(cleanRel)
	if dir != "" && dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			out.Message = StageFailure("创建制品服务目录失败", stageRoot, err)
			return out
		}
	}
	tmp := filepath.Join(dir, ".hiops-stage-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		out.Message = StageFailure("创建制品临时文件失败", stageRoot, err)
		return out
	}
	defer root.Remove(tmp)

	h := sha256.New()
	buf := make([]byte, 256<<10)
	n, copyErr := io.CopyBuffer(io.MultiWriter(f, h), io.LimitReader(res.Body, w.Size+1), buf)
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if copyErr != nil {
		_ = f.Close()
		out.Message = StageFailure("下载制品传输中断", stageRoot, copyErr)
		return out
	}
	if n != w.Size || !strings.EqualFold(gotSHA, w.SHA256) {
		_ = f.Close()
		out.Message = fmt.Sprintf("制品下载摘要不符（期望 %s，实际 %s）", w.SHA256, gotSHA)
		return out
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		out.Message = "设置制品文件权限失败"
		return out
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		out.Message = StageFailure("刷新制品文件落盘失败", stageRoot, err)
		return out
	}
	if err := f.Close(); err != nil {
		out.Message = "关闭制品临时文件失败"
		return out
	}
	if err := root.Rename(tmp, cleanRel); err != nil {
		out.Message = "原子落盘制品文件失败"
		return out
	}
	return agentproto.OperationResult{
		Success: true,
		SHA256:  w.SHA256,
		Message: filepath.Join(stageRoot, cleanRel),
	}
}

// StageFailure says which directory failed, for which account, and what to do
// next. A node program run by an ordinary user cannot create the default root,
// so the first deployment stops here (主路-7). The root is an environment
// setting, not a private path of this installation, and may be shown.
func StageFailure(step, stageRoot string, err error) string {
	switch {
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EROFS):
		return fmt.Sprintf("节点程序账号 %s 不能写制品暂存目录 %s。请在这台主机上建好这个目录并授权给该账号，或到“系统管理 › 环境管理”把“制品暂存根目录”改成它能写的目录，再重试", nodeAccount(), stageRoot)
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return fmt.Sprintf("节点磁盘空间不足，制品写不进暂存目录 %s。请清理空间后重试", stageRoot)
	}
	return step
}
