package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/configupdate"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

// A request reads the current environment once, including for all members of a
// run group. Only types in the resulting step library can enter a deployment.
type stepAvailability struct {
	envID     string
	items     []execution.ExecutorDescriptor
	byType    map[string]execution.ExecutorDescriptor
	supported map[string]bool
	databases map[string]bool
}

func listedStep(d execution.ExecutorDescriptor) bool {
	return d.Implemented && !d.Deprecated && !d.InternalOnly
}

func (s *Service) loadStepAvailability(ctx context.Context, envID string, envDB *sql.DB, appID string) (*stepAvailability, error) {
	if s.ControlDB == nil || envDB == nil || s.ExecutionService == nil || s.ExecutionService.Registry == nil {
		return nil, errors.New("部署步骤可用性检查未初始化")
	}
	var agent, salt, script, synced bool
	var clusterConfig []byte
	err := s.ControlDB.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM node_agents WHERE project_id=$1 AND disabled_at IS NULL AND retired_at IS NULL AND last_seen >= now() - `+agentproto.OnlineWindowSQL+`),
		(SELECT config FROM env_integrations WHERE scope=$1 AND kind='k8s_cluster' AND enabled)`, envID).Scan(&agent, &clusterConfig)
	if err != nil {
		return nil, err
	}
	err = envDB.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM node_salt_masters),
		EXISTS(SELECT 1 FROM ops_scripts WHERE appid=$1 AND script_status='approved')`, appID).Scan(&salt, &script)
	if err != nil {
		return nil, err
	}

	if agent && script {
		err = envDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts s
 JOIN ops_node_script_sync a ON a.project_id=$1 AND a.synced_revision>=s.registry_revision AND a.synced_digests @> jsonb_build_array(lower(s.sha256))
 JOIN node_agents n ON n.id=a.node_id AND n.name=a.node_name AND n.project_id=a.project_id
 WHERE s.appid=$2 AND s.script_status='approved' AND s.execute_user<>'' AND lower(s.type) IN ('shell','sh')
 AND n.disabled_at IS NULL AND n.retired_at IS NULL AND n.last_seen>=now()-`+agentproto.OnlineWindowSQL+`)`, envID, appID).Scan(&synced)
		if err != nil {
			return nil, err
		}
	}
	names, err := databaseNames(ctx, s.ControlDB, envID)
	if err != nil {
		return nil, err
	}
	raw := s.ExecutionService.Registry.List()
	a := &stepAvailability{
		envID: envID, databases: names,
		items:     make([]execution.ExecutorDescriptor, 0, len(raw)),
		byType:    make(map[string]execution.ExecutorDescriptor, len(raw)),
		supported: make(map[string]bool, len(raw)),
	}
	for _, d := range raw {
		if !listedStep(d) {
			continue
		}
		// Type support is independent of this environment's live prerequisites.
		a.supported[d.Type] = true
		d.UnavailableReason, d.FixPath = "", ""
		switch d.Type {
		case execution.APICallType:
			if !s.apiPlatform().Available(ctx, envID, appID) {
				continue
			}

		case configupdate.Type:
			if keyring.ValidateRequiredCredentialKey(s.ConfigCredentialKey) != nil {
				continue
			}
			ready, err := configupdate.Available(ctx, envDB, envID, appID)
			if err != nil {
				return nil, err
			}
			if !ready {
				continue
			}
			d.Requires = []string{"configuration_item"}
		case "sendFile", "script":
			d.Requires = []string{"host_channel"}
			if d.Type == "script" {
				d.Requires = append(d.Requires, "registered_script")
			}
			if !agent && !salt {
				d.UnavailableReason = "本环境还没有在线的执行节点或 Salt 主控"
				d.FixPath = "/console/env/" + envID + "/assets/nodes"
			} else if d.Type == "script" && !script {
				d.UnavailableReason = "本环境还没有可用的已登记脚本"
				d.FixPath = "/console/env/" + envID + "/ops/scripts"
			}
		case "sqlTool":
			d.Requires = []string{"database_connection"}
			if len(names) == 0 {
				d.UnavailableReason = "本环境尚未登记数据库连接"
				d.FixPath = "/console/admin/environments/" + envID + "/database-connections"
			}
		case "containerDeploy":
			d.Requires = []string{"k8s_cluster"}
			if !environment.K8sClusterConfigured(clusterConfig) {
				d.UnavailableReason = "本环境尚未配置并启用容器集群"
				d.FixPath = "/console/admin/environments/" + envID + "/k8s"
			}
		}
		if hoststep.Fields(d.Type) != nil {
			d.Requires = []string{"host_channel", "registered_script"}
			switch {
			case d.Type == "addUser" && keyring.ValidateRequiredCredentialKey(s.ConfigCredentialKey) != nil:
				d.UnavailableReason = hoststep.MissingKey
				d.FixPath = "/console/admin/environments/" + envID
			case !agent:
				d.UnavailableReason = "本环境还没有在线的 Go Agent"
				d.FixPath = "/console/env/" + envID + "/assets/nodes"
			case !script || !synced:
				d.UnavailableReason = "请登记执行账号及 Shell 脚本并同步至在线 Go Agent"
				d.FixPath = "/console/env/" + envID + "/ops/scripts"
			}
		}
		d.Available = d.UnavailableReason == ""
		a.items = append(a.items, d)
		a.byType[d.Type] = d
	}
	return a, nil
}

// These two entries deliberately disappear from the library when their
// prerequisites cannot be confirmed. A stored step may still refer to them.
// Only give guidance for that step, never expose rules, items or credentials.
func conditionalStepReason(typ string, supported bool) string {
	switch typ {
	case execution.APICallType:
		if supported {
			return "未能确认本环境的接口调用条件，请核对环境管理中的接口调用规则和授权，或替换此步骤"
		}
		return "当前未启用受控接口调用能力，请联系管理员核对或替换此步骤"
	case configupdate.Type:
		if supported {
			return "本环境暂不能更新配置，请核对配置中心的普通配置项和授权，或替换此步骤"
		}
		return "当前未启用配置更新能力，请联系管理员核对或替换此步骤"
	}
	return ""
}

// Check the same serialized input that will be dispatched, including when
// the template has been edited or deleted since the stack was created.
func (a *stepAvailability) checkStep(fields *httpx.FieldErrors, member, index int, typ string, input json.RawMessage) {
	path := fmt.Sprintf("steps[%d]", index)
	label := fmt.Sprintf("第 %d 步", index+1)
	if member > 0 {
		path = fmt.Sprintf("members[%d].%s", member-1, path)
		label = fmt.Sprintf("运行组第 %d 个成员的%s", member, label)
	}
	d, listed := a.byType[typ]
	switch {
	case typ == "":
		fields.Add(path+".type", label+" 缺少步骤类型，请先按统一步骤格式适配旧模板")
	case !listed:
		if reason := conditionalStepReason(typ, a.supported[typ]); reason != "" {
			fields.Add(path+".type", label+" "+reason)
		} else {
			fields.Add(path+".type", label+" 的步骤类型已停用或不支持部署，请替换为步骤库中的可用类型")
		}
	case typ == "sqlTool":
		if !legacyDatabaseStep(input) {
			checkDatabaseStep(fields, path+".config", label, input, a.databases)
		}
	case !d.Available:
		fields.Add(path+".type", fmt.Sprintf("%s（%s）%s，请前往 %s 配置", label, d.DisplayName, d.UnavailableReason, d.FixPath))
	}
	if typ == "containerDeploy" {
		// The container executor accepts an explicit environment override.
		var config struct {
			EnvID string `json:"envId"`
		}
		err := json.Unmarshal(input, &config)
		target := strings.TrimSpace(config.EnvID)
		if err != nil || (target != "" && target != a.envID) {
			fields.Add(path+".config.envId", label+" 的容器部署环境必须与当前环境一致，请清空此字段或选择当前环境")
		}
	}
}

func (a *stepAvailability) retryFields(run execution.Run, stepID string) []httpx.FieldError {
	// Leave invalid run states and step selections to the kernel's conflict checks.
	if run.Status == execution.StatusRunning || run.Status == execution.StatusPending {
		return nil
	}
	var fields httpx.FieldErrors
	matched := false
	for _, step := range run.Steps {
		selected := stepID == "" || step.ID == stepID || step.StepKey == stepID
		switch step.Status {
		case execution.StatusCancelled:
			// RetryRun resets all cancelled steps, even on a targeted retry.
		case execution.StatusFailed, execution.StatusManualIntervention:
			if !selected {
				continue
			}
		default:
			continue
		}
		matched = matched || selected
		a.checkStep(&fields, 0, step.Position, step.ExecutorType, step.Input)
	}
	if !matched {
		return nil
	}
	return fields.List()
}
