package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"liveops/internal/nodeoperation"
)

const NativeIACScriptExecutor = "native-iac-script"

// IACScriptRule authorizes the digest of a locally installed operation.
// The node must independently register the same file, identity and outputs.
type IACScriptRule struct {
	Environment string   `json:"environment"`
	App         string   `json:"appId"`
	User        string   `json:"execUser"`
	Type        string   `json:"scriptType"`
	Digest      string   `json:"sha256"`
	Outputs     []string `json:"outputs,omitempty"`
}

type IACScriptRegistry map[string]IACScriptRule

func nativeIACScriptKey(env, app, user, digest string) string {
	return resourceNetworkID("iac-agent-script", env, app, user, digest)
}

func (rule IACScriptRule) fingerprint() string {
	return resourceNetworkID(nativeIACScriptKey(rule.Environment, rule.App, rule.User, rule.Digest), rule.Type, iacScriptRegistrationOutputs(rule.Outputs))
}

func (rules IACScriptRegistry) Admits(env, app, user, digest, binding string, names []string) bool {
	rule, ok := rules[nativeIACScriptKey(env, app, user, digest)]
	if !ok || rule.fingerprint() != binding {
		return false
	}
	for _, name := range names {
		if !slices.Contains(rule.Outputs, name) {
			return false
		}
	}
	return true
}

