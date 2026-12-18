package service

import (
	"context"
	"sync"
	"time"
)

const stopEmptyRetry = "同批次验证仍无图，停止同类重试"

// Local to one request. Only a verified empty result on numeric 3 -> 4
// participates. Never compare prompts, users or unrelated conversations.
type imageBatch struct {
	slots   chan struct{}
	mu      sync.Mutex
	signal  string
	leader  int
	wait    chan struct{}
	open    bool
	matched bool
}

// The first retry doubles as the verification. Siblings with the same
// evidence yield their worker slots so unstarted pictures can still run.
func (b *imageBatch) verify(ctx context.Context, index int, signal string, latest time.Time) string {
	b.mu.Lock()
	if b.open || (b.signal != "" && b.signal != signal) {
		b.mu.Unlock()
		return ""
	}
	if b.signal == "" {
		b.signal, b.leader, b.wait = signal, index, make(chan struct{})
		b.mu.Unlock()
		return "状态 4 无图，先验证一张"
	}
	if b.leader != index {
		b.matched = true
	}
	if !b.matched {
		// A second failure at just one position is not a batch failure.
		b.mu.Unlock()
		return ""
	}
	wait := b.wait
	b.mu.Unlock()
	if wait != nil {
		// A slow verification must not spend the time reserved for a
		// sibling's retry. Fall back to normal limits when time is short.
		window := min(time.Until(latest), 45*time.Second)
		if window <= 0 {
			return "验证等待预算不足，按原策略重试"
		}
		timer := time.NewTimer(window)
		defer timer.Stop()
		<-b.slots
		var expired bool
		select {
		case <-wait:
		case <-ctx.Done():
		case <-timer.C:
			expired = true
		}
		b.slots <- struct{}{}
		if expired {
			return "验证等待到期，按原策略重试"
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open {
		return "同批次已有结果或异常变化，恢复重试"
	}
	return stopEmptyRetry
}

// Success at any position disproves a uniform failure. A different error
// (including an unavailable retry) also cannot confirm the first failure.
func (b *imageBatch) finish(index int, err *ImageError, saved bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if saved {
		b.open = true
	}
	if b.wait == nil || (!saved && index != b.leader) {
		return
	}
	if err == nil || err.confirmedFour != b.signal {
		b.open = true
	}
	close(b.wait)
	b.wait = nil
}
