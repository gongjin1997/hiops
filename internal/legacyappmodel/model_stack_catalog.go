package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"liveops/internal/legacysystem"
)

const catalogStepType = "createStack"
const catalogPlugin = "local-model-catalog"
const catalogBindingPrefix = "stack-catalog:"

var catalogPath = regexp.MustCompile(`^(/[^/!\\:*"<>|]+)+/?$`)
var catalogHostsKey = regexp.MustCompile(`^\$\{([\w.]+)\}$`)

type catalogStep struct {
	ModelID  string   `json:"modelId"`
	Spec     document `json:"spec,omitempty"`
	Disabled bool     `json:"disabled,omitempty"`
	Result   string   `json:"result,omitempty"`
	GroupID  string   `json:"groupId,omitempty"`
}

func validateCatalogStep(step document) error {
	for _, key := range []string{"groupId", "groupName", "processRule", "runUser"} {
		value, ok := step[key].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return modelError(key + "不能为空")
		}
	}
	for _, key := range []string{"workPath", "logPath"} {
		if !catalogPath.MatchString(step.string(key)) {
			return modelError(key + "须为有效的绝对路径")
		}
	}
	if _, ok := cloudELBInteger(step["port"], 65535); !ok {
		return modelError("运维堆栈端口须在 1 到 65535 之间")
	}
	cmds, ok := cloudELBObjects(step["command"])
	if !ok {
		return modelError("运维堆栈操作定义须为数组")
	}
	for _, cmd := range cmds {
		if strings.TrimSpace(cmd.string("name")) == "" {
			return modelError("操作定义名称不能为空")
		}
	}
	return nil
}

// The template DTO requires groupId, but the model creates its own group. The
// source receipt and the actor belong to the admitted job, independently of the
// public task. Nested operation descriptions are stored as metadata.
func catalogStepBody(step, job document) document {
	port, _ := cloudELBInteger(step["port"], 65535)
	fields := document{"port": strconv.Itoa(port), "hostInfos": step["hostInfos"]}
	replacements := []string{"[userid]", job.string("createBy"), "[appid]", job.string("appId")}
	if enterprise := job.string("enterpriseId"); enterprise != "" {
		replacements = append(replacements, "[enterpriseId]", enterprise)
	}
	replace := strings.NewReplacer(replacements...)
	for _, key := range []string{"groupName", "processRule", "runUser", "workPath", "logPath"} {
		fields[key] = replace.Replace(step.string(key))
	}
	cmds, _ := cloudELBObjects(step["command"])
	commands := make([]document, 0, len(cmds))
	for _, cmd := range cmds {
		item := document{"name": cmd["name"]}
		// Keep the explicit file selector supplied by the editor. Historical
		// templates that omitted type continue to create ordinary commands.
		if cmd.string("type") == "config" {
			item["type"] = "config"
		}
		if cmd["script"] != nil {
			item["script"] = cmd["script"]
		}
		commands = append(commands, item)
	}
	fields["command"] = commands
	return fields
}

// CommonServiceHelp resolves hostInfos separately from normal and merge fields.
// An unresolved or empty list supplies the original default host record. Only
// the two identity fields from the selected job input go into the catalog.
func catalogStepHosts(spec document, inputs map[string]document) []document {
	raw := spec["hostInfos"]
	if reference, ok := raw.(string); ok {
		if match := catalogHostsKey.FindStringSubmatch(reference); match != nil {
			raw = inputs[match[1]]["value"]
		}
	}
	if text, ok := raw.(string); ok {
		var list []document
		if json.Unmarshal([]byte(text), &list) == nil {
			raw = list
		}
	}
	hosts, _ := cloudELBObjects(raw)
	if len(hosts) == 0 {
		return []document{{"hostName": "default", "ip": "default"}}
	}
	return hosts
}

func (s service) catalogBindingFor(app string) string {
	if s.parameterEnvironment == "" || app == "" || app != s.parameterApp {
		return ""
	}
	return catalogBindingPrefix + resourceNetworkID(s.parameterEnvironment, app)
}

// The origin operation and both native catalog write routes use the same local
// account. For mutation the first check holds the environment's policy lock
// until the catalog, host logs and task receipt commit in this transaction.
func (s service) canRecordStack(ctx context.Context, tx *sql.Tx, app, actor, origin string, stable bool) (bool, error) {
	if s.catalogBindingFor(app) == "" {
		return false, nil
	}
	for _, action := range []string{origin, StackPrefix + "/addGroup", StackPrefix + "/addStack"} {
		allowed, err := s.canDeployStack(ctx, tx, actor, action, stable)
		if err != nil || !allowed {
			return false, err
		}
		stable = false
	}
	return true, nil
}

func checkCatalogScriptRules(ctx context.Context, tx *sql.Tx, spec document) error {
	commands, _ := cloudELBObjects(spec["command"])
	var rules legacysystem.ScriptRules
	loaded := false
	for _, command := range commands {
		content := command.string("script")
		kind := command.string("type")
		if content == "" || kind != "" && !strings.EqualFold(kind, "script") {
			continue
		}
		if !loaded {
			var err error
			rules, err = legacysystem.ReadScriptRules(ctx, tx)
			if err != nil {
				return err
			}
			loaded = true
		}
		if _, err := rules.Check(&content); err != nil {
			return modelError("操作[" + command.string("name") + "]" + err.Error())
		}
	}
	return nil
}
