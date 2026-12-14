package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"hiops/internal/deploy/step"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// These types define the editor inputs. Registry metadata is reflected from
// these exact declarations. SQL keeps the parser used by database dispatch.
type scriptInput struct {
	ID      string            `json:"scriptId" choice:"source"`
	Content string            `json:"scriptContent" choice:"source"`
	Type    string            `json:"scriptType"`
	Digest  string            `json:"scriptDigest"`
	Name    string            `json:"scriptName"`
	User    string            `json:"execUser" required:"true"`
	Hosts   any               `json:"hosts" required:"true" field:"hosts"`
	Params  map[string]string `json:"params" field:"stringMap"`
}

type fileInput struct {
	FilePath    string `json:"filePath" choice:"source"`
	KittingFile string `json:"kittingFile" choice:"source"`
	TargetPath  string `json:"targetPath" required:"true"`
	ExecUser    string `json:"execUser" required:"true"`
	Hosts       any    `json:"hosts" required:"true" field:"hosts"`
	User        string `json:"user"`
	Group       string `json:"group"`
	Mode        int    `json:"mode"`
}

type inputField struct {
	Key               string   `json:"key"`
	Type              string   `json:"type"`
	Required          bool     `json:"required"`
	Choice            string   `json:"choice,omitempty"`
	RequiredFor       []string `json:"requiredFor,omitempty"`
	UnavailableReason string   `json:"unavailableReason,omitempty"`
}

type stepTypeView struct {
	execution.ExecutorDescriptor
	InputFields []inputField `json:"inputFields,omitempty"`
}

func stepFields(typ string) []inputField {
	var schema reflect.Type
	switch typ {
	case "script":
		schema = reflect.TypeFor[scriptInput]()
	case "sendFile":
		schema = reflect.TypeFor[fileInput]()
	case "sqlTool":
		schema = reflect.TypeFor[step.DatabaseScript]()
	default:
		return nil
	}
	out := make([]inputField, 0, schema.NumField())
	for i := 0; i < schema.NumField(); i++ {
		f := schema.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		kind := f.Tag.Get("field")
		if kind == "" {
			switch f.Type.Kind() {
			case reflect.Bool:
				kind = "boolean"
			case reflect.Int:
				kind = "integer"
			case reflect.Slice:
				kind = "array"
			default:
				kind = "string"
			}
		}
		item := inputField{Key: key, Type: kind, Required: f.Tag.Get("required") == "true", Choice: f.Tag.Get("choice")}
		if raw := f.Tag.Get("requiredFor"); raw != "" {
			item.RequiredFor = strings.Split(raw, ",")
		}
		if typ == "sendFile" && key == "kittingFile" {
			item.UnavailableReason = missingKitContext
		}
		out = append(out, item)
	}
	return out
}

func stepLibrary(items []execution.ExecutorDescriptor) []stepTypeView {
	out := make([]stepTypeView, 0, len(items))
	for _, d := range items {
		out = append(out, stepTypeView{d, stepFields(d.Type)})
	}
	return out
}

type stepErrors struct {
	fields      *httpx.FieldErrors
	st          *TemplateStep
	path, label string
}

func atStep(fields *httpx.FieldErrors, st *TemplateStep, member, index int) stepErrors {
	path, label := fmt.Sprintf("steps[%d]", index), fmt.Sprintf("第 %d 步", index+1)
	if member > 0 {
		path = fmt.Sprintf("members[%d].%s", member-1, path)
		label = fmt.Sprintf("运行组第 %d 个成员的%s", member, label)
	}
	return stepErrors{fields, st, path, label}
}

func (e stepErrors) add(k, msg string) {
	e.fields.Add(e.path+"."+k, e.label+" "+msg)
}
func (e stepErrors) config(k, msg string) { e.add(e.st.property(k), msg) }

func (e stepErrors) common() {
	st := e.st
	for _, f := range st.inputErrors {
		e.add(f.Field, f.Message)
	}
	p := st.Policy
	if p.TimeoutSeconds < 0 || p.TimeoutSeconds > 604800 {
		e.add("policy.timeoutSeconds", "超时时间须为 1 至 604800 秒")
	}
	if p.OnFailure != "" && p.OnFailure != execution.OnFailureFail && p.OnFailure != execution.OnFailureContinue {
		e.add("policy.onFailure", "失败策略须为 fail 或 continue")
	}
	if st.Type == "script" || st.Type == "sendFile" || st.Type == "sqlTool" {
		if strings.TrimSpace(st.Name) == "" && strings.TrimSpace(st.Key) == "" {
			key := "name"
			if st.flat {
				key = "stepName"
			}
			e.add(key, "请填写步骤显示名")
		}
	}
}

// Inspect one property at a time. Decoding a whole object into a struct
// accepts case-insensitive matches and returns only the first type error.
func (e stepErrors) decode(out any) bool {
	st := e.st
	v := reflect.ValueOf(out).Elem()
	valid := true
	for i, f := range stepFields(st.Type) {
		value, exists := st.Config[f.Key]
		if !exists {
			continue
		}
		b, err := json.Marshal(value)
		if value == nil || err != nil || json.Unmarshal(b, v.Field(i).Addr().Interface()) != nil {
			e.config(f.Key, "请检查字段类型，预期为 "+f.Type)
			valid = false
		}
	}
	return valid
}
