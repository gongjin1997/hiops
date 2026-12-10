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
	"time"
)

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
}

// NewRunner creates a unified scheduler runner bound to db and worker owner ID.
func NewRunner(db *sql.DB, owner string) *Runner {
	if owner == "" {
		owner = defaultOwnerID()
	}
	return &Runner{
		db:    db,
		owner: owner,
		regs:  make(map[string]Registration),
	}
}

func defaultOwnerID() string {
	host, _ := os.Hostname()
	if host == "" {
		host = "node"
	}
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	return fmt.Sprintf("%s-%d-%s", host, os.Getpid(), hex.EncodeToString(suffix[:]))
}

// Owner returns this runner's lease owner identifier.
func (r *Runner) Owner() string { return r.owner }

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

	var wg sync.WaitGroup
	for _, reg := range regs {
		reg := reg
		wake := make(chan struct{}, max(1, reg.Kind.Workers))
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
		for i := 0; i < cap(wake); i++ {
			select {
			case wake <- struct{}{}:
			default:
				return
			}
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
	timer := time.NewTimer(reg.Kind.PollInterval)
	defer timer.Stop()
	// Drain immediately at startup before waiting for the first tick.
	for ctx.Err() == nil {
		worked, err := r.claimAndExecute(ctx, reg, workerID)
		if err != nil && ctx.Err() == nil && !errors.Is(err, ErrLeaseLost) {
			log.Printf("scheduler worker %s: %v", reg.Kind.Name, err)
		}
		if worked && err == nil {
			continue
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(reg.Kind.PollInterval)
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-timer.C:
		}
	}
}

// ProcessKindOnce runs the producer once (if registered) and claims & executes
// at most one due task of kindName. Intended for deterministic tests and CLI runs.
func (r *Runner) ProcessKindOnce(ctx context.Context, kindName string) (bool, error) {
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

// DrainKind runs the producer once and executes up to maxTasks due tasks of kindName.
func (r *Runner) DrainKind(ctx context.Context, kindName string, maxTasks int) (int, error) {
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
	effectiveMax := task.MaxAttempts
	if effectiveMax <= 0 {
		effectiveMax = reg.Kind.DefaultMaxAttempts
	}
	if effectiveMax > 0 && task.Attempt >= effectiveMax {
		failErr := fmt.Errorf("任务（%d）连续失败达到上限（%d 次，需人工处理）：%w", task.ID, effectiveMax, execErr)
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
