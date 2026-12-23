// Command hiops 是 Hand Infra OPS 的唯一程序：平台、机器上的节点程序、打包工具都是它。
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"strings"
)

// version 在构建时写入：-ldflags "-X main.version=1.0.0"。
var version = ""

const usage = `Hand Infra OPS（汉得基础架构运维平台）%s

平台：
  hiops install                   装成系统服务并启动；换了新程序再执行一次就是升级
  hiops serve --data 目录          直接在前台启动
  hiops reset-password 用户名       忘了密码时重设
  hiops remove                    卸掉系统服务，数据目录留着

安装包：
  hiops pkg check 目录或压缩包       检查写得对不对
  hiops pkg build 目录             打成 名称-版本.tar.gz

机器（一般不用手敲，在平台“主机资产”里复制接入命令）：
  hiops agent join --server 地址 --token 口令
  hiops agent remove              从这台机器上卸掉节点程序

每个命令后面加 -h 看参数。
`

var commands = map[string]func([]string) error{
	"serve": serve, "install": install, "remove": remove, "reset-password": resetPassword,
	"pkg check": pkgCheck, "pkg build": pkgBuild,
	"agent join": agentJoin, "agent run": agentRun, "agent remove": agentRemove,
	"demo": demo, // 只给示例安装包用
	"version": func([]string) error {
		fmt.Println(versionText())
		return nil
	},
}

func main() {
	args := os.Args[1:]
	for n := min(2, len(args)); n > 0; n-- {
		if f := commands[strings.Join(args[:n], " ")]; f != nil {
			if err := f(args[n:]); err != nil && !errors.Is(err, flag.ErrHelp) {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
	}
	fmt.Fprintf(os.Stderr, usage, versionText())
	if len(args) > 0 && args[0] != "help" && args[0] != "-h" && args[0] != "--help" {
		os.Exit(2)
	}
}

func versionText() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) > 7 {
				return "dev-" + s.Value[:7]
			}
		}
	}
	return "dev"
}

// parse 读参数。目录、用户名这些写在选项前面后面都行，多写了算错。
func parse(f *flag.FlagSet, args []string, positional ...*string) error {
	f.SetOutput(os.Stderr)
	for i := 0; ; i++ {
		if err := f.Parse(args); err != nil {
			return err
		}
		if f.NArg() == 0 {
			return nil
		}
		if i == len(positional) {
			return fmt.Errorf("多了参数：%s", strings.Join(f.Args(), " "))
		}
		*positional[i], args = f.Arg(0), f.Args()[1:]
	}
}
