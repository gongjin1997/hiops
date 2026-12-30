package workflow_test

import (
	"testing"

	"hiops/internal/delivery/workflow"
)

func TestCheckReasonShowsOnlyFixedWordsAndNumbers(t *testing.T) {
	for message, want := range map[string]string{
		"HTTP 状态码 503 不在期望范围 [200, 299] 内": "返回 503，应在 200 到 299 之间",
		"HTTP 状态码 502 不等于预期 200":           "返回 502，应为 200",
		"HTTP 响应内容未包含期望关键字":                "返回的内容里没有要求的文字",
		"进程实例数不足（匹配 0，要求至少 1）":             "找到 0 个进程，至少要 1 个",
		"容器工作负载 pay 就绪副本数 1 不等于期望值 3":      "就绪 1 个副本，应为 3 个",
		// 地址、脚本输出和网络库的原文都不带出来
		"检查脚本退出码 2（期望 0）：password=SECRET timeout":                                                         "脚本退出码 2，应为 0",
		`HTTP 请求失败：Get "http://10.0.0.8:8080/health?token=SECRET": dial tcp: connect: connection refused`: "连接被拒绝，服务可能没有启动",
		"TCP 连接 10.0.0.8:3306 超时":                                            "等不到回应，超时了",
		"TCP 探活失败: dial tcp: lookup db.internal: no such host":               "域名解析不到",
		"读取 Kubernetes 集群配置失败: secret SECRET":                                "读不到容器集群里的状态",
		"something unexpected at 10.0.0.8 SECRET":                            "",
		"HTTP 请求失败：Get \"http://10.0.0.8/health\": unexpected scheme SECRET": "",
		"": "",
	} {
		if got := workflow.CheckReason(message); got != want {
			t.Errorf("%q 得到 %q，应为 %q", message, got, want)
		}
	}
}
