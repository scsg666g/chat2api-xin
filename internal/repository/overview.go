package repository

import (
	"context"
	"time"
)

type CallSample struct {
	Time       time.Time
	Status     string
	Model      string
	DurationMS float64
}

func (r *Repository) CallSamples(ctx context.Context, start time.Time, end time.Time) ([]CallSample, error) {
	query := r.db.WithContext(ctx).Model(&Log{}).Select("time", "status", "model", "duration_ms").Where("status IN ?", []string{"success", "partial", "failed", "interrupted", "running"})
	if r.db.Dialector.Name() == "sqlite" {
		// julianday rounds at sub-millisecond boundaries. Leave room for
		// the exact time comparisons made while building the overview.
		query = query.Where("julianday(time) >= julianday(?) AND julianday(time) < julianday(?)", start.Add(-time.Millisecond), end.Add(time.Millisecond))
	} else {
		query = query.Where("time >= ? AND time <= ?", start, end)
	}
	items := []CallSample{}
	err := query.Find(&items).Error
	return items, err
}
