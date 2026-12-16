package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"

	"gopkg.in/yaml.v3"
)

const componentFamily = "dp_component_t"

type componentRow struct {
	family, id string
	raw        []byte
}

// deploy_templates has a composite primary key. Keep existing native URLs,
// and use reversible disjoint IDs even when the old table reused the same ID.
func (row componentRow) publicID() string {
	if row.family == contract.ComponentTemplateFamily {
		return "~old~" + base64.RawURLEncoding.EncodeToString([]byte(row.id))
	}
	if strings.HasPrefix(row.id, "~") {
		return "~new~" + base64.RawURLEncoding.EncodeToString([]byte(row.id))
	}
	return row.id
}

func componentIdentity(raw string) (componentRow, bool) {
	row := componentRow{family: componentFamily, id: raw}
	if strings.HasPrefix(raw, "~") {
		if strings.HasPrefix(raw, "~old~") {
			row.family = contract.ComponentTemplateFamily
		} else if !strings.HasPrefix(raw, "~new~") {
			return row, false
		}
		id, err := base64.RawURLEncoding.DecodeString(raw[5:])
		if err != nil {
			return row, false
		}
		row.id = string(id)
	}
	return row, row.id != "" && !strings.ContainsRune(row.id, 0) && row.publicID() == raw
}

var errComponentFormat = errors.New("旧组件无法完整转换为步骤，已停用并保留原始内容")

// Only one unambiguous document is accepted. Reject YAML merge keys,
// duplicate fields, recursive expansion, and non-string object keys.
func safeComponentNode(n *yaml.Node, depth int) bool {
	if depth > 64 || n.Kind == yaml.AliasNode || n.Anchor != "" {
		return false
	}
	if n.Kind == yaml.ScalarNode {
		switch n.ShortTag() {
		case "!!bool", "!!float", "!!int", "!!str", "!!null":
		default:
			return false
		}
	}
	if n.Kind == yaml.MappingNode {
		seen := make(map[string]bool)
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str" || seen[k.Value] {
				return false
			}
			seen[k.Value] = true
		}
	}
	for _, child := range n.Content {
		if !safeComponentNode(child, depth+1) {
			return false
		}
	}
	return true
}

func legacySteps(kind, content string) ([]TemplateStep, error) {
	if len(content) == 0 || len(content) > 1<<20 {
		return nil, errComponentFormat
	}
	dec := yaml.NewDecoder(strings.NewReader(content))
	var node, extra yaml.Node
	if dec.Decode(&node) != nil || dec.Decode(&extra) != io.EOF || !safeComponentNode(&node, 0) {
		return nil, errComponentFormat
	}
	raw := bytes.TrimSpace([]byte(content))
	switch strings.ToUpper(strings.TrimSpace(kind)) {
	case "JSON":
		if !json.Valid(raw) {
			return nil, errComponentFormat
		}
	case "YAML":
		var value any
		if node.Decode(&value) != nil {
			return nil, errComponentFormat
		}
		var err error
		raw, err = json.Marshal(value)
		if err != nil {
			return nil, errComponentFormat
		}
	default:
		return nil, errComponentFormat
	}
	if len(raw) > 0 && raw[0] == '{' {
		var doc map[string]json.RawMessage
		if json.Unmarshal(raw, &doc) != nil {
			return nil, errComponentFormat
		}
		if list, ok := doc["steps"]; ok {
			if doc["type"] != nil || doc["stepType"] != nil {
				return nil, errComponentFormat
			}
			raw = list
		} else if doc["type"] != nil || doc["stepType"] != nil {
			raw = append(append([]byte{'['}, raw...), ']')
		} else {
			return nil, errComponentFormat
		}
	}
	var steps []TemplateStep
	if json.Unmarshal(raw, &steps) != nil || len(steps) == 0 {
		return nil, errComponentFormat
	}
	return steps, nil
}

type componentHeader struct {
	Name            string          `json:"name"`
	Code            string          `json:"code"`
	Category        string          `json:"category"`
	Group           string          `json:"group"`
	Description     string          `json:"description"`
	Desc            string          `json:"desc"`
	Disabled        bool            `json:"disabled"`
	Status          string          `json:"status"`
	Type            string          `json:"type"`
	Revision        int64           `json:"revision"`
	UpdatedBy       string          `json:"updatedBy"`
	UpdatedAt       string          `json:"updatedAt"`
	LastUpdatedBy   string          `json:"lastUpdatedBy"`
	LastUpdatedDate string          `json:"lastUpdatedDate"`
	ContentType     string          `json:"contentType"`
	Content         *string         `json:"content"`
	Steps           json.RawMessage `json:"steps"`
	Original        json.RawMessage `json:"originalPayload"`
}

func (h componentHeader) retired() bool {
	kind := strings.TrimSpace(h.Type)
	return h.Disabled || h.Status == contract.ComponentStatusDisabled || strings.EqualFold(h.Status, "disabled") ||
		(kind != "" && kind != contract.ComponentTypeGeneral && !strings.EqualFold(kind, "general") && kind != httpx.LegacyComponentType)
}

