package service

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

type QuotaOverview struct {
	SampledAt          time.Time   `json:"sampled_at"`
	Normal             int         `json:"normal"`
	Cooling            int         `json:"cooling"`
	Exhausted          int         `json:"exhausted"`
	RateLimited        int         `json:"rate_limited"`
	Recover1h          int         `json:"recover_1h"`
	Recover6h          int         `json:"recover_6h"`
	TodayImages        int         `json:"today_images"`
	RecentSuccess      int         `json:"recent_success"`
	Unverified         int         `json:"unverified"`
	HourRequests       int         `json:"hour_requests"`
	HourErrors         int         `json:"hour_errors"`
	HourImages         int         `json:"hour_images"`
	DailyLimit         int         `json:"daily_limit"`
	LocalRemaining     *int        `json:"local_remaining"`
	SnapshotRemaining  int64       `json:"snapshot_remaining"`
	FreshAccounts      int         `json:"fresh_accounts"`
	TrustedAccounts    int         `json:"trusted_accounts"`
	TrustedRemaining   int         `json:"trusted_remaining"`
	SuspectAccounts    int         `json:"suspect_accounts"`
	PendingChecks      int         `json:"pending_checks"`
	TodayUndelivered   int         `json:"today_undelivered"`
	Estimate           *int        `json:"estimate"`
	Covered            int         `json:"covered"`
	Eligible           int         `json:"eligible"`
	Unused             int         `json:"unused"`
	Potential          *int        `json:"potential"`
	PotentialCovered   int         `json:"potential_covered"`
	Combined           *int        `json:"combined"`
	Plans              []QuotaPlan `json:"plans"`
	HistoryLimited     bool        `json:"history_limited"`
	HistoryUnavailable bool        `json:"history_unavailable"`
}

const minQuotaSamples = 5

type QuotaPlan struct {
	Plan          string  `json:"plan"`
	Eligible      int     `json:"eligible"`
	Covered       int     `json:"covered"`
	Trusted       int     `json:"trusted"`
	Decided       int     `json:"decided"`
	Successful    int     `json:"successful"`
	Completed     int     `json:"completed"`
	FirstAverage  float64 `json:"first_average"`
	DailyAccounts int     `json:"daily_accounts"`
	DailyAverage  float64 `json:"daily_average"`
	Source        string  `json:"source"`

	firstImages, days, dailyImages int
}

func (p *QuotaPlan) observeDays(days map[string]int) {
	if len(days) > 0 {
		p.DailyAccounts++
		p.days += len(days)
		for _, n := range days {
			p.dailyImages += n
		}
	}
}

// A first success or an explicit first exhaustion resolves a trial. Only
// positive cycles closed within 24h inform capacity, to limit refill bias.
func (p *QuotaPlan) observeTrial(firstAt, exhaustedAt int64, count int, since int64) {
	if firstAt >= since && count > 0 {
		p.Decided++
		p.Successful++
		if exhaustedAt > 0 && exhaustedAt-firstAt <= int64(24*time.Hour/time.Second) {
			p.Completed++
			p.firstImages += count
		}
	} else if count == 0 && exhaustedAt >= since {
		p.Decided++
	}
}

func (p *QuotaPlan) summarize() {
	if p.Completed > 0 {
		p.FirstAverage = float64(p.firstImages) / float64(p.Completed)
	}
	if p.days > 0 {
		p.DailyAverage = float64(p.dailyImages) / float64(p.days)
	}
	switch {
	case p.Completed >= minQuotaSamples:
		p.Source = "first"
	case p.DailyAccounts >= minQuotaSamples:
		p.Source = "daily"
	default:
		p.Source = "insufficient"
	}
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
	total, failures, images, err := s.repo.HourlyQuotaStats(ctx, now)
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
	q.HourRequests, q.HourErrors, q.HourImages = total, failures, images
	s.quota = &q
	return q, nil
}

