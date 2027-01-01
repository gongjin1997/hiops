// Package stackparams resolves optional stack inputs.
// Its preview contains no manual values and does not authorize admission.
package stackparams

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const Route = "/environments/{environment}/deploy/stacks/parameter-preview"

const Group = "group"

type StackParameterPreviewRequest struct {
	TemplateKind     string   `json:"templateKind,omitempty" enum:"template,group" label:"部署模板或组合模板"`
	TemplateID       string   `json:"templateId" required:"true" label:"模板编号"`
	TemplateVersion  string   `json:"templateVersion" required:"true" label:"模板版本"`
	TemplateRevision string   `json:"templateRevision" required:"true" label:"当前选用的模板修订"`
	ServiceName      string   `json:"serviceName,omitempty" label:"关联服务" maxLength:"128"`
	ConfigLabelIDs   []string `json:"configLabelIds" required:"true" label:"配置标签，未命中时依次读取服务与环境参数"`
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
	Source    string `json:"source" required:"true" label:"来源" enum:"manual,label,service,environment,default,missing,conflict"`
	Missing   bool   `json:"missing" required:"true" label:"未配置"`
	LabelID   string `json:"labelId,omitempty" label:"命中标签"`
	LabelName string `json:"labelName,omitempty" label:"命中标签名称"`
	Value     string `json:"value,omitempty" label:"允许展示的规范化值"`
	Issue     string `json:"issue,omitempty" label:"提交前必须解决的问题"`
}

type CreateInput struct {
	TemplateKind            string                     `json:"templateKind,omitempty" enum:"template,group" label:"部署模板或组合模板"`
	Name                    string                     `json:"name" label:"堆栈名称"`
	TemplateID              string                     `json:"templateId" required:"true" label:"模板编号"`
	TemplateVersion         string                     `json:"templateVersion" label:"模板版本"`
	ServiceName             string                     `json:"serviceName" label:"服务名称"`
	Parameters              map[string]json.RawMessage `json:"parameters" label:"部署参数值"`
	ConfirmEnvironment      string                     `json:"confirmEnvironment" label:"生产环境确认名称"`
	TemplateRevision        string                     `json:"templateRevision" label:"模板修订，填写时须与当前内容一致"`
	ConfigLabelIDs          []string                   `json:"configLabelIds" label:"配置标签编号列表"`
	ParameterSourceRevision string                     `json:"parameterSourceRevision" label:"参数来源修订"`
}

// WithSources tells whether the server fills parameters from configuration.
func (in CreateInput) WithSources() bool {
	return in.ConfigLabelIDs != nil || in.ParameterSourceRevision != ""
}

func (in CreateInput) Selection() StackParameterPreviewRequest {
	keys := make([]string, 0, len(in.Parameters))
	for k := range in.Parameters {
		keys = append(keys, k)
	}
	return StackParameterPreviewRequest{TemplateKind: in.TemplateKind, TemplateID: in.TemplateID, TemplateVersion: in.TemplateVersion, TemplateRevision: in.TemplateRevision, ServiceName: strings.TrimSpace(in.ServiceName), ConfigLabelIDs: in.ConfigLabelIDs, ManualKeys: keys}
}

func validList(values []string) bool {
	if values == nil {
		return false
	}
	slices.Sort(values)
	for i, v := range values {
		if v == "" || !utf8.ValidString(v) || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 || utf8.RuneCountInString(v) > 128 ||
			(i > 0 && v == values[i-1]) {
			return false
		}
	}
	return true
}

func (in StackParameterPreviewRequest) ValidTemplate(w http.ResponseWriter) bool {
	if in.TemplateKind != "" && in.TemplateKind != "template" && in.TemplateKind != Group {
		httpx.FailField(w, "templateKind", "请选择部署模板或组合模板")
		return false
	}
	if strings.TrimSpace(in.TemplateID) == "" || strings.ContainsRune(in.TemplateID, 0) {
		httpx.FailField(w, "templateId", "请选择模板")
		return false
	}
	return true
}

func (in StackParameterPreviewRequest) Validate(w http.ResponseWriter) bool {
	if !in.ValidTemplate(w) {
		return false
	}
	switch {
	case strings.TrimSpace(in.TemplateVersion) == "":
		httpx.FailField(w, "templateVersion", "请选择模板版本")
	case strings.TrimSpace(in.TemplateRevision) == "":
		httpx.FailField(w, "templateRevision", "请重新读取模板修订")
	case strings.TrimSpace(in.ServiceName) != in.ServiceName || utf8.RuneCountInString(in.ServiceName) > 128 || strings.IndexFunc(in.ServiceName, unicode.IsControl) >= 0:
		httpx.FailField(w, "serviceName", "请填写有效的关联服务名称")
	case !validList(in.ConfigLabelIDs):
		httpx.FailField(w, "configLabelIds", "标签编号须唯一有效，没有标签时请传空数组")
	case !validList(in.ManualKeys):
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
		"templateKind":   map[string]any{"type": "string", "enum": []string{"template", "group"}, "title": "部署模板或组合模板"},
		"parameters":     map[string]any{"type": "object", "title": "部署参数值", "additionalProperties": true, "description": "参数来源启用时只传手填值"},
		"configLabelIds": map[string]any{"type": "array", "title": "配置标签编号列表", "items": map[string]any{"type": "string"}, "description": "空数组只使用服务和环境参数，与模板版本、模板修订、来源修订一起传入"},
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
