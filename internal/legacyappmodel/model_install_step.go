package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"gopkg.in/yaml.v3"
)

const (
	modelInstallPlugin    = "local-model-minion"
	modelInstallPrefix    = "model-install-v1:"
	modelInstallJobPrefix = "model-install-"
	ModelInstallIDPrefix  = "model-minion-"
)

type modelInstallSpec struct {
	Master, Address, Name, Output string
	Timeout                       int
}

type admittedInstallStep struct {
	Disabled bool `json:"disabled,omitempty"`
	Spec     modelInstallSpec
	Result   string `json:"result,omitempty"`
}

func modelInstallBinding(env, app string) string {
	return modelInstallPrefix + resourceNetworkID(env, app)
}

func (s service) canInstallModelNode(ctx context.Context, tx *sql.Tx, app, actor, action string) (bool, error) {
	b := s.iacInstallMinion
	if b.AuthorizeModel == nil || b.AdmitModel == nil || b.Observe == nil || s.parameterEnvironment == "" || s.parameterApp != app {
		return false, nil
	}
	return b.AuthorizeModel(ctx, tx, s.parameterEnvironment, app, actor, action)
}

func deploymentInstallSpec(step document) (modelInstallSpec, error) {
	spec := modelInstallSpec{Master: step.string("masterIp"), Address: step.string("minionIp"), Name: step.string("minionHostName"), Output: step.string("outParam")}
	if err := validateInstallTarget(spec, true); err != nil {
		return spec, err
	}
	n := len(utf16.Encode([]rune(spec.Output)))
	if n < 2 || n > 32 || strings.TrimSpace(spec.Output) != spec.Output || strings.ContainsFunc(spec.Output, unicode.IsControl) {
		return spec, modelError("安装步骤的输出参数名须为 2 至 32 个字符")
	}
	if step["timeOut"] != nil {
		t, err := strconv.Atoi(step.string("timeOut"))
		if err != nil || t < 0 || t > 604800 {
			return spec, modelError("安装步骤的超时秒数无效")
		}
		if t == 0 {
			t = originalControlTimeout
		}
		spec.Timeout = t
	}
	return spec, nil
}

func validateInstallTarget(spec modelInstallSpec, expressions bool) error {
	for _, field := range []struct {
		name, value string
		valid       func(string) bool
	}{
		{"masterIp", spec.Master, validInstallMinionIP}, {"minionIp", spec.Address, validInstallMinionIP},
		{"minionHostName", spec.Name, func(v string) bool { return len(v) <= 253 && installMinionHostName.MatchString(v) }},
	} {
		if field.value == "" || len(field.value) > 512 {
			return modelError("模型节点安装字段缺失或过长 " + field.name)
		}
		if expressions && controlVariable.MatchString(field.value) {
			continue
		}
		if !field.valid(field.value) {
			return modelError("模型节点安装字段无效 " + field.name)
		}
	}
	return nil
}

// Remove only the old remote-login fields. Preserve unrelated steps and the
// exact text of common YAML unless it actually contains credentials to omit.
func stripModelInstallCredentials(step document) error {
	_, err := cleanInstallFields(step, 0, nil)
	return err
}

func cleanInstallFields(step document, depth int, removed map[string]bool) (bool, error) {
	switch step.string("stepType") {
	case "installMinion":
		return removeInstallLoginFields(step, removed, "pwd", "user", "portal"), nil
	case "installBasement":
		changed := removeInstallLoginFields(step, removed, "pwd", "user", "sshPort")
		hostsChanged, err := cleanBasementAgentHosts(step, removed)
		// Older templates may contain incomplete, unparseable host text.
		// Drop it from the read view so another model can still be listed.
		// Explicit edits continue to report an invalid host list.
		if err != nil && removed != nil {
			removeInstallLoginFields(step, removed, "agentHosts")
			return true, nil
		}
		return changed || hostsChanged, err
	case "common":
	default:
		return false, nil
	}
	raw := step.string("yamlString")
	if raw == "" {
		return false, nil
	}
	if depth >= 30 || len(utf16.Encode([]rune(raw))) > 20000 {
		return false, modelError("组合步骤超过嵌套或长度限制")
	}
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var body map[string]any
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
		if strings.Contains(raw, "installBasement") && removed != nil {
			removeInstallLoginFields(step, removed, "yamlString")
			return true, nil
		}
		if strings.Contains(raw, "installMinion") || strings.Contains(raw, "installBasement") {
			return false, modelError("包含节点安装的组合步骤须为单个有效 YAML 对象")
		}
		return false, nil
	}
	children, _ := body["steps"].([]any)
	changed := false
	for _, item := range children {
		child, _ := item.(map[string]any)
		ok, err := cleanInstallFields(document(child), depth+1, removed)
		if err != nil {
			return false, err
		}
		changed = changed || ok
	}
	if changed {
		// JSON is valid single-document YAML. Encoding the decoded object also
		// drops comments around removed login fields without copying their text.
		raw, err := json.Marshal(body)
		if err != nil {
			return false, modelError("节点安装组合步骤无法保存")
		}
		step["yamlString"] = string(raw)
	}
	return changed, nil
}

