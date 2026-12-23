package agent

import (
	"cmp"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"hiops/internal/proto"
)

// Facts 收集机器的基本情况，收不到的留空。
func Facts() proto.Facts {
	f := proto.Facts{OS: osName(), Arch: runtime.GOARCH, CPU: runtime.NumCPU(), Memory: memory(), Root: os.Geteuid() == 0}
	if data, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		f.Kernel = strings.TrimSpace(string(data))
	}
	mounts, _ := os.ReadFile("/proc/self/mounts")
	for _, path := range partitions(string(mounts)) {
		// 按 GB 取整：磁盘每时每刻都在变，不值得为几 KB 更新一次记录。
		if total, free := space(path); total>>30 > 0 {
			f.Disks = append(f.Disks, proto.Disk{Path: path, Total: total, Free: free >> 30 << 30})
		}
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			f.IPs = append(f.IPs, n.IP.String())
		}
	}
	return f
}

// partitions 从挂载表里挑出放得了东西的本机分区。网络盘不看：对面没开机时，查一下就会卡住。
func partitions(mounts string) []string {
	var out []string
	seen := map[string]bool{}
	for line := range strings.Lines(mounts) {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		device, path := f[0], strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`).Replace(f[1])
		switch f[2] {
		case "ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "f2fs", "jfs", "reiserfs":
		default:
			if path != "/" { // 容器里的根目录是叠出来的
				continue
			}
		}
		// 同一块盘挂在几个地方只算第一个；/boot 不放东西；容器里会把单个文件也挂进来。
		if st, err := os.Stat(path); seen[device] || strings.HasPrefix(path+"/", "/boot/") || err == nil && !st.IsDir() {
			continue
		}
		seen[device] = true
		out = append(out, path)
	}
	return out
}

// space 是一个目录所在分区的总量和还能用的。
func space(dir string) (total, free int64) {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0, 1 << 62 // 查不到就当够用，真不够时写文件会报错
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize)
}

func osName() string {
	data, _ := os.ReadFile("/etc/os-release")
	return osNameFrom(string(data))
}

// osNameFrom 取系统名和版本号，如 Ubuntu 24.04、CentOS Linux 7。
func osNameFrom(release string) string {
	v := map[string]string{}
	for line := range strings.Lines(release) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		v[key] = strings.Trim(value, `"'`)
	}
	name, version := cmp.Or(v["NAME"], "Linux"), v["VERSION_ID"]
	if version == "" || strings.Contains(name, version) {
		return name
	}
	return name + " " + version
}

func memory() int64 {
	data, _ := os.ReadFile("/proc/meminfo")
	fields := strings.Fields(string(data))
	if len(fields) > 1 && fields[0] == "MemTotal:" {
		kb, _ := strconv.ParseInt(fields[1], 10, 64)
		return kb << 10
	}
	return 0
}

func human(n int64) string {
	f, units := float64(n), []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for ; f >= 1024 && i < len(units)-1; i++ {
		f /= 1024
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// portOwner 找出占着端口的程序；没人占返回空。
func portOwner(port int) string {
	l, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err == nil {
		l.Close()
		return ""
	}
	if !strings.Contains(err.Error(), "in use") {
		return "" // 没权限监听低端口之类，不是被占
	}
	want := fmt.Sprintf(":%04X", port)
	for _, file := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, _ := os.ReadFile(file)
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) > 9 && strings.HasSuffix(f[1], want) && f[3] == "0A" { // 0A 是监听
				if name := socketOwner(f[9]); name != "" {
					return name
				}
			}
		}
	}
	return "别的程序"
}

func socketOwner(inode string) string {
	fds, _ := filepath.Glob("/proc/[0-9]*/fd/*")
	for _, fd := range fds {
		if to, err := os.Readlink(fd); err == nil && to == "socket:["+inode+"]" {
			pid := strings.Split(fd, "/")[2]
			comm, _ := os.ReadFile("/proc/" + pid + "/comm")
			return fmt.Sprintf(" %s（进程 %s）", strings.TrimSpace(string(comm)), pid)
		}
	}
	return ""
}
