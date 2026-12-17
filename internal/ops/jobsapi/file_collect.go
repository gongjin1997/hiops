package jobsapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/ops/collect"
	"hiops/internal/store"
)

func (s *Service) startCollection(w http.ResponseWriter, r *http.Request, actor httpx.Actor, req FileCollectRequest) {
	env, ctx := r.PathValue("project"), r.Context()
	if err := httpx.RequireProductionConfirm(ctx, s.ControlDB, env, req.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	// Existing node work does not carry a token lease to revalidate at handoff.
	if store.SubjectTypeFromContext(ctx) == store.SubjectTypePersonalToken || actor.SubjectType == store.SubjectTypeServiceAccount {
		httpx.Fail(w, http.StatusForbidden, "文件收集需要本人登录会话")
		return
	}
	var fe httpx.FieldErrors
	if strings.ContainsRune(req.Name, 0) {
		fe.Add("name", "请输入有效的作业名称")
	}
	options := collectionOptions(req, &fe)
	seen := map[string]bool{}
	for _, host := range req.Hosts {
		if host != strings.TrimSpace(host) || len(host) > 128 || strings.ContainsAny(host, "\x00\r\n") || seen[host] || len(req.Hosts) > 200 {
			fe.Add("hosts", "请选择不重复的受管主机，最多 200 台")
			break
		}
		seen[host] = true
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	tx, err := s.ControlDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	// executeUser from older clients is ignored. Each node reads with the
	// account its node program runs as (2026-12-15).
	p := collect.Plan{Collection: options, Hosts: req.Hosts, Path: req.Path, Confirm: req.ConfirmEnvironment}
	err = p.Check(ctx, tx, env, actor.ID, s.CredentialKey, &fe)
	switch {
	case errors.Is(err, collect.ErrDirectory):
		httpx.Fail(w, 404, "本环境没有该有效目录授权")
		return
	case errors.Is(err, collect.ErrDirectoryRevision):
		httpx.Fail(w, 409, collect.ErrDirectoryRevision.Error())
		return
	case errors.Is(err, collect.ErrOptions):
		httpx.FailGate(w, 409, "文件收集选项不可用", []httpx.GateViolation{{Gate: "file_collect", Code: "collection_options_unavailable", Message: collect.ErrOptions.Error()}})
		return
	}
	if errors.Is(err, collect.ErrStorage) {
		httpx.FailGate(w, 409, "文件收集存储不可用", []httpx.GateViolation{{Gate: "file_collect", Code: "storage_unavailable", Message: collect.ErrStorage.Error()}})
		return
	}
	if errors.Is(err, collect.ErrDenied) {
		httpx.FailGate(w, 409, "无法核验文件收集能力", []httpx.GateViolation{{Gate: "file_collect", Code: "collection_unavailable", Message: "所选节点要在线、属于同一应用，并且节点程序支持文件收集"}})
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "文件收集:" + req.Path
		if options != nil {
			name = "文件收集"
		}
	}
	run, err := p.Create(ctx, tx, s.ExecutionService, env, actor.ID, actor.SubjectType, name)
	if err == nil {
		// Who collected which file, from which nodes, read by which node account.
		detail := map[string]any{"targets": len(req.Hosts), "hosts": req.Hosts, "path": req.Path, "nodeUsers": p.Users}
		if options != nil {
			if options.DirectoryID != "" {
				detail["directoryId"] = options.DirectoryID
				detail["directoryRevision"] = options.Revision
			}
			if options.TailBytes > 0 {
				detail["tailBytes"] = options.TailBytes
			}
		}
		err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorType: actor.SubjectType, ActorID: actor.ID, Action: "ops.file_collect.create", ResourceType: "ops", ResourceID: run.ID, Outcome: "success", Detail: detail})
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	// The response only acknowledges admission. Query the persisted run for
	// per-host results, even if synchronous advancement was interrupted.
	if _, err := s.ExecutionService.AdvanceRun(ctx, run.ID); err == nil {
		if cur, err := s.ExecutionService.GetRun(ctx, env, run.ID); err == nil {
			run = cur
		}
	}
	httpx.WriteJSON(w, http.StatusAccepted, run)
}

func (s *Service) downloadCollection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	if store.SubjectTypeFromContext(r.Context()) == store.SubjectTypePersonalToken || actor.SubjectType == store.SubjectTypeServiceAccount {
		httpx.Fail(w, 403, "文件下载需要本人登录会话")
		return
	}
	service := collect.Executor{DB: s.ControlDB, Key: s.CredentialKey}
	file, err := service.Download(r.Context(), r.PathValue("project"), actor.ID, r.PathValue("run"), r.PathValue("target"))
	switch {
	case errors.Is(err, collect.ErrExpired):
		httpx.Fail(w, http.StatusGone, "收集文件已失效")
	case errors.Is(err, collect.ErrDenied):
		httpx.Fail(w, 404, "收集文件不可用")
	case err != nil:
		httpx.InternalError(w, err)
	default:
		defer file.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="collection.bin"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", strconv.FormatInt(file.Size, 10))
		w.Header().Set("ETag", `"`+file.Digest+`"`)
		if err = file.Write(r.Context(), w); err != nil {
			// Abort the transfer, never append a JSON body to a partial file.
			panic(http.ErrAbortHandler)
		}
	}
}

