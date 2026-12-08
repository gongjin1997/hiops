package delivery

import (
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/store"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const defaultModelKittingRuleset = "general-delivery-default"

var kittingPlaceholder = regexp.MustCompile(`\{([^}]*)\}`)

type kittingRule struct {
	object, image string
	variables     []object
}

func applyKittingRules(ctx context.Context, tx *sql.Tx, family, ruleset string, project, version object, items []object) error {
	rules, err := loadKittingRules(ctx, tx, family, ruleset)
	if err != nil {
		return err
	}
	for _, item := range items {
		if str(item["heam"]) == "1" && str(item["requiresRestore"]) == "1" {
			host, organization := str(project["imageRepo"]), str(project["imageOrga"])
			image, tag := str(item["baseImageName"]), str(item["baseImageVersion"])
			if host != "" && registryRepository.MatchString(organization+"/"+image) && registryTag.MatchString(tag) {
				item["baseImageRepoUrl"] = host + "/" + organization + "/" + image + ":" + tag
			}
		}
		ruleInput := asObject(item["ruleInput"])
		delete(item, "ruleInput")
		category := str(item["packcate"])
		if str(item["heam"]) == "1" || family == "model" && ruleInput != nil {
			category, item["schematar"] = selectHEAMRule(item, rules)
		}
		if family == "foundation" && str(item["requiresRestore"]) == "1" && str(item["type"]) == "docker-image" {
			if _, matched := rules[category]; !matched {
				category = "K8S ARM Image"
				if _, configured := rules[category]; !configured {
					return ruleArgumentError("精简齐套缺少 K8S ARM Image 路径规则")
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
			var source object
			switch str(variable["scope"]) {
			case "version":
				source = version
			case "project":
				source = project
			case "package":
				source = ruleInput
				if source == nil {
					source = object{
						"path": item["kittingPath"], "directory": item["origdirectory"], "pathname": item["pathname"],
						"name": item["name"], "type": item["type"], "tag_info": item["tagInfo"],
					}
				}
			case "entity", "pack", "result":
				source = item
			case "customize":
				source = object{"arm_architecture": "arm64", "x86_architecture": "amd64"}
			}
			value, err := kittingVariable(str(source[str(variable["mapfield"])]), str(variable["splitrule"]))
			if err != nil {
				return err
			}
			if value != "" {
				values[str(variable["varname"])] = value
			}
		}
		item["ruleVariable"] = document(values)
		kind := str(item["type"])
		registryCandidate := kind == "docker-image" || (kind == "baseimage" && str(item["heam"]) == "1")
		if destination, ready := expandKittingRule(rule.object, values); ready {
			directory := strings.Trim(destination, "/")
			if registryCandidate {
				item["mediumpath"] = path.Join(directory, str(item["fullname"]))
			} else {
				useDirectory := kind == "json" || str(item["iszippack"]) == "1" &&
					(family == "foundation" || str(item["schematar"]) == "UZ")
				if !useDirectory {
					destination += str(item["name"])
				}
				if !validTemplatePath(strings.Trim(destination, "/")) {
					return ruleArgumentError("制品规则生成了无效对象路径")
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

func loadKittingRules(ctx context.Context, tx *sql.Tx, family, ruleset string) (map[string]kittingRule, error) {
	result := map[string]kittingRule{}
	if ruleset == "" {
		return result, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT name,coalesce(`+store.LegacyColStoreRule+`,''),coalesce(`+store.LegacyColRegistryRule+`,''),variables FROM `+store.LegacyTablePrefix+`path_rule
 WHERE family=$1 AND ruleset_id=$2 ORDER BY name`, family, ruleset)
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
		return "", ruleArgumentError("路径规则的字段拆分位置必须是整数")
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

func selectHEAMRule(item object, rules map[string]kittingRule) (string, string) {
	if str(item["type"]) == "baseimage" {
		if _, ok := rules["Base Image"]; ok {
			return "Base Image", "UZ"
		}
		return "-1", "NZ"
	}
	var category, scheme string
	for _, label := range strings.Split(str(item["tagInfo"]), ",") {
		name, qualifiers, _ := strings.Cut(label, "&")
		if qualifiers == "" {
			name, qualifiers, _ = strings.Cut(name, "_")
		}
		name = strings.TrimSpace(name)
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
