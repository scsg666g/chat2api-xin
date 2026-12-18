package repository

import (
	"context"
	"time"
)

type CallSample struct {
	Time          time.Time
	Status        string
	Model         string
	DurationMS    float64
	LegacyFailure map[string]any `gorm:"serializer:json"`
}

func (r *Repository) CallSamples(ctx context.Context, start time.Time, end time.Time) ([]CallSample, error) {
	// Only legacy failure candidates need their timeline to distinguish mixed
	// batches. Never fetch the full detail of successful / running calls.
	query := r.db.WithContext(ctx).Model(&Log{}).Select(`time, status, model, duration_ms,
		CASE WHEN status = 'failed' AND detail NOT LIKE '%"failed_images"%'
		AND (detail LIKE '%"content_policy_violation"%' OR detail LIKE '%"invalid_image_request"%'
		OR detail LIKE '%"image_upload_too_large"%' OR detail LIKE '%"admin_cancelled"%'
		OR detail LIKE '%"request_context_cancelled"%') THEN detail END AS legacy_failure`).
		Where("status IN ?", []string{"success", "partial", "failed", "interrupted", "running", "blocked", "invalid"})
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