// Unknown legacy fields remain compatible. An ambiguous scope or tail
// field must never turn a partial collection into a full-file request.
func checkCollectionFields(w http.ResponseWriter, body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	_, _ = dec.Token()
	canonical := map[string]string{"directoryid": "directoryId", "directoryrevision": "directoryRevision", "tailbytes": "tailBytes", "path": "path"}
	normalize := strings.NewReplacer("_", "", "-", "")
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		var raw json.RawMessage
		if err != nil || dec.Decode(&raw) != nil {
			httpx.FailField(w, "body", "请求格式无效")
			return false
		}
		key, ok := token.(string)
		if !ok {
			httpx.FailField(w, "body", "请求字段格式无效")
			return false
		}
		norm := strings.ToLower(normalize.Replace(key))
		if field, known := canonical[norm]; known {
			if seen[norm] || key != field || bytes.Equal(raw, []byte("null")) {
				httpx.FailField(w, field, "请使用唯一且有效的收集选项")
				return false
			}
			seen[norm] = true
			continue
		}
		switch norm {
		case "root", "directory", "directorypath", "rootpath", "collection", "offset", "length", "range", "tail":
			httpx.FailField(w, "path", "请选择已授权目录并仅指定单个文件")
			return false
		}
	}
	return true
}

func collectionOptions(req FileCollectRequest, fe *httpx.FieldErrors) *agentproto.CollectionOptions {
	var opt agentproto.CollectionOptions
	if req.TailBytes != nil {
		opt.TailBytes = *req.TailBytes
		if opt.TailBytes < 1 || opt.TailBytes > agentproto.CollectionStreamMaxBytes {
			fe.Add("tailBytes", "末尾长度须为 1 到 1073741824 的整数")
		}
	}
	if req.DirectoryID != nil || req.DirectoryRevision != nil {
		if req.DirectoryID == nil || len(*req.DirectoryID) != 32 {
			fe.Add("directoryId", "请选择本环境的收集目录")
		} else {
			opt.DirectoryID = *req.DirectoryID
		}
		if req.DirectoryRevision == nil || *req.DirectoryRevision < 1 {
			fe.Add("directoryRevision", "请提供目录当前修订")
		} else {
			opt.Revision = *req.DirectoryRevision
		}
		if !agentproto.ValidCollectionRelative(req.Path) {
			fe.Add("path", "请输入目录内单个文件的相对路径，例如 app/error.log")
		}
		if !fe.Any() && !agentproto.ValidCollectionSelection(req.Path, &opt, false) {
			fe.Add("directoryId", "目录编号无效")
		}
	} else if !agentproto.ValidCollectionPath(req.Path) {
		fe.Add("path", "请输入收发工作区 /opt/hiops/files/ 内的单个文件路径，或先选择登记的目录")
	}
	if req.DirectoryID == nil && req.TailBytes == nil {
		return nil
	}
	return &opt
}
