package model

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/deploy/apicall"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/stack"
)

func QueryParams(in contract.Document) []string {
	keys := make(map[string]bool)
	out := make([]string, 0)
	for name, value := range in {
		if name == "script" {
			continue
		}
		b, _ := json.Marshal(value)
		for _, match := range contract.QueryParameterRegex.FindAllStringSubmatch(string(b), -1) {
			if !keys[match[1]] {
				keys[match[1]] = true
				out = append(out, match[1])
			}
		}
	}
	sort.Strings(out)
	return out
}

func PrepareSteps(ctx context.Context, tx *sql.Tx, app, id string, model contract.Document, steps []contract.Document) error {
	if len(steps) == 0 {
		return contract.ModelError("执行步骤参数steps不能为空!")
	}
	if len(steps) > 1000 {
		return contract.ModelError("执行步骤数量超出限制")
	}
	startNames := make(map[string]bool)
	for i, step := range steps {
		if step == nil {
			return contract.StepError(i+1, step, "数据格式必须为 JSON 对象")
		}
		if strings.TrimSpace(step.String("stepName")) == "" {
			return contract.StepError(i+1, step, "步骤名称不能为空")
		}
		if err := contract.StripModelInstallCredentials(step); err != nil {
			return contract.StepError(i+1, step, err.Error())
		}
		if err := ValidateStep(step); err != nil {
			return contract.StepError(i+1, step, err.Error())
		}
		for _, key := range []string{"params", "steps", "isError"} {
			delete(step, key)
		}
		if step.String("stepType") != "app" {
			delete(step, "amVersion")
		}
		if raw, ok := step["disable"]; ok && raw != nil {
			if b, ok := raw.(bool); ok {
				step["disable"] = b
			} else {
				return contract.StepError(i+1, step, "禁用标记须为布尔值")
			}
		}
		rawHostInfos := step.String("hostInfos")
		if !contract.HostParameterRegex.MatchString(rawHostInfos) {
			step["hostInfos"] = `[{"hostName":"default","ip":"default"}]`
		}
		if err := contract.ValidateAttachmentReference(ctx, tx, app, step); err != nil {
			return err
		}
		switch step.String("stepType") {
		case "startStep":
			name := step.String("stepName")
			if startNames[name] {
				return contract.ModelError("存在多个开始步骤名相同！")
			}
			startNames[name] = true
		case "app", "sleepStep":
			if err := checkTemplateReference(ctx, tx, app, id, model, step); err != nil {
				return err
			}
		case "script":
			if disabled, _ := step["disable"].(bool); !disabled {
				if err := validateScriptStepRegistrationTx(ctx, tx, app, step, extractStaticStepHosts(rawHostInfos, step)); err != nil {
					return contract.StepError(i+1, step, err.Error())
				}
			}
		case "sendAPI":
			if disabled, _ := step["disable"].(bool); !disabled {
				if err := apicall.ValidateSendAPIStepRuleAtSaveTx(ctx, tx, app, step.String("apiUrl")); err != nil {
					return contract.StepError(i+1, step, err.Error())
				}
			}
		}
	}
	model["steps"] = steps
	model["stepParams"], model["assAmIds"] = contract.DeriveParameters(steps)
	return nil
}

