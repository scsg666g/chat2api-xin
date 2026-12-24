package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/google/uuid"
)

var ErrAdminCancelled = errors.New("管理员已取消请求")
var ErrImageBudget = errors.New("图片请求总时间预算不足")

type slotKey struct{}
type arrivalKey struct{}
type arrival struct {
	at       time.Time
	settings config.ImageSettings
}

// Capture before reading the body. Background tasks inherit this value, not the submission connection.
func (s *TaskService) ImageArrival(ctx context.Context) context.Context {
	return context.WithValue(ctx, arrivalKey{}, arrival{time.Now(), s.config.ImageSnapshot()})
}

type imageProgress struct {
	Saved              int `json:"saved,omitempty"`
	Retries            int `json:"retries"`
	AccountSwitches    int `json:"account_switches"`
	GenerationAttempts int `json:"generation_attempts"`
}

type progress struct {
	imageProgress
	ID         string `json:"request_id"`
	Arrived    int64  `json:"arrived"`
	Until      int64  `json:"until,omitempty"`
	Stage      string `json:"stage"`
	Total      int    `json:"total,omitempty"`
	LogID      string `json:"log_id,omitempty"`
	Cancelling bool   `json:"cancelling,omitempty"`
}

type execution struct {
	progress
	ctx           context.Context
	cancel        context.CancelCauseFunc
	stop          context.CancelFunc
	stages        []string
	selections    map[int]LiveSelection
	conversations []*upstream.ConversationTrace
	arrival
}

// Each image worker owns one position, including across retries. Snapshot
// takes the limiter lock only to locate the traces, never on a stream read.
func (l *CallLog) setConversation(position int, trace *upstream.ConversationTrace) {
	if l == nil || l.slot == nil {
		return
	}
	r := l.slot
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	if position >= 0 && position < len(r.conversations) {
		r.conversations[position] = trace
	}
}

func (r *Reservation) initExecution(parent context.Context, now time.Time) {
	a, ok := parent.Value(arrivalKey{}).(arrival)
	if !ok {
		a = arrival{now, r.limiter.config.ImageSnapshot()}
	}
	ctx, cancel := context.WithCancelCause(context.WithValue(parent, slotKey{}, r))
	r.execution = execution{arrival: a, ctx: ctx, cancel: cancel, progress: progress{ID: strings.ReplaceAll(uuid.NewString(), "-", ""), Arrived: a.at.UnixMilli(), Stage: "等待执行"}}
	if r.info.Source == "创作台" || strings.Contains(r.info.Kind, "/images/") {
		r.enableBudgetLocked()
	}
}

func (r *Reservation) enableBudgetLocked() {
	if r.stop != nil {
		return
	}
	seconds := r.settings.APIBudget
	if r.info.Source == "创作台" {
		seconds = r.settings.TaskBudget
	}
	if seconds <= 0 {
		return
	}
	deadline := r.at.Add(time.Duration(seconds) * time.Second)
	r.ctx, r.stop = context.WithDeadlineCause(r.ctx, deadline, ErrImageBudget)
	actual, _ := r.ctx.Deadline()
	r.Until = actual.UnixMilli()
}

// Chat and Responses can only be identified as image calls after parsing their JSON.
func (r *Reservation) EnableImageBudget() context.Context {
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	r.enableBudgetLocked()
	return r.ctx
}
func (r *Reservation) Context() context.Context { return r.ctx }

// A completed picture must not hide the other workers still in progress.
func (r *Reservation) report(stage string, position int, counts imageProgress) string {
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	r.imageProgress = counts
	if position >= 0 && position < len(r.stages) {
		if stage == "图片已保存" || stage == "单图失败" {
			r.stages[position] = ""
			stage = "汇总结果"
			for _, active := range r.stages {
				if active != "" {
					stage = active
					break
				}
			}
		} else {
			r.stages[position] = stage
		}
	}
	r.Stage = stage
	return stage
}
func (l *RequestLimiter) findLocked(id string) *Reservation {
	for r := range l.running {
		if r.ID == id {
			return r
		}
	}
	for e := l.pending.Front(); e != nil; e = e.Next() {
		r := e.Value.(*Reservation)
		if r.ID == id {
			return r
		}
	}
	return nil
}
func (l *RequestLimiter) CancelRequest(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.findLocked(id)
	if r == nil || r.Cancelling || r.ctx.Err() != nil {
		return false
	}
	r.Cancelling = true
	r.execution.cancel(ErrAdminCancelled)
	// Running slots belong to their workers until cleanup has actually finished.
	if r.element != nil {
		r.finishLocked("cancelled", time.Now())
		r.discardLocked()
	}
	return true
}

func (r *Reservation) queueMillis() int64 {
	if r.entered.IsZero() {
		return 0
	}
	return r.started.Sub(r.entered).Milliseconds()
}
