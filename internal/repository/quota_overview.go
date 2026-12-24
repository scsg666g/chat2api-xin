package repository

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// One snapshot per local account, plan and Shanghai day. No FK cascade,
// credentials, email, prompt, URL or log ID; retired accounts still teach
// capacity but never contribute to the live pool. Pruned with image metrics.
type quotaSample struct {
	Day         string `gorm:"primaryKey;size:10"`
	AccountID   int64  `gorm:"primaryKey;autoIncrement:false"`
	Plan        string `gorm:"primaryKey;size:64"`
	Images      int
	LastSave    int64
	FirstAt     int64
	FirstCount  int
	ExhaustedAt int64
}

// Settlement already owns the account row lock. Replace the daily snapshot
// rather than counting retries or incrementing on an exhaustion event.
func saveQuotaSample(tx *gorm.DB, a Account, now time.Time) error {
	s := quotaSample{Day: ShanghaiDay(now), AccountID: a.ID, Plan: a.Type, Images: a.TodayImageCount(now)}
	if s.Images > 0 {
		s.LastSave = a.LastImageAt
	}
	if a.FirstImagePlan == a.Type {
		s.FirstAt, s.FirstCount, s.ExhaustedAt = a.FirstImageAt, a.FirstImageCount, a.FirstExhaustedAt
	}
	return tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&s).Error
}

func IsImageExhaustion(reason string) bool {
	return strings.HasPrefix(reason, "生图额度不足") || strings.HasPrefix(reason, "生图套餐额度不足")
}

// Called under the lease settlement row lock, before updating the daily counters.
// Existing users with earlier output have no observable start; never invent one.
func (a *Account) observeImageQuota(lease ImageLease, outcome ImageOutcome) {
	success := outcome.Kind == ImageOutcomeSuccess
	if !success && !(outcome.Kind == ImageOutcomeImageCooldown && IsImageExhaustion(outcome.Reason)) {
		return
	}
	now := outcome.Now.Unix()
	if success {
		a.LastImageAt = max(a.LastImageAt, now)
	}
	if a.FirstImagePlan == "" {
		if a.DailyImageDate != "" || a.DailyImageCount > 0 || (a.CooldownReason != nil && IsImageExhaustion(*a.CooldownReason)) {
			return
		}
		a.FirstImagePlan = a.Type
	}
	if a.FirstImagePlan != a.Type {
		return
	}
	if !success {
		if a.FirstExhaustedAt == 0 {
			a.FirstExhaustedAt = now
		}
		return
	}
	// Include late saves from siblings already in flight, not later probes.
	if a.FirstExhaustedAt != 0 && (lease.AcquiredAt == 0 || lease.AcquiredAt > a.FirstExhaustedAt || lease.ImageProbing) {
		return
	}
	if a.FirstImageAt == 0 {
		a.FirstImageAt = now
	}
	a.FirstImageCount++
}

// Only select fields used by the admin report, never the credentials.
func (r *Repository) QuotaAccounts(ctx context.Context) ([]Account, error) {
	var rows []Account
	err := r.db.WithContext(ctx).Select("id", "email", "type", "status", "remaining",
		"account_id", "quota_scope", "quota_checked_at", "quota_streak", "quota_spent", "reset_after",
		"undelivered_day", "undelivered_count", "quota_due_at",
		"image_cooldown_until", "upload_cooldown_until", "cooldown_reason",
		"daily_image_date", "daily_image_count", "first_image_plan", "first_image_at",
		"first_image_count", "first_exhausted_at", "last_image_at").Where("status = ?", "正常").Find(&rows).Error
	return rows, err
}

// Count final request errors separately from saved images (including partial batches).
func (r *Repository) HourlyQuotaStats(ctx context.Context, now time.Time) (total, failures, images int, err error) {
	err = r.db.WithContext(ctx).Model(&ImageMetric{}).
		Select(`COUNT(*), COUNT(CASE WHEN reason = ? AND status IN ('partial','failed') THEN 1 END),
			COALESCE(SUM(CASE WHEN stored_images > 0 THEN stored_images ELSE saved END), 0)`, "insufficient_quota").
		Where("finished > ? AND finished <= ?", now.Add(-time.Hour).Unix(), now.Unix()).
		Row().Scan(&total, &failures, &images)
	return
}