func checkTemplateReference(ctx context.Context, tx *sql.Tx, app, id string, model, step contract.Document) error {
	if step.String("stepType") == "app" {
		childID := step.String("amId")
		childVer := strings.TrimSpace(step.String("amVersion"))
		parentType := strings.ToLower(model.String("amType"))
		stepAmType := strings.ToLower(step.String("amType"))
		allowedChildType := stepAmType == "app" || stepAmType == "component" || stepAmType == "infra"
		if childID == id || (parentType != "cluster" && parentType != "component" && parentType != "infra") || !allowedChildType {
			return contract.ModelError("组合模板只能引用可访问的基础模板")
		}
		child, err := FindModelForDeployment(ctx, tx, app, childID, childVer)
		childType := ""
		if child != nil {
			childType = strings.ToLower(child.String("amType"))
		}
		if errors.Is(err, sql.ErrNoRows) || (err == nil && childType != "app" && childType != "component" && childType != "infra") {
			return contract.ModelError("所引用的基础模板不存在或不可访问")
		}
		if err != nil {
			return err
		}
		// Use the original selected values if present. The base template controls the parameter names.
		if _, exists := step["stepParams"]; !exists {
			step["stepParams"] = child["stepParams"]
		}
		return nil
	}
	startID := step.String("startAmId")
	if startID == id {
		return contract.ModelError("暂停模块中依赖模板不可引用自身")
	}
	dependency, err := contract.FindDocument(ctx, tx, contract.ModelFamily, startID, "amId", app, true)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.ModelError("暂停模块中依赖模板不存在")
	}
	if err != nil {
		return err
	}
	name := step.String("startName")
	for _, start := range dependency.Objects("steps") {
		if start.String("stepType") == "startStep" && start.String("stepName") == name {
			return nil
		}
	}
	return contract.ModelError("暂停模块中依赖的开始步骤不存在")
}

func ValidateStep(step contract.Document) error {
	if step.String("stepType") == "updateConfig" {
		if _, err := contract.ReadModelUpdateConfigItems(step); err != nil {
			return err
		}
	}
	kind := step.String("stepType")
	rule, known := StepRules[kind]
	if !known {
		if strings.TrimSpace(kind) == "" {
			return contract.ModelError("step类型不能为空")
		}
		return contract.ModelError(contract.RetiredStepTypeLabel + ": " + kind)
	}
	if kind == "installMinion" {
		_, err := install.DeploymentInstallSpec(step)
		return err
	}
	if kind == contract.CatalogStepType {
		return stack.ValidateCatalogStep(step)
	}
	if kind == contract.SQLToolStepType {
		if named, err := contract.ValidateSQLReference(step); named {
			return err
		}
	}
	for _, key := range rule.blank {
		if strings.TrimSpace(step.String(key)) == "" {
			return contract.ModelError(key + "不能为空")
		}
	}
	for _, key := range rule.present {
		if step[key] == nil {
			return contract.ModelError(key + "不能为空")
		}
	}
	for _, key := range rule.nonempty {
		value, ok := step[key].([]any)
		if !ok || len(value) == 0 {
			return contract.ModelError(key + "须为非空数组")
		}
	}
	if step.String("stepType") == "app" {
		params, ok := step["stepParams"].([]any)
		if !ok {
			return contract.ModelError("stepParams须为数组")
		}
		for _, value := range params {
			param, ok := value.(map[string]any)
			if !ok || strings.TrimSpace(contract.Document(param).String("name")) == "" {
				return contract.ModelError("stepParams包含无效参数")
			}
		}
	}
	if step.String("stepType") == "sleepStep" && step.String("skip") != "" && !contract.ParameterRegex.MatchString(step.String("skip")) {
		return contract.ModelError("skip字段必须是变量")
	}
	return nil
}

type StepRule struct {
	blank, present, nonempty []string
}

func extractStaticStepHosts(rawHostInfos string, step contract.Document) []string {
	seen := map[string]bool{}
	var out []string
	add := func(host string) {
		host = strings.TrimSpace(host)
		if host == "" || host == "default" || strings.Contains(host, "${") || seen[host] {
			return
		}
		seen[host] = true
		out = append(out, host)
	}
	if strings.HasPrefix(strings.TrimSpace(rawHostInfos), "[") {
		var items []map[string]any
		if json.Unmarshal([]byte(rawHostInfos), &items) == nil {
			for _, item := range items {
				if h, ok := item["hostName"].(string); ok {
					add(h)
				}
			}
		}
	}
	for _, key := range []string{"hosts", "targetHosts"} {
		if list, ok := step[key].([]any); ok {
			for _, v := range list {
				if h, ok := v.(string); ok {
					add(h)
				}
			}
		}
	}
	return out
}

