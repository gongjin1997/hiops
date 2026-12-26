package software

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	StagePrefix = stagePrefix
	StageMarker = stageMarker
	Retention   = retention
	stagePrefix = "transfer-"
	stageMarker = ".hiops-download-stage-v1"
	retention   = 24 * time.Hour
	sweepPeriod = 15 * time.Minute
)

func NewStageForTest(base string) (string, func(), error) { return newStage(base) }
func SweepStageDir(ctx context.Context, base string, cutoff time.Time) (int, error) {
	return sweep(ctx, base, cutoff)
}

var (
	stageDirMu     sync.RWMutex
	configuredRoot string
)

// SetStagingDirectory injects the startup-configured software.stage_dir path
// loaded via internal/conf (方案 3.9). Empty value reverts to the default temp root.
func SetStagingDirectory(dir string) {
	stageDirMu.Lock()
	configuredRoot = strings.TrimSpace(dir)
	stageDirMu.Unlock()
}

// StagingDirectory returns the active download staging root directory.
func StagingDirectory() string {
	stageDirMu.RLock()
	dir := configuredRoot
	stageDirMu.RUnlock()
	if dir != "" {
		return dir
	}
	return filepath.Join(os.TempDir(), "hiops-downloads-"+strconv.Itoa(os.Geteuid()))
}

func stagingDirectory() string {
	return StagingDirectory()
}

// NewDownloadStage creates a workspace held by an exclusive operating-system lock until
// release is called or the process exits. Call release after closing its files.
func NewDownloadStage() (directory string, release func(), err error) {
	return newStage(stagingDirectory())
}

func newStage(base string) (string, func(), error) {
	root, err := openPrivateRoot(base, true)
	if err != nil {
		return "", nil, err
	}
	var random [16]byte
	_, _ = rand.Read(random[:])
	name := stagePrefix + hex.EncodeToString(random[:])
	if err = root.Mkdir(name, 0700); err != nil {
		root.Close()
		return "", nil, err
	}
	var lock *os.File
	release := func() {
		if err := root.RemoveAll(name); err != nil {
			log.Printf("清理下载暂存目录失败: %v", err)
		}
		if lock != nil {
			lock.Close()
		}
		root.Close()
	}
	lock, err = root.Open(name)
	if err == nil {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err == nil {
		var marker *os.File
		marker, err = root.OpenFile(filepath.Join(name, stageMarker), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			err = marker.Close()
		}
	}
	if err != nil {
		release()
		return "", nil, err
	}
	return filepath.Join(base, name), release, nil
}

func openPrivateRoot(base string, create bool) (*os.Root, error) {
	if !filepath.IsAbs(base) {
		return nil, errors.New("下载暂存根目录必须为绝对路径")
	}
	if create {
		if err := os.Mkdir(base, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	info, err := os.Lstat(base)
	if err != nil {
		return nil, err
	}
	if !privateDirectory(info) {
		return nil, errors.New("下载暂存根目录必须由当前用户专用")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) || !privateDirectory(opened) {
		root.Close()
		return nil, errors.New("无法核对下载暂存根目录")
	}
	return root, nil
}

func privateDirectory(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm() == 0700 && stat.Uid == uint32(os.Geteuid())
}

func isStageName(name string) bool {
	suffix, ok := strings.CutPrefix(name, stagePrefix)
	if !ok || len(suffix) != 32 {
		return false
	}
	_, err := hex.DecodeString(suffix)
	return err == nil
}

func sweepStage(root *os.Root, directory string, cutoff time.Time) (bool, error) {
	before, err := root.Lstat(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !privateDirectory(before) || !before.ModTime().Before(cutoff) {
		return false, nil
	}
	lock, err := root.Open(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return false, nil
		}
		return false, err
	}
	opened, err := lock.Stat()
	if err != nil {
		return false, err
	}
	current, err := root.Lstat(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !privateDirectory(current) || !os.SameFile(opened, current) || !current.ModTime().Before(cutoff) {
		return false, nil
	}
	marker, err := root.Lstat(filepath.Join(directory, stageMarker))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !marker.Mode().IsRegular() || marker.Mode().Perm() != 0600 || marker.Size() != 0 || !marker.ModTime().Before(cutoff) {
		return false, nil
	}
	err = root.RemoveAll(directory)
	return err == nil, err
}

func sweep(ctx context.Context, base string, cutoff time.Time) (int, error) {
	root, err := openPrivateRoot(base, false)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var removed int
	var failures []error
	for {
		entries, readErr := dir.ReadDir(128)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return removed, err
			}
			if !entry.IsDir() || !isStageName(entry.Name()) {
				continue
			}
			cleared, err := sweepStage(root, entry.Name(), cutoff)
			if cleared {
				removed++
			}
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", entry.Name(), err))
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				failures = append(failures, readErr)
			}
			return removed, errors.Join(failures...)
		}
	}
}

// RunDownloadStageReaper starts cleanup at startup and repeats on this host. Multiple hiops
// processes can share one staging directory without deleting active transfers.
func RunDownloadStageReaper(ctx context.Context) {
	run(ctx, stagingDirectory(), sweepPeriod)
}

func run(ctx context.Context, directory string, period time.Duration) {
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for ctx.Err() == nil {
		count, err := sweep(ctx, directory, time.Now().Add(-retention))
		if count > 0 {
			log.Printf("回收 %d 个过期下载暂存目录", count)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("下载暂存清理失败: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
