package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

// Retain timings independently of prompt-bearing logs. No prompt, account or image URL.
type ImageMetric struct {
	PollMetrics         `gorm:"embedded"`
	ID                  int64 `gorm:"primaryKey"`
	Finished            int64 `gorm:"index"`
	Duration            int64
	Status              string `gorm:"size:16"`
	Reason              string `gorm:"size:64"`
	Retries             int
	PollTimeouts        int
	DirectHits          int `gorm:"default:0"`
	Rechecks            int `gorm:"default:0"`
	RecheckHits         int `gorm:"default:0"`
	SharedStops         int `gorm:"default:0"`
	Saved               int
	Requested           int `gorm:"default:0"`
	BlockedImages       int `gorm:"default:0"`
	InvalidImages       int `gorm:"default:0"`
	ProjectFailedImages int `gorm:"default:0"`
}

// Counters share the lifetime of ImageMetric. Defaults keep pre-upgrade rows
// out of both sides of the new per-image ratios.
type PollMetrics struct {
	ConnectionResets   int   `gorm:"default:0" json:"connection_resets"`
	TextRefusals       int   `gorm:"default:0" json:"text_refusals"`
	QueuedRequests     int   `gorm:"default:0" json:"queued_requests"`
	QueueWaitMS        int64 `gorm:"default:0" json:"queue_wait_ms"`
	NormalHits         int   `gorm:"default:0" json:"normal_hits"`
	ActiveTimeouts     int   `gorm:"default:0" json:"active_timeouts"`
	Extensions         int   `gorm:"default:0" json:"extensions"`
	ExtensionHits      int   `gorm:"default:0" json:"extension_hits"`
	ExtensionMS        int64 `gorm:"default:0" json:"extension_ms"`
	ExtensionTimeouts  int   `gorm:"default:0" json:"extension_timeouts"`
	ExtensionRefusals  int   `gorm:"default:0" json:"extension_refusals"`
	AvoidedRetries     int   `gorm:"default:0" json:"avoided_retries"`
	PollRetryImages    int   `gorm:"default:0" json:"poll_retry_images"`
	PollRetrySaved     int   `gorm:"default:0" json:"poll_retry_saved"`
	GenerationAttempts int   `gorm:"default:0" json:"generation_attempts"`
	AccountSwitches    int   `gorm:"default:0" json:"account_switches"`
	GenerationRetries  int   `gorm:"default:0" json:"generation_retries"`
	StoredImages       int   `gorm:"default:0" json:"stored_images"`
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
