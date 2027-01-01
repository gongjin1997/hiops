package agent

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"hiops/internal/agentproto"
)

// 只读检查。目录尚未创建时看最近一级已有父目录。不在节点上预建目录或更改权限。
func writableStage(root string) bool {
	for {
		info, err := os.Stat(root)
		if err == nil {
			return info.IsDir() && unix.Access(root, unix.W_OK|unix.X_OK) == nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			return false // 已存在但指向失效位置的链接不能用作新目录。
		}
		parent := filepath.Dir(root)
		if parent == root {
			return false
		}
		root = parent
	}
}

// 一次只查一个目录。即便挂载点卡住，节点仍可领取其他工作和上报心跳。
type stageProbe struct {
	root, result string
	next         time.Time
	pending      <-chan string
}

func (p *stageProbe) observe(root string) {
	if p.pending != nil || !agentproto.ValidStageRoot(root) || (root == p.root && time.Now().Before(p.next)) {
		return
	}
	if root != p.root {
		p.result = ""
	}
	p.root, p.next = root, time.Now().Add(10*time.Second)
	ch := make(chan string, 1)
	p.pending = ch
	go func() { ch <- agentproto.StageAccess(root, writableStage(root)) }()
}

func (p *stageProbe) report() string {
	select {
	case p.result = <-p.pending:
		p.pending = nil
	default:
	}
	// 离线后恢复或挂载点长时间不响应时，不把上次检查当成新回执。
	if time.Since(p.next) > 20*time.Second {
		p.result = ""
	}
	return p.result
}
