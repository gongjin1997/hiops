package legacyappmodel

import (
	"encoding/json"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// CSBStackParameterRule names one complete scalar in an approved template.
// Pointer uses RFC 6901 escaping and numeric indices for sequence items.
type CSBStackParameterRule struct {
	Key     string   `json:"key"`
	Pointer string   `json:"pointer"`
	Kind    string   `json:"kind"`
	Min     *int64   `json:"min,omitempty"`
	Max     *int64   `json:"max,omitempty"`
	Values  []string `json:"values,omitempty"`
}

var (
	csbStackParameterToken = regexp.MustCompile(`\$\$\{([A-Za-z0-9_.-]{1,128})\}`)
	csbStackEnumValue      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
)

func normalizeCSBStackRules(raw []CSBStackParameterRule) ([]CSBStackParameterRule, error) {
	if len(raw) > 100 {
		return nil, errCSBStackRegistration
	}
	rules := slices.Clone(raw)
	keys, pointers := map[string]bool{}, map[string]bool{}
	for i := range rules {
		rule := &rules[i]
		parts, valid := csbStackPointer(rule.Pointer)
		if !valid || !csbStackToken.MatchString(rule.Key) || keys[rule.Key] || pointers[rule.Pointer] {
			return nil, errCSBStackRegistration
		}
		keys[rule.Key], pointers[rule.Pointer] = true, true
		for _, part := range parts {
			if csbStackReservedSlot(part) {
				return nil, errCSBStackRegistration
			}
		}
		switch rule.Kind {
		case "integer":
			if rule.Min == nil || rule.Max == nil || *rule.Min > *rule.Max || len(rule.Values) != 0 {
				return nil, errCSBStackRegistration
			}
			minimum, maximum := *rule.Min, *rule.Max
			rule.Min, rule.Max = &minimum, &maximum
		case "boolean":
			if rule.Min != nil || rule.Max != nil || len(rule.Values) != 0 {
				return nil, errCSBStackRegistration
			}
		case "enum":
			if rule.Min != nil || rule.Max != nil || len(rule.Values) == 0 || len(rule.Values) > 100 {
				return nil, errCSBStackRegistration
			}
			rule.Values = slices.Clone(rule.Values)
			for _, value := range rule.Values {
				if !csbStackEnumValue.MatchString(value) || csbStackAmbiguousEnum(value) {
					return nil, errCSBStackRegistration
				}
			}
			slices.Sort(rule.Values)
			rule.Values = slices.Compact(rule.Values)
		default:
			return nil, errCSBStackRegistration
		}
	}
	slices.SortFunc(rules, func(a, b CSBStackParameterRule) int { return strings.Compare(a.Key, b.Key) })
	return rules, nil
}

func csbStackAmbiguousEnum(value string) bool {
	switch strings.ToLower(value) {
	case "n", "no", "y", "yes", "on", "off", "null", "true", "false":
		return true
	}
	return false
}

func csbStackPointer(pointer string) ([]string, bool) {
	if len(pointer) < 2 || len(pointer) > 1024 || pointer[0] != '/' || strings.ContainsAny(pointer, "\x00\r\n") {
		return nil, false
	}
	parts := strings.Split(pointer[1:], "/")
	if len(parts) > 32 {
		return nil, false
	}
	for i, part := range parts {
		for remaining := part; ; {
			_, rest, found := strings.Cut(remaining, "~")
			if !found {
				break
			}
			if len(rest) == 0 || rest[0] != '0' && rest[0] != '1' {
				return nil, false
			}
			remaining = rest[1:]
		}
		parts[i] = strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
	}
	return parts, true
}

func csbStackReservedSlot(part string) bool {
	word := strings.NewReplacer("-", "", "_", "", ".", "").Replace(strings.ToLower(part))
	if strings.HasSuffix(word, "url") || strings.HasSuffix(word, "uri") || strings.HasSuffix(word, "endpoint") ||
		strings.HasSuffix(word, "address") || strings.HasSuffix(word, "token") || strings.HasSuffix(word, "script") {
		return true
	}
	switch word {
	case "metadata", "name", "namespace", "kind", "apiversion", "type", "id", "appid", "applicationid", "project", "projectid",
		"tenant", "tenantid", "owner", "ownerid", "account", "accountid", "enterprise", "enterpriseid", "region", "regionid",
		"provider", "providerid", "resourceid", "resourcename", "stack", "stackid", "stackname", "cluster", "clusterid",
		"image", "imageid", "network", "networkid", "vpc", "vpcid", "subnet", "subnetid", "securitygroup", "securitygroupid",
		"host", "hostname", "hostip", "ip", "ipaddress", "endpoint", "url", "uri", "path", "address",
		"command", "commands", "args", "script", "userdata", "initcontainer", "initcontainers", "entrypoint", "secret", "token":
		return true
	}
	return false
}

// Replace tokens with unique string sentinels for parsing the source. JSON
// numeric/boolean placeholders are conventionally bare and need temporary quotes.
func csbStackRuleTemplate(target CSBStackTarget, source string) (map[string]any, bool) {
	matches := csbStackParameterToken.FindAllStringSubmatchIndex(source, len(target.Parameters)+1)
	if len(matches) != len(target.Parameters) || strings.Count(source, "$${") != len(matches) {
		return nil, false
	}
	markers := make(map[string]string, len(matches))
	seen := make(map[string]bool, len(matches))
	var b strings.Builder
	quoted, escaped := false, false
	offset := 0
	for i, match := range matches {
		prefix := source[offset:match[0]]
		b.WriteString(prefix)
		if target.BodyFormat == "json" {
			for _, c := range prefix {
				if escaped {
					escaped = false
				} else if quoted && c == '\\' {
					escaped = true
				} else if c == '"' {
					quoted = !quoted
				}
			}
		}
		key := source[match[2]:match[3]]
		if seen[key] || escaped {
			return nil, false
		}
		seen[key] = true
		marker := "LiveOpsApprovedSlot" + strconv.Itoa(i) + "Sentinel"
		if strings.Contains(source, marker) {
			return nil, false
		}
		markers[key] = marker
		if target.BodyFormat == "json" && !quoted {
			b.WriteString(strconv.Quote(marker))
		} else {
			b.WriteString(marker)
		}
		offset = match[1]
	}
	b.WriteString(source[offset:])
	obj := csbStackRuleDocument(target.BodyFormat, b.String())
	meta, _ := obj["metadata"].(map[string]any)
	if meta["name"] != target.StackName {
		return nil, false
	}
	for _, rule := range target.Parameters {
		marker := markers[rule.Key]
		if marker == "" || !csbStackReplaceSlot(obj, rule.Pointer, func(value any) (any, bool) {
			return value, value == marker
		}) {
			return nil, false
		}
	}
	return obj, true
}

func csbStackCheckRules(target CSBStackTarget, input CSBStackInput, rendered string) bool {
	if len(target.Parameters) == 0 || len(input.Inputs) != len(target.Parameters) {
		return false
	}
	expected, ok := csbStackRuleTemplate(target, input.DeployBody)
	if !ok {
		return false
	}
	provided := make(map[string]string, len(input.Inputs))
	for _, param := range input.Inputs {
		if _, repeated := provided[param.Key]; repeated {
			return false
		}
		provided[param.Key] = param.Value
	}
	actual := csbStackRuleDocument(target.BodyFormat, rendered)
	if actual == nil {
		return false
	}
	for _, rule := range target.Parameters {
		raw, exists := provided[rule.Key]
		value, valid := csbStackRuleValue(rule, raw)
		if !exists || !valid || !csbStackReplaceSlot(expected, rule.Pointer, func(_ any) (any, bool) {
			return value, true
		}) {
			return false
		}
	}
	return reflect.DeepEqual(expected, actual)
}

func csbStackRuleValue(rule CSBStackParameterRule, raw string) (any, bool) {
	switch rule.Kind {
	case "integer":
		number, err := strconv.ParseInt(raw, 10, 64)
		return json.Number(raw), err == nil && strconv.FormatInt(number, 10) == raw && number >= *rule.Min && number <= *rule.Max
	case "boolean":
		return raw == "true", raw == "true" || raw == "false"
	case "enum":
		return raw, slices.Contains(rule.Values, raw)
	}
	return nil, false
}

func csbStackReplaceSlot(value any, pointer string, change func(any) (any, bool)) bool {
	parts, _ := csbStackPointer(pointer)
	for i, part := range parts {
		last := i == len(parts)-1
		switch node := value.(type) {
		case map[string]any:
			current, exists := node[part]
			if !exists {
				return false
			}
			if last {
				next, ok := change(current)
				if ok {
					node[part] = next
				}
				return ok
			}
			value = current
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(node) || strconv.Itoa(index) != part {
				return false
			}
			if last {
				next, ok := change(node[index])
				if ok {
					node[index] = next
				}
				return ok
			}
			value = node[index]
		default:
			return false
		}
	}
	return false
}

func csbStackRuleDocument(format, body string) map[string]any {
	if format == "json" {
		doc, _ := decodeESImportObject([]byte(body))
		return doc
	}
	var doc yaml.Node
	d := yaml.NewDecoder(strings.NewReader(body))
	if d.Decode(&doc) != nil || len(doc.Content) != 1 || d.Decode(new(yaml.Node)) != io.EOF {
		return nil
	}
	value, valid := csbStackYAMLValue(doc.Content[0], 0)
	if !valid {
		return nil
	}
	obj, _ := value.(map[string]any)
	return obj
}

// Convert YAML's unambiguous JSON-shaped subset without resolving merges,
// aliases or tags. Preserve scalar types and lexical numeric precision.
func csbStackYAMLValue(node *yaml.Node, depth int) (any, bool) {
	if depth > 32 || node.Anchor != "" || node.Alias != nil || node.Style&yaml.TaggedStyle != 0 {
		return nil, false
	}
	switch node.Kind {
	case yaml.MappingNode:
		values := make(map[string]any, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" || key.Style&yaml.TaggedStyle != 0 {
				return nil, false
			}
			if _, exists := values[key.Value]; exists {
				return nil, false
			}
			result, ok := csbStackYAMLValue(node.Content[i+1], depth+1)
			if !ok {
				return nil, false
			}
			values[key.Value] = result
		}
		return values, true
	case yaml.SequenceNode:
		values := make([]any, len(node.Content))
		for i, child := range node.Content {
			result, ok := csbStackYAMLValue(child, depth+1)
			if !ok {
				return nil, false
			}
			values[i] = result
		}
		return values, true
	case yaml.ScalarNode:
		switch node.Tag {
		case "!!str":
			return node.Value, true
		case "!!bool":
			return node.Value == "true", node.Value == "true" || node.Value == "false"
		case "!!int", "!!float":
			return json.Number(node.Value), json.Valid([]byte(node.Value))
		case "!!null":
			return nil, node.Value == "null"
		}
	}
	return nil, false
}
