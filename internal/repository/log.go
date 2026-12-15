package repository

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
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

func (r *Repository) Logs(ctx context.Context, startDate string, endDate string, page int, pageSize int) ([]Log, int64, error) {
	db, err := filterLogDates(r.db.WithContext(ctx).Model(&Log{}), startDate, endDate)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var items []Log
	if err := db.Order("time DESC").Offset((page - 1) * pageSize).Limit(pageSize).Find(&items).Error; err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func filterLogDates(db *gorm.DB, startDate string, endDate string) (*gorm.DB, error) {
	if startDate != "" {
		db = db.Where("time >= ?", startDate)
	}
	if endDate != "" {
		end, err := time.Parse("2006-01-02", endDate)
		if err != nil {
			return nil, err
		}
		db = db.Where("time < ?", end.AddDate(0, 0, 1).Format("2006-01-02"))
	}
	return db, nil
}

func (r *Repository) SaveLog(ctx context.Context, item Log) error {
	item.Status, item.Model, item.DurationMS = logColumns(item.Detail)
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
	return status, model, duration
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
	return r.db.WithContext(ctx).Where("time < ?", cutoff).Delete(&Log{}).Error
}

func (r *Repository) DeleteLogs(ctx context.Context, ids []string) (int64, error) {
	result := r.db.WithContext(ctx).Where("id IN ?", ids).Delete(&Log{})
	return result.RowsAffected, result.Error
}

func (r *Repository) DeleteLogsInRange(ctx context.Context, startDate string, endDate string) (int64, error) {
	if startDate == "" || endDate == "" {
		return 0, errors.New("log deletion requires both dates")
	}
	db, err := filterLogDates(r.db.WithContext(ctx).Model(&Log{}), startDate, endDate)
	if err != nil {
		return 0, err
	}
	result := db.Delete(&Log{})
	return result.RowsAffected, result.Error
}
