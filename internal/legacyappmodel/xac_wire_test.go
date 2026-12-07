package legacyappmodel

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestXACWireDeployBody(t *testing.T) {
	body, err := buildXACDeployBody("resource \"fixture\" {\r\n  value = \"${var.alias}::${var.alias}::${var.unbound}\"\r\n}", "隔离-fixture",
		[]xacTemplateParam{{Key: "alias", Value: "${var.suffix}"}, {Key: "suffix", Value: "东京"}}, []xacTemplateParam{
			{Key: "retained", Value: "fixture.value"}, {Key: "second", Value: "${var.suffix}"},
		})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Data struct {
			Type       string            `json:"type"`
			Attributes map[string]string `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Data.Type != "stack" || got.Data.Attributes["stack_name"] != "隔离-fixture" || len(got.Data.Attributes) != 2 {
		t.Fatal("unexpected stack envelope", string(raw))
	}
	decoded, err := base64.StdEncoding.DecodeString(got.Data.Attributes["template_body"])
	want := "variable alias {\n  default = \"\"\n}\n" +
		"variable suffix {\n  default = \"\"\n}\n" +
		"resource \"fixture\" {\r\n  value = \"东京::东京::${var.unbound}\"\r\n}\n" +
		"output \"retained\" {\n  sensitive = true \n  value = fixture.value\n}\n" +
		"output \"second\" {\n  sensitive = true \n  value = ${var.suffix}\n}\n"
	if err != nil || string(decoded) != want {
		t.Fatalf("rendered template = %q, want %q: %v", decoded, want, err)
	}

	bare, err := buildXACDeployBody("fixture {}", "plain-stack", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := bare["data"].(document)["attributes"].(document).string("template_body"); got != "Zml4dHVyZSB7fQo=" {
		t.Fatalf("unparameterized template lost its trailing newline: %s", got)
	}
}

func TestXACWireValidationBodyRetainsReferencesAndOmitsStackName(t *testing.T) {
	template := "resource \"fixture\" {\r\n  value = \"${var.alias}\"\r\n}"
	inputs := []xacTemplateParam{{Key: "alias", Value: "value-not-sent"}}
	outputs := []xacTemplateParam{{Key: "result", Value: "fixture.value"}}
	body, err := buildXACValidationBody(template, inputs, outputs)
	if err != nil {
		t.Fatal(err)
	}
	data := body["data"].(document)
	attrs := data["attributes"].(document)
	if len(body) != 1 || len(data) != 2 || len(attrs) != 1 || data.string("type") != "template" {
		t.Fatalf("unexpected validation envelope: %v", body)
	}
	got, err := base64.StdEncoding.DecodeString(attrs.string("template_body"))
	want := "variable alias {\n  default = \"\"\n}\n" + template + "\n" +
		"output \"result\" {\n  sensitive = true \n  value = fixture.value\n}\n"
	if err != nil || string(got) != want {
		t.Fatalf("validation template = %q, want %q: %v", got, want, err)
	}
}

func TestXACWireRenderRejectsInvalidOrOversizedTemplates(t *testing.T) {
	for _, tc := range []struct {
		name, template, stack string
		inputs, outputs       []xacTemplateParam
	}{
		{name: "empty", template: "", stack: "stack"},
		{name: "empty stack", template: "values {}", stack: ""},
		{name: "invalid UTF-8", template: string([]byte{255}), stack: "stack"},
		{name: "missing output expression", template: "values {}", stack: "stack", outputs: []xacTemplateParam{{Key: "out"}}},
		{name: "substitution budget", template: "${var.x}${var.x}", stack: "stack", inputs: []xacTemplateParam{{Key: "x", Value: strings.Repeat("a", maxXACRenderedTemplate)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := buildXACDeployBody(tc.template, tc.stack, tc.inputs, tc.outputs); got != nil || !errors.Is(err, errXACTemplate) {
				t.Fatalf("invalid template rendered: %v %v", got, err)
			}
		})
	}
}

func TestXACWireHeaders(t *testing.T) {
	got := xacHeaders("xac-project", "trusted-actor", "test-env", "fixture-token", "")
	want := document{"authorization": "fixture-token", "X-HIC-Info": document{
		"appid": "xac-project", "userid": "trusted-actor", "env": "test-env",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("deploy additional headers = %v, want %v", got, want)
	}
	want["jobId"] = "bound-upstream-job"
	if got := xacHeaders("xac-project", "trusted-actor", "test-env", "fixture-token", "bound-upstream-job"); !reflect.DeepEqual(got, want) {
		t.Fatalf("query additional headers = %v, want %v", got, want)
	}
}

func xacTestRuntimeReply(t *testing.T, raw string) document {
	t.Helper()
	out, err := decodeDocument([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestXACWireOnlyAcceptsNestedDeployID(t *testing.T) {
	for _, test := range []struct {
		name, reply, id string
		wantErr         error
	}{
		{"received nested", `{"code":200,"job_id":"outer-decoy","data":{"data":{"attributes":{"job_id":"upstream-42","status":"5"}}}}`, "upstream-42", nil},
		{"outer refusal still contains a nested ID", `{"code":403,"data":{"data":{"attributes":{"job_id":"upstream-403"}}}}`, "upstream-403", nil},
		{"HTTP helper string body", `{"code":200,"data":"{\"data\":{\"attributes\":{\"job_id\":\"upstream-43\"}}}"}`, "upstream-43", nil},
		{"numeric ID", `{"data":{"data":{"attributes":{"job_id":42}}}}`, "42", nil},
		{"no reply", `null`, "", errXACDeployNoResponse},
		{"missing", `{}`, "", errXACDeployReceipt},
		{"wrong placement", `{"job_id":"outer","data":{"job_id":"inner","data":{"job_id":"wrong"}}}`, "", errXACDeployReceipt},
		{"empty", `{"data":{"data":{"attributes":{"job_id":""}}}}`, "", errXACDeployReceipt},
		{"invalid nested data", `{"data":"not-json"}`, "", errXACDeployReceipt},
		{"invalid identifier", `{"data":{"data":{"attributes":{"job_id":"fixture\r\nother"}}}}`, "", errXACDeployReceipt},
		{"non-scalar identifier", `{"data":{"data":{"attributes":{"job_id":{"id":"untrusted"}}}}}`, "", errXACDeployReceipt},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseXACDeployReceipt(xacTestRuntimeReply(t, test.reply))
			if got != test.id || !errors.Is(err, test.wantErr) {
				t.Fatalf("third-party ID = %q, error %v; want %q, %v", got, err, test.id, test.wantErr)
			}
		})
	}
}

func xacTestStatus(attributes document) document {
	return document{"data": document{"data": document{"attributes": attributes}}}
}

func TestXACWireQueryStatus(t *testing.T) {
	const running = `{"@message":"任务计划"}\n{"@message":"applied"}\n{"type":"outputs","outputs":{"never":{"value":"early"}}}`
	const failed = `{"@message":"old detail"}\n{"@message":"fixture failed","type":"outputs","outputs":{"never":{"value":"early"}}}`
	const success = `{"type":"outputs","outputs":{"ignored":{"value":"earlier"}}}\n{"type":"outputs","outputs":{"result":{"value":"完成"},"count":{"value":9007199254740993},"enabled":{"value":true},"items":{"value":["one",{"two":"value"}]},"empty":{"value":""}}}`
	badTerminal := xacJobStatus{State: xacJobFailed, Status: "3", Message: errXACStatusMessages.Error()}
	for _, tc := range []struct {
		name  string
		reply document
		want  xacJobStatus
		err   error
	}{
		{name: "unavailable", want: xacJobStatus{State: xacJobUnavailable, Message: "xac查询请求无响应"}},
		{name: "empty payload", reply: document{}, want: xacJobStatus{State: xacJobWaiting, Message: "XAC 查询响应缺少作业状态"}},
		{name: "no status", reply: xacTestStatus(document{"msg": success}), want: xacJobStatus{State: xacJobWaiting, Message: "XAC 查询响应缺少作业状态"}},
		{name: "blank status", reply: xacTestStatus(document{"status": ""}), want: xacJobStatus{State: xacJobWaiting, Message: "XAC 查询响应缺少作业状态"}},
		{name: "running without plan", reply: xacTestStatus(document{"status": "1"}), want: xacJobStatus{State: xacJobRunning, Status: "1", Message: "等待生成任务计划..."}},
		{name: "running numeric status", reply: xacTestStatus(document{"status": json.Number("2"), "msg": running}), want: xacJobStatus{State: xacJobRunning, Status: "2", Message: "任务计划\napplied\nnull\n"}},
		{name: "planning malformed messages", reply: xacTestStatus(document{"status": "1", "msg": "not-json"}), want: xacJobStatus{State: xacJobRunning, Status: "1", Message: "等待生成任务计划..."}},
		{name: "running malformed messages", reply: xacTestStatus(document{"status": "2", "msg": "not-json"}), want: xacJobStatus{State: xacJobRunning, Status: "2", Message: "等待生成任务计划..."}},
		{name: "failure", reply: xacTestStatus(document{"status": "4", "msg": failed}), want: xacJobStatus{State: xacJobFailed, Status: "4", Message: "fixture failed"}},
		{name: "failure 5", reply: xacTestStatus(document{"status": "5", "msg": failed}), want: xacJobStatus{State: xacJobFailed, Status: "5", Message: "fixture failed"}},
		{name: "failure 4 invalid stack", reply: xacTestStatus(document{"status": "4", "msg": "opaque status text"}), want: xacJobStatus{State: xacJobFailed, Status: "4", Message: "XAC 作业失败"}},
		{name: "failure invalid stack", reply: xacTestStatus(document{"status": "5", "msg": "opaque status text"}), want: xacJobStatus{State: xacJobFailed, Status: "5", Message: "XAC 作业失败"}},
		{name: "success ignores earlier outputs when last message is a normal entry", reply: xacTestStatus(document{"status": "3", "msg": `{"type":"outputs","outputs":{"ignored":{"value":"earlier"}}}\n{"@message":"done"}`}), want: xacJobStatus{State: xacJobSucceeded, Status: "3", Message: "xac任务成功"}},
		{name: "legacy other nonempty terminal", reply: xacTestStatus(document{"status": "6", "msg": `{"@message":"done"}`}), want: xacJobStatus{State: xacJobSucceeded, Status: "6", Message: "xac任务成功"}},
		{name: "success with typed outputs", reply: xacTestStatus(document{"status": "3", "msg": success}), want: xacJobStatus{State: xacJobSucceeded, Status: "3", Message: "xac任务成功", Outputs: []xacOutput{
			{"count", "string", json.Number("9007199254740993")}, {"empty", "string", ""}, {"enabled", "string", true},
			{"items", "string", []any{"one", map[string]any{"two": "value"}}}, {"result", "string", "完成"},
		}}},
		{name: "success empty messages", reply: xacTestStatus(document{"status": "3", "msg": ""}), want: badTerminal, err: errXACStatusMessages},
		{name: "success bad message", reply: xacTestStatus(document{"status": "3", "msg": "not-json"}), want: badTerminal, err: errXACStatusMessages},
		{name: "success bad final outputs", reply: xacTestStatus(document{"status": "3", "msg": `{"type":"outputs","outputs":{"a":{"value":"unpublished"},"b":0}}`}), want: badTerminal, err: errXACStatusMessages},
		{name: "invalid envelope", reply: document{"data": "not-json"}, err: errXACStatusEnvelope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseXACJobStatus(tc.reply)
			if !reflect.DeepEqual(got, tc.want) || !errors.Is(err, tc.err) {
				t.Fatalf("status = %+v, error %v; want %+v, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestXACWireQueryDecodesRawHTTPWrapper(t *testing.T) {
	wire := `{"code":200,"data":"{\"data\":{\"attributes\":{\"status\":3,\"msg\":\"{\\\"type\\\":\\\"outputs\\\",\\\"outputs\\\":{\\\"message\\\":{\\\"value\\\":\\\"ready\\\"}}}\"}}}"}`
	got, err := parseXACJobStatus(xacTestRuntimeReply(t, wire))
	if err != nil || got.State != xacJobSucceeded || !reflect.DeepEqual(got.Outputs, []xacOutput{{"message", "string", "ready"}}) {
		t.Fatalf("raw Runtime response: %+v %v", got, err)
	}
}