// Use at most one source per account. A raw snapshot or local cap alone is
// not evidence of capacity.
func summarizeQuota(accounts []repository.Account, history *repository.ImageHistory, limit int, now time.Time) QuotaOverview {
	q := QuotaOverview{SampledAt: now, Normal: len(accounts), DailyLimit: limit, HistoryUnavailable: history == nil}
	if history == nil {
		history = &repository.ImageHistory{}
	}
	q.HistoryLimited = history.Truncated
	plans := map[string]*QuotaPlan{}
	live := make(map[int64]string, len(accounts))
	since := now.Add(-7 * 24 * time.Hour).Unix()
	for _, a := range accounts {
		live[a.ID] = a.Type
		if plans[a.Type] == nil {
			plans[a.Type] = &QuotaPlan{Plan: a.Type}
		}
		p := plans[a.Type]
		p.observeDays(history.Days[a.ID])
		if a.FirstImagePlan == a.Type {
			p.observeTrial(a.FirstImageAt, a.FirstExhaustedAt, a.FirstImageCount, since)
		}
	}
	for _, p := range plans {
		for id, sample := range history.Archived[p.Plan] {
			// A disabled account could have returned during the cache window.
			if plan, ok := live[id]; ok && plan == p.Plan {
				continue
			}
			p.observeDays(sample.Days)
			p.observeTrial(sample.FirstAt, sample.ExhaustedAt, sample.FirstCount, since)
		}
		p.summarize()
	}
	if limit > 0 {
		q.LocalRemaining = new(int)
	}
	var estimate, potential float64
	recentCutoff := now.Add(-24 * time.Hour)
	today := repository.ShanghaiDay(now)
	for _, a := range accounts {
		used := a.TodayImageCount(now)
		q.TodayImages += used
		undelivered := 0
		if a.UndeliveredDay == today {
			undelivered = a.UndeliveredCount
			q.TodayUndelivered += undelivered
		}
		recent := used > 0 || a.LastImageAt > recentCutoff.Unix() || history.LastSave[a.ID].After(recentCutoff)
		if recent {
			q.RecentSuccess++
		}

		if a.ImageCooldownUntil > now.Unix() {
			q.Cooling++
			if a.CooldownReason != nil {
				reason := *a.CooldownReason
				switch {
				case repository.IsImageExhaustion(reason):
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
		q.Eligible++
		if a.QuotaDueAt > 0 {
			q.PendingChecks++
		}
		if a.FreshQuota(now) {
			q.FreshAccounts++
			if a.QuotaStreak <= -2 {
				q.SuspectAccounts++
			}
		}
		p := plans[a.Type]
		p.Eligible++
		if !recent {
			q.Unverified++
		}
		// An expired cooldown is permission to probe, not evidence of a refill.
		if a.CooldownReason != nil && repository.IsImageExhaustion(*a.CooldownReason) {
			continue
		}
		if recent && a.TrustedQuota(now) {
			available := max(0, a.Remaining)
			if limit > 0 {
				available = min(available, limit-used)
			}
			q.TrustedAccounts++
			p.Trusted++
			q.TrustedRemaining += available
			estimate += float64(available)
			q.Covered++
			p.Covered++
			continue
		}
		if !recent {
			// Do not reclassify older users, or exhausted accounts awaiting a probe, as fresh imports.
			if a.UndeliveredDay != "" || a.DailyImageDate != "" || a.DailyImageCount > 0 || a.LastImageAt != 0 || a.FirstImagePlan != "" ||
				len(history.Days[a.ID]) > 0 || !history.LastSave[a.ID].IsZero() {
				continue
			}
			q.Unused++
			if p.Source == "first" {
				capacity := p.FirstAverage
				if limit > 0 {
					capacity = min(capacity, float64(limit))
				}
				potential += capacity * float64(p.Successful) / float64(p.Decided)
				q.PotentialCovered++
				p.Covered++
			}
			continue
		}
		if p.Source == "insufficient" {
			continue
		}
		remaining := p.DailyAverage - float64(used)
		if p.Source == "first" {
			consumed := used
			if a.FirstExhaustedAt == 0 && a.FirstImageAt > recentCutoff.Unix() {
				consumed = max(consumed, a.FirstImageCount)
			}
			remaining = p.FirstAverage - float64(consumed)
		}
		remaining -= float64(undelivered)
		if limit > 0 {
			remaining = min(remaining, float64(limit-used))
		}
		estimate += max(0, remaining)
		q.Covered++
		p.Covered++
	}
	q.Plans = make([]QuotaPlan, 0, len(plans))
	for _, p := range plans {
		q.Plans = append(q.Plans, *p)
	}
	sort.Slice(q.Plans, func(i, j int) bool { return q.Plans[i].Plan < q.Plans[j].Plan })
	combined := 0
	if q.Covered > 0 {
		n := int(math.Round(estimate))
		q.Estimate = &n
		combined += n
	}
	if q.PotentialCovered > 0 {
		n := int(math.Round(potential))
		q.Potential = &n
		combined += n
	}
	if q.Covered+q.PotentialCovered > 0 {
		q.Combined = &combined
	}
	return q
}
