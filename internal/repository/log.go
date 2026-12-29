package repository

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Log struct {
	ID         string         `gorm:"type:varchar(32);primaryKey"`
	Time       time.Time      `gorm:"not null;index:idx_logs_time_status,priority:1"`
	Status     string         `gorm:"size:16;not null;default:'';index:idx_logs_time_status,priority:2"`
	Model      string         `gorm:"size:255;not null;default:''"`
	DurationMS float64        `gorm:"not null;default:0"`
	Summary    string         `gorm:"type:text;not null"`
	Detail     map[string]any `gorm:"not null;serializer:json"`
}

func (Log) TableName() string { return "logs" }

type ReplyRuleUsage struct {
	Count    int            `json:"count"`
	Requests int            `json:"requests"`
	Outcomes map[string]int `json:"outcomes"`
	Last     time.Time      `json:"last"`
}

// Read all retained completed calls for this version. Rule usage is already
// recorded in each call's event log, so this keeps the settings summary in
// sync with the history instead of silently dropping older matches.
func (r *Repository) ReplyRuleUsage(ctx context.Context, version string) (map[int]ReplyRuleUsage, error) {
	rows, err := r.db.WithContext(ctx).Model(&Log{}).Select("time, status, detail").
		Where("status <> ?", "running").
		Where("detail LIKE ?", `%"reply_rule_index"%`).
		Where("detail LIKE ?", "%\"reply_rule_version\":\""+version+"\"%").Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stats := make(map[int]ReplyRuleUsage)
	for rows.Next() {
		var at time.Time
		var status, raw string
		if err := rows.Scan(&at, &status, &raw); err != nil {
			return nil, err
		}
		if !strings.Contains(raw, `"reply_rule_index"`) {
			continue
		}
		var log struct {
			Version string `json:"reply_rule_version"`
			Events  []struct {
				Detail struct {
					Index int `json:"reply_rule_index"`
				} `json:"detail"`
			} `json:"events"`
		}
		if json.Unmarshal([]byte(raw), &log) != nil || log.Version != version {
			continue
		}
		// Multiple attempts or slots may adopt the same rule in one request.
		seen := make(map[int]bool)
		for _, event := range log.Events {
			if n := event.Detail.Index; n > 0 {
				usage := stats[n]
				usage.Count++
				if !seen[n] {
					seen[n] = true
					usage.Requests++
					if usage.Outcomes == nil {
						usage.Outcomes = make(map[string]int)
					}
					usage.Outcomes[status]++
				}
				if at.After(usage.Last) {
					usage.Last = at
				}
				stats[n] = usage
			}
		}
	}
	return stats, rows.Err()
}

func (r *Repository) Logs(ctx context.Context, startDate string, endDate string, page int, pageSize int) ([]Log, int64, error) {
	items, counts, err := r.LogPage(ctx, LogFilter{StartDate: startDate, EndDate: endDate}, page, pageSize)
	return items, counts["all"], err
}

