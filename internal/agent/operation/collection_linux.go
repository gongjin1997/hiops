package operation

import (
	"errors"
	"fmt"
	"os"
	"os/user"

	"golang.org/x/sys/unix"
	"hiops/internal/agentproto"
)

// collectionAccount is the account this node program runs as. Files are read
// with this identity and never by switching users. Root and privileged
// services collect like any other account: a system service reads every
// file, a user service only what its account can read.
func collectionAccount() string {
	u, err := user.Current()
	if err != nil || !agentproto.ValidCollectionUser(u.Username) {
		return ""
	}
	return u.Username
}

// openCollectionFile opens the file like any ordinary read: links are
// followed, and the directory, mount point, owner and mode bits do not
// matter. Two rules keep the read correct: the target must be a regular file
// (O_NONBLOCK keeps a FIFO or device from blocking the open) and must fit the
// size limit unless only its tail is requested.
func openCollectionFile(path, account string, w *agentproto.OperationWork, limit int64) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, collectionOpenError(err, account)
	}
	file := os.NewFile(uintptr(fd), "collection")
	var info unix.Stat_t
	switch {
	case unix.Fstat(fd, &info) != nil:
		err = errCollectionUnreadable
	case info.Mode&unix.S_IFMT != unix.S_IFREG:
		err = errCollectionNotFile
	case info.Size < 1:
		err = errCollectionEmpty
	case info.Size > limit && (w.Collection == nil || w.Collection.TailBytes <= 0):
		err = errCollectionTooLarge
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// The message reaches the execution detail. It names the node account but
// never the local path.
func collectionOpenError(err error, account string) error {
	switch {
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return basicFileError(fmt.Sprintf("节点程序账号 %s 没有读权限", account))
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENOTDIR):
		return errCollectionMissing
	case errors.Is(err, unix.ELOOP):
		return errCollectionLoop
	}
	return errCollectionUnreadable
}
