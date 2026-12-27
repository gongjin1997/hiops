package operation

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Apply a verified registration to this child only. Never switch the agent
// process or let the child inherit root's supplementary groups.
func setScriptIdentity(cmd *exec.Cmd, account string) error {
	if account == "" {
		return nil
	}
	if strings.TrimSpace(account) != account || strings.ContainsAny(account, "\r\n\x00/:") || len(account) > 128 {
		return basicFileError("执行账号格式无效")
	}
	var target *user.User
	var err error
	if _, e := strconv.ParseUint(account, 10, 32); e == nil {
		target, err = user.LookupId(account)
	} else {
		target, err = user.Lookup(account)
	}
	if err != nil {
		return basicFileError("节点上没有执行账号 " + account)
	}
	uid, uidErr := strconv.ParseUint(target.Uid, 10, 32)
	gid, gidErr := strconv.ParseUint(target.Gid, 10, 32)
	if uidErr != nil || gidErr != nil || uid == 1<<32-1 || gid == 1<<32-1 {
		return basicFileError("节点无法核对执行账号的用户或组编号")
	}
	if os.Geteuid() != 0 {
		if uint64(os.Geteuid()) != uid {
			current := strconv.Itoa(os.Geteuid())
			if u, e := user.LookupId(current); e == nil {
				current = u.Username
			}
			return basicFileError(fmt.Sprintf("节点程序以 %s 运行，只能用 %s 执行；要用其他账号，节点程序需以 root 运行", current, current))
		}
	} else {
		groups, err := target.GroupIds()
		if err != nil {
			return basicFileError("节点无法读取执行账号的附加组")
		}
		cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
		for _, g := range groups {
			n, e := strconv.ParseUint(g, 10, 32)
			if e != nil || n == 1<<32-1 {
				return basicFileError("节点无法核对执行账号的附加组")
			}
			if n != gid {
				cred.Groups = append(cred.Groups, uint32(n))
			}
		}
		cmd.SysProcAttr.Credential = cred
	}
	home := target.HomeDir
	if !filepath.IsAbs(home) {
		home = "/"
	}
	cmd.Dir = home
	if info, err := os.Stat(home); err != nil || !info.IsDir() {
		cmd.Dir = "/"
	}
	cmd.Env = append(cmd.Env, "HOME="+home, "USER="+target.Username, "LOGNAME="+target.Username)
	return nil
}