type LogFilter struct {
	Status    string    `json:"status"`
	StartDate string    `json:"start_date"`
	EndDate   string    `json:"end_date"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
}

func (f LogFilter) Validate() error {
	switch f.Status {
	case "", "success", "failed", "partial", "running", "blocked", "invalid", "interrupted":
	default:
		return errors.New("无效的日志状态")
	}
	if !f.Start.IsZero() || !f.End.IsZero() {
		if f.Start.IsZero() || f.End.IsZero() || f.Start.After(f.End) || f.StartDate != "" || f.EndDate != "" {
			return errors.New("无效的统计时段")
		}
	}
	for _, day := range []string{f.StartDate, f.EndDate} {
		if _, err := time.Parse(time.DateOnly, day); day != "" && err != nil {
			return errors.New("无效的记录日期")
		}
	}
	if f.EndDate != "" && f.StartDate > f.EndDate {
		return errors.New("无效的日期范围")
	}
	return nil
}

func (f LogFilter) scope(db *gorm.DB) *gorm.DB {
	if f.Status != "" {
		db = db.Where("status = ?", f.Status)
	}
	if !f.Start.IsZero() {
		if db.Dialector.Name() == "sqlite" {
			return db.Where("julianday(time) BETWEEN julianday(?) AND julianday(?)", f.Start, f.End)
		}
		return db.Where("time BETWEEN ? AND ?", f.Start, f.End)
	}
	return filterLogDates(db, f.StartDate, f.EndDate)
}

func (r *Repository) LogPage(ctx context.Context, f LogFilter, page, size int) ([]Log, map[string]int64, error) {
	if err := f.Validate(); err != nil {
		return nil, nil, err
	}
	var items []Log
	counts := map[string]int64{"all": 0}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var groups []struct {
			Status string
			Total  int64
		}
		window := f
		window.Status = ""
		if err := window.scope(tx.Model(&Log{})).Select("status, count(*) AS total").Group("status").Scan(&groups).Error; err != nil {
			return err
		}
		for _, g := range groups {
			counts[g.Status] = g.Total
			counts["all"] += g.Total
		}
		return f.scope(tx.Model(&Log{})).Order("time DESC, id DESC").Offset((page - 1) * size).Limit(size).Find(&items).Error
	})
	return items, counts, err
}

func (r *Repository) SelectLogIDs(ctx context.Context, f LogFilter) ([]string, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	var ids []string
	err := f.scope(r.db.WithContext(ctx).Model(&Log{})).Where("status <> ?", "running").Pluck("id", &ids).Error
	return ids, err
}

func filterLogDates(db *gorm.DB, startDate string, endDate string) *gorm.DB {
	if startDate != "" {
		db = db.Where("time >= ?", startDate)
	}
	if endDate != "" {
		end, _ := time.Parse(time.DateOnly, endDate)
		db = db.Where("time < ?", end.AddDate(0, 0, 1).Format("2006-01-02"))
	}
	return db
}

func (r *Repository) SaveLog(ctx context.Context, item Log) error {
	item.Status, item.Model, item.DurationMS = logColumns(item.Detail)
	// A new log already has a UUID. Avoid Save's UPDATE followed by INSERT
	// on SQLite, while retaining upsert semantics for existing IDs.
	if r.db.Dialector.Name() == "sqlite" {
		return r.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(&item).Error
	}
	return r.db.WithContext(ctx).Save(&item).Error
}

func (r *Repository) UpdateLog(ctx context.Context, id string, summary string, detail map[string]any) error {
	status, model, duration := logColumns(detail)
	// Update through the model so Gorm applies Detail's JSON serializer.
	result := r.db.WithContext(ctx).Model(&Log{}).Where("id = ?", id).Updates(Log{Summary: summary, Detail: detail, Status: status, Model: model, DurationMS: duration})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// logColumns 把概览统计用的状态、模型、耗时从详情里取出来单独存列
func logColumns(detail map[string]any) (string, string, float64) {
	status, _ := detail["status"].(string)
	model, _ := detail["model"].(string)
	duration := 0.0
	switch value := detail["duration_ms"].(type) {
	case int64:
		duration = float64(value)
	case float64:
		duration = value
	}
	return HistoricalImageStatus(status, detail), model, duration
}

// InterruptRunningLogs runs before the HTTP server accepts calls, so these
// unfinished records belong to a previous process.
func (r *Repository) InterruptRunningLogs(ctx context.Context, now time.Time) error {
	const message = "服务重启，调用中断"
	stamp := now.Format("2006-01-02 15:04:05")
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var logs []Log
		if err := tx.Where("status = ?", "running").Find(&logs).Error; err != nil {
			return err
		}
		for _, item := range logs {
			if item.Detail == nil {
				item.Detail = make(map[string]any)
			}
			events, _ := item.Detail["events"].([]any)
			item.Detail["events"] = append(events, map[string]any{"time": stamp, "message": message})
			item.Detail["status"], item.Detail["stage"] = "interrupted", message
			item.Detail["error"], item.Detail["error_code"] = message, "service_restarted"
			item.Detail["updated_at"] = stamp
			item.Summary = strings.TrimSuffix(item.Summary, "调用已接收")
			result := tx.Model(&Log{}).Where("id = ? AND status = ?", item.ID, "running").
				Select("Status", "Detail", "Summary").Updates(Log{Status: "interrupted", Detail: item.Detail, Summary: item.Summary + " · 调用中断"})
			if result.Error != nil {
				return result.Error
			}
		}
		return nil
	})
}

func (r *Repository) DeleteLogsBefore(ctx context.Context, cutoff time.Time) error {
	db := r.db.WithContext(ctx)
	if db.Dialector.Name() != "sqlite" {
		return db.Where("time < ? AND status <> ?", cutoff, "running").Delete(&Log{}).Error
	}
	// Release SQLite's writer lock between batches of large JSON records.
	const batch = 200
	for {
		expired := db.Model(&Log{}).Select("id").Where("time < ? AND status <> ?", cutoff, "running").Order("time").Limit(batch)
		result := db.Where("id IN (?)", expired).Delete(&Log{})
		if result.Error != nil || result.RowsAffected < batch {
			return result.Error
		}
	}
}

func (r *Repository) DeleteLogs(ctx context.Context, ids []string) (int64, error) {
	return r.DeleteSelectedLogs(ctx, LogFilter{}, ids)
}

func (r *Repository) DeleteSelectedLogs(ctx context.Context, f LogFilter, ids []string) (int64, error) {
	if err := f.Validate(); err != nil {
		return 0, err
	}
	var removed int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Bound the number of SQL parameters, even for cross-page selections.
		for len(ids) > 0 {
			n := min(len(ids), 500)
			result := f.scope(tx.Model(&Log{})).Where("id IN ? AND status <> ?", ids[:n], "running").Delete(&Log{})
			if result.Error != nil {
				return result.Error
			}
			removed += result.RowsAffected
			ids = ids[n:]
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

func (r *Repository) DeleteLogsInRange(ctx context.Context, startDate string, endDate string) (int64, error) {
	if startDate == "" || endDate == "" {
		return 0, errors.New("log deletion requires both dates")
	}
	f := LogFilter{StartDate: startDate, EndDate: endDate}
	if err := f.Validate(); err != nil {
		return 0, err
	}
	result := f.scope(r.db.WithContext(ctx).Model(&Log{})).Where("status <> ?", "running").Delete(&Log{})
	return result.RowsAffected, result.Error
}
