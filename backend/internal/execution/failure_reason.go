package execution

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// 一句原因最多这么长，完整的说明和输出在详情里。
const maxFailureReason = 160

var (
	terminalCodes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b[()][0-9A-B]`)
	// 像是在说原因的一行
	reasonLine = regexp.MustCompile(`(?i)\b(error|fatal|fail(ed|ure)?|denied|refused|cannot|can't|unable|not found|no such|not permitted|unreachable|timed? ?out|already in use|in use|exceeded|invalid|missing|killed|panic|exception|no space)\b|Error:|Exception:|错误|失败|拒绝|超时|不存在|找不到|没有权限|权限不足|无法|不能|不足|占用|冲突|缺少|无效`)
	// 只说明结束了，或者是命令回显、堆栈和分隔线，不算原因
	noiseLine = regexp.MustCompile(`(?i)^\++ |^[-=*#\s.]+$|^at \S|^File "|^Traceback\b|^make(\[\d+\])?: \*\*\*|^npm ERR! (code|errno|A complete log)|^(command |script )?(exit(ed)?|returned)( with)?( (code|status))?[ :]*\d*$|^…（中间省略`)
)

// 节点把脚本的输出接在这句话后面。
const scriptFailedPrefix = "节点运维脚本失败 "

// FailureReason 从失败说明里挑出真正的原因。节点把脚本的整段输出放在说明里，有用的一句通常在最后几行：
// 从后往前找像是在说原因的那一行，找不到就用最后一行。它只截取说明里已有的文字，不带来新的内容。
func FailureReason(message string) string {
	text := strings.TrimPrefix(terminalCodes.ReplaceAllString(message, ""), scriptFailedPrefix)
	var last, reason string
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || noiseLine.MatchString(line) {
			continue
		}
		last = line
		if reasonLine.MatchString(line) {
			reason = line
		}
	}
	if reason == "" {
		reason = last
	}
	if utf8.RuneCountInString(reason) > maxFailureReason {
		reason = string([]rune(reason)[:maxFailureReason]) + "…"
	}
	return reason
}
