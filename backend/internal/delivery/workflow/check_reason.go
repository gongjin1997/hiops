package workflow

import (
	"regexp"
	"strings"
)

// 检查没通过的原因。检查的原始消息里可能有地址和脚本输出，页面不显示它；
// 这里只认平台和节点自己写的几种说法，拿出其中的数字，换成一句固定的话。认不出来时不写原因。
var checkReasons = []struct {
	pattern *regexp.Regexp
	text    string
}{
	{regexp.MustCompile(`^检查脚本退出码 (-?\d+)（期望 (\d+)）`), "脚本退出码 $1，应为 $2"},
	{regexp.MustCompile(`^HTTP 状态码 (\d+) 不在期望范围 \[(\d+), (\d+)\] 内$`), "返回 $1，应在 $2 到 $3 之间"},
	{regexp.MustCompile(`^HTTP 状态码 (\d+) 不等于预期 (\d+)$`), "返回 $1，应为 $2"},
	{regexp.MustCompile(`^HTTP 响应内容未包含期望关键字$|^HTTP 响应体未包含预期内容$`), "返回的内容里没有要求的文字"},
	{regexp.MustCompile(`^进程实例数不足（匹配 (\d+)，要求至少 (\d+)）$`), "找到 $1 个进程，至少要 $2 个"},
	{regexp.MustCompile(`^容器工作负载 .* 就绪副本数 (\d+) 不等于期望值 (\d+)$`), "就绪 $1 个副本，应为 $2 个"},
	{regexp.MustCompile(`^当前环境未配置已启用的 Kubernetes 集群集成$`), "环境没有启用容器集群"},
	{regexp.MustCompile(`^(读取 Kubernetes 集群配置|查询容器工作负载状态)失败: `), "读不到容器集群里的状态"},
	{regexp.MustCompile(`^数据库连接检查失败，`), "数据库连不上"},
	{regexp.MustCompile(`^节点检查脚本 .* 未在当前环境登记$`), "检查脚本没有在这个环境登记"},
	{regexp.MustCompile(`^内核跳过了本项检查，`), "这次没有执行，请重新调测"},
	// 下面几种来自网络库，前面都有平台写的开头。
	{regexp.MustCompile(`^(HTTP|TCP) .*(超时|timeout|deadline exceeded)`), "等不到回应，超时了"},
	{regexp.MustCompile(`^(HTTP|TCP) .*connection refused`), "连接被拒绝，服务可能没有启动"},
	{regexp.MustCompile(`^(HTTP|TCP) .*no such host`), "域名解析不到"},
	{regexp.MustCompile(`^(HTTP|TCP) .*(no route to host|network is unreachable)`), "网络不通"},
	{regexp.MustCompile(`^(HTTP|TCP) .*(x509|certificate)`), "证书没有通过校验"},
	{regexp.MustCompile(`^(HTTP|TCP) .*(connection reset|EOF)`), "连接被对方断开"},
	{regexp.MustCompile(`^(进程检查|节点检查脚本执行|读取 HTTP 响应体)超时$`), "超时没有完成"},
}

// CheckReason 把一条没通过的检查消息换成可以直接显示的原因，认不出来时返回空。
func CheckReason(message string) string {
	message = strings.TrimSpace(message)
	for _, r := range checkReasons {
		if m := r.pattern.FindStringSubmatchIndex(message); m != nil {
			return string(r.pattern.ExpandString(nil, r.text, message, m))
		}
	}
	return ""
}
