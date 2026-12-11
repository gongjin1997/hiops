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
	"hiops/internal/deploy/contract"
	modelpkg "hiops/internal/deploy/model"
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
func EngineeringStepParameters(ctx context.Context, tx *sql.Tx, app, id string, isGroup bool) ([]string, bool, error) {
	report, found, err := ValidateEngineeringTemplateTx(ctx, tx, app, id, isGroup, nil)
	if err != nil || !found {
		return nil, found, err
	}
	return report.Parameters, true, nil
}

// ValidateEngineeringTemplateTx runs platform-native validation on an
// application model or model group without invoking any external IaC provider.
func ValidateEngineeringTemplateTx(ctx context.Context, tx *sql.Tx, app, id string, isGroup bool, scriptRules contract.IACScriptRegistry) (EngineeringTemplateReport, bool, error) {
	var report EngineeringTemplateReport
	family, identity := contract.ModelFamily, "amId"
	if isGroup {
		family, identity = contract.ModelGroupFamily, "id"
	}
	doc, err := contract.FindDocument(ctx, tx, family, id, identity, app, !isGroup)
	if errors.Is(err, sql.ErrNoRows) {
		return report, false, nil
	}
	if err != nil {
		return report, false, err
	}

	models := make([]contract.Document, 0, 1)
	seenParam := map[string]bool{}
	addParam := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seenParam[name] {
			return
		}
		seenParam[name] = true
		report.Parameters = append(report.Parameters, name)
	}

	if isGroup {
		if _, hasMembers := doc["amMembers"]; hasMembers {
			params, err := modelpkg.GroupParameters(ctx, tx, app, doc)
			if err != nil {
				var invalid contract.ModelError
				if !errors.As(err, &invalid) {
					return report, false, err
				}
				return report, false, nil
			}
			for _, p := range params {
				addParam(p.String("name"))
			}
			for _, member := range doc.Objects("amMembers") {
				mid := member.String("amId")
				m, err := contract.FindDocument(ctx, tx, contract.ModelFamily, mid, "amId", app, true)
				if err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						return report, false, nil
					}
					return report, false, err
				}
				models = append(models, m)
			}
		} else {
			for _, p := range doc.Objects("stepParams") {
				addParam(p.String("name"))
			}
		}
	} else {
		for _, p := range doc.Objects("stepParams") {
			addParam(p.String("name"))
		}
		models = append(models, doc)
	}

	var hasScriptTable *bool
	checkScriptTable := func() bool {
		if hasScriptTable != nil {
			return *hasScriptTable
		}
		var ok bool
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass('ops_scripts') IS NOT NULL`).Scan(&ok); err != nil {
			ok = false
		}
		hasScriptTable = &ok
		return ok
	}

	for _, mdl := range models {
		modelID := mdl.String("amId")
		steps := mdl.Objects("steps")
		if len(steps) == 0 {
			continue
		}
		derived, _ := contract.DeriveParameters(steps)
		for _, p := range derived {
			addParam(p.String("name"))
		}
		for idx, st := range steps {
			if st == nil {
				report.StepErrors = append(report.StepErrors, fmt.Sprintf("第 %d 步数据格式无效", idx+1))
				continue
			}
			if disabled, _ := st["disable"].(bool); disabled {
				continue
			}
			stepName := strings.TrimSpace(st.String("stepName"))
			if stepName == "" {
				stepName = fmt.Sprintf("第%d步", idx+1)
			}
			if err := modelpkg.ValidateStep(st); err != nil {
				report.StepErrors = append(report.StepErrors, fmt.Sprintf("步骤[%s]校验失败: %s", stepName, err.Error()))
				continue
			}
			if st.String("stepType") == "script" {
				script := st.String("script")
				scriptType := strings.ToLower(strings.TrimSpace(st.String("scriptType")))
				if scriptType == "" {
					scriptType = "sh"
				}
				execUser := strings.TrimSpace(st.String("execUser"))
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
			if st.String("stepType") == "sendAPI" && st.String("authMigrationStatus") == apicall.SendAPIAuthMigrationRequired {
				report.StepWarnings = append(report.StepWarnings, fmt.Sprintf("步骤[%s]原启用了已移除的网关签名，需重新配置认证，请前往「环境管理 › 接口调用」配置接口调用规则", stepName))
			}
			if st.String("stepType") == contract.SQLToolStepType {
				if connURL := strings.TrimSpace(st.String("connectionUrl")); connURL != "" && !strings.Contains(connURL, "${") {
					if _, warns, dsnErr := sqlstep.TargetDSN(connURL, st.String("username"), "", ""); dsnErr == nil {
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

func isEngineeringScriptRegistered(ctx context.Context, tx *sql.Tx, hasScriptTable bool, app, scriptType, execUser, script, digest string, rules contract.IACScriptRegistry) (bool, error) {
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
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts WHERE appid=$1 AND lower(type)=ANY($2) AND content=$3 AND lower(coalesce(script_status,''))='approved' AND lower(coalesce(sha256,''))=$4)`, app, pq.Array(types), script, strings.ToLower(strings.TrimSpace(digest))).Scan(&registered)
	return registered, err
}
