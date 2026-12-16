package service

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

var (
	ErrRequestConcurrency = errors.New("请求总并发已达上限，请稍后重试")
	ErrQueueFull          = errors.New("请求总并发已达上限，请稍后重试")
	ErrQueueTimeout       = errors.New("请求排队超时，请稍后重试")
)

// RequestLimiter shares execution slots and one FIFO across HTTP and background tasks.
type RequestLimiter struct {
	mu      sync.Mutex
	running map[*Reservation]struct{}
	stats   queueStats
	pending list.List
	config  *config.Config
}

type Reservation struct {
	execution
	limiter          *RequestLimiter
	element          *list.Element
	deadline         time.Time
	deadlineErr      error
	ready            chan struct{}
	granted          bool
	info             RequestInfo
	started, entered time.Time
	recorded         bool
}

func NewRequestLimiter(cfg *config.Config) *RequestLimiter {
	return &RequestLimiter{
		config:  cfg,
		running: make(map[*Reservation]struct{}),
		stats:   queueStats{minutes: make(map[int64]*repository.QueueMinute), dirty: make(map[int64]bool)},
	}
}

// Reserve takes a slot or a place in line before an asynchronous task is persisted.
func (l *RequestLimiter) Reserve() (*Reservation, error) { return l.ReserveRequest(RequestInfo{}) }

func (l *RequestLimiter) ReserveRequest(info RequestInfo) (*Reservation, error) {
	return l.ReserveContext(context.Background(), info)
}
func (l *RequestLimiter) ReserveContext(parent context.Context, info RequestInfo) (*Reservation, error) {
	if len(info.Model) > 128 {
		info.Model = ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	limits := l.config.Limits()
	l.dispatchLocked(limits.RequestConcurrency)
	now := time.Now()
	r := &Reservation{limiter: l, info: info}
	r.initExecution(parent, now)
	if cause := context.Cause(r.ctx); cause != nil {
		r.dispose()
		return nil, cause
	}
	if limits.RequestConcurrency == 0 || len(l.running) < limits.RequestConcurrency {
		r.granted = true
		r.started = now
		r.Stage = "执行中"
		if r.Until > 0 {
			r.Stage = "解析请求"
		}
		l.running[r] = struct{}{}
		l.peakLocked(now)
		return r, nil
	}
	if limits.QueueSize == 0 {
		r.dispose()
		l.recordLocked(r.ID, info, now, 0, "limited")
		return nil, ErrRequestConcurrency
	}
	if l.pending.Len() >= limits.QueueSize {
		r.dispose()
		l.recordLocked(r.ID, info, now, 0, "full")
		return nil, ErrQueueFull
	}
	r.entered = now
	r.ready = make(chan struct{})
	r.deadline = now.Add(time.Duration(limits.QueueTimeoutSeconds) * time.Second)
	if d, ok := r.ctx.Deadline(); ok && d.Before(r.deadline) {
		r.deadline = d
		r.deadlineErr = ErrImageBudget
		if caller, ok := parent.Deadline(); ok && caller.Equal(d) {
			r.deadlineErr = context.DeadlineExceeded
		}
	}
	r.element = l.pending.PushBack(r)
	l.stats.bucket(now).Queued++
	l.peakLocked(now)
	return r, nil
}

// Deadline is zero if execution can start immediately.
func (r *Reservation) Deadline() time.Time { return r.deadline }

// Wait consumes a reservation. On success the caller must release the slot.
func (r *Reservation) Wait(ctx context.Context) error {
	if r.ready != nil {
		timer := time.NewTimer(time.Until(r.deadline))
		defer timer.Stop()
		select {
		case <-r.ready:
		case <-ctx.Done():
		case <-r.ctx.Done():
		case <-timer.C:
		}
	}
	l := r.limiter
	l.mu.Lock()
	defer l.mu.Unlock()
	// A grant can race both cancellation and the timer. Only the lock holder
	// decides whether this slot belongs to the caller or returns to the FIFO.
	err := context.Cause(r.ctx)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && !r.granted {
		err = r.deadlineErr
	}
	if err != nil {
		result := "cancelled"
		if errors.Is(err, ErrImageBudget) || errors.Is(err, context.DeadlineExceeded) {
			result = "timeout"
		}
		r.finishLocked(result, time.Now())
		r.discardLocked()
		return err
	}
	if !r.granted {
		r.finishLocked("timeout", time.Now())
		r.discardLocked()
		return ErrQueueTimeout
	}
	r.finishLocked("granted", time.Now())
	return nil
}

// Cancel releases a reservation if setup fails before Wait.
func (r *Reservation) Cancel() { r.cancel("cancelled") }
func (r *Reservation) Expire() { r.cancel("timeout") }
func (r *Reservation) cancel(result string) {
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	r.finishLocked(result, time.Now())
	r.discardLocked()
}

func (r *Reservation) dispose() {
	r.execution.cancel(nil)
	if r.stop != nil {
		r.stop()
	}
}
func (r *Reservation) discardLocked() {
	r.dispose()
	l := r.limiter
	l.peakLocked(time.Now())
	if r.element != nil {
		l.pending.Remove(r.element)
		r.element = nil
	} else if r.granted {
		r.granted = false
		delete(l.running, r)
		l.dispatchLocked(l.config.RequestConcurrencyLimit())
	}
}

func (r *Reservation) Release() {
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	r.discardLocked()
}

func (r *Reservation) SetModel(model string) {
	if len(model) > 128 {
		return
	}
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	r.info.Model = model
}

// Reschedule immediately fills slots added by a settings change.
func (l *RequestLimiter) Reschedule() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dispatchLocked(l.config.RequestConcurrencyLimit())
}

func (l *RequestLimiter) dispatchLocked(limit int) {
	for l.pending.Len() > 0 && (limit == 0 || len(l.running) < limit) {
		l.peakLocked(time.Now())
		r := l.pending.Remove(l.pending.Front()).(*Reservation)
		r.element = nil
		now := time.Now()
		if now.Before(r.deadline) {
			r.started = now
			r.Stage = "执行中"
			if r.Until > 0 {
				r.Stage = "解析请求"
			}
			l.running[r] = struct{}{}
			l.peakLocked(now)
			r.granted = true
		}
		close(r.ready)
	}
}
