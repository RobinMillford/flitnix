package main

import (
	"sync"
	"time"
)

const (
	defaultShareCoalesceWindow = 300 * time.Millisecond
	maxShareCoalesceBatch      = 128
)

// shareBatchCoalescer merges rapid OS file-manager / single-instance share
// deliveries (such as Windows Explorer launching N per-file instances or macOS
// Finder emitting N open-file events) into one single Flitnix batch.
type shareBatchCoalescer struct {
	window  time.Duration
	onFlush func(paths []string)

	mu      sync.Mutex
	closed  bool
	seen    map[string]bool
	pending []string
	timer   *time.Timer
}

func newShareBatchCoalescer(window time.Duration, onFlush func(paths []string)) *shareBatchCoalescer {
	if window <= 0 {
		window = defaultShareCoalesceWindow
	}
	return &shareBatchCoalescer{
		window:  window,
		onFlush: onFlush,
		seen:    make(map[string]bool),
	}
}

func (c *shareBatchCoalescer) Enqueue(paths []string) {
	if len(paths) == 0 {
		return
	}
	var immediate []string

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	for _, p := range paths {
		if p == "" || c.seen[p] {
			continue
		}
		c.seen[p] = true
		c.pending = append(c.pending, p)
	}
	if len(c.pending) >= maxShareCoalesceBatch {
		immediate = c.takeLocked()
		if c.timer != nil {
			c.timer.Stop()
			c.timer = nil
		}
	} else if len(c.pending) > 0 {
		if c.timer != nil {
			c.timer.Stop()
		}
		c.timer = time.AfterFunc(c.window, c.flushTimer)
	}
	c.mu.Unlock()

	if len(immediate) > 0 && c.onFlush != nil {
		c.onFlush(immediate)
	}
}

func (c *shareBatchCoalescer) flushTimer() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	batch := c.takeLocked()
	c.timer = nil
	c.mu.Unlock()

	if len(batch) > 0 && c.onFlush != nil {
		c.onFlush(batch)
	}
}

func (c *shareBatchCoalescer) takeLocked() []string {
	if len(c.pending) == 0 {
		return nil
	}
	out := make([]string, len(c.pending))
	copy(out, c.pending)
	c.pending = nil
	c.seen = make(map[string]bool)
	return out
}

func (c *shareBatchCoalescer) Close() {
	c.mu.Lock()
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	batch := c.takeLocked()
	c.mu.Unlock()

	if len(batch) > 0 && c.onFlush != nil {
		c.onFlush(batch)
	}
}
