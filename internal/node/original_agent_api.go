package node

import (
	"crypto/rand"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node/saltjob"
)

const originalFileCommand = httpx.LegacyPrefix + "/opsFile/api/fileManager/execCommand"
const originalConnection = httpx.LegacyPrefix + "/foundation/api/test/connection"

type originalAgentAPI struct {
	saltjob.API
	server *Service
}

func (s *Service) RegisterOriginalAgentAPI(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	compat := originalAgentAPI{server: s, API: s.saltJobService().NewAPI()}
	var key [32]byte
	_, _ = rand.Read(key[:])
	compat.SetKey(key)
	mux.Handle("POST "+saltjob.OriginalSaltAPI+"/login", access(http.HandlerFunc(compat.saltLogin)))
	mux.Handle("POST "+saltjob.OriginalSaltAPI, access(http.HandlerFunc(compat.saltAction)))
	mux.Handle("POST "+originalFileCommand, access(http.HandlerFunc(compat.fileCommand)))
	mux.Handle("POST "+originalConnection, access(http.HandlerFunc(compat.checkConnection)))
}

func (a originalAgentAPI) saltLogin(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Type                   string   `json:"type"`
		HostList               []string `json:"hostList"`
		ExpectedBindingVersion *string  `json:"expectedBindingVersion,omitempty"`
	}
	if !saltjob.OriginalAgentRequest(w, r, &input) {
		return
	}
	expected := input.ExpectedBindingVersion
	const changed = "Salt 绑定已变更，请刷新后再试"
	if expected != nil && len(input.HostList) != 1 {
		saltjob.OriginalAgentResult(w, 409, nil, changed)
		return
	}
	if !saltjob.OriginalSaltType(input.Type) || len(input.HostList) > 32 {
		saltjob.OriginalAgentResult(w, 422, nil, "当前支持本地节点会话")
		return
	}
	observation, err := a.ReadSaltObservation(r, input.HostList, nil)
	if err != nil {
		var problem *httpx.ReleaseError
		if expected != nil && errors.As(err, &problem) && (problem.Status == 404 || problem.Status == 409 || problem.Status == 422) {
			saltjob.OriginalAgentResult(w, 409, nil, changed)
			return
		}
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	if expected != nil && (len(observation.External()) != 1 || observation.External()[0].Grant != *expected) {
		saltjob.OriginalAgentResult(w, 409, nil, changed)
		return
	}
	scope, err := a.UpstreamSaltScope(r, observation, len(input.HostList) > 0)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	now := time.Now().Unix()
	proof := a.SaltProof(r, now+120, scope.Encode())
	if proof == "" {
		saltjob.OriginalAgentResult(w, 401, nil, "本地会话无效")
		return
	}
	perms := []string{"test.ping"}
	if len(scope.External) > 0 && a.CanUseSaltFileRules(r, scope) {
		perms = append(perms, "cp.get_file", "jobs.lookup_jid", "file.file_exists", "file.copy", "file.chown", "file.set_mode")
	}
	if len(scope.External) > 0 && a.CanUseSaltOps(r, scope) {
		perms = append(perms, "cmd.script", "cp.push", "test.check", "file.check_hash", "file.remote_copy")
		if !slices.Contains(perms, "jobs.lookup_jid") {
			perms = append(perms, "jobs.lookup_jid")
		}
	}
	if r.Header.Get(httpx.CanonicalRoleHeader) == "admin" && (scope.Native != nil || len(scope.External) == 0) {
		perms = append(perms, "test.remote", "service.start", "service.stop", "service.reload", "service.status")
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, 200, httpx.PortalInput{"return": []httpx.PortalInput{{"start": now, "expire": now + 120, "token": proof,
		"eauth": httpx.LegacySaltEAuth, "user": r.Header.Get("userid"), "perms": perms}}})
	auditTarget := "local"
	if len(scope.External) > 0 {
		auditTarget = "registered:" + strconv.Itoa(len(scope.External))
	}
	a.server.RecordLegacyAudit(r, "legacy.salt.login", auditTarget)
}

