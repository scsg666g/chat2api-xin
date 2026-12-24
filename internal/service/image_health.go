package service

import (
	"maps"
	"sync"
	"time"
)

// Per-process image scheduling only. Use the same identity as the attempted
// set so token refreshes do not reset a cooldown. No token or reply is stored.
type imageHealth struct {
	mu       sync.Mutex
	accounts map[string]imageHealthEntry
}

type imageHealthEntry struct {
	failures       int
	until, expires time.Time
}

const imageHealthWindow = 2 * time.Hour

// Count only confirmed session capability failures, not arbitrary 502s,
// safety refusals, timeouts, or informational replies with conflicting evidence.
func (h *imageHealth) failed(email string, failure *ImageError, now time.Time, log *CallLog, position int) {
	if email == "" || failure.Code != "image_generation_unavailable" || recoveryReason(failure) == "" {
		return
	}
	h.mu.Lock()
	e := h.accounts[email]
	if now.Before(e.until) {
		// Another in-flight image failed during this cooldown, not after it.
		h.mu.Unlock()
		return
	}
	if !now.Before(e.expires) {
		e = imageHealthEntry{}
	}
	e.failures++
	e.expires = now.Add(imageHealthWindow)
	switch e.failures {
	case 1:
		// Prefer other accounts, but keep this one as a fallback.
	case 2:
		e.until = now.Add(30 * time.Minute)
	default:
		e.until = now.Add(2 * time.Hour)
	}
	if !e.until.IsZero() {
		// Remember the penalty for a limited time after the account reopens.
		e.expires = e.until.Add(imageHealthWindow)
	}
	if h.accounts == nil {
		h.accounts = make(map[string]imageHealthEntry)
	}
	h.accounts[email] = e
	h.mu.Unlock()

	fields := map[string]any{"position": position, "capability_failures": e.failures, "retry_reason": recoveryReason(failure)}
	if e.until.IsZero() {
		log.Add("账号生图能力异常，降低调度优先级", fields)
	} else {
		fields["retry_at"] = e.until.Format(time.RFC3339)
		log.Add("账号生图能力连续异常，暂停生图", fields)
	}
}

func (h *imageHealth) succeeded(email string, log *CallLog, position int) {
	h.mu.Lock()
	e, ok := h.accounts[email]
	delete(h.accounts, email)
	h.mu.Unlock()
	if ok {
		log.Add("账号生图能力已恢复", map[string]any{"position": position, "capability_failures": e.failures})
	}
}

func (h *imageHealth) cooling(email string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return time.Now().Before(h.accounts[email].until)
}

// Never mutate attempted: a deprioritized candidate can still be used if
// no healthy account is free. Only the second set permits that fallback.
func (h *imageHealth) exclusions(attempted map[string]bool, now time.Time) (preferred, eligible map[string]bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	preferred, eligible = attempted, attempted
	copySet := func() map[string]bool {
		set := make(map[string]bool, len(attempted)+len(h.accounts))
		maps.Copy(set, attempted)
		return set
	}
	for email, e := range h.accounts {
		if !now.Before(e.expires) {
			delete(h.accounts, email)
			continue
		}
		if _, tried := attempted[email]; tried {
			continue
		}
		if e.failures > 1 && !now.Before(e.until) {
			// Back in rotation; retain only the history for escalation.
			continue
		}
		if len(preferred) == len(attempted) {
			preferred = copySet()
		}
		preferred[email] = true
		if now.Before(e.until) {
			if len(eligible) == len(attempted) {
				eligible = copySet()
			}
			eligible[email] = true
		}
	}
	return preferred, eligible
}
