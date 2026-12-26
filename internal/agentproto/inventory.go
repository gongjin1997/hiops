package agentproto

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

type HostDisk struct {
	Device     string `json:"device,omitempty"`
	MountPoint string `json:"mountPoint"`
	FSType     string `json:"fsType,omitempty"`
	TotalBytes int64  `json:"totalBytes"`
	FreeBytes  int64  `json:"freeBytes,omitempty"`
}

type HostInterface struct {
	Name      string   `json:"name"`
	MAC       string   `json:"mac,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
}

type InventorySnapshot struct {
	Hostname     string          `json:"hostname"`
	OS           string          `json:"os"`
	Arch         string          `json:"arch"`
	CPUCount     int             `json:"cpuCount"`
	MemoryBytes  int64           `json:"memoryBytes,omitempty"`
	DiskBytes    int64           `json:"diskBytes,omitempty"`
	Disks        []HostDisk      `json:"disks,omitempty"`
	Interfaces   []HostInterface `json:"interfaces,omitempty"`
	Processes    []string        `json:"processes,omitempty"`
	Accounts     []HostAccount   `json:"accounts,omitempty"`
	ManagedFiles []ManagedFiles  `json:"managedFiles,omitempty"`
}

type ManagedFiles struct {
	Application        string `json:"application"`
	Environment        string `json:"environment"`
	Status             string `json:"status"`
	ArtifactBytes      int64  `json:"artifactBytes,omitempty"`
	ConfigurationBytes int64  `json:"configurationBytes,omitempty"`
}

type HostAccount struct {
	Name string `json:"name"`
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
	Home string `json:"home"`
}

const MaxInventoryEntries = 4096

// CollectLocalInventory reads bounded local operating-system metadata.
func CollectLocalInventory() (InventorySnapshot, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return InventorySnapshot{}, err
	}
	if strings.TrimSpace(hostname) == "" {
		return InventorySnapshot{}, errors.New("本机主机名为空")
	}
	out := InventorySnapshot{Hostname: hostname, OS: runtime.GOOS, Arch: runtime.GOARCH, CPUCount: runtime.NumCPU()}
	if runtime.GOOS == "linux" {
		out.MemoryBytes = localMemory(os.DirFS("/proc"))
		out.Disks, out.DiskBytes = localDisks(os.DirFS("/proc"))
		out.Processes = localProcesses(os.DirFS("/proc"))
		out.Accounts = localAccounts(os.DirFS("/etc"))
	}
	out.Interfaces = localInterfaces()
	return out, nil
}

func localDisks(proc fs.FS) ([]HostDisk, int64) {
	file, err := proc.Open("mounts")
	if err != nil {
		return nil, 0
	}
	defer file.Close()
	skipFS := map[string]bool{
		"proc": true, "sysfs": true, "tmpfs": true, "devtmpfs": true, "devpts": true,
		"cgroup": true, "cgroup2": true, "overlay": true, "squashfs": true, "tracefs": true,
		"debugfs": true, "mqueue": true, "hugetlbfs": true, "pstore": true, "securityfs": true,
		"autofs": true, "nsfs": true, "fusectl": true, "bpf": true, "rpc_pipefs": true,
		"configfs": true, "efivarfs": true, "ramfs": true,
	}
	seenDev := map[string]bool{}
	seenMount := map[string]bool{}
	var disks []HostDisk
	var totalBytes int64
	scan := bufio.NewScanner(io.LimitReader(file, 512<<10))
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) < 3 {
			continue
		}
		device, mountPoint, fsType := fields[0], fields[1], fields[2]
		if skipFS[fsType] || !strings.HasPrefix(mountPoint, "/") || seenMount[mountPoint] {
			continue
		}
		if strings.HasPrefix(device, "/") && seenDev[device] {
			continue
		}
		var st syscall.Statfs_t
		if err := syscall.Statfs(mountPoint, &st); err != nil || st.Blocks == 0 || st.Bsize <= 0 {
			continue
		}
		total := int64(st.Blocks) * int64(st.Bsize)
		free := int64(st.Bavail) * int64(st.Bsize)
		if total <= 0 {
			continue
		}
		seenMount[mountPoint] = true
		if strings.HasPrefix(device, "/") {
			seenDev[device] = true
		}
		disks = append(disks, HostDisk{
			Device:     device,
			MountPoint: mountPoint,
			FSType:     fsType,
			TotalBytes: total,
			FreeBytes:  free,
		})
		totalBytes += total
		if len(disks) >= 128 {
			break
		}
	}
	return disks, totalBytes
}

func localInterfaces() []HostInterface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]HostInterface, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || iface.Name == "" || len(iface.Name) > 64 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		var ips []string
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
				continue
			}
			ips = append(ips, ip.String())
		}
		if len(ips) == 0 && len(iface.HardwareAddr) == 0 {
			continue
		}
		sort.Strings(ips)
		out = append(out, HostInterface{
			Name:      iface.Name,
			MAC:       iface.HardwareAddr.String(),
			Addresses: ips,
		})
		if len(out) >= 128 {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func LocalMemoryForTest(proc fs.FS) int64          { return localMemory(proc) }
func LocalProcessesForTest(proc fs.FS) []string    { return localProcesses(proc) }
func LocalAccountsForTest(etc fs.FS) []HostAccount { return localAccounts(etc) }

func localMemory(proc fs.FS) int64 {
	file, err := proc.Open("meminfo")
	if err != nil {
		return 0
	}
	defer file.Close()
	scan := bufio.NewScanner(io.LimitReader(file, 32<<10))
	for scan.Scan() {
		parts := strings.Fields(scan.Text())
		if len(parts) != 3 || parts[0] != "MemTotal:" || parts[2] != "kB" {
			continue
		}
		number, err := strconv.ParseInt(parts[1], 10, 53)
		if err == nil && number > 0 {
			return number * 1024
		}
	}
	return 0
}

func localProcesses(proc fs.FS) []string {
	entries, err := fs.ReadDir(proc, ".")
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := strconv.ParseUint(entry.Name(), 10, 32); err != nil {
			continue
		}
		file, err := proc.Open(entry.Name() + "/comm")
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(file, 256))
		_ = file.Close()
		name := strings.TrimSpace(string(raw))
		if err != nil || name == "" || strings.ContainsAny(name, "\x00\r\n") {
			continue
		}
		if _, duplicate := seen[name]; duplicate {
			continue
		}
		names = append(names, name)
		seen[name] = struct{}{}
		if len(names) >= MaxInventoryEntries {
			break
		}
	}
	return names
}

func localAccounts(etc fs.FS) []HostAccount {
	file, err := etc.Open("passwd")
	if err != nil {
		return nil
	}
	defer file.Close()
	out := []HostAccount{}
	scan := bufio.NewScanner(io.LimitReader(file, 2<<20))
	for scan.Scan() {
		fields := strings.Split(scan.Text(), ":")
		if len(fields) != 7 || fields[0] == "" || len(fields[0]) > 64 || len(fields[5]) > 512 {
			continue
		}
		uid, uidErr := strconv.ParseUint(fields[2], 10, 31)
		gid, gidErr := strconv.ParseUint(fields[3], 10, 31)
		if uidErr != nil || gidErr != nil {
			continue
		}
		out = append(out, HostAccount{Name: fields[0], UID: int(uid), GID: int(gid), Home: fields[5]})
		if len(out) >= MaxInventoryEntries {
			break
		}
	}
	return out
}
