package platform

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacysystem"
)

const originalSaltAPI = "/liveops/opsSalt/api/salt"
const originalFileCommand = "/liveops/opsFile/api/fileManager/execCommand"
const originalConnection = "/liveops/foundation/api/test/connection"

type originalAgentAPI struct {
	server *Server
	key    [32]byte
	salt   *legacysystem.SaltBackend
}

func (s *Server) registerOriginalAgentAPI(mux *http.ServeMux) {
	compat := originalAgentAPI{server: s, salt: s.registeredSalt()}
	_, _ = rand.Read(compat.key[:])
	mux.Handle("POST "+originalSaltAPI+"/login", s.legacyAccess(http.HandlerFunc(compat.saltLogin)))
	mux.Handle("POST "+originalSaltAPI, s.legacyAccess(http.HandlerFunc(compat.saltAction)))
	mux.Handle("POST "+originalFileCommand, s.legacyAccess(http.HandlerFunc(compat.fileCommand)))
	mux.Handle("POST "+originalConnection, s.legacyAccess(http.HandlerFunc(compat.checkConnection)))
}

type agentTarget struct {
	ID, Name, Address string
	Enabled, Online   bool
}

func (s *Server) agentControlDB() *sql.DB {
	return s.platformServer().DB
}

func resolveOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (agentTarget, error) {
	node, err := lookupOriginalAgent(r, tx, project, target)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !node.Enabled {
		return agentTarget{}, &releaseError{404, "当前环境未登记此可用节点"}
	}
	return node, err
}

func lookupOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (agentTarget, error) {
	if !validSaltSelector(target) {
		return agentTarget{}, &releaseError{422, "节点必须是确切登记编号、主机名或地址"}
	}
	rows, err := tx.QueryContext(r.Context(), `SELECT id,name,coalesce(address,''),disabled_at IS NULL,
 coalesce(last_seen>clock_timestamp()-interval '2 minutes',false) FROM nodes
 WHERE project_id=$1 AND (id=$2 OR name=$2 OR address=$2) ORDER BY id LIMIT 2 FOR SHARE`, project, target)
	if err != nil {
		return agentTarget{}, err
	}
	defer rows.Close()
	var found agentTarget
	for rows.Next() {
		var item agentTarget
		if err := rows.Scan(&item.ID, &item.Name, &item.Address, &item.Enabled, &item.Online); err != nil {
			return agentTarget{}, err
		}
		if found.ID != "" {
			return agentTarget{}, &releaseError{409, "节点绑定不唯一"}
		}
		found = item
	}
	if err := rows.Err(); err != nil {
		return agentTarget{}, err
	}
	if found.ID == "" {
		return found, sql.ErrNoRows
	}
	return found, nil
}

func originalAgentRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		originalAgentResult(w, 422, nil, "请求字段无效或包含未登记的参数")
		return false
	}
	return true
}

func originalAgentEnvelope(status int, data any, message string) portalInput {
	code := "200"
	if status != 200 {
		code = "201"
	}
	return portalInput{"status": code, "code": code, "msg": message, "data": data}
}

func originalAgentResult(w http.ResponseWriter, status int, data any, message string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, originalAgentEnvelope(status, data, message))
}

func originalAgentFailure(w http.ResponseWriter, err error) {
	var problem *releaseError
	if errors.As(err, &problem) {
		originalAgentResult(w, problem.status, nil, problem.message)
		return
	}
	internalError(w, err)
}

