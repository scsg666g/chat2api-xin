package service

import (
	"context"
	"errors"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

const (
	selectDB    = "查询候选账号"
	selectWait  = "等待账号空闲"
	selectCheck = "检查账号信息"
	selectQuota = "查询图片额度"
)

// Each image worker owns its trace. Only small value copies are published to
// the limiter, so readers never touch a worker's mutable counters.
type LiveSelection struct {
	Position int    `json:"position"`
	Round    int    `json:"generation_round"`
	Started  int64  `json:"started"`
	Phase    string `json:"phase"`
	Since    int64  `json:"phase_started"`
}

type selectionMetrics struct {
	Position int    `json:"position"`
	Round    int    `json:"generation_round"`
	TotalMS  int64  `json:"account_select_ms"`
	DBMS     int64  `json:"account_db_ms"`
	WaitMS   int64  `json:"account_wait_ms"`
	CheckMS  int64  `json:"account_check_ms"`
	QuotaMS  int64  `json:"account_quota_ms"`
	Checks   int    `json:"account_check_count"`
	Busy     int    `json:"account_busy_count"`
	Empty    int    `json:"account_quota_empty_count"`
	Errors   int    `json:"account_check_error_count"`
	Timeouts int    `json:"account_check_timeout_count"`
	Reason   string `json:"account_select_reason"`
}

type selectionTrace struct {
	selectionMetrics
	noWait                 bool // Optional recovery should not queue behind busy accounts.
	log                    *CallLog
	start, since           time.Time
	phase                  string
	db, wait, check, quota time.Duration
}

func startSelection(log *CallLog, position, round int) *selectionTrace {
	t := &selectionTrace{log: log, start: time.Now()}
	t.Position, t.Round = position, round
	t.move(selectDB)
	return t
}

func (t *selectionTrace) move(phase string) {
	if t == nil || t.phase == phase {
		return
	}
	now := time.Now()
	d := now.Sub(t.since)
	switch t.phase {
	case selectDB:
		t.db += d
	case selectWait:
		t.wait += d
	case selectCheck:
		t.check += d
	case selectQuota:
		t.quota += d
	}
	t.phase, t.since = phase, now
	if t.log == nil || t.log.slot == nil {
		return
	}
	r := t.log.slot
	r.limiter.mu.Lock()
	defer r.limiter.mu.Unlock()
	if phase == "" {
		delete(r.selections, t.Position)
		return
	}
	if r.selections == nil {
		r.selections = make(map[int]LiveSelection)
	}
	r.selections[t.Position] = LiveSelection{Position: t.Position, Round: t.Round, Started: t.start.UnixMilli(), Phase: phase, Since: now.UnixMilli()}
}

func (t *selectionTrace) checked(ctx context.Context, quota int, err error) {
	t.Checks++
	if err == nil {
		if quota == 0 {
			t.Empty++
		}
	} else if ctx.Err() == nil {
		t.Errors++
		var timeout interface{ Timeout() bool }
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
			t.Timeouts++
		}
	}
}

func (t *selectionTrace) reason(ctx context.Context, err error) string {
	if cause := context.Cause(ctx); cause != nil {
		if errors.Is(cause, context.Canceled) || errors.Is(cause, ErrAdminCancelled) {
			return ImageContextError(cause).Code
		}
		switch t.phase {
		case selectWait:
			return "account_wait_timeout"
		case selectCheck, selectQuota:
			return "account_check_timeout"
		}
		return "account_select_timeout"
	}
	if err == nil {
		return "selected"
	}
	var failure *ImageError
	if !errors.As(err, &failure) {
		return "account_select_failed"
	}
	if failure.Code == "insufficient_quota" {
		switch {
		case t.Timeouts > 0 && t.Timeouts == t.Errors:
			return "account_check_timeout"
		case t.Errors > 0:
			return "account_check_failed"
		case t.Checks >= imageCandidateLimit:
			return "candidate_limit"
		case t.Empty == 0 && failure.RetryAt.IsZero():
			return "no_eligible_account"
		}
	}
	return failure.Code
}

// Persist with the next existing event, including 单图失败 on early returns.
func (t *selectionTrace) finish(ctx context.Context, err error) {
	t.Reason = t.reason(ctx, err)
	t.move("")
	t.TotalMS = t.since.Sub(t.start).Milliseconds()
	t.DBMS, t.WaitMS = t.db.Milliseconds(), t.wait.Milliseconds()
	t.CheckMS, t.QuotaMS = t.check.Milliseconds(), t.quota.Milliseconds()
	l := t.log
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.finished {
		items, _ := l.detail["account_selections"].([]selectionMetrics)
		l.detail["account_selections"] = append(items, t.selectionMetrics)
	}
}

// Called only under the limiter lock.
func (r *Reservation) liveSelections() []LiveSelection {
	var out []LiveSelection
	for _, s := range r.selections {
		out = append(out, s)
	}
	return out
}

// Overlay admin reads only; never persist a ticking timer or publish it to inference clients.
func (l *RequestLimiter) AttachSelections(item repository.Log) {
	if l == nil || item.Status != "running" || item.Detail == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.findLocked(item.ID); r != nil && len(r.selections) > 0 {
		item.Detail["live_selections"] = r.liveSelections()
		item.Detail["selection_now"] = time.Now().UnixMilli()
	}
}
