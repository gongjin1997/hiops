package legacyappmodel

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxXACRenderedTemplate = 1 << 20

type xacTemplateParam struct {
	Key, Value string
}

type xacOutput struct {
	Key, Type string
	Value     any
}

type xacJobState string

const (
	xacJobUnavailable xacJobState = "unavailable"
	xacJobWaiting     xacJobState = "waiting"
	xacJobRunning     xacJobState = "running"
	xacJobFailed      xacJobState = "failed"
	xacJobSucceeded   xacJobState = "succeeded"
)

type xacJobStatus struct {
	State   xacJobState
	Status  string
	Message string
	Outputs []xacOutput
}

var (
	errXACTemplate         = errors.New("XAC 已登记模板或参数无效")
	errXACDeployNoResponse = errors.New("xac部署请求无响应")
	errXACDeployReceipt    = errors.New("XAC 部署响应缺少有效的第三方作业标识")
	errXACStatusEnvelope   = errors.New("XAC 查询响应结构无效")
	errXACStatusMessages   = errors.New("XAC 终态响应的消息或输出格式无效")
)

// buildXACDeployBody renders already bound parameters using the original
// Runtime format. The function treats template and output expressions as text.
func buildXACDeployBody(template, stackName string, inputs, outputs []xacTemplateParam) (document, error) {
	if strings.TrimSpace(stackName) == "" || !validXACTemplateText(stackName) {
		return nil, errXACTemplate
	}
	rendered, err := renderXACTemplate(template, inputs, outputs, true)
	if err != nil {
		return nil, err
	}
	return document{"data": document{"type": "stack", "attributes": document{
		"template_body": rendered, "stack_name": stackName,
	}}}, nil
}

// Validation sends unresolved variable references with default declarations.
func buildXACValidationBody(template string, inputs, outputs []xacTemplateParam) (document, error) {
	rendered, err := renderXACTemplate(template, inputs, outputs, false)
	if err != nil {
		return nil, err
	}
	return document{"data": document{"type": "template", "attributes": document{
		"template_body": rendered,
	}}}, nil
}

func renderXACTemplate(template string, inputs, outputs []xacTemplateParam, substitute bool) (string, error) {
	if strings.TrimSpace(template) == "" || !validXACTemplateText(template) {
		return "", errXACTemplate
	}
	var prefix, suffix strings.Builder
	for _, in := range inputs {
		if strings.TrimSpace(in.Key) == "" || !validXACTemplateText(in.Key) ||
			prefix.Len()+len(in.Key)+len("variable  {\n  default = \"\"\n}\n") > maxXACRenderedTemplate {
			return "", errXACTemplate
		}
		prefix.WriteString("variable " + in.Key + " {\n  default = \"\"\n}\n")
		if !substitute {
			continue
		}
		if !validXACTemplateText(in.Value) {
			return "", errXACTemplate
		}
		token := "${var." + in.Key + "}"
		growth := len(in.Value) - len(token)
		if growth > 0 && strings.Count(template, token) > (maxXACRenderedTemplate-len(template))/growth {
			return "", errXACTemplate
		}
		template = strings.ReplaceAll(template, token, in.Value)
	}
	for _, out := range outputs {
		if strings.TrimSpace(out.Key) == "" || !validXACTemplateText(out.Key) ||
			strings.TrimSpace(out.Value) == "" || !validXACTemplateText(out.Value) ||
			suffix.Len()+len(out.Key)+len(out.Value)+len("output \"\" {\n  sensitive = true \n  value = \n}\n") > maxXACRenderedTemplate {
			return "", errXACTemplate
		}
		suffix.WriteString("output \"" + out.Key + "\" {\n  sensitive = true \n  value = " + out.Value + "\n}\n")
	}
	if prefix.Len()+len(template)+1+suffix.Len() > maxXACRenderedTemplate {
		return "", errXACTemplate
	}
	rendered := prefix.String() + template + "\n" + suffix.String()
	return base64.StdEncoding.EncodeToString([]byte(rendered)), nil
}

