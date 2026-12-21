package cli

import (
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"strings"

	"hiops/internal/httpx"
)

type buildMetadata struct {
	Version        string
	BuildTime      string
	Revision       string
	ReportRevision string
	GoVersion      string
	Platform       string
}

func readBuildMetadata() buildMetadata {
	ver, builtAt := httpx.RuntimeBuildInfo()
	rev := ""
	modified := false
	if info, ok := debug.ReadBuildInfo(); ok {
		if ver == "dev" {
			mainVer := strings.TrimSpace(info.Main.Version)
			if mainVer != "" && mainVer != "(devel)" {
				ver = mainVer
			}
		}
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				rev = strings.TrimSpace(setting.Value)
			case "vcs.modified":
				modified = strings.TrimSpace(setting.Value) == "true"
			}
		}
	}
	if builtAt == "" {
		builtAt = "未记录"
	}
	reportRevision := rev
	if rev != "" && modified {
		reportRevision += "-dirty"
	}
	if rev == "" {
		rev = "未记录"
	} else if modified {
		rev += "（含未提交改动）"
	}
	return buildMetadata{
		Version:        ver,
		BuildTime:      builtAt,
		Revision:       rev,
		ReportRevision: reportRevision,
		GoVersion:      runtime.Version(),
		Platform:       runtime.GOOS + "/" + runtime.GOARCH,
	}
}

func writeVersionInfo(w io.Writer) error {
	meta := readBuildMetadata()
	_, err := fmt.Fprintf(
		w,
		"Hand Infra OPS 节点代理（hiops-agent）\n程序版本: %s\n构建时间: %s\n代码提交: %s\n运行环境: %s (%s)\n",
		meta.Version,
		meta.BuildTime,
		meta.Revision,
		meta.GoVersion,
		meta.Platform,
	)
	return err
}

const rootHelpText = `Hand Infra OPS（汉得基础架构运维平台）节点代理（hiops-agent）

用法:
  hiops-agent [运行选项]
  hiops-agent <子命令> [选项]

子命令:
  enroll    使用一次性接入票据完成本机节点接入并安装或启动服务
  version   显示程序版本、构建时间、代码提交与运行环境（离线可用）
  help      显示本帮助或指定子命令的帮助（如 hiops-agent help enroll）

核心与连接选项（二选一：已接入目录 --enrollment-state，或手动提供 --server / --node / --token-file）:
  --enrollment-state <目录>     从私有目录加载已完成接入的本机节点身份与凭据（默认取自配置）
  --config <文件>               指定 hiops.yaml 配置文件路径（请使用空格传参，如 --config /etc/hiops/hiops.yaml；未指定时按默认路径与环境变量加载）
  --server <地址>               平台服务地址（HTTPS URL；手动运行模式必填，可由配置提供）
  --node <编号>                 平台分配的节点编号（手动运行模式必填，可由配置提供）
  --token-file <文件>           节点认证令牌文件路径（仅本人可读；不接受命令行直接传明文令牌）
  --root <目录>                 节点本地受管安装根目录
  --poll <时长>                 心跳与任务领取轮询间隔覆盖（如 5s；默认 0 使用内置间隔）
  --version                     显示版本信息并退出（等同于 hiops-agent version，离线可用）

本地受管清单与文件交换选项:
  --services-file <文件>        本地允许管理的服务白名单文件
  --exchange-root <目录>        环境级受控文件交换的本地根目录
  --exchange-prefix <路径>      任务中映射到文件交换目录的绝对路径前缀
  --peer-checks-file <文件>     本地登记的对等节点与服务端口连通性检查清单
  --operations-file <文件>      本地已登记的运维脚本与参数定义文件
  --iac-operations-file <文件>  本地已登记的 IaC 脚本与公开输出定义文件
  --stack-status-file <文件>    本地受信任的堆栈服务状态登记文件

本地监督器选项（启用本机自更新与失败回退时使用）:
  --supervisor-state <目录>     本地已批准节点发行与监督状态的私有目录（非空时以监督器模式启动）
  --supervisor-releases <目录>  本地候选发行版本所在目录
  --supervisor-trust <文件>     本地版本号到 SHA-256 摘要的批准清单文件

危险选项（请谨慎启用）:
  --allow-http                  允许以明文 HTTP 连接非本机回环的平台地址（默认关闭）。
                                后果：节点认证令牌、任务指令、脚本内容与运行回执将以明文传输，
                                存在窃听、篡改与中间人劫持风险；仅限隔离可信内网使用，
                                禁止在公网或不可信网络开启。

注意事项:
  1. version、--version、help、--help、-h 均完全离线可用，不读取配置文件、不连接数据库，也不启动节点。
  2. 命令行选项会覆盖 hiops.yaml 及 HIOPS_AGENT_* 环境变量中的同名设置；指定 --config 时请使用空格传参（如 --config /etc/hiops/hiops.yaml），不要使用 --config=... 等号写法（等号写法会沿用环境变量或默认配置预加载）。
  3. 切勿将令牌或接入票据明文写在命令行参数中，请始终使用权限为 chmod 600 的私有文件或标准输入管道。

常用示例:
  1. 查看版本（离线）:     hiops-agent version
  2. 查看接入帮助（离线）: hiops-agent enroll --help
  3. 首次接入本机节点:     hiops-agent enroll --ticket-file ./enroll-ticket.json
  4. 按已接入状态运行:     hiops-agent --enrollment-state /var/lib/hiops-agent/enrollment
`

