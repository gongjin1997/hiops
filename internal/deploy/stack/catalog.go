package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	execpkg "hiops/internal/exec"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

var catalogPath = regexp.MustCompile(`^(/[^/!\\:*"<>|]+)+/?$`)
var catalogHostsKey = regexp.MustCompile(`^\$\{([\w.]+)\}$`)

func ValidateCatalogStep(step contract.Document) error {
	for _, key := range []string{"groupId", "groupName", "processRule", "runUser"} {
		value, ok := step[key].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return contract.ModelError(key + "不能为空")
		}
	}
	for _, key := range []string{"workPath", "logPath"} {
		if !catalogPath.MatchString(step.String(key)) {
			return contract.ModelError(key + "须为有效的绝对路径")
		}
	}
	if _, ok := runconfig.CloudELBInteger(step["port"], 65535); !ok {
		return contract.ModelError("运维堆栈端口须在 1 到 65535 之间")
	}
	cmds, ok := runconfig.CloudELBObjects(step["command"])
	if !ok {
		return contract.ModelError("运维堆栈操作定义须为数组")
	}
	for _, cmd := range cmds {
		if strings.TrimSpace(cmd.String("name")) == "" {
			return contract.ModelError("操作定义名称不能为空")
		}
	}
	return nil
}

// The template DTO requires groupId, but the model creates its own group. The
// source receipt and the actor belong to the admitted job, independently of the
// public task. Nested operation descriptions are stored as metadata.
func CatalogStepBody(step, job contract.Document) contract.Document {
	port, _ := runconfig.CloudELBInteger(step["port"], 65535)
	fields := contract.Document{"port": strconv.Itoa(port), "hostInfos": step["hostInfos"]}
	replacements := []string{"[userid]", job.String("createBy"), "[appid]", job.String("appId")}
	if enterprise := job.String("enterpriseId"); enterprise != "" {
		replacements = append(replacements, "[enterpriseId]", enterprise)
	}
	replace := strings.NewReplacer(replacements...)
	for _, key := range []string{"groupName", "processRule", "runUser", "workPath", "logPath"} {
		fields[key] = replace.Replace(step.String(key))
	}
	cmds, _ := runconfig.CloudELBObjects(step["command"])
	commands := make([]contract.Document, 0, len(cmds))
	for _, cmd := range cmds {
		item := contract.Document{"name": cmd["name"]}
		// Keep the explicit file selector supplied by the editor. Historical
		// templates that omitted type continue to create ordinary commands.
		if cmd.String("type") == "config" {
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
func catalogStepHosts(spec contract.Document, inputs map[string]contract.Document) []contract.Document {
	raw := spec["hostInfos"]
	if reference, ok := raw.(string); ok {
		if match := catalogHostsKey.FindStringSubmatch(reference); match != nil {
			raw = inputs[match[1]]["value"]
		}
	}
	if text, ok := raw.(string); ok {
		var list []contract.Document
		if json.Unmarshal([]byte(text), &list) == nil {
			raw = list
		}
	}
	hosts, _ := runconfig.CloudELBObjects(raw)
	if len(hosts) == 0 {
		return []contract.Document{{"hostName": "default", "ip": "default"}}
	}
	return hosts
}

func (s Service) CatalogBindingFor(app string) string {
	if s.ParameterEnvironment == "" || app == "" || app != s.ParameterApp {
		return ""
	}
	return contract.CatalogBindingPrefix + contract.ResourceNetworkID(s.ParameterEnvironment, app)
}

// The origin operation and both native catalog write routes use the same local
// account. For mutation the first check holds the environment's policy lock
// until the catalog, host logs and task receipt commit in this transaction.
func (s Service) CanRecordStack(ctx context.Context, tx *sql.Tx, app, actor, origin string, stable bool) (bool, error) {
	if s.CatalogBindingFor(app) == "" {
		return false, nil
	}
	for _, action := range []string{origin, contract.StackPrefix + "/addGroup", contract.StackPrefix + "/addStack"} {
		allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, actor, action, stable)
		if err != nil || !allowed {
			return false, err
		}
		stable = false
	}
	return true, nil
}

func checkCatalogScriptRules(ctx context.Context, tx *sql.Tx, spec contract.Document) error {
	commands, _ := runconfig.CloudELBObjects(spec["command"])
	var rules execpkg.ScriptRules
	loaded := false
	for _, command := range commands {
		content := command.String("script")
		kind := command.String("type")
		if content == "" || kind != "" && !strings.EqualFold(kind, "script") {
			continue
		}
		if !loaded {
			var err error
			rules, err = execpkg.ReadScriptRules(ctx, tx)
			if err != nil {
				return err
			}
			loaded = true
		}
		if _, err := rules.Check(&content); err != nil {
			return contract.ModelError("操作[" + command.String("name") + "]" + err.Error())
		}
	}
	return nil
}
