package operation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

// Messages reach the execution detail, so none of them names a local path.
// The platform passes on only the texts listed in agentproto.
const (
	errCollectionMissing    = basicFileError(agentproto.CollectionFailMissing)
	errCollectionNotFile    = basicFileError(agentproto.CollectionFailNotFile)
	errCollectionEmpty      = basicFileError(agentproto.CollectionFailEmpty)
	errCollectionTooLarge   = basicFileError(agentproto.CollectionFailTooLarge)
	errCollectionLoop       = basicFileError(agentproto.CollectionFailLoop)
	errCollectionUnreadable = basicFileError(agentproto.CollectionFailUnreadable)
	errCollectionScope      = basicFileError(agentproto.CollectionFailScope)
)

// Every Linux node announces the account it runs as. The exchange area is
// only needed for workspace paths; registered directories work without it.
func (a *Runner) advertiseCollection(headers http.Header) {
	account := collectionAccount()
	if account == "" {
		return
	}
	headers.Set(agentproto.CollectionHeader, agentproto.CollectionVersion)
	headers.Set(agentproto.CollectionUserHeader, account)
	headers.Set(agentproto.CollectionStreamHeader, agentproto.CollectionStreamVersion)
	headers.Set(agentproto.CollectionScopeHeader, agentproto.CollectionScopeVersion)
}

func validCollectionWork(w *agentproto.OperationWork) bool {
	expected := agentproto.CollectionKind
	if w.Collection != nil {
		expected = agentproto.ScopedCollectionKind
	}
	if w.Kind != expected {
		return false
	}
	return transport.SafeComponent(w.ID, 128) && transport.LowercaseDigest(w.Lease) &&
		transport.SafeComponent(w.Application, 128) && transport.SafeComponent(w.Environment, 128) &&
		agentproto.ValidCollectionUser(w.User) && agentproto.ValidCollectionSelection(w.Path, w.Collection, true) && w.Timeout > 0 && w.Timeout <= 120 &&
		w.StageArtifact == nil && w.ServiceCheck == nil && w.Parameters == nil &&
		w.ScriptDigest == "" && w.ScriptType == "" && w.Group == "" && w.Mode == 0 && !w.Backup && w.Size == 0 && w.SHA256 == ""
}

func (a *Runner) collectScopedFile(ctx context.Context, w *agentproto.OperationWork) error {
	if !validCollectionWork(w) || a.Base == "" || a.HTTP == nil {
		return errCollectionScope
	}
	// The platform fills User with the account this node reported. A
	// mismatch means the service account changed since admission.
	account := collectionAccount()
	if account == "" || account != w.User {
		return errCollectionScope
	}
	headers := make(http.Header)
	headers.Set(agentproto.CollectionHeader, agentproto.CollectionVersion)
	headers.Set(agentproto.CollectionUserHeader, account)
	headers.Set(agentproto.CollectionStreamHeader, agentproto.CollectionStreamVersion)
	headers.Set(agentproto.CollectionScopeHeader, agentproto.CollectionScopeVersion)
	// Recheck the live lease, requester, account and exact path before
	// opening any file. A bare heartbeat from an older server is insufficient.
	check, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	res, err := a.RequestHeaders(check, "POST", agentproto.OperationPrefix+w.ID+"/heartbeat", w.Lease, nil, headers)
	if err != nil {
		return errCollectionScope
	}
	var ack agentproto.OperationHeartbeatResponse
	err = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&ack)
	res.Body.Close()
	if err != nil || ack.Status != "running" || ack.CollectionBinding != agentproto.CollectionReadBinding(w.ID, w.Application, w.Environment, account, w.Path, w.Collection) || ctx.Err() != nil {
		return errCollectionScope
	}
	// A pre-upgrade server only returns the original read binding. Never
	// increase the file limit on the strength of our own advertisement.
	limit := int64(agentproto.CollectionMaxBytes)
	switch versions := res.Header.Values(agentproto.CollectionStreamHeader); {
	case len(versions) == 0:
		if w.Collection != nil {
			return errCollectionScope
		}
		headers.Del(agentproto.CollectionStreamHeader)
	case len(versions) == 1 && versions[0] == agentproto.CollectionStreamVersion:
		limit = agentproto.CollectionStreamMaxBytes
	default:
		return errCollectionScope
	}
	path, err := a.collectionFile(w)
	if err != nil {
		return err
	}
	file, err := openCollectionFile(path, account, w, limit)
	if err != nil {
		return err
	}
	defer file.Close()
	return a.uploadCollection(ctx, file, w, headers, limit)
}

// collectionFile maps the work to a local path. A registered directory is
// used as given, anywhere on the host. A workspace path maps below the
// exchange area as <exchange>/<application>/<environment>/<file>.
func (a *Runner) collectionFile(w *agentproto.OperationWork) (string, error) {
	if w.Collection != nil && w.Collection.DirectoryID != "" {
		if !agentproto.ValidCollectionDirectory(w.Collection.Root) || !agentproto.ValidCollectionRelative(w.Path) {
			return "", errCollectionScope
		}
		return filepath.Join(w.Collection.Root, w.Path), nil
	}
	if a.Opts.ExchangePrefix != "" && a.Opts.ExchangePrefix != agentproto.CollectionRoot {
		return "", errCollectionMissing
	}
	base := a.Opts.ExchangeRoot
	if base == "" {
		base = filepath.Join(a.Opts.Root, "exchange")
	}
	if !filepath.IsAbs(base) {
		return "", errCollectionMissing
	}
	return filepath.Join(base, w.Application, w.Environment, strings.TrimPrefix(w.Path, agentproto.CollectionRoot+"/")), nil
}

// uploadCollection sends the selected part of a file and its digest. A lost
// reply is sent again; the platform answers a repeated digest with its receipt.
func (a *Runner) uploadCollection(ctx context.Context, file *os.File, w *agentproto.OperationWork, headers http.Header, limit int64) error {
	info, e := file.Stat()
	if e != nil || !info.Mode().IsRegular() {
		return basicFileError("源文件类型或大小不支持")
	}
	offset, length := int64(0), info.Size()
	if w.Collection != nil {
		selected, ok := agentproto.CollectionWindow(length, w.Collection.TailBytes)
		if !ok {
			return errCollectionTooLarge
		}
		headers.Set(agentproto.CollectionSourceHeader, strconv.FormatInt(length, 10))
		offset, length = selected.Offset, selected.Length
	}
	if length > limit || w.Collection == nil && length == 0 {
		return basicFileError("源文件类型或大小不支持")
	}
	hash := sha256.New()
	n, e := io.Copy(hash, collectionSource{ctx, io.NewSectionReader(file, offset, length)})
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

type collectionSource struct {
	ctx    context.Context
	source io.Reader
}

func (s collectionSource) Read(buf []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.source.Read(buf)
}
