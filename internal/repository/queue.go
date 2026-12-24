package repository

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Minute is the Unix timestamp at the start of a minute. Aggregates are
// independent of the removable, request-level history.
type QueueMinute struct {
	Minute    int64 `gorm:"primaryKey;autoIncrement:false" json:"minute"`
	Active    int   `json:"active"`
	Waiting   int   `json:"waiting"`
	Queued    int64 `json:"queued"`
	Granted   int64 `json:"granted"`
	Timeout   int64 `json:"timeout"`
	Cancelled int64 `json:"cancelled"`
	Full      int64 `json:"full"`
	Limited   int64 `json:"limited"`
}

type QueueRecord struct {
	RequestID string `gorm:"size:36" json:"request_id"`
	ID        int64  `gorm:"primaryKey;autoIncrement" json:"id"`
	Entered   int64  `gorm:"index" json:"entered"`
	Kind      string `gorm:"size:64" json:"kind"`
	Source    string `gorm:"size:16" json:"source"`
	Model     string `gorm:"size:128" json:"model"`
	Result    string `gorm:"size:16;index" json:"result"`
	WaitMS    int64  `json:"wait_ms"`
}

func (r *Repository) QueueMinutes(ctx context.Context, since int64) ([]QueueMinute, error) {
	var rows []QueueMinute
	err := r.db.WithContext(ctx).Where("minute >= ?", since).Order("minute").Find(&rows).Error
	return rows, err
}

func (r *Repository) SaveQueue(ctx context.Context, rows []QueueMinute, events []QueueRecord, pruneBefore int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(rows) > 0 {
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).CreateInBatches(&rows, 100).Error; err != nil {
				return err
			}
		}
		if len(events) > 0 {
			if err := tx.CreateInBatches(&events, 100).Error; err != nil {
				return err
			}
		}
		if pruneBefore > 0 {
			if err := tx.Where("day < ?", ShanghaiDay(time.Unix(pruneBefore, 0))).Delete(&quotaSample{}).Error; err != nil {
				return err
			}
			if err := tx.Where("finished < ?", pruneBefore).Delete(&ImageMetric{}).Error; err != nil {
				return err
			}
			if err := tx.Where("minute < ?", pruneBefore).Delete(&QueueMinute{}).Error; err != nil {
				return err
			}
			return tx.Where("entered < ?", pruneBefore*1000).Delete(&QueueRecord{}).Error
		}
		return nil
	})
}

type QueueFilter struct {
	Start, End int64
	Result     string
}

func (f QueueFilter) query(db *gorm.DB) *gorm.DB {
	q := db.Model(&QueueRecord{})
	if f.Start != 0 {
		q = q.Where("entered >= ? AND entered < ?", f.Start, f.End)
	}
	if f.Result != "" {
		q = q.Where("result = ?", f.Result)
	}
	return q
}

type QueuePage struct {
	Items   []QueueRecord `gorm:"-" json:"items"`
	Total   int64         `json:"total"`
	Through int64         `gorm:"column:max_id" json:"through"`
}

func (r *Repository) QueueRecords(ctx context.Context, f QueueFilter, page, size int) (QueuePage, error) {
	var out QueuePage
	db := r.db.WithContext(ctx)
	if err := f.query(db).Select("COUNT(*) AS total, COALESCE(MAX(id),0) AS max_id").Scan(&out).Error; err != nil {
		return out, err
	}
	err := f.query(db).Where("id <= ?", out.Through).Order("id DESC").Offset((page - 1) * size).Limit(size).Find(&out.Items).Error
	return out, err
}

// Never remove events that arrived after the administrator opened the dialog.
func (r *Repository) ClearQueueRecords(ctx context.Context, f QueueFilter, through int64) (int64, error) {
	result := f.query(r.db.WithContext(ctx)).Where("id <= ?", through).Delete(&QueueRecord{})
	return result.RowsAffected, result.Error
}
