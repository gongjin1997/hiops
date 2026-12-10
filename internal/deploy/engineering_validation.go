package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/sqlstep"
)

// ScriptPrecheckItem records one script step's registration precheck result.
type ScriptPrecheckItem struct {
	ModelID    string `json:"modelId,omitempty"`
	StepName   string `json:"stepName"`
	ScriptType string `json:"scriptType"`
	ExecUser   string `json:"execUser,omitempty"`
	Digest     string `json:"digest"`
	Registered bool   `json:"registered"`
	Message    string `json:"message,omitempty"`
}

// EngineeringTemplateReport aggregates platform-side validation findings for a
// native deployment template or model group (required parameters, ${...} refs,
// step field rules, and registered script prechecks).
type EngineeringTemplateReport struct {
	Parameters      []string
	StepErrors      []string
	StepWarnings    []string
	ScriptPrechecks []ScriptPrecheckItem
}

// EngineeringStepParameters reads the same parameter declarations exposed to the
// model service. Group member parameters are derived from the current records.
func EngineeringStepParameters(ctx context.Context, tx *sql.Tx, app, id string, group bool) ([]string, bool, error) {
	report, found, err := ValidateEngineeringTemplateTx(ctx, tx, app, id, group, nil)
	if err != nil || !found {
		return nil, found, err
	}
	return report.Parameters, true, nil
}

// ValidateEngineeringTemplateTx runs platform-native validation on an
// application model or model group without invoking any external IaC provider.
func ValidateEngineeringTemplateTx(ctx context.Context, tx *sql.Tx, app, id string, group bool, scriptRules IACScriptRegistry) (EngineeringTemplateReport, bool, error) {
	var report EngineeringTemplateReport
	family, identity := modelFamily, "amId"
	if group {
		family, identity = modelGroupFamily, "id"
	}
	doc, err := findDocument(ctx, tx, family, id, identity, app, !group)
	if errors.Is(err, sql.ErrNoRows) {
		return report, false, nil
	}
	if err != nil {
		return report, false, err
	}

	models := make([]document, 0, 1)
	seenParam := map[string]bool{}
	addParam := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seenParam[name] {
			return
		}
		seenParam[name] = true
		report.Parameters = append(report.Parameters, name)
	}

	if group {
		if _, hasMembers := doc["amMembers"]; hasMembers {
			params, err := groupParameters(ctx, tx, app, doc)
			if err != nil {
				var invalid modelError
				if !errors.As(err, &invalid) {
					return report, false, err
				}
				return report, false, nil
			}
			for _, p := range params {
				addParam(p.string("name"))
			}
			for _, member := range doc.objects("amMembers") {
				mid := member.string("amId")
				m, err := findDocument(ctx, tx, modelFamily, mid, "amId", app, true)
				if err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						return report, false, nil
					}
					return report, false, err
				}
				models = append(models, m)
			}
		} else {
			for _, p := range doc.objects("stepParams") {
				addParam(p.string("name"))
			}
		}
	} else {
		for _, p := range doc.objects("stepParams") {
			addParam(p.string("name"))
		}
		models = append(models, doc)
	}

	var hasScriptTable *bool
	checkScriptTable := func() bool {
		if hasScriptTable != nil {
			return *hasScriptTable
		}
		var ok bool
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass('ops_script_t') IS NOT NULL`).Scan(&ok); err != nil {
			ok = false
		}
		hasScriptTable = &ok
		return ok
	}

	for _, model := range models {
		modelID := model.string("amId")
		steps := model.objects("steps")
		if len(steps) == 0 {
			continue
		}
		// Include any ${...} variable referenced across active step fields so
		// templates edited or imported with undeclared expressions are validated too.
		derived, _ := deriveParameters(steps)
		for _, p := range derived {
			addParam(p.string("name"))
		}
		for idx, step := range steps {
			if step == nil {
				report.StepErrors = append(report.StepErrors, fmt.Sprintf("第 %d 步数据格式无效", idx+1))
				continue
			}
			if disabled, _ := step["disable"].(bool); disabled {
				continue
			}
			stepName := strings.TrimSpace(step.string("stepName"))
			if stepName == "" {
				stepName = fmt.Sprintf("第%d步", idx+1)
			}
			if err := validateStep(step); err != nil {
				report.StepErrors = append(report.StepErrors, fmt.Sprintf("步骤[%s]校验失败: %s", stepName, err.Error()))
				continue
			}
			if step.string("stepType") == "script" {
				script := step.string("script")
				scriptType := strings.ToLower(strings.TrimSpace(step.string("scriptType")))
				if scriptType == "" {
					scriptType = "sh"
				}
				execUser := strings.TrimSpace(step.string("execUser"))
				sum := sha256.Sum256([]byte(script))
				digest := hex.EncodeToString(sum[:])

				registered, err := isEngineeringScriptRegistered(ctx, tx, checkScriptTable(), app, scriptType, execUser, script, digest, scriptRules)
				if err != nil {
					return report, false, err
				}
				item := ScriptPrecheckItem{
					ModelID:    modelID,
					StepName:   stepName,
					ScriptType: scriptType,
					ExecUser:   execUser,
					Digest:     digest,
					Registered: registered,
				}
				if !registered {
					item.Message = fmt.Sprintf("步骤[%s]脚本尚未在脚本仓库登记，执行前请先完成脚本登记", stepName)
					report.StepWarnings = append(report.StepWarnings, item.Message)
				}
				report.ScriptPrechecks = append(report.ScriptPrechecks, item)
			}
			if step.string("stepType") == "sendAPI" && step.string("authMigrationStatus") == apicall.SendAPIAuthMigrationRequired {
				report.StepWarnings = append(report.StepWarnings, fmt.Sprintf("步骤[%s]原启用了已移除的网关签名，需重新配置认证，请前往「环境管理 › 接口调用」配置接口调用规则", stepName))
			}
			if step.string("stepType") == sqlToolStepType {
				if connURL := strings.TrimSpace(step.string("connectionUrl")); connURL != "" && !strings.Contains(connURL, "${") {
					if _, warns, dsnErr := sqlstep.TargetDSN(connURL, step.string("username"), "", ""); dsnErr == nil {
						for _, w := range warns {
							report.StepWarnings = append(report.StepWarnings, fmt.Sprintf("步骤[%s]数据库连接安全提醒：%s", stepName, w))
						}
					}
				}
			}
		}
	}
	return report, true, nil
}

func isEngineeringScriptRegistered(ctx context.Context, tx *sql.Tx, hasScriptTable bool, app, scriptType, execUser, script, digest string, rules IACScriptRegistry) (bool, error) {
	for _, rule := range rules {
		if rule.App == app && rule.Digest == digest && (rule.User == "" || execUser == "" || rule.User == execUser) {
			return true, nil
		}
	}
	if !hasScriptTable {
		return false, nil
	}
	types := []string{scriptType}
	switch scriptType {
	case "sh", "shell":
		types = []string{"sh", "shell"}
	case "python", "python3":
		types = []string{"python", "python3"}
	}
	var registered bool
	err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM ops_script_t WHERE appid=$1 AND lower(type)=ANY($2) AND content=$3 AND lower(coalesce(script_status,''))='approved' AND lower(coalesce(sha256,''))=$4)`,
		app, pq.Array(types), script, strings.ToLower(strings.TrimSpace(digest))).Scan(&registered)
	return registered, err
}