func validXACTemplateText(s string) bool {
	return len(s) <= maxXACRenderedTemplate && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// xacHeaders returns the original additional Runtime headers. The transport
// adds configured appKey and the outer app and actor, serializing X-HIC-Info
// as JSON when it writes the HTTP header.
func xacHeaders(app, actor, env, token, jobID string) document {
	headers := document{"authorization": token, "X-HIC-Info": document{
		"appid": app, "userid": actor, "env": env,
	}}
	if jobID != "" {
		headers["jobId"] = jobID
	}
	return headers
}

func parseXACDeployReceipt(reply document) (string, error) {
	if reply == nil {
		return "", errXACDeployNoResponse
	}
	attrs, err := xacReplyAttributes(reply)
	if err != nil {
		return "", errXACDeployReceipt
	}
	id, ok := xacScalar(attrs["job_id"])
	if !ok || !validCSBHeader(id) {
		return "", errXACDeployReceipt
	}
	return id, nil
}

func parseXACJobStatus(reply document) (xacJobStatus, error) {
	if reply == nil {
		return xacJobStatus{State: xacJobUnavailable, Message: "xac查询请求无响应"}, nil
	}
	attrs, err := xacReplyAttributes(reply)
	if err != nil {
		return xacJobStatus{}, err
	}
	status, statusOK := xacScalar(attrs["status"])
	if !statusOK || status != "" && !validCSBHeader(status) {
		return xacJobStatus{}, errXACStatusEnvelope
	}
	result := xacJobStatus{Status: status, State: xacJobWaiting}
	if status == "" {
		result.Message = "XAC 查询响应缺少作业状态"
		return result, nil
	}
	messages, messagesOK := xacMessageStack(attrs["msg"])
	switch status {
	case "1", "2":
		result.State = xacJobRunning
		if !messagesOK || len(messages) == 0 {
			result.Message = "等待生成任务计划..."
			return result, nil
		}
		var log strings.Builder
		for _, msg := range messages {
			text, ok := xacScalar(msg["@message"])
			if !ok || msg["@message"] == nil {
				text = "null"
			}
			log.WriteString(text)
			log.WriteByte('\n')
		}
		result.Message = log.String()
	case "4", "5":
		result.State, result.Message = xacJobFailed, "XAC 作业失败"
		if messagesOK && len(messages) > 0 {
			if last, ok := xacScalar(messages[len(messages)-1]["@message"]); ok && last != "" {
				result.Message = last
			}
		}
	default:
		// A terminal success code without a usable final message raised an
		// exception in the original step and the resolver marked it failed.
		result.State, result.Message = xacJobFailed, errXACStatusMessages.Error()
		if !messagesOK || len(messages) == 0 || messages[len(messages)-1] == nil {
			return result, errXACStatusMessages
		}
		result.Outputs, err = xacMessageOutputs(messages[len(messages)-1])
		if err != nil {
			return result, err
		}
		result.State, result.Message = xacJobSucceeded, "xac任务成功"
	}
	return result, nil
}

func xacReplyAttributes(reply document) (document, error) {
	// The Java HTTP helper returns the response body as string-valued data.
	// Some callers already decoded that outer data object.
	current := reply
	for _, key := range []string{"data", "data", "attributes"} {
		next, ok := xacWireObject(current[key])
		if !ok {
			return nil, errXACStatusEnvelope
		}
		current = next
	}
	return current, nil
}

func xacWireObject(value any) (document, bool) {
	switch typed := value.(type) {
	case nil:
		return nil, true
	case document:
		return typed, true
	case map[string]any:
		return typed, true
	case string:
		var obj document
		err := xacDecodeJSON(typed, &obj)
		return obj, err == nil
	default:
		return nil, false
	}
}

func xacScalar(value any) (string, bool) {
	switch value.(type) {
	case nil:
		return "", true
	case string, json.Number, float64:
		return document{"value": value}.string("value"), true
	default:
		return "", false
	}
}

func xacMessageStack(value any) ([]document, bool) {
	msg, ok := value.(string)
	if !ok {
		return nil, value == nil
	}
	if msg == "" {
		return nil, true
	}
	var stack []document
	// Runtime msg is a sequence of JSON objects joined by literal backslash-n.
	// The Java service replaces those delimiters globally before parsing.
	err := xacDecodeJSON("["+strings.ReplaceAll(msg, "\\n", ",")+"]", &stack)
	return stack, err == nil
}

func xacMessageOutputs(message document) ([]xacOutput, error) {
	if message.string("type") != "outputs" {
		return nil, nil
	}
	fields, ok := xacWireObject(message["outputs"])
	if !ok {
		return nil, errXACStatusMessages
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]xacOutput, 0, len(keys))
	for _, key := range keys {
		item, ok := xacWireObject(fields[key])
		if !ok || item == nil {
			return nil, errXACStatusMessages
		}
		out = append(out, xacOutput{Key: key, Type: "string", Value: item["value"]})
	}
	return out, nil
}

func xacDecodeJSON(text string, out any) error {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errXACStatusEnvelope
	}
	return nil
}
