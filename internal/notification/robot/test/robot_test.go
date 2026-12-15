package robot_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"hiops/internal/notification/robot"
)

func TestRobotSigning(t *testing.T) {
	at := time.UnixMilli(1700000000123)
	u, _ := url.Parse("https://oapi.dingtalk.com/robot/send?access_token=sample")
	b, err := robot.Encode("dingtalk", u, "example", "sample-sign", at)
	if err != nil || string(b) != `{"msgtype":"text","text":{"content":"example"}}` || u.RawQuery != "access_token=sample&sign=JanXGRKBtmxMGa1YR%2FrdxuRrXw%2B5Uz8rpY3NbgHFSzI%3D&timestamp=1700000000123" {
		t.Fatal("ding signature")
	}
	u, _ = url.Parse("https://open.feishu.cn/open-apis/bot/v2/hook/sample")
	b, err = robot.Encode("feishu", u, "example", "sample-sign", at)
	if err != nil || string(b) != `{"content":{"text":"example"},"msg_type":"text","sign":"hygtAYiiG7NPUmGjEV3x7KSxG7Iplqjde2er009U1R8=","timestamp":"1700000000"}` {
		t.Fatal("feishu signature")
	}
	changed, err := robot.Encode("feishu", u, "example", "sample-sign", at.Add(time.Second))
	if err != nil || string(changed) == string(b) || !strings.Contains(string(changed), `"text":"example"`) {
		t.Fatal("timestamp not refreshed")
	}
	if _, err := robot.Encode("wecom", u, "example", "", at); err == nil {
		t.Fatal("host mismatch")
	}
	u, _ = url.Parse("https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=sample")
	if _, err := robot.Encode("wecom", u, "example", "sample-sign", at); err == nil {
		t.Fatal("misleading signature")
	}
}
func TestRobotAcknowledgements(t *testing.T) {
	for _, tc := range []struct {
		kind, body  string
		code        int64
		limited, ok bool
	}{
		{"wecom", `{"errcode":0,"errmsg":"ok"}`, 0, false, true},
		{"wecom", `{"errcode":45009}`, 45009, true, true},
		{"dingtalk", `{"errcode":130101}`, 130101, true, true},
		{"dingtalk", `{"errcode":310000,"errmsg":"private"}`, 310000, false, true},
		{"feishu", `{"code":11232}`, 11232, true, true},
		{"feishu", `{"code":0}`, 0, false, true},
		{"feishu", `{"errcode":0}`, 0, false, false},
		{"feishu", `{"code":0,"code":1}`, 0, false, false},
		{"wecom", `{"errcode":null}`, 0, false, false},
		{"wecom", `{"errcode":"0"}`, 0, false, false},
		{"wecom", `{"errcode":0}{}`, 0, false, false},
		{"wecom", `{"errcode":0`, 0, false, false},
	} {
		c, l, ok := robot.Receipt(tc.kind, []byte(tc.body))
		if c != tc.code || l != tc.limited || ok != tc.ok {
			t.Fatalf("unexpected receipt for %s", tc.kind)
		}
	}
}
