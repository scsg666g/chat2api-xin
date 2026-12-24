package repository

import (
	"context"
	"encoding/json"
	"time"
)

// Only select fields used by the admin report, never the credentials.
func (r *Repository) QuotaAccounts(ctx context.Context) ([]Account, error) {
	var rows []Account
	err := r.db.WithContext(ctx).Select("id", "email", "type", "status", "remaining",
		"image_cooldown_until", "upload_cooldown_until", "cooldown_reason",
		"daily_image_date", "daily_image_count").Where("status = ?", "正常").Find(&rows).Error
	return rows, err
}

// Count final request outcomes, not intermediate errors or individual images.
func (r *Repository) HourlyQuotaErrors(ctx context.Context, now time.Time) (total, failures int, err error) {
	err = r.db.WithContext(ctx).Model(&ImageMetric{}).
		Select("COUNT(*), COUNT(CASE WHEN reason = ? AND status IN ('partial','failed') THEN 1 END)", "insufficient_quota").
		Where("finished > ? AND finished <= ?", now.Add(-time.Hour).Unix(), now.Unix()).
		Row().Scan(&total, &failures)
	return
}

type ImageHistory struct {
	SampledAt time.Time
	Truncated bool
	LastSave  map[int64]time.Time
	Days      map[int64]map[string]int
}

// Current-day successes come from daily_image_count. Only read prior days
// on a cache miss. Bound large installations and stream one log at a time.
func (r *Repository) PriorImageHistory(ctx context.Context, accounts []Account, now time.Time) (*ImageHistory, error) {
	const maxLogs = 5000
	h := &ImageHistory{SampledAt: now, LastSave: map[int64]time.Time{}, Days: map[int64]map[string]int{}}
	ids := make(map[string]int64, len(accounts))
	for _, a := range accounts {
		if a.Email != nil && *a.Email != "" {
			ids[*a.Email] = a.ID
		}
	}
	if len(ids) == 0 {
		return h, nil
	}
	end := time.Unix(NextShanghaiMidnightUnix(now), 0).Add(-24 * time.Hour)
	start := end.Add(-7 * 24 * time.Hour)
	// Logs are indexed by request start. Allow the maximum image budget
	// for requests crossing midnight; classify by the actual save event.
	from := start.Add(-time.Hour)
	q := r.db.WithContext(ctx).Model(&Log{}).Select("time", "detail")
	if r.db.Dialector.Name() == "sqlite" {
		// Preserve index range scans even for timestamps with mixed offsets.
		q = q.Where("time >= ? AND time < ? AND julianday(time) >= julianday(?) AND julianday(time) < julianday(?)",
			from.UTC().Add(-24*time.Hour).Format(time.DateOnly), end.UTC().Add(48*time.Hour).Format(time.DateOnly), from, end)
	} else {
		q = q.Where("time >= ? AND time < ?", from, end)
	}
	rows, err := q.Where("detail LIKE ?", "%图片已保存%").Order("time DESC").Limit(maxLogs + 1).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for n := 0; rows.Next(); n++ {
		var started time.Time
		var detail []byte
		if err := rows.Scan(&started, &detail); err != nil {
			return nil, err
		}
		if n == maxLogs {
			// Discard the incomplete oldest day from the daily averages.
			h.Truncated = true
			cutoff := ShanghaiDay(started.Add(time.Hour))
			for _, days := range h.Days {
				for day := range days {
					if day <= cutoff {
						delete(days, day)
					}
				}
			}
			break
		}
		h.collect(detail, ids, started, start, end)
	}
	return h, rows.Err()
}

// Account selection can change on retry and multiple positions can run
// concurrently. The top-level account_email is not reliable for attribution.
func (h *ImageHistory) collect(raw []byte, ids map[string]int64, started, start, end time.Time) {
	var log struct {
		Events []struct {
			Message string
			Elapsed int64 `json:"elapsed_ms"`
			Detail  struct {
				Position *int
				Email    string `json:"account_email"`
			}
		}
	}
	if json.Unmarshal(raw, &log) != nil {
		return
	}
	selected := map[int]int64{}
	for _, event := range log.Events {
		if event.Detail.Position == nil {
			continue
		}
		pos := *event.Detail.Position
		switch event.Message {
		case "已选择上游账号":
			selected[pos] = ids[event.Detail.Email]
		case "图片已保存":
			id := selected[pos]
			delete(selected, pos)
			saved := started.Add(time.Duration(event.Elapsed) * time.Millisecond)
			if id == 0 || saved.Before(start) || !saved.Before(end) {
				continue
			}
			if saved.After(h.LastSave[id]) {
				h.LastSave[id] = saved
			}
			if h.Days[id] == nil {
				h.Days[id] = map[string]int{}
			}
			h.Days[id][ShanghaiDay(saved)]++
		}
	}
}
