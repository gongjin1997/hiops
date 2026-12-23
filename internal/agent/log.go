package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"hiops/internal/proto"
)

const (
	logEvery = 300 * time.Millisecond
	logBatch = 256 << 10
	logMax   = 20 << 20 // 一件活的日志最多这么大，再多就不记了
)

// taskLog 收一件活的输出：遮住密码，先写本机文件，再分批传给平台。平台一时连不上也不丢。
type taskLog struct {
	agent *Agent
	task  *proto.Task
	ctx   context.Context

	mu      sync.Mutex
	partial []byte // 还没写完的一行
	size    int64  // 已写进本机文件的长度
	sent    int64
	full    bool
	file    *os.File
	stop    chan struct{}
	ended   chan struct{}
	hide    *strings.Replacer
}

func newLog(ctx context.Context, a *Agent, t *proto.Task) *taskLog {
	var pairs []string
	for _, s := range t.Secrets {
		pairs = append(pairs, s, "******")
	}
	l := &taskLog{agent: a, task: t, ctx: ctx, hide: strings.NewReplacer(pairs...), stop: make(chan struct{}), ended: make(chan struct{})}
	file, err := os.CreateTemp(a.path("tasks"), "log-")
	if err != nil {
		log.Printf("日志写不了：%v", err)
	} else {
		os.Remove(file.Name()) // 用完即走，进程没了文件也就没了
		l.file = file
	}
	go l.upload()
	return l
}

func (l *taskLog) mask(s string) string { return l.hide.Replace(s) }

// Write 收脚本的输出，按整行处理，密码不会被切成两半漏出去。进度条只写回车不换行，也算一行，免得一直看不到。
func (l *taskLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.partial = append(l.partial, p...)
	i := bytes.LastIndexAny(l.partial, "\r\n")
	if i < 0 && len(l.partial) < 64<<10 {
		return len(p), nil
	}
	if i < 0 {
		i = len(l.partial) - 1
	}
	l.save(l.partial[:i+1])
	l.partial = append([]byte(nil), l.partial[i+1:]...)
	return len(p), nil
}

func (l *taskLog) save(data []byte) {
	if l.file == nil || l.full {
		return
	}
	text := l.mask(strings.ToValidUTF8(string(data), "?"))
	if l.size+int64(len(text)) > logMax {
		text, l.full = "\n……日志太长，后面的没有记\n", true
	}
	n, err := l.file.WriteString(text)
	l.size += int64(n)
	if err != nil {
		l.full = true
	}
}

func (l *taskLog) line(text string) { l.Write([]byte(text + "\n")) }

// close 把剩下的传完。
func (l *taskLog) close() {
	l.mu.Lock()
	if len(l.partial) > 0 {
		l.save(append(l.partial, '\n'))
		l.partial = nil
	}
	l.mu.Unlock()
	close(l.stop)
	<-l.ended
	if l.file != nil {
		l.file.Close()
	}
}

func (l *taskLog) upload() {
	defer close(l.ended)
	stopping := false
	for wait := logEvery; ; {
		more, err := l.push()
		var no *refused
		if errors.As(err, &no) || l.ctx.Err() != nil {
			return
		}
		if stopping && err == nil && !more {
			return
		}
		if err != nil {
			wait = min(wait*2, 15*time.Second)
		} else {
			wait = logEvery
		}
		if more && err == nil {
			continue
		}
		if stopping {
			sleep(l.ctx, wait)
			continue
		}
		select {
		case <-l.stop:
			stopping = true
		case <-l.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// push 传一批，返回还有没有没传的。
func (l *taskLog) push() (bool, error) {
	l.mu.Lock()
	size := l.size
	l.mu.Unlock()
	if l.file == nil || l.sent >= size {
		return false, nil
	}
	buf := make([]byte, min(size-l.sent, logBatch))
	if _, err := l.file.ReadAt(buf, l.sent); err != nil {
		return false, err
	}
	if i := bytes.LastIndexByte(buf, '\n'); i >= 0 && l.sent+int64(len(buf)) < size {
		buf = buf[:i+1] // 一批传不完时停在行尾，免得切开一个汉字
	}
	ctx, cancel := context.WithTimeout(l.ctx, 30*time.Second)
	defer cancel()
	res, err := l.agent.request(ctx, "POST", fmt.Sprintf("/agent/tasks/%d/log?attempt=%d&at=%d", l.task.ID, l.task.Attempt, l.sent), bytes.NewReader(buf))
	if err != nil {
		return true, err
	}
	defer res.Body.Close()
	var next int64
	if _, err := fmt.Fscan(res.Body, &next); err != nil {
		return true, err
	}
	l.sent = next
	return l.sent < size, nil
}