// Opaque content stays in the database. Do not introduce a route that exports
// connection credentials which the template read API deliberately hides.
var componentSecret = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:password|passwd|passphrase|secret|access_?key|secret_?key|private_?key|token|authorization|connection_?url|dsn|sslkey|username)["']?\s*[:=]|-----BEGIN [A-Z ]*PRIVATE KEY-----|(?:postgres|postgresql|mysql)://`)

// Walk decoded keys too, so JSON escapes and quoted YAML keys cannot
// turn a credential field into ordinary export text.
func hasCredentialKey(raw string) bool {
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var inspect func(*yaml.Node, int) bool
	inspect = func(n *yaml.Node, depth int) bool {
		if depth > 64 {
			return true
		}
		var configStep, rows bool
		for i, child := range n.Content {
			if n.Kind == yaml.MappingNode && i%2 == 0 {
				if componentSecret.MatchString(child.Value + ":") {
					return true
				}
				switch child.Value {
				case "stepType", "type":
					if n.Content[i+1].Value == "sendAPI" {
						return true
					}
					configStep = configStep || n.Content[i+1].Value == "updateConfig"
				case "configs", configRowsKey, "config":
					rows = true
				}
				if configStep && rows {
					return true
				}
			}
			if inspect(child, depth+1) {
				return true
			}
		}
		return false
	}
	for {
		var doc yaml.Node
		if dec.Decode(&doc) != nil {
			return false
		}
		if inspect(&doc, 0) {
			return true
		}
	}
}

func oldSource(raw []byte) *ComponentSource {
	var h componentHeader
	src := &ComponentSource{ContentType: "JSON", Content: string(raw)}
	if json.Unmarshal(raw, &h) == nil && h.Content != nil {
		src.ContentType, src.Content = h.ContentType, *h.Content
	}
	if strings.Contains(src.Content, credentialField) || componentSecret.MatchString(src.Content) || hasCredentialKey(src.Content) || strings.Contains(src.Content, "sendAPI") || strings.Contains(src.Content, storedAPIKey) ||
		strings.Contains(src.Content, "updateConfig") && strings.Contains(src.Content, "configs") {
		src.Content = ""
		src.Redacted = true
	}
	return src
}

func (c *ComponentRecord) protect(raw []byte, reason string) {
	c.Steps = []TemplateStep{}
	c.StepCount = 0
	c.Disabled, c.ReadOnly, c.Insertable = true, true, false
	c.DisabledReason = reason
	c.LegacySource = oldSource(raw)
}

func (s *Service) projectComponent(r *http.Request, row componentRow) (ComponentRecord, error) {
	var h componentHeader
	err := json.Unmarshal(row.raw, &h)
	c := ComponentRecord{ID: row.publicID(), UpdatedBy: h.UpdatedBy, UpdatedAt: h.UpdatedAt}
	c.Name, c.Code, c.Category, c.Description = h.Name, h.Code, h.Category, h.Description
	if c.Category == "" {
		c.Category = h.Group
	}
	if c.Description == "" {
		c.Description = h.Desc
	}
	if c.UpdatedBy == "" {
		c.UpdatedBy = h.LastUpdatedBy
	}
	if c.UpdatedAt == "" {
		c.UpdatedAt = h.LastUpdatedDate
	}
	c.Revision = h.Revision
	if c.Revision < 1 {
		c.Revision = 1
	}
	if err != nil {
		c.protect(row.raw, errComponentFormat.Error())
		return c, nil
	}
	if h.Content != nil {
		if h.retired() || len(h.Steps) > 0 {
			c.protect(row.raw, "旧组件已停用或存在多种内容，仅可查看和导出")
			return c, nil
		}
		c.LegacySource = oldSource(row.raw)
		if c.LegacySource.Redacted {
			c.protect(row.raw, "旧组件含敏感字段，已停用并隐藏原文")
			return c, nil
		}
		c.Steps, err = legacySteps(h.ContentType, *h.Content)
	} else {
		if len(h.Original) != 0 {
			c.LegacySource = oldSource(h.Original)
		}
		err = json.Unmarshal(h.Steps, &c.Steps)
	}
	if err != nil || len(c.Steps) == 0 {
		c.protect(row.raw, errComponentFormat.Error())
		return c, nil
	}
	for i := range c.Steps {
		c.Steps[i].fromStore = true
		if c.Steps[i].legacyCustom() {
			c.protect(row.raw, legacyCustomReason)
			c.LegacySource.Content, c.LegacySource.Redacted = "", true
			return c, nil
		}
		protectLegacyConfig(&c.Steps[i])
		protectLegacyAPI(&c.Steps[i])
		if c.Steps[i].Type == "sendAPI" && (c.Steps[i].Config == nil || h.Content != nil) {
			c.protect(row.raw, "旧接口调用需重新配置")
			c.LegacySource.Content, c.LegacySource.Redacted = "", true
			return c, nil
		}
		if c.Steps[i].Type == "updateConfig" && (c.Steps[i].Config == nil || h.Content != nil) {
			c.protect(row.raw, "旧配置更新步骤需要重新选择目标")
			c.LegacySource.Content, c.LegacySource.Redacted = "", true
			return c, nil
		}
	}
	issues, err := s.stepWriteFields(r, c.Steps, stepContext{component: true, inspect: true})
	if err != nil {
		return c, err
	}
	if len(issues) > 0 {
		c.protect(row.raw, errComponentFormat.Error()+"（"+issues[0].Field+"）")
		return c, nil
	}
	c.StepCount = len(c.Steps)
	c.Disabled = h.Disabled || h.Status == contract.ComponentStatusDisabled
	c.Insertable = !c.Disabled
	if c.Disabled {
		c.DisabledReason = "组件已停用"
	}
	return c, nil
}