func validateScriptStepRegistrationTx(ctx context.Context, tx *sql.Tx, app string, step contract.Document, staticHosts []string) error {
	if !contract.ScriptTableExists(ctx, tx) {
		return nil
	}
	script := step.String("script")
	if strings.TrimSpace(script) == "" {
		return nil
	}
	scriptType := strings.ToLower(strings.TrimSpace(step.String("scriptType")))
	if scriptType == "" {
		scriptType = "shell"
	}
	types := []string{scriptType}
	switch scriptType {
	case "sh", "shell":
		types = []string{"sh", "shell"}
	case "python", "python3":
		types = []string{"python", "python3"}
	}
	var hasApprovalCols bool
	_ = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema = ANY(current_schemas(false)) AND table_name='ops_scripts' AND column_name='approved_at'
)`).Scan(&hasApprovalCols)

	var (
		name         string
		rawStatus    sql.NullString
		storedDigest string
		hasApproved  bool
		err          error
	)
	if hasApprovalCols {
		err = tx.QueryRowContext(ctx, `SELECT coalesce(script_name,''), script_status, coalesce(sha256,''), approved_at IS NOT NULL FROM ops_scripts WHERE appid=$1 AND lower(type)=ANY($2) AND content=$3 ORDER BY created_date DESC NULLS LAST LIMIT 1`, app, pq.Array(types), script).Scan(&name, &rawStatus, &storedDigest, &hasApproved)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT coalesce(script_name,''), script_status FROM ops_scripts WHERE appid=$1 AND lower(type)=ANY($2) AND content=$3 ORDER BY created_date DESC NULLS LAST LIMIT 1`, app, pq.Array(types), script).Scan(&name, &rawStatus)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return contract.ModelError("步骤脚本未在脚本仓库中登记，请前往「运维作业 › 脚本仓库」新建并保存登记")
	}
	if err != nil {
		return err
	}
	status := strings.ToLower(strings.TrimSpace(rawStatus.String))
	if status != "approved" {
		label := status
		if label == "" {
			label = "待确认（升级前登记）"
		}
		return contract.ModelError("步骤脚本「" + name + "」当前状态为「" + label + "」，尚未登记为可执行，请前往「运维作业 › 脚本仓库」保存登记")
	}
	sum := sha256.Sum256([]byte(script))
	digest := hex.EncodeToString(sum[:])
	if hasApprovalCols && !strings.EqualFold(strings.TrimSpace(storedDigest), digest) {
		return contract.ModelError("步骤脚本「" + name + "」内容与登记时不一致，已禁止保存，请前往「运维作业 › 脚本仓库」重新保存登记")
	}
	if len(staticHosts) == 0 {
		return nil
	}
	var hasSyncTable, hasNodesTable bool
	_ = tx.QueryRowContext(ctx, `SELECT to_regclass('ops_node_script_sync') IS NOT NULL, to_regclass('node_agents') IS NOT NULL`).Scan(&hasSyncTable, &hasNodesTable)
	if !hasSyncTable || !hasNodesTable {
		return nil
	}
	var missing []string
	for _, host := range staticHosts {
		var nodeID string
		nerr := tx.QueryRowContext(ctx, `SELECT id FROM node_agents WHERE name=$1 AND disabled_at IS NULL AND retired_at IS NULL
 AND project_id IN (SELECT environment_id FROM env_storages WHERE namespace=current_schema() UNION SELECT $2) ORDER BY id LIMIT 1`, host, app).Scan(&nodeID)
		if errors.Is(nerr, sql.ErrNoRows) {
			continue
		}
		if nerr != nil {
			return nerr
		}
		var rawDigests []byte
		serr := tx.QueryRowContext(ctx, `SELECT synced_digests FROM ops_node_script_sync WHERE node_id=$1`, nodeID).Scan(&rawDigests)
		if errors.Is(serr, sql.ErrNoRows) {
			if hasApproved {
				missing = append(missing, host)
			}
			continue
		}
		if serr != nil {
			return serr
		}
		var digests []string
		_ = json.Unmarshal(rawDigests, &digests)
		if !slices.Contains(digests, digest) {
			missing = append(missing, host)
		}
	}
	if len(missing) > 0 {
		return contract.ModelError("目标节点 [" + strings.Join(missing, ", ") + "] 尚未同步已登记脚本「" + name + "」的本地登记缓存，请确认节点在线并完成同步，或前往「运维作业 › 脚本仓库」检查下发状态")
	}
	return nil
}
