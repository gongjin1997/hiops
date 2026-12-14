package jobsapi

import (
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
	if !agentproto.ValidCollectionUser(req.ExecuteUser) {
		fe.Add("executeUser", "请选择本环境的非特权执行账号")
	}
	if !agentproto.ValidCollectionPath(req.Path) {
		fe.Add("path", "请输入收发工作区 /opt/hiops/files/ 内的单个文件路径")
	}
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
	p := collect.Plan{Hosts: req.Hosts, User: req.ExecuteUser, Path: req.Path, Confirm: req.ConfirmEnvironment}
	err = p.Check(ctx, tx, env, actor.ID, s.CredentialKey, &fe)
	if errors.Is(err, collect.ErrStorage) {
		httpx.FailGate(w, 409, "文件收集存储不可用", []httpx.GateViolation{{Gate: "file_collect", Code: "storage_unavailable", Message: collect.ErrStorage.Error()}})
		return
	}
	if errors.Is(err, collect.ErrDenied) {
		httpx.FailGate(w, 409, "无法核验文件收集能力", []httpx.GateViolation{{Gate: "file_collect", Code: "collection_unavailable", Message: "节点必须支持当前账号及收发工作区核验，并已启用安全存储"}})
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
	}
	run, err := p.Create(ctx, tx, s.ExecutionService, env, actor.ID, actor.SubjectType, name)
	if err == nil {
		err = audit.RecordEnv(ctx, tx, audit.Event{ProjectID: env, ActorType: actor.SubjectType, ActorID: actor.ID, Action: "ops.file_collect.create", ResourceType: "ops", ResourceID: run.ID, Outcome: "success", Detail: map[string]any{"targets": len(req.Hosts)}})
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
