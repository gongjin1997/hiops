package app

import (
	"context"
	"hiops/internal/store"
	"sync"
	"time"
)

type environmentQueue struct {
	interval time.Duration
	run      func(*Server, context.Context) (bool, error)
}

// The directory is common to all legacy business queues. One round reads it
// once, then hands the same immutable list to every queue that is due.
func (s *Server) runEnvironmentQueues(ctx context.Context, queues ...environmentQueue) {
	if len(queues) == 0 {
		return
	}
	var workers sync.WaitGroup
	inputs := make([]chan []string, len(queues))
	refresh := queues[0].interval
	for i, queue := range queues {
		input := make(chan []string, 1)
		inputs[i] = input
		refresh = min(refresh, queue.interval)
		workers.Go(func() { s.processEnvironmentQueue(ctx, input, queue.run) })
	}
	defer workers.Wait()
	now := time.Now()
	ticker := time.NewTicker(refresh)
	defer ticker.Stop()
	ids := []string{s.legacyProject()}
	due := make([]time.Time, len(queues))
	for ctx.Err() == nil {
		if s.options.EnvironmentDSN != "" {
			// A delayed catalog query must not freeze work in known environments.
			lookup, cancel := context.WithTimeout(ctx, refresh)
			found, err := s.initializedEnvironmentIDs(lookup)
			cancel()
			if err == nil {
				ids = found
			}
		}
		for i, queue := range queues {
			if now.Before(due[i]) {
				continue
			}
			select {
			case inputs[i] <- ids:
			default: // A full discovery round is already waiting for this queue.
			}
			if due[i].IsZero() {
				due[i] = now
			}
			// Anchor to the previous due time to avoid accumulating polling drift.
			due[i] = due[i].Add((now.Sub(due[i])/queue.interval + 1) * queue.interval)
		}
		select {
		case <-ctx.Done():
			return
		case now = <-ticker.C:
		}
	}
}

func (s *Server) initializedEnvironmentIDs(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT environment_id FROM "+store.LegacyTablePrefix+"environment_storage ORDER BY environment_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{s.legacyProject()}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != ids[0] {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// A slow environment occupies one slot in its own queue. Other environments
// continue independently; an environment with more work rejoins at the end.
func (s *Server) processEnvironmentQueue(ctx context.Context, rounds <-chan []string, run func(*Server, context.Context) (bool, error)) {
	const parallelism = 4
	type result struct {
		id   string
		more bool
	}
	done := make(chan result, parallelism)
	pending := []string{}
	booked := make(map[string]bool)
	add := func(id string) {
		if !booked[id] {
			booked[id] = true
			pending = append(pending, id)
		}
	}
	start := func(id string) {
		item := result{id: id}
		defer func() { done <- item }()
		target := s
		if id != s.legacyProject() {
			scope, err := s.legacyEnvironment(ctx, id)
			if err != nil {
				return
			}
			target = scope.server
		}
		more, err := run(target, ctx)
		item.more = more && err == nil
	}
	var work sync.WaitGroup
	defer work.Wait()
	running := 0
	for ctx.Err() == nil {
		for running < parallelism && len(pending) > 0 {
			id := pending[0]
			pending = pending[1:]
			running++
			work.Go(func() { start(id) })
		}
		select {
		case <-ctx.Done():
			return
		case ids := <-rounds:
			for _, id := range ids {
				add(id)
			}
		case finished := <-done:
			running--
			delete(booked, finished.id)
			if finished.more {
				add(finished.id)
			}
		}
	}
}