func (a originalAgentAPI) saltAction(w http.ResponseWriter, r *http.Request) {
	var input saltjob.SaltActionInput
	if !saltjob.OriginalAgentRequest(w, r, &input) {
		return
	}
	if input.Token == "" {
		input.Token = r.Header.Get("X-Auth-Token")
	}
	if input.ExprForm != "" && input.ExprForm != "list" || input.TargetType != "" && input.TargetType != "list" {
		saltjob.OriginalAgentResult(w, 422, nil, "仅支持精确主机列表")
		return
	}
	submitFile := input.Function == "cp.get_file"
	lookupJob := input.Function == "jobs.lookup_jid"
	filePresence := input.Function == "file.file_exists"
	fileBackup := input.Function == "file.copy"
	scopedFile := submitFile || filePresence || fileBackup
	if (input.VerifyOnly && !fileBackup) || (!scopedFile && input.ExpectedRule != nil) || (!scopedFile && !lookupJob && input.ExpectedBinding != nil) ||
		(!lookupJob && input.JID != "") {
		saltjob.OriginalAgentResult(w, 422, nil, "本操作不接受这些作业参数")
		return
	}
	scope, valid := a.SaltTokenTargets(r, input.Token)
	allowed := scope.Local()
	if !valid {
		saltjob.OriginalAgentResult(w, 401, nil, "本地节点令牌无效或已过期")
		return
	}
	if saltjob.OriginalSaltType(input.Type) && (submitFile || lookupJob) {
		a.SaltFileAction(w, r, scope, input)
		return
	}
	if saltjob.OriginalSaltType(input.Type) && filePresence {
		a.SaltFilePresence(w, r, scope, input)
		return
	}
	if saltjob.OriginalSaltType(input.Type) && fileBackup {
		a.SaltFileBackup(w, r, scope, input)
		return
	}
	if saltjob.OriginalSaltType(input.Type) && input.Function == "cmd.script" {
		a.SaltScriptAction(w, r, scope, input)
		return
	}
	if saltjob.OriginalSaltType(input.Type) && input.Function == "cp.push" {
		a.SaltPushAction(w, r, scope, input)
		return
	}
	if saltjob.OriginalSaltType(input.Type) && (input.Function == "file.chown" || input.Function == "file.set_mode") {
		a.SaltAttrAction(w, r, scope, input)
		return
	}
	if saltjob.OriginalSaltType(input.Type) && input.Function == "test.check" {
		a.SaltCheckAction(w, r, scope, input)
		return
	}
	if saltjob.OriginalSaltType(input.Type) && input.Function == "file.check_hash" {
		a.SaltFileCheckHashAction(w, r, scope, input)
		return
	}
	if saltjob.OriginalSaltType(input.Type) && input.Function == "file.remote_copy" {
		a.SaltRemoteCopyAction(w, r, scope, input)
		return
	}
	if !saltjob.OriginalSaltType(input.Type) ||
		(input.Client != "" && input.Client != "local" && input.Client != "local_async") {
		saltjob.OriginalAgentResult(w, 422, nil, "当前节点 API 仅接受已登记本地操作")
		return
	}
	targets, err := saltjob.OriginalSaltTargets(input.Targets)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	if input.Function != "test.ping" && len(scope.External) > 0 && scope.Native == nil {
		saltjob.OriginalAgentResult(w, 403, nil, "外部 Salt 票据仅授权同步心跳查询")
		return
	}
	switch input.Function {
	case "test.ping":
		if len(input.Args) != 0 || len(scope.External) > 0 && len(input.TargetIPs) != 0 {
			saltjob.OriginalAgentResult(w, 422, nil, "心跳查询无需额外参数")
			return
		}
		if len(scope.External) > 0 {
			a.ScopedSaltPing(w, r, targets, scope, input.Client)
		} else {
			a.saltPing(w, r, targets, allowed)
		}
	case "test.remote":
		if len(input.Args) != 0 {
			saltjob.OriginalAgentResult(w, 422, nil, "连通性检查不接受命令参数")
			return
		}
		a.saltRemoteConnection(w, r, targets, input.TargetIPs, allowed)
	case "service.start", "service.stop", "service.reload", "service.status":
		if len(targets) != 1 || len(input.Args) > 1 || (len(input.Args) == 1 && input.Args[0] != a.server.LegacyAppID()) {
			saltjob.OriginalAgentResult(w, 422, nil, "服务动作仅接受一个已登记节点和当前应用")
			return
		}
		a.saltService(w, r, targets[0], strings.TrimPrefix(input.Function, "service."), allowed)
	default:
		saltjob.OriginalAgentResult(w, 422, nil, "节点操作未登记")
	}
}

func (a originalAgentAPI) saltPing(w http.ResponseWriter, r *http.Request, targets []string, allowed map[string]bool) {
	tx, err := a.OriginalAgentTx(r)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	results := httpx.PortalInput{}
	seen := map[string]bool{}
	for _, id := range targets {
		node, err := saltjob.ResolveOriginalAgent(r, tx, r.PathValue("project"), id)
		if err != nil {
			saltjob.OriginalAgentFailure(w, err)
			return
		}
		if len(allowed) != 0 && !allowed[node.ID] {
			saltjob.OriginalAgentResult(w, 403, nil, "节点不属于此令牌的登记范围")
			return
		}
		if seen[node.ID] {
			saltjob.OriginalAgentResult(w, 422, nil, "节点绑定重复")
			return
		}
		seen[node.ID] = true
		results[node.Name] = node.Online
	}
	err = tx.Commit()
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	saltjob.OriginalAgentResult(w, 200, []httpx.PortalInput{results}, "success")
	a.server.RecordLegacyAudit(r, "legacy.salt.test.ping", strconv.Itoa(len(results)))
}

func (a originalAgentAPI) saltService(w http.ResponseWriter, r *http.Request, target, action string, allowed map[string]bool) {
	tx, err := a.OriginalAgentTx(r)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = iam.LockProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "admin"); err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	node, err := saltjob.ResolveOriginalAgent(r, tx, r.PathValue("project"), target)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	if len(allowed) != 0 && !allowed[node.ID] {
		saltjob.OriginalAgentResult(w, 403, nil, "节点不属于此令牌的登记范围")
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	id, found, err := a.server.QueueNodeAction(r, action, "", "", node.ID)
	if err != nil || !found {
		saltjob.OriginalAgentResult(w, 409, nil, "节点服务动作提交失败")
		return
	}
	saltjob.OriginalAgentResult(w, 200, httpx.PortalInput{"id": id, "status": "queued", "node": node.ID}, "操作已提交")
	a.server.RecordLegacyAudit(r, "legacy.salt.service."+action, node.ID)
}
