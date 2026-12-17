package service

import (
	"context"
	"log"
	"sort"
	"time"

	"github.com/basketikun/chatgpt2api/internal/repository"
)

func (l *CallLog) saveMetric(status string) {
	reason, _ := l.detail["error_code"].(string)
	saved, _ := l.detail["saved_count"].(int)
	duration, _ := l.detail["total_ms"].(int64)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := l.service.repo.SaveImageMetric(ctx, repository.ImageMetric{
		PollMetrics: l.polling,
		Finished:    time.Now().Unix(), Duration: duration, Status: status, Reason: reason,
		Retries: l.retries, PollTimeouts: l.pollTimeouts, Saved: saved,
		DirectHits: l.directHits, Rechecks: l.rechecks, RecheckHits: l.recheckHits, SharedStops: l.sharedStops,
	})
	if err != nil {
		log.Printf("保存图片统计失败: %v", err)
	}
}

type ImageQuality struct {
	repository.PollMetrics
	DirectHits   int            `json:"direct_hits"`
	Rechecks     int            `json:"rechecks"`
	RecheckHits  int            `json:"recheck_hits"`
	SharedStops  int            `json:"shared_stops"`
	Total        int            `json:"total"`
	Success      int            `json:"success"`
	Partial      int            `json:"partial"`
	Failed       int            `json:"failed"`
	Retried      int            `json:"retried"`
	Recovered    int            `json:"recovered"`
	RetryPartial int            `json:"retry_partial"`
	RetryFailed  int            `json:"retry_failed"`
	PollTimeouts int            `json:"poll_timeouts"`
	Saved        int            `json:"saved"`
	Avg          int64          `json:"average"`
	Percentiles  [3]int64       `json:"percentiles"`
	Buckets      [7]int         `json:"buckets"`
	Reasons      map[string]int `json:"reasons"`
}

func SummarizeImages(rows []repository.ImageMetric) ImageQuality {
	q := ImageQuality{Total: len(rows), Reasons: map[string]int{}}
	var durations []int64
	for _, m := range rows {
		durations = append(durations, m.Duration)
		i := 0
		for _, ceiling := range []int64{30000, 60000, 90000, 120000, 180000, 240000} {
			if m.Duration <= ceiling {
				break
			}
			i++
		}
		q.Buckets[i]++
		q.PollTimeouts += m.PollTimeouts
		q.DirectHits += m.DirectHits
		q.NormalHits += m.NormalHits
		q.ActiveTimeouts += m.ActiveTimeouts
		q.Extensions += m.Extensions
		q.ExtensionHits += m.ExtensionHits
		q.ExtensionMS += m.ExtensionMS
		q.ExtensionTimeouts += m.ExtensionTimeouts
		q.ExtensionRefusals += m.ExtensionRefusals
		q.AvoidedRetries += m.AvoidedRetries
		q.PollRetryImages += m.PollRetryImages
		q.PollRetrySaved += m.PollRetrySaved
		q.GenerationAttempts += m.GenerationAttempts
		q.StoredImages += m.StoredImages
		q.Rechecks += m.Rechecks
		q.RecheckHits += m.RecheckHits
		q.SharedStops += m.SharedStops
		if m.Reason != "" {
			q.Reasons[m.Reason]++
		}
		if m.Retries > 0 {
			q.Retried++
		}
		switch m.Status {
		case "success":
			q.Success++
			q.Avg += m.Duration
			if m.Retries > 0 {
				q.Recovered++
			}
		case "partial":
			q.Partial++
			q.Saved += m.Saved
			if m.Retries > 0 {
				q.RetryPartial++
			}
		default:
			q.Failed++
			if m.Retries > 0 {
				q.RetryFailed++
			}
		}
	}
	if q.Success > 0 {
		q.Avg /= int64(q.Success)
	}
	if q.Total > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		for i, p := range []int{50, 95, 99} {
			q.Percentiles[i] = durations[(q.Total*p-1)/100]
		}
	}
	return q
}
