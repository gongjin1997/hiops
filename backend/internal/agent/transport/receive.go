package transport

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const incoming = ".hiops-incoming"

var errCheckpoint = errors.New("不能独占使用下载暂存文件")

// A Receipt holds a private, verified file on the destination volume. No
// transfer needs another full copy under the agent's own data directory.
type Receipt struct {
	*os.File
	root *os.Root
	name string
}

func (p *Receipt) Close() error {
	if p.name != "" && p.current() {
		_ = p.root.Remove(p.name)
	}
	_ = p.root.Remove(incoming)
	return p.File.Close()
}

// Publish replaces a file atomically, or links it once for a shared archive.
// Never make the partly received name a visible delivery path.
func (p *Receipt) Publish(ctx context.Context, target string, replace bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.Sync(); err != nil {
		return diskError(err)
	}
	if !p.current() {
		return errCheckpoint
	}
	if replace {
		if err := p.root.Rename(p.name, target); err != nil {
			return err
		}
		p.name = ""
	} else if err := p.root.Link(p.name, target); err != nil {
		return err
	}
	dir, err := p.root.Open(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (p *Receipt) current() bool {
	link, err := p.root.Lstat(p.name)
	if err != nil || !link.Mode().IsRegular() {
		return false
	}
	actual, err := p.Stat()
	return err == nil && os.SameFile(actual, link)
}

func diskError(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return ErrDownloadSpace
	}
	return err
}

func private(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0077 == 0 && (info.IsDir() || info.Mode().IsRegular() && st.Nlink == 1)
}

func openCheckpoint(root *os.Root, name string, create bool) (*Receipt, error) {
	flags := os.O_RDWR | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if create {
		flags |= os.O_CREATE
	}
	file, err := root.OpenFile(name, flags, 0600)
	if err != nil {
		return nil, diskError(err)
	}
	p := &Receipt{File: file, root: root, name: name}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() || !private(info) || syscall.Flock(int(file.Fd()), syscall.LOCK_NB|syscall.LOCK_EX) != nil || !p.current() {
		file.Close()
		return nil, errCheckpoint
	}
	return p, nil
}

func prune(root *os.Root, keep string) {
	dir, err := root.Open(incoming)
	if err != nil {
		return
	}
	defer dir.Close()
	before := time.Now().Add(-7 * 24 * time.Hour)
	for {
		entries, err := dir.ReadDir(128)
		for _, e := range entries {
			name := filepath.Join(incoming, e.Name())
			if name == keep || !e.Type().IsRegular() || !LowercaseDigest(e.Name()) {
				continue
			}
			if p, err := openCheckpoint(root, name, false); err == nil {
				if info, err := p.Stat(); err == nil && info.ModTime().Before(before) {
					_ = root.Remove(name)
				}
				p.File.Close()
			}
		}
		if err != nil {
			return
		}
	}
}

func checkpoint(root *os.Root, name string) (*Receipt, error) {
	// Closing a concurrent receipt can remove the empty directory just
	// before our open. Recreate it if and only if that happened.
	for attempt := 0; ; attempt++ {
		err := root.Mkdir(incoming, 0700)
		fresh := err == nil
		if err != nil && !errors.Is(err, os.ErrExist) {
			return nil, diskError(err)
		}
		info, err := root.Lstat(incoming)
		if attempt == 0 && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() || !private(info) {
			return nil, errCheckpoint
		}
		p, err := openCheckpoint(root, name, true)
		if attempt == 0 && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && !fresh {
			prune(root, name)
		}
		return p, err
	}
}

// Receive is scoped by server, node, operation and immutable digest. Neither
// the lease nor the node token goes to disk. A running writer holds the lock
// until the caller publishes or discards the result.
func (c *Client) Receive(ctx context.Context, root *os.Root, path, lease string, size int64, expect string) (*Receipt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := sha256.Sum256([]byte(c.Base + "\x00" + c.Opts.NodeID + "\x00" + path + "\x00" + expect))
	name := filepath.Join(incoming, fmt.Sprintf("%x", id))
	p, err := checkpoint(root, name)
	if err != nil {
		return nil, err
	}
	err = c.Download(ctx, path, lease, p.File, size, expect)
	if err == nil {
		return p, nil
	}
	// Failed integrity checks, denied requests and local errors must not
	// poison later attempts. Preserve only a useful prefix on interruption.
	if RetryableTransfer(err) || errors.Is(err, ErrDownloadSpace) {
		if info, e := p.Stat(); e == nil && info.Size() > 0 && p.Sync() == nil {
			p.name = ""
		}
	}
	_ = p.Close()
	return nil, diskError(err)
}

func (c *Client) DownloadTo(ctx context.Context, directory, target, path, lease string, size int64, expect string, replace bool) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	p, err := c.Receive(ctx, root, path, lease, size, expect)
	if err != nil {
		return err
	}
	defer p.Close()
	return p.Publish(ctx, target, replace)
}
