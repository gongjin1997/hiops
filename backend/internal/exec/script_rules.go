package exec

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
)

// ScriptRules is one ordered snapshot of the selected environment's dictionary.
type ScriptRules struct {
	rules  []scriptRule
	digest string
}

type scriptRule struct {
	name  string
	match *regexp.Regexp
}

func ReadScriptRules(ctx context.Context, tx *sql.Tx, env string) (ScriptRules, error) {
	var result ScriptRules
	rows, err := tx.QueryContext(ctx, `
SELECT name,value FROM config_dictionaries
WHERE environment_id=$1 AND namespace='platform' AND parent_code='script_risk_patterns' AND value<>''
  AND NOT EXISTS (SELECT 1 FROM config_dictionaries
                  WHERE environment_id=$1 AND namespace='platform' AND code='script_risk_patterns' AND lower(value)='false')
ORDER BY order_num DESC NULLS LAST,created_at,code`, env)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	digest := sha256.New()
	for rows.Next() {
		var name, pattern string
		if err := rows.Scan(&name, &pattern); err != nil {
			return result, err
		}
		rule, _ := regexp.Compile(pattern)
		// Retain invalid entries in their original position. An earlier
		// matching rule still gives the same answer as the streamed reader.
		result.rules = append(result.rules, scriptRule{name: name, match: rule})
		digest.Write([]byte(name))
		digest.Write([]byte{0})
		digest.Write([]byte(pattern))
		digest.Write([]byte{0})
	}
	result.digest = hex.EncodeToString(digest.Sum(nil))
	return result, rows.Err()
}

// Check also returns the rule-set digest used to bind an admitted node job.
// A nil script validates and fingerprints the current rules without matching.
func (rules ScriptRules) Check(script *string) (string, error) {
	var content string
	if script != nil {
		content = strings.NewReplacer("\\r\\n", "\\n", "\\\n", "").Replace(*script)
	}
	for _, rule := range rules.rules {
		if rule.match == nil {
			return "", errors.New("环境脚本风险规则配置无效 " + rule.name)
		}
		if script != nil && rule.match.MatchString(content) {
			return "", errors.New("触发环境脚本风险规则 " + rule.name)
		}
	}
	return rules.digest, nil
}
