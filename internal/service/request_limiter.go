package service

import (
	"errors"
	"sync"

	"github.com/basketikun/chatgpt2api/internal/config"
)

var ErrRequestConcurrency = errors.New("项目请求总并发已达上限，请稍后重试")

// RequestLimiter counts accepted inference calls until their handler or worker finishes.
type RequestLimiter struct {
	mu     sync.Mutex
	active int
	config *config.Config
}

func NewRequestLimiter(cfg *config.Config) *RequestLimiter {
	return &RequestLimiter{config: cfg}
}

func (l *RequestLimiter) TryAcquire() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit := l.config.RequestConcurrencyLimit(); limit > 0 && l.active >= limit {
		return false
	}
	l.active++
	return true
}

func (l *RequestLimiter) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active--
}
