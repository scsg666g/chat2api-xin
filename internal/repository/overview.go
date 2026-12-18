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
	FailureDetail map[string]any `gorm:"serializer:json"`
}

func (r *Repository) CallSamples(ctx context.Context, start time.Time, end time.Time) ([]CallSample, error) {
	// Only load details for possible project faults and legacy mixed batches.
	// LIKE is a prefilter only. Attribution uses structured fields, never prompts.
	query := r.db.WithContext(ctx).Model(&Log{}).Select(`time, status, model, duration_ms,
		CASE WHEN status IN ('failed', 'partial') AND
		(detail LIKE '%"project_failed_images"%' OR detail LIKE '%"image_temp_storage_%'
		OR detail LIKE '%"internal_call_unfinished"%' OR detail LIKE '%"调用未正常结束"%')
		THEN detail
		WHEN status = 'failed' AND detail NOT LIKE '%"failed_images"%'
		AND (detail LIKE '%"content_policy_violation"%' OR detail LIKE '%"invalid_image_request"%'
		OR detail LIKE '%"invalid_image_prompt"%' OR detail LIKE '%"invalid_image_reference"%' OR detail LIKE '%"upstream_prepare_rejected"%'
		OR detail LIKE '%"image_upload_too_large"%' OR detail LIKE '%"admin_cancelled"%'
		OR detail LIKE '%"request_context_cancelled"%') THEN detail END AS failure_detail`).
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
