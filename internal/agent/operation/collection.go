package operation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

const (
	errCollectionFile  = basicFileError("收集文件不在当前账号的受管范围内或文件不可用")
	errCollectionScope = basicFileError("无法核实文件收集授权、节点身份或交换区")
)

func (a *agent) advertiseCollection(headers http.Header) {
	root, account := a.collectionRoot()
	if root == nil {
		return
	}
	root.Close()
	headers.Set(agentproto.CollectionHeader, agentproto.CollectionVersion)
	headers.Set(agentproto.CollectionUserHeader, account)
}

func validCollectionWork(w *agentproto.OperationWork) bool {
	return w.Kind == agentproto.CollectionKind && transport.SafeComponent(w.ID, 128) && transport.LowercaseDigest(w.Lease) &&
		transport.SafeComponent(w.Application, 128) && transport.SafeComponent(w.Environment, 128) &&
		agentproto.ValidCollectionUser(w.User) && agentproto.ValidCollectionPath(w.Path) && w.Timeout > 0 && w.Timeout <= 120 &&
		w.ModelFile == nil && w.StageArtifact == nil && w.IACScript == nil && w.ServiceCheck == nil && w.StackStatus == nil && w.Parameters == nil &&
		w.Check == "" && w.ScriptDigest == "" && w.ScriptType == "" && w.Group == "" && w.Mode == 0 && !w.OwnerPrimaryGroup && !w.Backup && w.Size == 0 && w.SHA256 == ""
}

func (a *agent) collectScopedFile(ctx context.Context, w *agentproto.OperationWork) error {
	if !validCollectionWork(w) || a.Base == "" || a.HTTP == nil {
		return errCollectionScope
	}
	root, account := a.collectionRoot()
	if root == nil {
		return errCollectionScope
	}
	defer root.Close()
	if account != w.User {
		return errCollectionScope
	}
	headers := make(http.Header)
	headers.Set(agentproto.CollectionHeader, agentproto.CollectionVersion)
	headers.Set(agentproto.CollectionUserHeader, account)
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
	if err != nil || ack.Status != "running" || ack.CollectionBinding != agentproto.CollectionBinding(w.ID, w.Application, w.Environment, account, w.Path) || ctx.Err() != nil {
		return errCollectionScope
	}
	file, err := openCollectionFile(root, w)
	if err != nil {
		return errCollectionFile
	}
	defer file.Close()
	return a.uploadBasicFile(ctx, file, w, headers, agentproto.CollectionMaxBytes)
}
