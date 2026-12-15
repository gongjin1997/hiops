package operation

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"hiops/internal/agentproto"
)

// Never switch users. Refuse privileged or ambiguous process credentials.
// The username in a work request is a comparison value, not a local selector.
func collectionIdentity() string {
	uid, euid, suid := unix.Getresuid()
	gid, egid, sgid := unix.Getresgid()
	if uid <= 0 || uid != euid || uid != suid || gid <= 0 || gid != egid || gid != sgid {
		return ""
	}
	groups, err := os.Getgroups()
	if err != nil {
		return ""
	}
	for _, group := range groups {
		if group == 0 {
			return ""
		}
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if unix.Capget(&hdr, &caps[0]) != nil {
		return ""
	}
	for _, c := range caps {
		if c.Effective != 0 || c.Permitted != 0 {
			return ""
		}
	}
	u, err := user.Current()
	if err != nil || u.Uid != strconv.Itoa(uid) || u.Gid != strconv.Itoa(gid) || !agentproto.ValidCollectionUser(u.Username) {
		return ""
	}
	return u.Username
}

func (a *agent) collectionRoot() (*os.File, string) {
	if a.Opts.ExchangePrefix != "" && a.Opts.ExchangePrefix != agentproto.CollectionRoot {
		return nil, ""
	}
	base := a.Opts.ExchangeRoot
	if base == "" {
		base = filepath.Join(a.Opts.Root, "exchange")
	}
	if !filepath.IsAbs(base) || filepath.Clean(base) != base || base == "/" {
		return nil, ""
	}
	account := collectionIdentity()
	if account == "" {
		return nil, ""
	}
	// A missing root, links anywhere in its path or an unsupported kernel
	// disable this capability. Collection never creates an exchange directory.
	fd, err := unix.Openat2(unix.AT_FDCWD, base, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, ""
	}
	root := os.NewFile(uintptr(fd), "exchange")
	if !trustedCollectionDir(root) {
		root.Close()
		return nil, ""
	}
	return root, account
}

func trustedCollectionDir(dir *os.File) bool {
	var info unix.Stat_t
	return unix.Fstat(int(dir.Fd()), &info) == nil && info.Mode&unix.S_IFMT == unix.S_IFDIR && info.Mode&0022 == 0 && info.Uid == uint32(os.Geteuid())
}

// Resolve only below the verified directory. Reject mount crossings,
// symlinks (including intermediate components), hard links, and non-files.
func openCollectionFile(root *os.File, w *agentproto.OperationWork, limit int64) (*os.File, error) {
	rel := w.Application + "/" + w.Environment + "/" + strings.TrimPrefix(w.Path, agentproto.CollectionRoot+"/")
	if w.Collection != nil && w.Collection.DirectoryID != "" {
		if !agentproto.ValidCollectionRelative(w.Path) {
			return nil, errCollectionFile
		}
		rel = w.Path
	}
	const resolve = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV
	// Validate directories without following links. Reopen the complete
	// relative path from the pinned root so a moved directory cannot escape.
	for i, ch := range rel {
		if ch != '/' {
			continue
		}
		fd, err := unix.Openat2(int(root.Fd()), rel[:i], &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: resolve})
		if err != nil {
			return nil, errCollectionFile
		}
		dir := os.NewFile(uintptr(fd), "directory")
		ok := trustedCollectionDir(dir)
		dir.Close()
		if !ok {
			return nil, errCollectionFile
		}
	}
	fd, err := unix.Openat2(int(root.Fd()), rel, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY, Resolve: resolve})
	if err != nil {
		return nil, errCollectionFile
	}
	file := os.NewFile(uintptr(fd), "collection")
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0022 != 0 || info.Nlink != 1 || info.Uid != uint32(os.Geteuid()) || info.Size < 1 || info.Size > limit && (w.Collection == nil || w.Collection.TailBytes <= 0) {
		file.Close()
		return nil, errCollectionFile
	}
	return file, nil
}

// A directory selected by ID is still subject to local boundaries. Never
// re-export the agent's workspace or configuration under a different name.
func (a *agent) registeredCollectionRoot(path string) (*os.File, error) {
	if !agentproto.ValidCollectionDirectory(path) {
		return nil, errCollectionFile
	}
	for _, private := range []string{a.Opts.Root, a.Opts.EnrollmentDir, a.Opts.ExchangeRoot, a.Opts.ServicesFile, a.Opts.OperationsFile, a.Opts.IACOperationsFile, a.Opts.StackStatusFile} {
		if private == "" {
			continue
		}
		abs, err := filepath.Abs(private)
		if err != nil || abs == path || strings.HasPrefix(abs, path+"/") || strings.HasPrefix(path, abs+"/") {
			return nil, errCollectionFile
		}
	}
	// The authorized root itself may be on another mount. Pin it without
	// following links. openCollectionFile enforces NO_XDEV below this fd.
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, errCollectionFile
	}
	dir := os.NewFile(uintptr(fd), "authorized-directory")
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Mode&0022 != 0 || (info.Uid != 0 && info.Uid != uint32(os.Geteuid())) {
		dir.Close()
		return nil, errCollectionFile
	}
	return dir, nil
}
