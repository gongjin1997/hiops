package legacysystem

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// SaltHostInventory holds read-only host inventory collected from a registered
// Salt 3008.6 Minion via grains.item and status.diskusage.
type SaltHostInventory struct {
	OSInfo      string
	Uname       string
	Arch        string
	CPU         int
	MemoryMB    int64
	DiskGB      int64
	HostName    string
	FQDN        string
	Kernel      string
	KernelRel   string
}

// ScanHostInventory reads OS, architecture, CPU, memory, and root disk totals
// from a registered Salt 3008.6 Minion using read-only grains.item and
// status.diskusage calls.
func (s *SaltBackend) ScanHostInventory(ctx context.Context, target SaltTarget) (SaltHostInventory, error) {
	var out SaltHostInventory
	if !validSaltFileTarget(target) {
		return out, ErrSaltFileInvalid
	}
	grainArgs := []string{"os", "osfullname", "osrelease", "kernel", "kernelrelease", "osarch", "num_cpus", "mem_total", "host", "fqdn"}
	grains, err := s.fileReturns(ctx, target, saltFileLocal(target.Minion, "grains.item", grainArgs, nil))
	if err != nil {
		return out, err
	}
	rawGrains, ok := grains[target.Minion]
	if !ok {
		return out, ErrSaltFileLookupUnavailable
	}
	var parsed struct {
		OS            string `json:"os"`
		OSFullName    string `json:"osfullname"`
		OSRelease     string `json:"osrelease"`
		Kernel        string `json:"kernel"`
		KernelRelease string `json:"kernelrelease"`
		OSArch        string `json:"osarch"`
		NumCPUs       int    `json:"num_cpus"`
		MemTotal      int64  `json:"mem_total"`
		Host          string `json:"host"`
		FQDN          string `json:"fqdn"`
	}
	if json.Unmarshal(rawGrains, &parsed) != nil {
		return out, ErrSaltFileLookupUnavailable
	}
	osName := strings.TrimSpace(parsed.OSFullName)
	if osName == "" {
		osName = strings.TrimSpace(parsed.OS)
	}
	if rel := strings.TrimSpace(parsed.OSRelease); rel != "" && !strings.Contains(osName, rel) {
		osName = strings.TrimSpace(osName + " " + rel)
	}
	out.OSInfo = osName
	out.Arch = strings.TrimSpace(parsed.OSArch)
	out.Kernel = strings.TrimSpace(parsed.Kernel)
	out.KernelRel = strings.TrimSpace(parsed.KernelRelease)
	out.HostName = strings.TrimSpace(parsed.Host)
	out.FQDN = strings.TrimSpace(parsed.FQDN)
	parts := []string{}
	for _, p := range []string{out.Kernel, out.HostName, out.KernelRel, out.Arch} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	out.Uname = strings.Join(parts, " ")
	if parsed.NumCPUs > 0 {
		out.CPU = parsed.NumCPUs
	}
	if parsed.MemTotal > 0 {
		out.MemoryMB = parsed.MemTotal
	}
	// Best-effort root disk usage (read-only).
	if diskMap, derr := s.fileReturns(ctx, target, saltFileLocal(target.Minion, "status.diskusage", []string{"/"}, nil)); derr == nil {
		if rawDisk, exists := diskMap[target.Minion]; exists {
			var mounts map[string]struct {
				Total     int64 `json:"total"`
				Available int64 `json:"available"`
			}
			if json.Unmarshal(rawDisk, &mounts) == nil {
				if root, ok := mounts["/"]; ok && root.Total > 0 {
					out.DiskGB = int64(math.Round(float64(root.Total) / (1024 * 1024 * 1024)))
					if out.DiskGB == 0 {
						out.DiskGB = 1
					}
				}
			}
		}
	}
	if out.OSInfo == "" && out.Uname == "" && out.CPU == 0 && out.MemoryMB == 0 {
		return out, fmt.Errorf("empty Salt inventory: %w", ErrSaltFileLookupUnavailable)
	}
	return out, nil
}
