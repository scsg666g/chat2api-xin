package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

// Retain timings independently of prompt-bearing logs. No prompt, account or image URL.
type ImageMetric struct {
	ID           int64 `gorm:"primaryKey"`
	Finished     int64 `gorm:"index"`
	Duration     int64
	Status       string `gorm:"size:16"`
	Reason       string `gorm:"size:64"`
	Retries      int
	PollTimeouts int
	DirectHits   int `gorm:"default:0"`
	Rechecks     int `gorm:"default:0"`
	RecheckHits  int `gorm:"default:0"`
	SharedStops  int `gorm:"default:0"`
	Saved        int
}

func (r *Repository) SaveImageMetric(ctx context.Context, m ImageMetric) error {
	return r.db.WithContext(ctx).Create(&m).Error
}
func (r *Repository) ImageMetrics(ctx context.Context, since int64) ([]ImageMetric, error) {
	var rows []ImageMetric
	err := r.db.WithContext(ctx).Where("finished >= ?", since).Find(&rows).Error
	return rows, err
}
func (r *Repository) RequestLog(ctx context.Context, id string) (Log, error) {
	var item Log
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return item, ErrNotFound
	}
	return item, err
}
