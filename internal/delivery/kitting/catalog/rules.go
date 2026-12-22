package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"

	"hiops/internal/delivery/wire"
)

const DefaultModelKittingRuleset = "general-delivery-default"

var kittingPlaceholder = regexp.MustCompile(`\{([^}]*)\}`)

type kittingRule struct {
	object, image string
	variables     []wire.Object
}

func ApplyKittingRules(ctx context.Context, tx *sql.Tx, family, ruleset string, project, version wire.Object, items []wire.Object) error {
	rules, err := loadKittingRules(ctx, tx, family, ruleset)
	if err != nil {
		return err
	}
	for _, item := range items {
		ruleInput := wire.AsObject(item["ruleInput"])
		delete(item, "ruleInput")
		category := wire.Str(item["packcate"])
		if family == "model" && ruleInput != nil {
			category, item["schematar"] = selectPlatformRule(item, rules)
		}
		if family == "foundation" && wire.Str(item["requiresRestore"]) == "1" && wire.Str(item["type"]) == "docker-image" {
			if _, matched := rules[category]; !matched {
				category = "K8S ARM Image"
				if _, configured := rules[category]; !configured {
					return wire.RuleArgumentError("精简齐套缺少 K8S ARM Image 路径规则")
				}
			}
		}
		item["packcate"] = category
		rule, ok := rules[category]
		if !ok {
			item["packcate"] = "-1"
			continue
		}
		values := map[string]string{}
		for _, variable := range rule.variables {
			var source wire.Object
			switch wire.Str(variable["scope"]) {
			case "version":
				source = version
			case "project":
				source = project
			case "package":
				source = ruleInput
				if source == nil {
					source = wire.Object{
						"path": item["kittingPath"], "directory": item["origdirectory"], "pathname": item["pathname"],
						"name": item["name"], "type": item["type"], "tag_info": item["tagInfo"],
					}
				}
			case "entity", "pack", "result":
				source = item
			case "customize":
				source = wire.Object{"arm_architecture": "arm64", "x86_architecture": "amd64"}
			}
			value, err := kittingVariable(wire.Str(source[wire.Str(variable["mapfield"])]), wire.Str(variable["splitrule"]))
			if err != nil {
				return err
			}
			if value != "" {
				values[wire.Str(variable["varname"])] = value
			}
		}
		item["ruleVariable"] = wire.Document(values)
		kind := wire.Str(item["type"])
		registryCandidate := kind == "docker-image"
		if destination, ready := expandKittingRule(rule.object, values); ready {
			directory := strings.Trim(destination, "/")
			if registryCandidate {
				item["mediumpath"] = path.Join(directory, wire.Str(item["fullname"]))
			} else {
				useDirectory := kind == "json" || wire.Str(item["iszippack"]) == "1" &&
					(family == "foundation" || wire.Str(item["schematar"]) == "UZ")
				if !useDirectory {
					destination += wire.Str(item["name"])
				}
				if !wire.ValidTemplatePath(strings.Trim(destination, "/")) {
					return wire.RuleArgumentError("制品规则生成了无效对象路径")
				}
				item["currpath"] = strings.TrimPrefix(destination, "/")
			}
		}
		if registryCandidate {
			if registry, ready := expandKittingRule(rule.image, values); ready {
				item["currpath"] = registry
				item["registryPublish"] = "1"
			}
		}
	}
	return nil
}

func loadKittingRules(ctx context.Context, tx *sql.Tx, _ string, ruleset string) (map[string]kittingRule, error) {
	result := map[string]kittingRule{}
	if ruleset == "" {
		return result, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT name,coalesce(storage_rule,''),coalesce(registry_rule,''),variables FROM delivery_artifact_rules
 WHERE ruleset_id=$1 ORDER BY name`, ruleset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var rule kittingRule
		var raw []byte
		if err = rows.Scan(&name, &rule.object, &rule.image, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &rule.variables); err != nil {
			return nil, err
		}
		result[name] = rule
	}
	return result, rows.Err()
}

func kittingVariable(value, rule string) (string, error) {
	if value == "" || rule == "" {
		return value, nil
	}
	separator, rawIndex, ok := strings.Cut(rule, ",")
	if !ok || separator == "" || strings.Contains(rawIndex, ",") {
		return "", nil
	}
	index, err := strconv.ParseInt(rawIndex, 10, 32)
	if err != nil {
		return "", wire.RuleArgumentError("路径规则的字段拆分位置必须是整数")
	}
	if index < 0 {
		return "", nil
	}
	tokens := strings.Split(separator, " ")
	for i, token := range tokens {
		if token == "" {
			return "", nil
		}
		tokens[i] = regexp.QuoteMeta(token)
	}
	parts := regexp.MustCompile(strings.Join(tokens, "|")).Split(value, -1)
	for _, part := range parts {
		if part == "" {
			continue
		}
		if index == 0 {
			return part, nil
		}
		index--
	}
	return "", nil
}

func expandKittingRule(template string, values map[string]string) (string, bool) {
	if template == "" {
		return "", false
	}
	ready := true
	target := kittingPlaceholder.ReplaceAllStringFunc(template, func(token string) string {
		value := values[token[1:len(token)-1]]
		if value == "" {
			ready = false
		}
		return value
	})
	return target, ready
}

func selectPlatformRule(item wire.Object, rules map[string]kittingRule) (string, string) {
	if wire.Str(item["type"]) == "base-image" && wire.Str(item["tagInfo"]) == "" {
		if _, ok := rules["Base Image"]; ok {
			return "Base Image", "NZ"
		}
	}
	var category, scheme string
	for _, label := range strings.Split(wire.Str(item["tagInfo"]), ",") {
		name, qualifiers, hasAmp := strings.Cut(label, "&")
		name = strings.TrimSpace(name)
		if _, ok := rules[name]; !ok && !hasAmp {
			if base, suffix, hasUnderscore := strings.Cut(name, "_"); hasUnderscore {
				name = strings.TrimSpace(base)
				qualifiers = suffix
			}
		}
		if _, ok := rules[name]; !ok {
			continue
		}
		if category != "" {
			return "-1", "NZ"
		}
		category, scheme = name, "UZ"
		if strings.Contains(strings.ToUpper(qualifiers), "NZ") {
			scheme = "NZ"
		}
	}
	if category == "" {
		return "-1", "NZ"
	}
	return category, scheme
}
