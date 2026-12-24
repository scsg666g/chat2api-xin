package service

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

type QuotaOverview struct {
	SampledAt          time.Time `json:"sampled_at"`
	Normal             int       `json:"normal"`
	Cooling            int       `json:"cooling"`
	Exhausted          int       `json:"exhausted"`
	RateLimited        int       `json:"rate_limited"`
	Recover1h          int       `json:"recover_1h"`
	Recover6h          int       `json:"recover_6h"`
	TodayImages        int       `json:"today_images"`
	RecentSuccess      int       `json:"recent_success"`
	Unverified         int       `json:"unverified"`
	HourRequests       int       `json:"hour_requests"`
	HourErrors         int       `json:"hour_errors"`
	DailyLimit         int       `json:"daily_limit"`
	LocalRemaining     *int      `json:"local_remaining"`
	SnapshotRemaining  int64     `json:"snapshot_remaining"`
	Estimate           *int      `json:"estimate"`
	Covered            int       `json:"covered"`
	HistoryLimited     bool      `json:"history_limited"`
	HistoryUnavailable bool      `json:"history_unavailable"`
}

func (s *OverviewService) Quota(ctx context.Context, refresh bool) (QuotaOverview, error) {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	now := time.Now()
	today := repository.ShanghaiDay(now)
	limit := max(0, s.config.ImageSnapshot().AccountDailyLimit)
	if q := s.quota; !refresh && q != nil && q.DailyLimit == limit && now.Sub(q.SampledAt) < 30*time.Second && repository.ShanghaiDay(q.SampledAt) == today {
		return *q, nil
	}
	accounts, err := s.repo.QuotaAccounts(ctx)
	if err != nil {
		return QuotaOverview{}, err
	}
	total, failures, err := s.repo.HourlyQuotaErrors(ctx, now)
	if err != nil {
		return QuotaOverview{}, err
	}

	// Completed days change rarely. Refreshing live counters must not cause
	// repeated log scans, even with several admins viewing the dashboard.
	h := s.history
	stale := h == nil || now.Sub(h.SampledAt) >= 15*time.Minute || repository.ShanghaiDay(h.SampledAt) != today
	if stale && !now.Before(s.historyRetryAt) {
		historyCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		h, err = s.repo.PriorImageHistory(historyCtx, accounts, now)
		cancel()
		if ctx.Err() != nil {
			return QuotaOverview{}, ctx.Err()
		}
		if err != nil {
			// Preserve live counts if a large history exceeds the read budget.
			h = nil
			s.historyRetryAt = now.Add(5 * time.Minute)
		}
		s.history = h
	}
	q := summarizeQuota(accounts, h, limit, now)
	q.HourRequests, q.HourErrors = total, failures
	s.quota = &q
	return q, nil
}

// Use only positive, completed account-days, not upstream remaining or a
// configured quota. Observed output is a demand-dependent reference, not a cap.
func summarizeQuota(accounts []repository.Account, history *repository.ImageHistory, limit int, now time.Time) QuotaOverview {
	q := QuotaOverview{SampledAt: now, Normal: len(accounts), DailyLimit: limit, HistoryUnavailable: history == nil}
	if history == nil {
		history = &repository.ImageHistory{}
	}
	q.HistoryLimited = history.Truncated
	type sample struct{ accounts, days, images int }
	plans := map[string]sample{}
	for _, a := range accounts {
		days := history.Days[a.ID]
		if len(days) == 0 {
			continue
		}
		p := plans[a.Type]
		p.accounts++
		p.days += len(days)
		for _, n := range days {
			p.images += n
		}
		plans[a.Type] = p
	}
	if limit > 0 {
		q.LocalRemaining = new(int)
	}
	var estimate float64
	for _, a := range accounts {
		used := a.TodayImageCount(now)
		q.TodayImages += used
		recent := used > 0 || history.LastSave[a.ID].After(now.Add(-24*time.Hour))
		if recent {
			q.RecentSuccess++
		}

		if a.ImageCooldownUntil > now.Unix() {
			q.Cooling++
			if a.CooldownReason != nil {
				reason := *a.CooldownReason
				switch {
				case strings.HasPrefix(reason, "生图额度不足"), strings.HasPrefix(reason, "生图套餐额度不足"):
					q.Exhausted++
				case strings.Contains(reason, "限流") && !strings.Contains(reason, "上传"):
					q.RateLimited++
				}
			}
			if a.ImageCooldownUntil <= now.Add(time.Hour).Unix() {
				q.Recover1h++
			}
			if a.ImageCooldownUntil <= now.Add(6*time.Hour).Unix() {
				q.Recover6h++
			}
			continue
		}
		// Match the account summary for both the snapshot and the local limit.
		if a.IsCoolingOrCapped(limit, now) {
			continue
		}
		q.SnapshotRemaining += int64(max(0, a.Remaining))
		if limit > 0 {
			*q.LocalRemaining += limit - used
		}
		if !recent {
			q.Unverified++
			continue
		}
		p := plans[a.Type]
		if p.accounts < 5 {
			continue
		}
		average := float64(p.images) / float64(p.days)
		if limit > 0 {
			average = min(average, float64(limit))
		}
		estimate += max(0, average-float64(used))
		q.Covered++
	}
	if q.Covered > 0 {
		n := int(math.Round(estimate))
		q.Estimate = &n
	}
	return q
}
