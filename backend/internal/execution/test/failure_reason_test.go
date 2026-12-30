package execution_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"hiops/internal/execution"
)

func TestFailureReasonPicksTheUsefulLine(t *testing.T) {
	for name, tc := range map[string]struct{ message, want string }{
		"平台自己的一句话原样保留": {"目标执行超过截止时间", "目标执行超过截止时间"},
		"只有一行输出时去掉前缀":  {"节点运维脚本失败 /bin/sh: 2: python3: not found", "/bin/sh: 2: python3: not found"},
		"原因在中间，后面是收尾": {
			"节点运维脚本失败 解压安装包\n启动 redis\nbind: Address already in use 0.0.0.0:6379\n恢复原来的配置\n+ exit 1\n",
			"bind: Address already in use 0.0.0.0:6379",
		},
		"中文原因": {"节点运维脚本失败 检查端口\n端口 6379 已被占用\n已退出 1", "端口 6379 已被占用"},
		"Python 堆栈取最后的异常": {
			"节点运维脚本失败 Traceback (most recent call last):\n  File \"<stdin>\", line 3, in <module>\nPermissionError: [Errno 13] Permission denied: '/data'",
			"PermissionError: [Errno 13] Permission denied: '/data'",
		},
		"终端颜色去掉":  {"节点运维脚本失败 start\n\x1b[31mERROR: disk is full\x1b[0m\r\n", "ERROR: disk is full"},
		"没有像原因的行": {"节点运维脚本失败 第一步\n第二步\n----\nexit 3", "第二步"},
		"只有收尾行":   {"节点运维脚本失败 exit 3", ""},
		"空":       {"  \n", ""},
	} {
		if got := execution.FailureReason(tc.message); got != tc.want {
			t.Errorf("%s：得到 %q，应为 %q", name, got, tc.want)
		}
	}
	long := execution.FailureReason("error: " + strings.Repeat("长", 400))
	if n := utf8.RuneCountInString(long); n != 161 || !strings.HasSuffix(long, "…") {
		t.Errorf("过长的原因没有截断：%d 字", n)
	}
}