func (a originalAgentAPI) saltProof(r *http.Request, expires int64, encoded string) string {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return ""
	}
	text := fmt.Sprintf("%d\n%s\n%s\n%s\n%s", expires, r.PathValue("project"), r.Header.Get("userid"), tokenDigest(cookie.Value), encoded)
	mac := hmac.New(sha256.New, a.key[:])
	_, _ = io.WriteString(mac, text)
	return strconv.FormatInt(expires, 10) + "." + encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a originalAgentAPI) saltTokenTargets(r *http.Request, token string) (saltScope, bool) {
	var scope saltScope
	if len(token) > 16<<10 {
		return scope, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return scope, false
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	now := time.Now().Unix()
	if err != nil || expires <= now || expires > now+120 ||
		!hmac.Equal([]byte(token), []byte(a.saltProof(r, expires, parts[1]))) {
		return scope, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(raw) == 0 {
		return scope, false
	}
	switch raw[0] {
	case '[':
		err = json.Unmarshal(raw, &scope.Native)
	case '{':
		err = json.Unmarshal(raw, &scope)
	default:
		return scope, false
	}
	return scope, err == nil && len(scope.Native)+len(scope.External) <= legacysystem.MaxSaltTargets
}

func (a originalAgentAPI) originalAgentTx(r *http.Request) (*sql.Tx, error) {
	tx, err := a.server.agentControlDB().BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	if _, err = riskProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "operator"); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (a originalAgentAPI) saltLogin(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Type                   string   `json:"type"`
		HostList               []string `json:"hostList"`
		ExpectedBindingVersion *string  `json:"expectedBindingVersion,omitempty"`
	}
	if !originalAgentRequest(w, r, &input) {
		return
	}
	expected := input.ExpectedBindingVersion
	const changed = "Salt 绑定已变更，请刷新后再试"
	if expected != nil && (len(input.HostList) != 1 || strings.EqualFold(input.Type, "basement")) {
		originalAgentResult(w, 409, nil, changed)
		return
	}
	if strings.EqualFold(input.Type, "basement") {
		a.issueBasement(w, r, input.HostList)
		return
	}
	if !originalSaltType(input.Type) || len(input.HostList) > 32 {
		originalAgentResult(w, 422, nil, "当前支持本地节点会话")
		return
	}
	observation, err := a.readSaltObservation(r, input.HostList, nil)
	if err != nil {
		var problem *releaseError
		if expected != nil && errors.As(err, &problem) && (problem.status == 404 || problem.status == 409 || problem.status == 422) {
			originalAgentResult(w, 409, nil, changed)
			return
		}
		originalAgentFailure(w, err)
		return
	}
	if expected != nil && (len(observation.external) != 1 || observation.external[0].Grant != *expected) {
		originalAgentResult(w, 409, nil, changed)
		return
	}
	scope, err := a.upstreamSaltScope(r, observation, len(input.HostList) > 0)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	now := time.Now().Unix()
	proof := a.saltProof(r, now+120, scope.encode())
	if proof == "" {
		originalAgentResult(w, 401, nil, "本地会话无效")
		return
	}
	perms := []string{"test.ping"}
	if len(scope.External) > 0 && a.canUseSaltFileRules(r, scope) {
		perms = append(perms, "cp.get_file", "jobs.lookup_jid", "file.file_exists", "file.copy", "file.chown", "file.set_mode")
	}
	if len(scope.External) > 0 && a.canUseSaltOps(r, scope) {
		perms = append(perms, "cmd.script", "cp.push", "test.check", "file.check_hash", "file.remote_copy")
		if !slices.Contains(perms, "jobs.lookup_jid") {
			perms = append(perms, "jobs.lookup_jid")
		}
	}
	if r.Header.Get("LiveOps-Role") == "admin" && (scope.Native != nil || len(scope.External) == 0) {
		perms = append(perms, "test.remote", "service.start", "service.stop", "service.reload", "service.status")
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, portalInput{"return": []portalInput{{"start": now, "expire": now + 120, "token": proof,
		"eauth": "liveops", "user": r.Header.Get("userid"), "perms": perms}}})
	auditTarget := "local"
	if len(scope.External) > 0 {
		auditTarget = "registered:" + strconv.Itoa(len(scope.External))
	}
	a.server.recordLegacyAudit(r, "legacy.salt.login", auditTarget)
}

type saltActionInput struct {
	Type            string            `json:"type"`
	Client          string            `json:"client"`
	Function        string            `json:"fun"`
	Targets         json.RawMessage   `json:"tgt"`
	TargetIPs       []json.RawMessage `json:"targetIps"`
	Args            []string          `json:"arg"`
	Token           string            `json:"token"`
	JID             string            `json:"jid"`
	Src             string            `json:"src,omitempty"`
	SrcFileName     string            `json:"srcFileName,omitempty"`
	TgtFileName     string            `json:"tgtFileName,omitempty"`
	ExprForm        string            `json:"expr_form"`
	TargetType      string            `json:"tgt_type"`
	ExpectedBinding *string           `json:"expectedBindingVersion"`
	ExpectedRule    *string           `json:"expectedRuleVersion"`
	VerifyOnly      bool              `json:"verifyOnly,omitempty"`
}

func (a originalAgentAPI) saltAction(w http.ResponseWriter, r *http.Request) {
	var input saltActionInput
	if !originalAgentRequest(w, r, &input) {
		return
	}
	if input.Token == "" {
		input.Token = r.Header.Get("X-Auth-Token")
	}
	if input.ExprForm != "" && input.ExprForm != "list" || input.TargetType != "" && input.TargetType != "list" {
		originalAgentResult(w, 422, nil, "仅支持精确主机列表")
		return
	}
	submitFile := input.Function == "cp.get_file"
	lookupJob := input.Function == "jobs.lookup_jid"
	filePresence := input.Function == "file.file_exists"
	fileBackup := input.Function == "file.copy"
	scopedFile := submitFile || filePresence || fileBackup
	if (input.VerifyOnly && !fileBackup) || (!scopedFile && input.ExpectedRule != nil) || (!scopedFile && !lookupJob && input.ExpectedBinding != nil) ||
		(!lookupJob && input.JID != "") {
		originalAgentResult(w, 422, nil, "本操作不接受这些作业参数")
		return
	}
	if strings.EqualFold(input.Type, "basement") {
		a.directBasementPing(w, r, input.Token, input.Client, input.Function, input.Targets, len(input.Args)+len(input.TargetIPs) != 0)
		return
	}
	scope, valid := a.saltTokenTargets(r, input.Token)
	allowed := scope.local()
	if !valid {
		originalAgentResult(w, 401, nil, "本地节点令牌无效或已过期")
		return
	}
	if originalSaltType(input.Type) && (submitFile || lookupJob) {
		a.saltFileAction(w, r, scope, input)
		return
	}
	if originalSaltType(input.Type) && filePresence {
		a.saltFilePresence(w, r, scope, input)
		return
	}
	if originalSaltType(input.Type) && fileBackup {
		a.saltFileBackup(w, r, scope, input)
		return
	}
	if originalSaltType(input.Type) && input.Function == "cmd.script" {
		a.saltScriptAction(w, r, scope, input)
		return
	}
	if originalSaltType(input.Type) && input.Function == "cp.push" {
		a.saltPushAction(w, r, scope, input)
		return
	}
	if originalSaltType(input.Type) && (input.Function == "file.chown" || input.Function == "file.set_mode") {
		a.saltAttrAction(w, r, scope, input)
		return
	}
	if originalSaltType(input.Type) && input.Function == "test.check" {
		a.saltCheckAction(w, r, scope, input)
		return
	}
	if originalSaltType(input.Type) && input.Function == "file.check_hash" {
		a.saltFileCheckHashAction(w, r, scope, input)
		return
	}
	if originalSaltType(input.Type) && input.Function == "file.remote_copy" {
		a.saltRemoteCopyAction(w, r, scope, input)
		return
	}
	if !originalSaltType(input.Type) ||
		(input.Client != "" && input.Client != "local" && input.Client != "local_async") {
		originalAgentResult(w, 422, nil, "当前节点 API 仅接受已登记本地操作")
		return
	}
	targets, err := originalSaltTargets(input.Targets)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	if input.Function != "test.ping" && len(scope.External) > 0 && scope.Native == nil {
		originalAgentResult(w, 403, nil, "外部 Salt 票据仅授权同步心跳查询")
		return
	}
	switch input.Function {
	case "test.ping":
		if len(input.Args) != 0 || len(scope.External) > 0 && len(input.TargetIPs) != 0 {
			originalAgentResult(w, 422, nil, "心跳查询无需额外参数")
			return
		}
		if len(scope.External) > 0 {
			a.scopedSaltPing(w, r, targets, scope, input.Client)
		} else {
			a.saltPing(w, r, targets, allowed)
		}
	case "test.remote":
		if len(input.Args) != 0 {
			originalAgentResult(w, 422, nil, "连通性检查不接受命令参数")
			return
		}
		a.saltRemoteConnection(w, r, targets, input.TargetIPs, allowed)
	case "service.start", "service.stop", "service.reload", "service.status":
		if len(targets) != 1 || len(input.Args) > 1 || (len(input.Args) == 1 && input.Args[0] != a.server.legacyAppID()) {
			originalAgentResult(w, 422, nil, "服务动作仅接受一个已登记节点和当前应用")
			return
		}
		a.saltService(w, r, targets[0], strings.TrimPrefix(input.Function, "service."), allowed)
	default:
		originalAgentResult(w, 422, nil, "节点操作未登记")
	}
}

func originalSaltTargets(raw json.RawMessage) ([]string, error) {
	var values []string
	if json.Unmarshal(raw, &values) != nil {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return nil, &releaseError{422, "节点集合格式无效"}
		}
		values = []string{value}
	}
	if len(values) == 0 || len(values) > 32 {
		return nil, &releaseError{422, "节点集合数量无效"}
	}
	seen := map[string]bool{}
	for _, id := range values {
		if id == "" || seen[id] {
			return nil, &releaseError{422, "节点为空或重复"}
		}
		seen[id] = true
	}
	return values, nil
}