type ImageHistory struct {
	SampledAt time.Time
	Truncated bool
	LastSave  map[int64]time.Time
	Days      map[int64]map[string]int
	Archived  map[string]map[int64]*ArchivedQuota
}

type ArchivedQuota struct {
	FirstAt, ExhaustedAt int64
	FirstCount           int
	Days                 map[string]int
}

// Current-day successes come from daily_image_count. Only read prior days
// on a cache miss. Bound large installations and stream one log at a time.
func (r *Repository) PriorImageHistory(ctx context.Context, accounts []Account, now time.Time) (*ImageHistory, error) {
	const maxLogs = 5000
	h := &ImageHistory{SampledAt: now, LastSave: map[int64]time.Time{}, Days: map[int64]map[string]int{}}
	end := time.Unix(NextShanghaiMidnightUnix(now), 0).Add(-24 * time.Hour)
	start := end.Add(-7 * 24 * time.Hour)
	var samples []quotaSample
	if err := r.db.WithContext(ctx).Where("day >= ? AND day <= ?", ShanghaiDay(start), ShanghaiDay(end)).
		Order("day").Find(&samples).Error; err != nil {
		return nil, err
	}
	// Include the rollout day for accounts last used before the upgrade.
	// When both sources exist the settled snapshot replaces the log total.
	var firstDay string
	if err := r.db.WithContext(ctx).Model(&quotaSample{}).Select("COALESCE(MIN(day), '')").Scan(&firstDay).Error; err != nil {
		return nil, err
	}
	if firstDay != "" && firstDay < ShanghaiDay(end) {
		first, err := time.ParseInLocation(time.DateOnly, firstDay, ShanghaiZone)
		if err != nil {
			return nil, err
		}
		end = first.AddDate(0, 0, 1)
	}
	if start.Before(end) {
		if err := r.collectLegacyDays(ctx, h, accounts, start, end, maxLogs); err != nil {
			return nil, err
		}
	}
	h.mergeSamples(accounts, samples, ShanghaiDay(now))
	return h, nil
}

func (h *ImageHistory) mergeSamples(accounts []Account, samples []quotaSample, today string) {
	live := make(map[int64]string, len(accounts))
	for _, a := range accounts {
		live[a.ID] = a.Type
	}
	h.Archived = make(map[string]map[int64]*ArchivedQuota)
	for _, s := range samples {
		if plan, ok := live[s.AccountID]; ok && plan == s.Plan {
			// Current first-cycle counters are fresher than the history cache.
			if s.Day < today && s.Images > 0 {
				if h.Days[s.AccountID] == nil {
					h.Days[s.AccountID] = map[string]int{}
				}
				h.Days[s.AccountID][s.Day] = s.Images
				if stamp := time.Unix(s.LastSave, 0); stamp.After(h.LastSave[s.AccountID]) {
					h.LastSave[s.AccountID] = stamp
				}
			}
			continue
		}
		if h.Archived[s.Plan] == nil {
			h.Archived[s.Plan] = map[int64]*ArchivedQuota{}
		}
		a := h.Archived[s.Plan][s.AccountID]
		if a == nil {
			a = &ArchivedQuota{Days: map[string]int{}}
			h.Archived[s.Plan][s.AccountID] = a
		}
		// Ordered snapshots: a trial that spans midnight counts only once.
		a.FirstAt, a.FirstCount, a.ExhaustedAt = s.FirstAt, s.FirstCount, s.ExhaustedAt
		if s.Day < today && s.Images > 0 {
			a.Days[s.Day] = s.Images
		}
	}
}

func (r *Repository) collectLegacyDays(ctx context.Context, h *ImageHistory, accounts []Account, start, end time.Time, maxLogs int) error {
	ids := make(map[string]int64, len(accounts))
	for _, a := range accounts {
		if a.Email != nil && *a.Email != "" {
			ids[*a.Email] = a.ID
		}
	}
	if len(ids) == 0 {
		return nil
	}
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
		return err
	}
	defer rows.Close()
	for n := 0; rows.Next(); n++ {
		var started time.Time
		var detail []byte
		if err := rows.Scan(&started, &detail); err != nil {
			return err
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
	return rows.Err()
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
