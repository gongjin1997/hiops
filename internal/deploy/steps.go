package deploy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/deploy/apicall"
)

var (
	parameter      = regexp.MustCompile(`\$\{([\w-]+(?:\.[\w-]+)?)(\[[^{}]*\])*\}`)
	queryParameter = regexp.MustCompile(`\$\{([\w-]+)\}`)
	hostParameter  = regexp.MustCompile(`^(\$\{(\w+\.)?\w+(\[(\d,)*\d\])?\})+$`)
)

func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return hex.EncodeToString(b[:])
}

func queryParams(in document) []string {
	keys := make(map[string]bool)
	out := make([]string, 0)
	for name, value := range in {
		if name == "script" {
			continue
		}
		b, _ := json.Marshal(value)
		for _, match := range queryParameter.FindAllStringSubmatch(string(b), -1) {
			if !keys[match[1]] {
				keys[match[1]] = true
				out = append(out, match[1])
			}
		}
	}
	sort.Strings(out)
	return out
}

func prepareSteps(ctx context.Context, tx *sql.Tx, app, id string, model document, steps []document) error {
	if len(steps) == 0 {
		return modelError("执行步骤参数steps不能为空!")
	}
	if len(steps) > 1000 {
		return modelError("执行步骤数量超出限制")
	}
	startNames := make(map[string]bool)
	for i, step := range steps {
		if step == nil {
			return stepError(i+1, step, "数据格式必须为 JSON 对象")
		}
		if strings.TrimSpace(step.string("stepName")) == "" {
			return stepError(i+1, step, "步骤名称不能为空")
		}
		if err := stripModelInstallCredentials(step); err != nil {
			return stepError(i+1, step, err.Error())
		}
		if err := validateStep(step); err != nil {
			return stepError(i+1, step, err.Error())
		}
		for _, key := range []string{"params", "steps", "isError"} {
			delete(step, key)
		}
		if step.string("stepType") != "app" {
			delete(step, "amVersion")
		}
		if raw, ok := step["disable"]; ok && raw != nil {
			if b, ok := raw.(bool); ok {
				step["disable"] = b
			} else {
				return stepError(i+1, step, "禁用标记须为布尔值")
			}
		}
		rawHostInfos := step.string("hostInfos")
		if !hostParameter.MatchString(rawHostInfos) {
			step["hostInfos"] = `[{"hostName":"default","ip":"default"}]`
		}
		if err := validateAttachmentReference(ctx, tx, app, step); err != nil {
			return err
		}
		switch step.string("stepType") {
		case "startStep":
			name := step.string("stepName")
			if startNames[name] {
				return modelError("存在多个开始步骤名相同！")
			}
			startNames[name] = true
		case "app", "sleepStep":
			if err := checkTemplateReference(ctx, tx, app, id, model, step); err != nil {
				return err
			}
		case "script":
			if disabled, _ := step["disable"].(bool); !disabled {
				if err := validateScriptStepRegistrationTx(ctx, tx, app, step, extractStaticStepHosts(rawHostInfos, step)); err != nil {
					return stepError(i+1, step, err.Error())
				}
			}
		case "sendAPI":
			if disabled, _ := step["disable"].(bool); !disabled {
				if err := apicall.ValidateSendAPIStepRuleAtSaveTx(ctx, tx, app, step.string("apiUrl")); err != nil {
					return stepError(i+1, step, err.Error())
				}
			}
		}
	}
	model["steps"] = steps
	model["stepParams"], model["assAmIds"] = deriveParameters(steps)
	return nil
}