func (a originalAgentAPI) saltPing(w http.ResponseWriter, r *http.Request, targets []string, allowed map[string]bool) {
	tx, err := a.originalAgentTx(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	results := portalInput{}
	seen := map[string]bool{}
	for _, id := range targets {
		node, err := resolveOriginalAgent(r, tx, r.PathValue("project"), id)
		if err != nil {
			originalAgentFailure(w, err)
			return
		}
		if len(allowed) != 0 && !allowed[node.ID] {
			originalAgentResult(w, 403, nil, "节点不属于此令牌的登记范围")
			return
		}
		if seen[node.ID] {
			originalAgentResult(w, 422, nil, "节点绑定重复")
			return
		}
		seen[node.ID] = true
		results[node.Name] = node.Online
	}
	err = tx.Commit()
	if err != nil {
		internalError(w, err)
		return
	}
	originalAgentResult(w, 200, []portalInput{results}, "success")
	a.server.recordLegacyAudit(r, "legacy.salt.test.ping", strconv.Itoa(len(results)))
}

func (a originalAgentAPI) saltService(w http.ResponseWriter, r *http.Request, target, action string, allowed map[string]bool) {
	tx, err := a.originalAgentTx(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = riskProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "admin"); err != nil {
		originalAgentFailure(w, err)
		return
	}
	node, err := resolveOriginalAgent(r, tx, r.PathValue("project"), target)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	if len(allowed) != 0 && !allowed[node.ID] {
		originalAgentResult(w, 403, nil, "节点不属于此令牌的登记范围")
		return
	}
	if err = tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	id, found, err := a.server.queueNodeAction(r, action, "", "", node.ID)
	if err != nil || !found {
		originalAgentResult(w, 409, nil, "节点服务动作提交失败")
		return
	}
	originalAgentResult(w, 200, portalInput{"id": id, "status": "queued", "node": node.ID}, "操作已提交")
	a.server.recordLegacyAudit(r, "legacy.salt.service."+action, node.ID)
}
