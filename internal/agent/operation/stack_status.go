package operation

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agentproto"
)

type stackStatusPolicy struct {
	ID            string  `json:"id"`
	EnvironmentID string  `json:"environmentId"`
	Application   string  `json:"application"`
	Environment   string  `json:"environment"`
	Port          int     `json:"port"`
	ProcessRule   string  `json:"processRule"`
	PIDFile       string  `json:"pidFile"`
	Executable    string  `json:"executable"`
	UID           *uint32 `json:"uid"`
}

func (a *agent) checkStackStatus(ctx context.Context, w *agentproto.OperationWork) agentproto.OperationResult {
	target := w.StackStatus
	result := agentproto.OperationResult{StackStatus: &agentproto.StackStatusResult{
		ServiceID: target.ServiceID, Selector: target.Selector, State: agentproto.StackUnknown,
	}}
	if !target.Valid() || target.Deadline.IsZero() || !time.Now().Before(target.Deadline) ||
		w.Kind != "stackStatus" || !agentproto.ValidStackStatusID(w.Application) || !agentproto.ValidStackStatusID(w.Environment) {
		return result
	}
	ctx, cancel := context.WithDeadline(ctx, target.Deadline)
	defer cancel()
	policy := a.stackStatusPolicy(w)
	if policy == nil {
		return result
	}
	state := LocalStackStatus(ctx, *policy)
	if ctx.Err() == nil {
		result.StackStatus.State = state
		result.Success = state != agentproto.StackUnknown
	}
	return result
}

func (a *agent) stackStatusPolicy(w *agentproto.OperationWork) *stackStatusPolicy {
	raw, err := readStackStatusFile(a.Opts.StackStatusFile, 64<<10)
	if err != nil {
		return nil
	}
	var entries []stackStatusPolicy
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&entries) != nil || decoder.Decode(new(any)) != io.EOF || len(entries) == 0 || len(entries) > 128 {
		return nil
	}
	var policy *stackStatusPolicy
	for i := range entries {
		entry := &entries[i]
		if entry.ID != w.StackStatus.ServiceID || entry.Application != w.Application || entry.Environment != w.Environment ||
			entry.EnvironmentID != w.StackStatus.EnvironmentID {
			continue
		}
		if policy != nil || entry.UID == nil || entry.Port < 1 || entry.Port > 65535 ||
			entry.ProcessRule == "" || len(entry.ProcessRule) > 255 || !agentproto.ValidOperationPath(entry.PIDFile) ||
			!agentproto.ValidOperationPath(entry.Executable) ||
			agentproto.StackStatusSelector(strconv.Itoa(entry.Port), entry.ProcessRule) != w.StackStatus.Selector {
			return nil
		}
		policy = entry
	}
	return policy
}

func readStackStatusFile(path string, max int64) ([]byte, error) {
	// The registered settings and PID record are administrator or Agent
	// owned, non-writable by other accounts, and use canonical paths.
	if !agentproto.ValidOperationPath(path) {
		return nil, os.ErrInvalid
	}
	if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
		return nil, os.ErrInvalid
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return nil, os.ErrInvalid
		}
		identity, ok := info.Sys().(*syscall.Stat_t)
		if !ok || identity.Uid != 0 && identity.Uid != uint32(os.Geteuid()) ||
			info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return nil, os.ErrInvalid
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return readLocalOperationFile(path, max, true)
}

func stackStatusPID(path string) (string, bool) {
	raw, err := readStackStatusFile(path, 64)
	if err != nil {
		return "", false
	}
	text := strings.TrimSpace(string(raw))
	pid, err := strconv.ParseUint(text, 10, 31)
	return text, err == nil && strconv.FormatUint(pid, 10) == text
}

func LocalStackStatus(ctx context.Context, policy stackStatusPolicy) string {
	pid, ok := stackStatusPID(policy.PIDFile)
	if !ok || ctx.Err() != nil {
		return agentproto.StackUnknown
	}
	if pid == "0" {
		// A trusted service supervisor can explicitly publish a stopped
		// record. An absent, stale or unreadable PID is inconclusive.
		if again, ok := stackStatusPID(policy.PIDFile); ok && again == pid {
			return agentproto.StackStopped
		}
		return agentproto.StackUnknown
	}
	proc := filepath.Join("/proc", pid)
	start, ok := stackProcessIdentity(proc, policy)
	if !ok || !stackOwnedListener(ctx, proc, policy.Port) {
		return agentproto.StackUnknown
	}
	again, pidOK := stackStatusPID(policy.PIDFile)
	current, processOK := stackProcessIdentity(proc, policy)
	if !pidOK || again != pid || !processOK || current != start || !stackOwnedListener(ctx, proc, policy.Port) {
		return agentproto.StackUnknown
	}
	return agentproto.StackRunning
}

func stackProcessIdentity(proc string, policy stackStatusPolicy) (string, bool) {
	executable, err := os.Readlink(filepath.Join(proc, "exe"))
	if err != nil || executable != policy.Executable {
		return "", false
	}
	status, err := readStackProcFile(filepath.Join(proc, "status"), 32<<10)
	if err != nil {
		return "", false
	}
	uidMatches := false
	for _, line := range strings.Split(string(status), "\n") {
		value, found := strings.CutPrefix(line, "Uid:")
		if found {
			ids := strings.Fields(value)
			uid := strconv.FormatUint(uint64(*policy.UID), 10)
			uidMatches = len(ids) == 4 && ids[0] == uid && ids[1] == uid
			break
		}
	}
	if !uidMatches {
		return "", false
	}
	stat, err := readStackProcFile(filepath.Join(proc, "stat"), 8<<10)
	if err != nil {
		return "", false
	}
	text := string(stat)
	end := strings.LastIndex(text, ")")
	if end < 0 {
		return "", false
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return "", false
	}
	_, err = strconv.ParseUint(fields[19], 10, 64)
	return fields[19], err == nil
}

func readStackProcFile(path string, max int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, max+1))
	if int64(len(raw)) > max {
		return nil, os.ErrInvalid
	}
	return raw, err
}

func stackOwnedListener(ctx context.Context, proc string, port int) bool {
	inodes := make(map[string]bool)
	for _, table := range []string{"tcp", "tcp6"} {
		raw, err := readStackProcFile(filepath.Join(proc, "net", table), 1<<20)
		if err != nil {
			continue
		}
		rows := bufio.NewScanner(bytes.NewReader(raw))
		for rows.Scan() && ctx.Err() == nil {
			parts := strings.Fields(rows.Text())
			if len(parts) < 10 || parts[3] != "0A" {
				continue
			}
			_, hexPort, ok := strings.Cut(parts[1], ":")
			value, err := strconv.ParseUint(hexPort, 16, 16)
			if ok && err == nil && int(value) == port && parts[9] != "0" {
				inodes[parts[9]] = true
			}
		}
	}
	if len(inodes) == 0 || ctx.Err() != nil {
		return false
	}
	fd := filepath.Join(proc, "fd")
	dir, err := os.Open(fd)
	if err != nil {
		return false
	}
	defer dir.Close()
	for range 32 {
		names, readErr := dir.Readdirnames(128)
		for _, name := range names {
			target, err := os.Readlink(filepath.Join(fd, name))
			if err == nil && strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]") && inodes[target[8:len(target)-1]] {
				return ctx.Err() == nil
			}
		}
		if readErr != nil || ctx.Err() != nil {
			return false
		}
	}
	return false
}