func checkTemplateReference(ctx context.Context, tx *sql.Tx, app, id string, model, step document) error {
	if step.string("stepType") == "app" {
		childID := step.string("amId")
		childVer := strings.TrimSpace(step.string("amVersion"))
		parentType := strings.ToLower(model.string("amType"))
		stepAmType := strings.ToLower(step.string("amType"))
		allowedChildType := stepAmType == "app" || stepAmType == "component" || stepAmType == "infra"
		if childID == id || (parentType != "cluster" && parentType != "component" && parentType != "infra") || !allowedChildType {
			return modelError("组合模板只能引用可访问的基础模板")
		}
		child, err := findModelForDeployment(ctx, tx, app, childID, childVer)
		childType := ""
		if child != nil {
			childType = strings.ToLower(child.string("amType"))
		}
		if errors.Is(err, sql.ErrNoRows) || (err == nil && childType != "app" && childType != "component" && childType != "infra") {
			return modelError("所引用的基础模板不存在或不可访问")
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
	startID := step.string("startAmId")
	if startID == id {
		return modelError("暂停模块中依赖模板不可引用自身")
	}
	dependency, err := findDocument(ctx, tx, modelFamily, startID, "amId", app, true)
	if errors.Is(err, sql.ErrNoRows) {
		return modelError("暂停模块中依赖模板不存在")
	}
	if err != nil {
		return err
	}
	name := step.string("startName")
	for _, start := range dependency.objects("steps") {
		if start.string("stepType") == "startStep" && start.string("stepName") == name {
			return nil
		}
	}
	return modelError("暂停模块中依赖的开始步骤不存在")
}

func validateStep(step document) error {
	if step.string("stepType") == "updateConfig" {
		if _, err := readModelUpdateConfigItems(step); err != nil {
			return err
		}
	}
	kind := step.string("stepType")
	rule, known := stepRules[kind]
	if !known {
		if strings.TrimSpace(kind) == "" {
			return modelError("step类型不能为空")
		}
		return modelError(retiredStepTypeLabel + ": " + kind)
	}
	if kind == "installMinion" {
		_, err := deploymentInstallSpec(step)
		return err
	}
	if kind == catalogStepType {
		return validateCatalogStep(step)
	}
	for _, key := range rule.blank {
		if strings.TrimSpace(step.string(key)) == "" {
			return modelError(key + "不能为空")
		}
	}
	for _, key := range rule.present {
		if step[key] == nil {
			return modelError(key + "不能为空")
		}
	}
	for _, key := range rule.nonempty {
		value, ok := step[key].([]any)
		if !ok || len(value) == 0 {
			return modelError(key + "须为非空数组")
		}
	}
	if step.string("stepType") == "app" {
		params, ok := step["stepParams"].([]any)
		if !ok {
			return modelError("stepParams须为数组")
		}
		for _, value := range params {
			param, ok := value.(map[string]any)
			if !ok || strings.TrimSpace(document(param).string("name")) == "" {
				return modelError("stepParams包含无效参数")
			}
		}
	}
	if step.string("stepType") == "sleepStep" && step.string("skip") != "" && !parameter.MatchString(step.string("skip")) {
		return modelError("skip字段必须是变量")
	}
	return nil
}

type stepRule struct {
	blank, present, nonempty []string
}

func deriveParameters(steps []document) ([]document, []string) {
	params := make([]document, 0)
	references := make([]string, 0)
	seen, produced := make(map[string]bool), make(map[string]bool)
	for _, step := range steps {
		keys := make([]string, 0, len(step))
		for key := range step {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if step.string("stepType") == "updateConfig" && key != "configs" && key != "hostInfos" {
				continue
			}
			value := step[key]
			// UpdateConfigStepModel.stringParams derives UI inputs only from
			// the values. The execution-time normal-field pass covers every row.
			if key == "configs" && step.string("stepType") == "updateConfig" {
				values := []string{}
				items, _ := readModelUpdateConfigItems(step)
				for _, item := range items {
					values = append(values, item.Value)
				}
				value = values
			}
			var fromFile []byte
			if str, ok := value.(string); ok {
				fromFile = []byte(str)
			} else {
				fromFile, _ = json.Marshal(value)
			}
			for _, match := range parameter.FindAllSubmatch(fromFile, -1) {
				name := string(match[1])
				if prefix, _, found := strings.Cut(name, "."); found && !slices.Contains(references, prefix) {
					references = append(references, prefix)
				}
				if step["disable"] == true || key == "script" || key == "outParam" || key == "outPuts" || key == "stepParams" || produced[name] || seen[name] {
					continue
				}
				paramType := "string"
				if key == "hostInfos" || len(match[2]) > 0 {
					paramType = "hosts"
				}
				params = append(params, document{"name": name, "type": paramType, "desc": "[" + step.string("stepName") + "]步骤使用参数."})
				seen[name] = true
			}
		}
		if step["disable"] == true {
			continue
		}
		if step.string("stepType") == "app" {
			for _, param := range step.objects("stepParams") {
				name := param.string("name")
				if name != "" && !produced[name] && !seen[name] {
					params = append(params, param)
					seen[name] = true
				}
			}
		}
		for _, key := range []string{"outParam", "output", "outPut"} {
			if name := step.string(key); name != "" {
				produced[name] = true
			}
		}
		for _, output := range step.objects("outPuts") {
			produced[output.string("key")] = true
		}
		if step.string("stepType") == "sleepStep" {
			for _, output := range step.objects("dependList") {
				produced[output.string("mappingKey")] = true
			}
		}
	}
	return params, references
}

func extractStaticStepHosts(rawHostInfos string, step document) []string {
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

func validateScriptStepRegistrationTx(ctx context.Context, tx *sql.Tx, app string, step document, staticHosts []string) error {
	if !scriptTableExists(ctx, tx) {
		return nil
	}
	script := step.string("script")
	if strings.TrimSpace(script) == "" {
		return nil
	}
	scriptType := strings.ToLower(strings.TrimSpace(step.string("scriptType")))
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
 WHERE table_schema = ANY(current_schemas(false)) AND table_name='ops_script_t' AND column_name='approved_at'
)`).Scan(&hasApprovalCols)

	var (
		name         string
		rawStatus    sql.NullString
		storedDigest string
		hasApproved  bool
		err          error
	)
	if hasApprovalCols {
		err = tx.QueryRowContext(ctx,
			`SELECT coalesce(script_name,''), script_status, coalesce(sha256,''), approved_at IS NOT NULL FROM ops_script_t WHERE appid=$1 AND lower(type)=ANY($2) AND content=$3 ORDER BY created_date DESC NULLS LAST LIMIT 1`,
			app, pq.Array(types), script).Scan(&name, &rawStatus, &storedDigest, &hasApproved)
	} else {
		err = tx.QueryRowContext(ctx,
			`SELECT coalesce(script_name,''), script_status FROM ops_script_t WHERE appid=$1 AND lower(type)=ANY($2) AND content=$3 ORDER BY created_date DESC NULLS LAST LIMIT 1`,
			app, pq.Array(types), script).Scan(&name, &rawStatus)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return modelError("步骤脚本未在脚本仓库中登记，请前往「运维作业 › 脚本仓库」新建并提交批准")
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
		return modelError("步骤脚本「" + name + "」当前状态为「" + label + "」，尚未批准，请前往「运维作业 › 脚本仓库」提交并完成批准")
	}
	sum := sha256.Sum256([]byte(script))
	digest := hex.EncodeToString(sum[:])
	if hasApprovalCols && !strings.EqualFold(strings.TrimSpace(storedDigest), digest) {
		return modelError("步骤脚本「" + name + "」内容与批准时不一致，已禁止保存，请前往「运维作业 › 脚本仓库」重新审阅并批准")
	}
	if len(staticHosts) == 0 {
		return nil
	}
	var hasSyncTable, hasNodesTable bool
	_ = tx.QueryRowContext(ctx, `SELECT to_regclass('ops_node_script_sync') IS NOT NULL, to_regclass('nodes') IS NOT NULL`).Scan(&hasSyncTable, &hasNodesTable)
	if !hasSyncTable || !hasNodesTable {
		return nil
	}
	var missing []string
	for _, host := range staticHosts {
		var nodeID string
		nerr := tx.QueryRowContext(ctx, `SELECT id FROM nodes WHERE name=$1 AND disabled_at IS NULL ORDER BY id LIMIT 1`, host).Scan(&nodeID)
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
		return modelError("目标节点 [" + strings.Join(missing, ", ") + "] 尚未同步已批准脚本「" + name + "」的本地登记缓存，请确认节点在线并完成同步，或前往「运维作业 › 脚本仓库」检查下发状态")
	}
	return nil
}