const enrollHelpText = `Hand Infra OPS 节点代理首次接入（hiops-agent enroll）

用法:
  hiops-agent enroll --ticket-file <票据文件> [其他选项]
  hiops-agent enroll --ticket-file - [其他选项] < <票据文件>

必填输入选项（二选一：通过 --ticket-file 指定 0600 私有文件，或省略 / 传 - 经管道标准输入读取）:
  --ticket-file <文件>   一次性接入票据 JSON 文件路径（须归当前用户所有且权限为 chmod 600，
                         内容为平台签发的 v1 接入票据 JSON）。
                         省略或传 "-" 时从标准输入管道读取完整 JSON（拒绝交互终端直接输入）。

常用可选选项:
  --state-dir <目录>     保存本机节点身份、已安装代理程序及运行状态的私有目录（须为绝对路径）。
                         默认：指定 --system 时为 /var/lib/hiops-agent/enrollment；
                         否则为 ${XDG_DATA_HOME:-~/.local/share}/hiops-agent/enrollment。
  --system               以 root 身份安装系统级 systemd 服务单元（/etc/systemd/system）；
                         默认安装当前用户的 systemd 用户单元。
                         注意：必须以 root 运行，且不可与 --foreground 同时使用。
  --foreground           完成接入认领后直接在前台运行节点代理，不安装 systemd 服务单元（默认关闭）。
                         注意：不可与 --system 同时使用，适合容器或临时调试场景。

危险选项（请谨慎启用）:
  --allow-http           允许通过明文 HTTP 连接非本机回环的平台地址（默认关闭，仅默认放行 HTTPS 与回环地址）。
                         后果：一次性接入票据、认领生成的长期节点凭据以及后续心跳与任务均以明文传输，
                         存在凭据泄露与中间人劫持风险；仅限隔离可信内网使用，禁止在公网或不可信网络开启。

注意事项:
  1. enroll 仅接受命名选项，严禁将凭证或票据作为位置参数传入，以免泄露到进程列表与命令历史。
  2. 票据文件必须满足当前用户所有且权限为 0600（chmod 600 <文件>）；接入完成后请立即删除本地一次性票据文件。
  3. 同一状态目录绑定某台主机与环境后不可复用于其他主机或环境；若服务安装中断，可用同一票据与状态目录重跑续接。
  4. 查看本帮助完全离线，不会读取票据文件、不会连接平台，也不会安装或修改本机 systemd 单元。

常用示例:
  1. 使用私有票据文件接入（安装当前用户级 systemd 服务）:
     chmod 600 ./enroll-ticket.json
     hiops-agent enroll --ticket-file ./enroll-ticket.json
     rm -f ./enroll-ticket.json
  2. 以 root 安装系统级服务（默认状态目录 /var/lib/hiops-agent/enrollment）:
     sudo hiops-agent enroll --ticket-file /root/enroll-ticket.json --system
  3. 通过管道传入票据并在前台运行（不安装 systemd 服务）:
     hiops-agent enroll --ticket-file - --foreground < ./enroll-ticket.json
`

const versionHelpText = `Hand Infra OPS 节点代理版本查询（hiops-agent version）

用法:
  hiops-agent version
  hiops-agent --version

说明:
  离线输出当前 hiops-agent 可执行文件的实际构建版本、构建时间、代码提交与运行环境信息。
  该命令不读取配置文件、不连接数据库或平台服务，也不会启动节点代理。
`

func writeRootHelp(w io.Writer) error {
	_, err := io.WriteString(w, rootHelpText)
	return err
}

func writeEnrollHelp(w io.Writer) error {
	_, err := io.WriteString(w, enrollHelpText)
	return err
}

func writeVersionHelp(w io.Writer) error {
	_, err := io.WriteString(w, versionHelpText)
	return err
}
