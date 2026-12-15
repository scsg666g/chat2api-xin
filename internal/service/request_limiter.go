package service

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
)

var (
	ErrRequestConcurrency = errors.New("请求总并发已达上限，请稍后重试")
	ErrQueueFull          = errors.New("请求总并发已达上限，请稍后重试")
	ErrQueueTimeout       = errors.New("请求排队超时，请稍后重试")
)

// RequestLimiter shares execution slots and one FIFO across HTTP and background tasks.
type RequestLimiter struct {
	mu      sync.Mutex
	active  int
	pending list.List
	config  *config.Config
}

type Reservation struct {
	limiter  *RequestLimiter
	element  *list.Element
	deadline time.Time
	ready    chan struct{}
	granted  bool
}

func NewRequestLimiter(cfg *config.Config) *RequestLimiter {
	return &RequestLimiter{config: cfg}
}

// Reserve takes a slot or a place in line before an asynchronous task is persisted.
func (l *RequestLimiter) Reserve() (*Reservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	limits := l.config.Limits()
	l.dispatchLocked(limits.RequestConcurrency)
	if limits.RequestConcurrency == 0 || l.active < limits.RequestConcurrency {
		l.active++
		return &Reservation{limiter: l, granted: true}, nil
	}
	if limits.QueueSize == 0 {
		return nil, ErrRequestConcurrency
	}
	if l.pending.Len() >= limits.QueueSize {
		return nil, ErrQueueFull
	}
	r := &Reservation{
		limiter:  l,
		deadline: time.Now().Add(time.Duration(limits.QueueTimeoutSeconds) * time.Second),
		ready:    make(chan struct{}),
	}
	r.element = l.pending.PushBack(r)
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
		case <-timer.C:
		}
	}
	l := r.limiter
	l.mu.Lock()
	defer l.mu.Unlock()
	// A grant can race both cancellation and the timer. Only the lock holder
	// decides whether this slot belongs to the caller or returns to the FIFO.
	if err := ctx.Err(); err != nil {
		r.discardLocked()
		return err
	}
	if !r.granted {
		r.discardLocked()
		return ErrQueueTimeout
	}
	return nil
}

// Cancel releases a reservation if setup fails before Wait.
func (r *Reservation) Cancel() {
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	r.discardLocked()
}

func (r *Reservation) discardLocked() {
	l := r.limiter
	if r.element != nil {
		l.pending.Remove(r.element)
		r.element = nil
	} else if r.granted {
		r.granted = false
		l.active--
		l.dispatchLocked(l.config.RequestConcurrencyLimit())
	}
}

func (l *RequestLimiter) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active--
	l.dispatchLocked(l.config.RequestConcurrencyLimit())
}

// Reschedule immediately fills slots added by a settings change.
func (l *RequestLimiter) Reschedule() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dispatchLocked(l.config.RequestConcurrencyLimit())
}

func (l *RequestLimiter) dispatchLocked(limit int) {
	for l.pending.Len() > 0 && (limit == 0 || l.active < limit) {
		r := l.pending.Remove(l.pending.Front()).(*Reservation)
		r.element = nil
		if time.Now().Before(r.deadline) {
			l.active++
			r.granted = true
		}
		close(r.ready)
	}
}