// Previously generated declarations for pwd/user/portal must not require a
// secret on a subsequent run. Keep independently declared or still-used inputs.
func normalizeInstallDeclarations(model document, steps []document) error {
	removed := map[string]map[string]bool{}
	for _, step := range steps {
		keys := map[string]bool{}
		if _, err := cleanInstallFields(step, 0, keys); err != nil {
			return err
		}
		for key := range keys {
			if removed[key] == nil {
				removed[key] = map[string]bool{}
			}
			removed[key]["["+step.string("stepName")+"]步骤使用参数."] = true
		}
	}
	if len(removed) == 0 {
		return nil
	}
	current, _ := deriveParameters(steps)
	for _, p := range current {
		delete(removed, p.string("name"))
	}
	if len(removed) == 0 {
		return nil
	}
	old := model.objects("stepParams")
	next := make([]any, 0, len(old))
	for _, param := range old {
		if len(param) == 3 && removed[param.string("name")][param.string("desc")] {
			continue
		}
		next = append(next, map[string]any(param))
	}
	model["stepParams"] = next
	return nil
}

func modelInstallDuration(step modelInstallSpec, job document) time.Duration {
	seconds := step.Timeout
	if seconds == 0 {
		seconds, _ = strconv.Atoi(job.string("timeOut"))
	}
	if seconds < 1 || seconds > 604800 {
		seconds = originalControlTimeout
	}
	return time.Duration(seconds) * time.Second
}

type verifiedInstallHost struct {
	Name, Address string
}

func (host verifiedInstallHost) value() []any {
	return []any{map[string]any{"hostName": host.Name, "ip": host.Address, "desc": "true"}}
}

func (host verifiedInstallHost) matches(input document) bool {
	if input.string("type") != "hosts" {
		return false
	}
	hosts, err := controlHosts(input)
	return err == nil && len(hosts) == 1 && hosts[0].string("hostName") == host.Name &&
		hosts[0].string("ip") == host.Address && hosts[0].string("desc") == "true"
}

func (work *runtimeWork) publishModelInstallOutput(inputs map[string]document, name string, host verifiedInstallHost) {
	work.removeHostOutputAliases(inputs, name)
	if work.minionOutputs == nil {
		work.minionOutputs = make(map[string]verifiedInstallHost)
	}
	work.minionOutputs[name] = host
	inputs[name] = document{"key": name, "type": "hosts", "value": host.value()}
}

// Ordinary and protected inputs stay private. Publish only the host tuple
// actually verified for this installation while it is the current value.
func modelInstallOutputMetadata(work runtimeWork, inputs map[string]document) []document {
	items := runtimeWorkInputMetadata(inputs, nil)
	for _, item := range items {
		key := item.string("key")
		if ecsOutputMatches(work, key, inputs[key]) {
			item["name"], item["value"] = key, inputs[key]["value"]
		}
		if digest := work.eksOutputs[key]; digest != "" && inputs[key].string("type") == "string" {
			if value, ok := inputs[key]["value"].(string); ok && digest == xacOutputDigest(value) {
				item["name"], item["value"] = key, value
			}
		}
		if repo, ok := work.ecrOutputs[key]; ok && repo.matches(inputs[key]) {
			item["name"], item["value"] = key, repo
		}
		if hosts, ok := work.basementOutputs[key]; ok && basementOutputMatches(inputs[key], hosts) {
			item["name"], item["value"] = key, publicBasementHosts(hosts)
		}
		if host, ok := work.minionOutputs[key]; ok && host.matches(inputs[key]) {
			item["value"] = host.value()
		}
	}
	return items
}

func installBusinessFailure(err error) bool {
	var rejected IACInstallRejection
	var invalid modelError
	return errors.As(err, &rejected) || errors.As(err, &invalid)
}
