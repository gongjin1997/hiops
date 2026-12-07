package agentproto

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strconv"
	"strings"
)

type InventorySnapshot struct {
	Hostname     string         `json:"hostname"`
	OS           string         `json:"os"`
	Arch         string         `json:"arch"`
	CPUCount     int            `json:"cpuCount"`
	MemoryBytes  int64          `json:"memoryBytes,omitempty"`
	Processes    []string       `json:"processes,omitempty"`
	Accounts     []HostAccount  `json:"accounts,omitempty"`
	ManagedFiles []ManagedFiles `json:"managedFiles,omitempty"`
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
		out.Processes = localProcesses(os.DirFS("/proc"))
		out.Accounts = localAccounts(os.DirFS("/etc"))
	}
	return out, nil
}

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
