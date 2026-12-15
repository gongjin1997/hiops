package message_test

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"hiops/internal/notification/message"
	"hiops/internal/notification/robot"
)

type sample struct {
	Identity           message.Identity
	Snapshot, Expected json.RawMessage
}

func samples(t *testing.T) []sample {
	t.Helper()
	b, err := os.ReadFile("testdata/events.json")
	var all []sample
	if err != nil || json.Unmarshal(b, &all) != nil || len(all) != 5 {
		t.Fatal("invalid golden events")
	}
	return all
}

func TestWebhookBodies(t *testing.T) {
	for _, f := range samples(t) {
		t.Run(f.Identity.Event, func(t *testing.T) {
			var expected bytes.Buffer
			if err := json.Compact(&expected, f.Expected); err != nil {
				t.Fatal(err)
			}
			m, err := message.Render(f.Identity, f.Snapshot)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(m)
			if err != nil || !bytes.Equal(raw, expected.Bytes()) {
				t.Fatalf("unexpected event %s", raw)
			}
			text, _ := json.Marshal(m.Text)
			for kind, host := range map[string]string{"wecom": "qyapi.weixin.qq.com", "dingtalk": "oapi.dingtalk.com", "feishu": "open.feishu.cn"} {
				u := &url.URL{Scheme: "https", Host: host, Path: "/sample"}
				got, err := robot.Encode(kind, u, m.Text, "", m.OccurredAt)
				want := `{"msgtype":"text","text":{"content":` + string(text) + "}}"
				if kind == "feishu" {
					want = `{"content":{"text":` + string(text) + `},"msg_type":"text"}`
				}
				if err != nil || string(got) != want {
					t.Fatalf("%s body mismatch", kind)
				}
			}
		})
	}
}

func TestWebhookBounds(t *testing.T) {
	all := samples(t)
	f := all[3]
	var obj map[string]any
	if json.Unmarshal(f.Snapshot, &obj) != nil {
		t.Fatal("sample")
	}
	task := obj["task"].(map[string]any)
	task["trigger"] = "manual"
	task["scheduledAt"] = nil
	task["name"] = strings.Repeat("长", 100)
	task["failedSteps"] = []string{"一", "二", "三", "四"}
	task["steps"] = map[string]int{"total": 6, "failed": 4, "succeeded": 1, "skipped": 1}
	task["reason"] = "never-include"
	obj["base"] = ""
	obj["site"] = ""
	raw, _ := json.Marshal(obj)
	m, err := message.Render(f.Identity, raw)
	b, _ := json.Marshal(m)
	if err != nil || m.Link != "" || strings.Contains(string(b), "never-include") || strings.Contains(m.Text, "计划时间") || !strings.Contains(m.Text, "触发：手动\n") || !strings.Contains(m.Text, "一、二、三等 4 个）") || !strings.Contains(m.Text, "1 步跳过") || !strings.HasSuffix(m.Text, "来自 Hand Infra OPS") || utf8.RuneCountInString(m.Task.Name) != 64 || !strings.HasSuffix(m.Task.Name, "…") {
		t.Fatal("manual run, allowlist or truncation")
	}
	veryLong := strings.Repeat("😀", 128)
	obj["site"], obj["environmentName"], task["name"] = veryLong, veryLong, veryLong
	task["workflow"].(map[string]any)["name"] = veryLong
	task["failedSteps"] = []string{veryLong, veryLong, veryLong, veryLong}
	obj["base"] = "https://ops.example.com/" + strings.Repeat("a", 600)
	raw, _ = json.Marshal(obj)
	m, err = message.Render(f.Identity, raw)
	if err != nil || len(m.Text) > 2000 || !utf8.ValidString(m.Text) || !strings.Contains(m.Text, "查看："+obj["base"].(string)+"/console/env/env/release/workflows/runs/run\n") {
		t.Fatal("budget or link")
	}
	for _, base := range []string{"https://u:p@ops.example.com", "https://ops.example.com/?a=b", "https://ops.example.com/#frag", "file:///tmp/test"} {
		obj["base"] = base
		raw, _ = json.Marshal(obj)
		m, err = message.Render(f.Identity, raw)
		if err != nil || m.Link != "" || strings.Contains(m.Text, "查看：") {
			t.Fatal("unsafe link")
		}
	}
	f = all[0]
	f.Identity.Environment = "a/b"
	f.Identity.SourceID = "a+b/测试"
	raw = bytes.Replace(f.Snapshot, []byte(`"id": "check"`), []byte(`"id": "a+b/测试"`), 1)
	m, err = message.Render(f.Identity, raw)
	if err != nil || !strings.HasSuffix(m.Link, "/console/env/a%2Fb/monitor/checks?check=a%2Bb%2F%E6%B5%8B%E8%AF%95") {
		t.Fatal("identifier escaping")
	}
}
