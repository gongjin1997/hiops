// Package stackparams resolves optional ordinary-template stack inputs.
// Its preview contains no manual values and does not authorize admission.
package stackparams

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const Route = "/environments/{project}/deploy/stacks/parameter-preview"

type StackParameterPreviewRequest struct {
	TemplateID       string   `json:"templateId" required:"true" label:"模板编号"`
	TemplateVersion  string   `json:"templateVersion" required:"true" label:"模板版本"`
	TemplateRevision string   `json:"templateRevision" required:"true" label:"当前选用的模板修订"`
	ConfigLabelIDs   []string `json:"configLabelIds" required:"true" label:"标签编号，空数组选用环境全局参数"`
	ManualKeys       []string `json:"manualKeys" required:"true" label:"本次手填的参数键，不传值"`
}

type StackParameterPreview struct {
	TemplateRevision        string               `json:"templateRevision" required:"true" label:"模板修订"`
	ParameterSourceRevision string               `json:"parameterSourceRevision" required:"true" label:"建栈时原样提交的来源修订"`
	Items                   []StackParameterItem `json:"items" required:"true" label:"按声明顺序的参数来源"`
}

type StackParameterItem struct {
	Key       string `json:"key" required:"true" label:"参数键"`
	Type      string `json:"type" required:"true" label:"模板参数类型" enum:"string,host,bool"`
	Source    string `json:"source" required:"true" label:"来源" enum:"manual,label,global,default,missing,conflict"`
	Missing   bool   `json:"missing" required:"true" label:"未配置"`
	LabelID   string `json:"labelId,omitempty" label:"命中标签"`
	LabelName string `json:"labelName,omitempty" label:"命中标签名称"`
	Value     string `json:"value,omitempty" label:"允许展示的规范化值"`
	Issue     string `json:"issue,omitempty" label:"提交前必须解决的问题"`
}

type CreateInput struct {
	Name                    string                     `json:"name,omitempty" label:"堆栈名称"`
	TemplateID              string                     `json:"templateId" required:"true" label:"模板编号"`
	TemplateVersion         string                     `json:"templateVersion,omitempty" label:"模板版本"`
	ServiceName             string                     `json:"serviceName,omitempty" label:"服务名称"`
	Parameters              map[string]json.RawMessage `json:"parameters,omitempty" label:"部署参数值"`
	ConfirmEnvironment      string                     `json:"confirmEnvironment,omitempty" label:"生产环境确认名称"`
	TemplateRevision        string                     `json:"templateRevision,omitempty" label:"模板修订"`
	ConfigLabelIDs          []string                   `json:"configLabelIds,omitempty" label:"配置标签编号列表"`
	ParameterSourceRevision string                     `json:"parameterSourceRevision,omitempty" label:"参数来源修订"`
	WithSources             bool                       `json:"-"`
}

var badJSON = errors.New("invalid parameter selection")

// Require a single unambiguous spelling for all fields on opt-in requests.
// Legacy stack bodies still use their original permissive decoder.
func unique(raw []byte, allowed ...string) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return badJSON
	}
	seen := map[string]bool{}
	for d.More() {
		tok, err := d.Token()
		k, ok := tok.(string)
		if err != nil || !ok || seen[k] || len(allowed) > 0 && !slices.Contains(allowed, k) {
			return badJSON
		}
		seen[k] = true
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return badJSON
		}
		if len(allowed) > 0 && k == "parameters" && unique(v) != nil {
			return badJSON
		}
	}
	return nil
}

func (in *StackParameterPreviewRequest) UnmarshalJSON(raw []byte) error {
	if unique(raw, "templateId", "templateVersion", "templateRevision", "configLabelIds", "manualKeys") != nil {
		return badJSON
	}
	type plain StackParameterPreviewRequest
	return json.Unmarshal(raw, (*plain)(in))
}
func (in *CreateInput) UnmarshalJSON(raw []byte) error {
	type plain CreateInput
	if err := json.Unmarshal(raw, (*plain)(in)); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for k := range fields {
		switch strings.ToLower(k) {
		case "configlabelids", "templaterevision", "parametersourcerevision":
			in.WithSources = true
			return unique(raw, "templateId", "templateVersion", "templateRevision", "configLabelIds", "parameterSourceRevision", "parameters", "name", "serviceName", "confirmEnvironment")
		}
	}
	return nil
}

func (in CreateInput) Selection() StackParameterPreviewRequest {
	keys := make([]string, 0, len(in.Parameters))
	for k := range in.Parameters {
		keys = append(keys, k)
	}
	return StackParameterPreviewRequest{TemplateID: in.TemplateID, TemplateVersion: in.TemplateVersion, TemplateRevision: in.TemplateRevision, ConfigLabelIDs: in.ConfigLabelIDs, ManualKeys: keys}
}

func validList(values []string, labels bool) bool {
	if values == nil {
		return false
	}
	slices.Sort(values)
	for i, v := range values {
		if v == "" || !utf8.ValidString(v) || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 || utf8.RuneCountInString(v) > 128 ||
			(i > 0 && v == values[i-1]) || labels && strings.EqualFold(v, "global") {
			return false
		}
	}
	return true
}

func (in StackParameterPreviewRequest) Validate(w http.ResponseWriter) bool {
	switch {
	case strings.TrimSpace(in.TemplateID) == "" || strings.ContainsRune(in.TemplateID, 0):
		httpx.FailField(w, "templateId", "请选择模板")
	case strings.TrimSpace(in.TemplateVersion) == "":
		httpx.FailField(w, "templateVersion", "请选择模板版本")
	case strings.TrimSpace(in.TemplateRevision) == "":
		httpx.FailField(w, "templateRevision", "请重新读取模板修订")
	case !validList(in.ConfigLabelIDs, true):
		httpx.FailField(w, "configLabelIds", "标签编号须唯一有效，全局配置请传空数组")
	case !validList(in.ManualKeys, false):
		httpx.FailField(w, "manualKeys", "请传入唯一有效的手填参数键数组")
	default:
		return true
	}
	return false
}

// The existing input map accepts string, boolean, and host list forms.
// Keep it open here rather than modeling its RawMessage values as objects.
func CreateSchema() map[string]any {
	fields := map[string]any{
		"parameters":     map[string]any{"type": "object", "title": "部署参数值", "additionalProperties": true, "description": "参数来源启用时只传手填值"},
		"configLabelIds": map[string]any{"type": "array", "title": "配置标签编号列表", "items": map[string]any{"type": "string"}, "description": "空数组选全局，与模板版本、模板修订、来源修订一起传入"},
	}
	titles := map[string]string{
		"templateId":              "模板编号",
		"templateVersion":         "模板版本",
		"templateRevision":        "模板修订",
		"parameterSourceRevision": "参数来源修订",
		"name":                    "堆栈名称",
		"serviceName":             "服务名称",
		"confirmEnvironment":      "生产环境确认名称",
	}
	for _, k := range []string{"templateId", "templateVersion", "templateRevision", "parameterSourceRevision", "name", "serviceName", "confirmEnvironment"} {
		fields[k] = map[string]any{"type": "string", "title": titles[k]}
	}
	return map[string]any{"type": "object", "properties": fields, "required": []string{"templateId"}}
}
