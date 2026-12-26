package artifact

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"unicode/utf8"

	"hiops/internal/delivery/wire"
	hiopsstore "hiops/internal/store"
)

//go:embed path_rules_data.sql
var rulesSeed string

var RulesSchema = `CREATE TABLE ` + hiopsstore.BootstrapTablePrefix + `path_ruleset (
 family text NOT NULL, id text NOT NULL, name text NOT NULL, description text, creator text NOT NULL, updater text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(family,id), UNIQUE(family,name)
);
CREATE TABLE ` + hiopsstore.BootstrapTablePrefix + `path_rule (
 family text NOT NULL, id text NOT NULL, ruleset_id text NOT NULL, name text NOT NULL, name_cn text, ` + hiopsstore.BootstrapStoreRule + ` text, ` + hiopsstore.BootstrapRegistryRule + ` text, variables jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(variables)='array'),
 creator text NOT NULL, updater text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(family,id), FOREIGN KEY(family,ruleset_id) REFERENCES ` + hiopsstore.BootstrapTablePrefix + `path_ruleset(family,id) ON DELETE CASCADE,
 UNIQUE(family,ruleset_id,name)
);
CREATE INDEX ` + hiopsstore.BootstrapTablePrefix + `path_rule_time ON ` + hiopsstore.BootstrapTablePrefix + `path_rule(family,ruleset_id,updated_at,id);` + rulesSeed

var ruleEnglish = regexp.MustCompile(`^[A-Za-z0-9 _-]{1,64}$`)
var ruleChinese = regexp.MustCompile(`^[一-龥A-Za-z0-9._-]{1,64}$`)
var rulePattern = regexp.MustCompile(`^[A-Za-z0-9_:/{}.\-]{1,512}$`)

func ruleVariables(v any) ([]byte, error) {
	if v == nil {
		return []byte("[]"), nil
	}
	if text, ok := v.(string); ok {
		var data []any
		if json.Unmarshal([]byte(text), &data) != nil || data == nil {
			return nil, wire.RuleArgumentError("变量列表格式错误")
		}
		v = data
	}
	list, ok := v.([]any)
	if !ok || len(list) > 200 {
		return nil, wire.RuleArgumentError("变量列表格式错误")
	}
	for _, item := range list {
		obj := wire.AsObject(item)
		if !wire.RuleVariable.MatchString(wire.Str(obj["varname"])) || !wire.RuleVariable.MatchString(wire.Str(obj["mapfield"])) || utf8.RuneCountInString(wire.Str(obj["splitrule"])) > 128 {
			return nil, wire.RuleArgumentError("变量名、映射字段或取值规则无效")
		}
	}
	return json.Marshal(list)
}
