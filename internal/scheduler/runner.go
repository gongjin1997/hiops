package scheduler

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

// IdleWaitCap bounds how long an idle worker waits between claims while the
// runner hears new-work notices. Tasks retried with a delay or left by a crashed
// worker are picked up within this bound.
const IdleWaitCap = 5 * time.Second

// Registration binds one background task kind to its optional producer and
// required task handler.
type Registration struct {
	Kind    Kind
	Produce func(ctx context.Context, db *sql.DB) error
	Handle  func(ctx context.Context, task *Task) error
}

// Runner coordinates producers and worker pools for all registered task kinds.
type Runner struct {
	db    *sql.DB
	owner string

	mu   sync.RWMutex
	regs map[string]Registration

	notifyDSN  string
	listenerUp atomic.Bool
}

// EnableNotify makes Run listen for new-work notices on dsn's database. While
// the listener is connected, idle workers back off up to IdleWaitCap instead of
// querying every PollInterval, and wake as soon as work is queued.
func (r *Runner) EnableNotify(dsn string) { r.notifyDSN = dsn }

// NewRunner creates a unified scheduler runner bound to db. It leases tasks under a name of its own.
func NewRunner(db *sql.DB) *Runner {
	return &Runner{
		db:    db,
		owner: newOwnerID(),
		regs:  make(map[string]Registration),
	}
}

func newOwnerID() string {
	host, _ := os.Hostname()
	if host == "" {
		host = "node"
	}
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	return fmt.Sprintf("%s-%d-%s", host, os.Getpid(), hex.EncodeToString(suffix[:]))
}

// Register adds one task kind to the runner. Duplicate names are rejected.
func (r *Runner) Register(reg Registration) error {
	if reg.Handle == nil {
		return errors.New("调度任务必须提供处理函数")
	}
	k, err := reg.Kind.normalized()
	if err != nil {
		return err
	}
	reg.Kind = k
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.regs[k.Name]; exists {
		return fmt.Errorf("调度任务类别重复注册：%s", k.Name)
	}
	r.regs[k.Name] = reg
	return nil
}

// Kinds returns all registered task kinds sorted by name.
func (r *Runner) Kinds() []Kind {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Kind, 0, len(r.regs))
	for _, reg := range r.regs {
		out = append(out, reg.Kind)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Run starts all registered producers and worker pools and blocks until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) {
	r.mu.RLock()
	regs := make([]Registration, 0, len(r.regs))
	for _, reg := range r.regs {
		regs = append(regs, reg)
	}
	r.mu.RUnlock()

	wakes := make(map[string]chan struct{}, len(regs))
	for _, reg := range regs {
		wakes[reg.Kind.Name] = make(chan struct{}, max(1, reg.Kind.Workers))
	}
	var wg sync.WaitGroup
	if r.notifyDSN != "" {
		wg.Go(func() { r.runListener(ctx, wakes) })
	}
	for _, reg := range regs {
		reg := reg
		wake := wakes[reg.Kind.Name]
		if reg.Produce != nil {
			wg.Go(func() { r.runProducer(ctx, reg, wake) })
		}
		for w := range reg.Kind.Workers {
			workerID := fmt.Sprintf("%s/%s#%d", r.owner, reg.Kind.Name, w+1)
			wg.Go(func() { r.runConsumer(ctx, reg, workerID, wake) })
		}
	}
	wg.Wait()
}

func (r *Runner) runProducer(ctx context.Context, reg Registration, wake chan struct{}) {
	runOnce := func() {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("scheduler produce panic kind=%s panic=%v\n%s", reg.Kind.Name, rec, debug.Stack())
			}
		}()
		if err := reg.Produce(ctx, r.db); err != nil {
			if ctx.Err() == nil {
				log.Printf("scheduler produce %s: %v", reg.Kind.Name, err)
			}
			return
		}
		if !r.listenerUp.Load() {
			// Without notices the producer cannot tell whether it queued
			// anything, so it wakes the workers to look.
			fill(wake)
		}
	}
	runOnce()
	ticker := time.NewTicker(reg.Kind.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runOnce()
		}
	}
}

func (r *Runner) runConsumer(ctx context.Context, reg Registration, workerID string, wake <-chan struct{}) {
	poll := reg.Kind.PollInterval
	wait := poll
	timer := time.NewTimer(poll)
	defer timer.Stop()
	// Drain immediately at startup before waiting for the first tick.
	for ctx.Err() == nil {
		worked, err := r.claimAndExecute(ctx, reg, workerID)
		if err != nil && ctx.Err() == nil && !errors.Is(err, ErrLeaseLost) {
			log.Printf("scheduler worker %s: %v", reg.Kind.Name, err)
		}
		if worked && err == nil {
			wait = poll
			continue
		}
		if err != nil {
			wait = poll
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return
		case <-wake:
			wait = poll
		case <-timer.C:
			wait = NextIdleWait(wait, poll, r.listenerUp.Load())
		}
	}
}

// NextIdleWait doubles an idle worker's wait up to IdleWaitCap, but only while
// new-work notices are being heard; otherwise workers keep polling at poll.
func NextIdleWait(wait, poll time.Duration, notified bool) time.Duration {
	if !notified {
		return poll
	}
	return min(max(wait, poll)*2, max(poll, IdleWaitCap))
}