func ParseIACScriptRegistry(raw string) (IACScriptRegistry, error) {
	rules := IACScriptRegistry{}
	if raw == "" {
		return rules, nil
	}
	bad := errors.New("IaC 脚本登记的环境、应用、账号、类型、摘要或输出变量无效")
	if len(raw) > 1<<20 {
		return nil, bad
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	var entries []IACScriptRule
	if err := d.Decode(&entries); err != nil || entries == nil || len(entries) > 256 || d.Decode(new(any)) != io.EOF {
		return nil, bad
	}
	for _, rule := range entries {
		digest, err := hex.DecodeString(rule.Digest)
		if err != nil || len(digest) != 32 || strings.ToLower(rule.Digest) != rule.Digest || !validCloudComputeID(rule.Environment) || !validCloudComputeID(rule.App) || !iacFileUser.MatchString(rule.User) || (rule.Type != "sh" && rule.Type != "shell") || !nodeoperation.ValidIACScriptNames(rule.Outputs) {
			return nil, bad
		}
		key := nativeIACScriptKey(rule.Environment, rule.App, rule.User, rule.Digest)
		if _, exists := rules[key]; exists {
			return nil, bad
		}
		slices.Sort(rule.Outputs)
		rules[key] = rule
	}
	return rules, nil
}

type IACScriptHandoff struct {
	IACAgentBatch
	Rule IACScriptRule
	// Content is used for this environment's script-risk policy. It is never put in an agent payload or job record.
	Content string
}

type IACScriptRejection string

func (e IACScriptRejection) Error() string { return string(e) }

// Explicit Go requests always use the native queue. A legacy Salt request
// keeps its exact installed Salt binding, even when that site later fails.
func (s service) useNativeIACScript(r *http.Request, in document) bool {
	if in.string("agent") == "go" {
		return true
	}
	if in.string("agent") != "saltstack" || len(s.iacAgent.Scripts) == 0 {
		return false
	}
	env, app, user := r.PathValue("project"), appID(r), in.string("execUser")
	content, ok := in["script"].(string)
	if !ok {
		return false
	}
	if _, ok := s.iacAgent.Scripts[nativeIACScriptKey(env, app, user, iacScriptDigest(content))]; !ok {
		return false
	}
	if cloud := s.provider.iacScriptCloud(env, app); cloud != nil {
		if _, err := cloud.registeredSaltCommand(r, user, content); err == nil {
			return false
		}
	}
	return true
}

func (s service) createNativeIACScript(r *http.Request, in document, key iacScriptRetry) (reply, error) {
	ctx := r.Context()
	env, app, actor := r.PathValue("project"), appID(r), r.Header.Get("userid")
	user := in.string("execUser")
	content, ok := in["script"].(string)
	if !ok || len(content) > 128<<10 || strings.TrimSpace(content) == "" || strings.ContainsRune(content, 0) {
		return reply{}, modelError("IaC 脚本内容无效")
	}
	hosts, err := readIACHosts(in["hosts"])
	if err != nil {
		return reply{}, err
	}
	timeout, err := readIACComponentTimeout(in)
	if err != nil {
		return reply{}, err
	}
	digest := iacScriptDigest(content)
	rule, ok := s.iacAgent.Scripts[nativeIACScriptKey(env, app, user, digest)]
	if !ok || s.iacAgent.Nodes == nil || s.iacAgent.QueueScript == nil {
		return reply{}, modelError("当前环境未登记该原生脚本摘要或执行账号")
	}
	bindings, err := bindIACScriptOutputs(in["outputs"], hosts, rule.Outputs)
	if err != nil {
		return reply{}, err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	if result, found, err := s.replayNativeScript(ctx, tx, r, key); found || err != nil {
		return result, err
	}
	useSalt := false
	nodes, err := s.iacAgent.Nodes(ctx, tx, env, app, actor, hosts)
	if err == nil && len(nodes) != len(hosts) && in.string("agent") == "saltstack" && s.iacAgent.SaltNodes != nil && s.iacAgent.QueueSaltScript != nil {
		nodes, err = s.iacAgent.SaltNodes(ctx, tx, env, app, actor, hosts)
		if err == nil && len(nodes) == len(hosts) {
			useSalt = true
		}
	}
	if err != nil {
		return reply{}, err
	}
	if len(nodes) != len(hosts) {
		return reply{}, modelError("节点、最近心跳或环境部署授权无效")
	}
	id := key.id
	if id == "" {
		id = uuid()
	}
	plan := IACAgentBatch{ID: id, Environment: env, App: app, Actor: actor, Hosts: hosts, Nodes: nodes, Timeout: timeout}
	queueFn := s.iacAgent.QueueScript
	if useSalt {
		queueFn = s.iacAgent.QueueSaltScript
	}
	targets, err := queueFn(r, tx, IACScriptHandoff{IACAgentBatch: plan, Rule: rule, Content: content})
	var refusal IACScriptRejection
	if errors.As(err, &refusal) {
		return reply{}, modelError(refusal)
	}
	if err != nil {
		return reply{}, err
	}
	if len(targets) != len(hosts) {
		return reply{}, modelError("脚本队列未登记全部节点")
	}
	now := time.Now().Format(timeFormat)
	job := document{"id": id, "appid": app, "project": env, "createdBy": actor, "type": "script", "agent": in.string("agent"), "executor": NativeIACScriptExecutor,
		"execUser": user, "scriptType": rule.Type, "scriptSHA256": digest, "scriptBinding": rule.fingerprint(), "status": "running", "timeout": timeout, "createdDate": now, "lastUpdatedDate": now, "outputs": document{},
		"jobStatus": document{"totalNum": len(hosts), "initNum": len(hosts), "runningNum": 0, "successNum": 0, "failNum": 0}}
	if key.id != "" {
		job["scriptRequestScope"], job["scriptRequestHash"] = key.scope, key.fingerprint
	}
	if err = saveDocument(ctx, tx, iacJobFamily, id, job); err != nil {
		return reply{}, err
	}
	for _, host := range hosts {
		target := targets[host]
		if target == "" {
			return reply{}, modelError("节点脚本队列未建立")
		}
		sub := document{"id": target, "appid": app, "project": env, "parentJobId": id, "type": "script", "host": host, "jid": target, "scriptJid": target, "status": "queued", "phase": "script", "createdDate": now}
		if len(bindings[host]) > 0 {
			sub[iacScriptOutputBindings] = bindings[host]
		}
		setIACLog(sub, "queued", "固定脚本已登记，等待本机校验并领取")
		if err = saveDocument(ctx, tx, iacSubJobFamily, target, sub); err != nil {
			return reply{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "iac.job.create", id)
	return reply{Code: "200", Data: document{"jobId": id}}, nil
}

// IACScriptOutputNames exposes the exact variables (never the consumer's
// aliases) for one native assignment. Callers already locked its basic job.
func IACScriptOutputNames(ctx context.Context, tx *sql.Tx, env, app, job, target, host string) ([]string, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT coalesce(payload->'scriptOutputBindings','{}'::jsonb) FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'parentJobId'=$3 AND payload->>'project'=$4 AND payload->>'appid'=$5 AND payload->>'host'=$6 AND payload->>'jid'=$2", iacSubJobFamily, target, job, env, app, host).Scan(&raw)
	if err != nil {
		return nil, err
	}
	values, err := decodeDocument(raw)
	if err != nil {
		return nil, err
	}
	return nativeIACScriptNames(values)
}

func nativeIACScriptNames(aliases document) ([]string, error) {
	seen := map[string]bool{}
	var names []string
	for _, item := range aliases {
		name, ok := item.(string)
		if !ok {
			return nil, modelError("节点脚本输出登记无效")
		}
		if !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	slices.Sort(names)
	if !nodeoperation.ValidIACScriptNames(names) {
		return nil, modelError("节点脚本输出登记无效")
	}
	return names, nil
}