func fill(wake chan struct{}) {
	for i := 0; i < cap(wake); i++ {
		select {
		case wake <- struct{}{}:
		default:
			return
		}
	}
}

func (r *Runner) runListener(ctx context.Context, wakes map[string]chan struct{}) {
	wakeAll := func() {
		for _, w := range wakes {
			fill(w)
		}
	}
	// lib/pq may report Connected before LISTEN is acknowledged. Keep wake
	// events queued until then, so producers continue to signal workers.
	var connected atomic.Bool
	changes := make(chan struct{}, 1)
	l := pq.NewListener(r.notifyDSN, time.Second, 30*time.Second, func(ev pq.ListenerEventType, err error) {
		up := ev == pq.ListenerEventConnected || ev == pq.ListenerEventReconnected
		if !up && err != nil && ctx.Err() == nil {
			log.Printf("scheduler listener: %v", err)
		}
		if connected.Swap(up) != up {
			select {
			case changes <- struct{}{}:
			default:
			}
		}
	})
	// Listen can block indefinitely on the first connection. Close releases
	// that wait even when the worker pool is already shutting down.
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer func() {
		if stop() {
			_ = l.Close()
		}
		r.listenerUp.Store(false)
	}()
	if err := l.Listen(NotifyChannel); err != nil {
		if ctx.Err() == nil {
			log.Printf("scheduler listener: %v", err)
		}
		return
	}
	ping := time.NewTicker(90 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
			r.listenerUp.Store(connected.Load())
			// On connection, drain work missed during the gap. On disconnect,
			// interrupt backoff so workers return to their normal poll interval.
			wakeAll()
		case n, ok := <-l.Notify:
			if !ok {
				return
			}
			if n == nil {
				continue // A reconnect also arrives as ListenerEventReconnected.
			}
			if w, ok := wakes[n.Extra]; ok {
				fill(w)
			}
		case <-ping.C:
			go func() { _ = l.Ping() }()
		}
	}
}

// ProcessKindOnceForTest runs the producer once (if registered) and claims & executes
// at most one due task of kindName. Intended for deterministic tests and CLI runs.
func (r *Runner) ProcessKindOnceForTest(ctx context.Context, kindName string) (bool, error) {
	r.mu.RLock()
	reg, ok := r.regs[kindName]
	r.mu.RUnlock()
	if !ok {
		return false, fmt.Errorf("未注册的调度任务类别：%s", kindName)
	}
	if reg.Produce != nil {
		if err := reg.Produce(ctx, r.db); err != nil {
			return false, err
		}
	}
	return r.claimAndExecute(ctx, reg, r.owner+"/"+kindName+"#once")
}

// DrainKindForTest runs the producer once and executes up to maxTasks due tasks of kindName.
func (r *Runner) DrainKindForTest(ctx context.Context, kindName string, maxTasks int) (int, error) {
	r.mu.RLock()
	reg, ok := r.regs[kindName]
	r.mu.RUnlock()
	if !ok {
		return 0, fmt.Errorf("未注册的调度任务类别：%s", kindName)
	}
	if reg.Produce != nil {
		if err := reg.Produce(ctx, r.db); err != nil {
			return 0, err
		}
	}
	if maxTasks <= 0 {
		maxTasks = 100
	}
	var count int
	for count < maxTasks {
		worked, err := r.claimAndExecute(ctx, reg, r.owner+"/"+kindName+"#drain")
		if err != nil {
			return count, err
		}
		if !worked {
			return count, nil
		}
		count++
	}
	return count, nil
}

func (r *Runner) claimAndExecute(ctx context.Context, reg Registration, workerID string) (bool, error) {
	task, err := Claim(ctx, r.db, reg.Kind, workerID)
	if err != nil || task == nil {
		return false, err
	}
	execErr := Work(ctx, r.db, task, reg.Handle)
	if errors.Is(execErr, ErrLeaseLost) {
		return true, execErr
	}
	if task.Settled() {
		return true, execErr
	}
	if execErr == nil {
		if err := task.CompleteDB(ctx, r.db); err != nil && !errors.Is(err, ErrLeaseLost) {
			return true, err
		}
		return true, nil
	}
	if ctx.Err() != nil {
		// Process shutting down: let lease expire or retry cleanly without recording shutdown as failure.
		return true, execErr
	}
	if limit := reg.Kind.MaxAttempts; limit > 0 && task.Attempt >= limit {
		failErr := fmt.Errorf("任务（%d）连续失败达到上限（%d 次，需人工处理）：%w", task.ID, limit, execErr)
		if err := task.Fail(ctx, r.db, failErr); err != nil && !errors.Is(err, ErrLeaseLost) {
			return true, err
		}
		return true, execErr
	}
	backoff := retryBackoff(task.Attempt)
	if err := task.Retry(ctx, r.db, backoff, execErr); err != nil && !errors.Is(err, ErrLeaseLost) {
		return true, err
	}
	return true, execErr
}

func retryBackoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 8 {
		attempt = 8
	}
	d := time.Second << uint(attempt-1)
	if d > 5*time.Minute {
		return 5 * time.Minute
	}
	return d
}
