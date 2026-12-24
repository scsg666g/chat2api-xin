package repository

import (
	"context"
	"errors"
	"slices"
	"time"

	"gorm.io/gorm"
)

type Account struct {
	ID                     int64   `gorm:"primaryKey"`
	AccessToken            string  `gorm:"type:text;not null"`
	RefreshToken           string  `gorm:"type:text;not null"`
	IDToken                string  `gorm:"type:text;not null"`
	Email                  *string `gorm:"size:255;uniqueIndex"`
	UserID                 *string `gorm:"size:255"`
	AccountID              string  `gorm:"size:255;not null"`
	Type                   string  `gorm:"size:32;not null;default:free"`
	IsCodex                bool    `gorm:"not null;default:false"`
	Status                 string  `gorm:"size:32;not null;default:正常"`
	Quota                  int     `gorm:"not null;default:0"`
	Proxy                  string  `gorm:"type:text;not null"`
	Remaining              int     `gorm:"not null;default:0"`
	ResetAfter             *string `gorm:"size:64"`
	Success                int     `gorm:"not null;default:0"`
	Fail                   int     `gorm:"not null;default:0"`
	LastUsedAt             *string `gorm:"size:32"`
	LastRefreshAt          *string `gorm:"size:32"`
	LastCheckAt            *string `gorm:"size:32"`
	LastError              *string `gorm:"type:text"`
	CreatedAt              string  `gorm:"size:32;not null"`
	ImageInflight          int     `gorm:"not null;default:0"`
	ImageQuotaBlockedUntil int64   `gorm:"not null;default:0"`

	ImageUploadBlockedUntil int64 `gorm:"not null;default:0"`
}

func (Account) TableName() string { return "accounts" }

const imageAccountAvailableCondition = "status = '正常' AND quota > 0 AND image_quota_blocked_until <= ?"

func (a Account) AvailableImageQuota(now int64) int {
	if a.Status == "正常" && a.Quota > 0 && a.ImageQuotaBlockedUntil <= now {
		return a.Quota
	}
	return 0
}

func (r *Repository) AccountPage(ctx context.Context, page int, pageSize int, query string, accountType string, status string) ([]Account, int64, []string, error) {
	db := r.db.WithContext(ctx).Model(&Account{})
	if query != "" {
		operator := "LIKE"
		if r.db.Dialector.Name() == "postgres" {
			operator = "ILIKE"
		}
		db = db.Where("email "+operator+" ?", "%"+query+"%")
	}
	if accountType != "" {
		db = db.Where("type = ?", accountType)
	}
	switch status {
	case "image_available":
		db = db.Where(imageAccountAvailableCondition, time.Now().Unix())
	case "image_paused":
		db = db.Where("image_quota_blocked_until > ?", time.Now().Unix())
	case "upload_paused":
		db = db.Where("image_upload_blocked_until > ?", time.Now().Unix())
	case "":
	default:
		db = db.Where("status = ?", status)
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, nil, err
	}
	var items []Account
	if err := db.Order("id").Offset((page - 1) * pageSize).Limit(pageSize).Find(&items).Error; err != nil {
		return nil, 0, nil, err
	}
	var types []string
	if err := r.db.WithContext(ctx).Model(&Account{}).Distinct().Order("type").Pluck("type", &types).Error; err != nil {
		return nil, 0, nil, err
	}
	return items, total, types, nil
}

func (r *Repository) Accounts(ctx context.Context) ([]Account, error) {
	var items []Account
	err := r.db.WithContext(ctx).Order("id").Find(&items).Error
	return items, err
}

func (r *Repository) AccountTypeCounts(ctx context.Context) (map[string]int64, error) {
	var rows []struct {
		Type  string
		Count int64
	}
	if err := r.db.WithContext(ctx).Model(&Account{}).Select("type, count(*) AS count").Where("status NOT IN ?", []string{"禁用", "异常"}).Group("type").Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make(map[string]int64, len(rows))
	for _, row := range rows {
		result[row.Type] = row.Count
	}
	return result, nil
}

func (r *Repository) ActiveAccounts(ctx context.Context) ([]Account, error) {
	var items []Account
	err := r.db.WithContext(ctx).Where("status NOT IN ?", []string{"禁用", "异常"}).Order("id").Find(&items).Error
	return items, err
}

// NextTextAccount 取最久未使用的可用账号；types 为 nil 表示不限套餐
func (r *Repository) NextTextAccount(ctx context.Context, types []string, excludedEmails []string) (Account, error) {
	db := r.db.WithContext(ctx).Where("access_token <> '' AND status NOT IN ?", []string{"禁用", "异常"})
	if types != nil {
		db = db.Where("type IN ?", types)
	}
	if len(excludedEmails) > 0 {
		db = db.Where("email NOT IN ?", excludedEmails)
	}
	var item Account
	if err := db.Order("COALESCE(last_used_at, '') ASC, id ASC").First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Account{}, ErrNotFound
		}
		return Account{}, err
	}
	return item, nil
}

func (r *Repository) AccountByEmail(ctx context.Context, email string) (Account, error) {
	var item Account
	if err := r.db.WithContext(ctx).Where("email = ?", email).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Account{}, ErrNotFound
		}
		return Account{}, err
	}
	return item, nil
}

func (r *Repository) AccountByID(ctx context.Context, id int64) (Account, error) {
	var item Account
	if err := r.db.WithContext(ctx).First(&item, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Account{}, ErrNotFound
		}
		return Account{}, err
	}
	return item, nil
}

func (r *Repository) SaveAccounts(ctx context.Context, items []Account) (int, int, error) {
	added, updated := 0, 0
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, item := range items {
			var current Account
			err := tx.Where("email = ?", item.Email).First(&current).Error
			if err == nil {
				item.ID = current.ID
				updated++
			} else if errors.Is(err, gorm.ErrRecordNotFound) {
				added++
			} else {
				return err
			}
			if err := tx.Omit("ImageInflight", "ImageQuotaBlockedUntil", "ImageUploadBlockedUntil").Save(&item).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return added, updated, err
}

func (r *Repository) DeleteAccounts(ctx context.Context, emails []string) (int64, error) {
	result := r.db.WithContext(ctx).Where("email IN ?", emails).Delete(&Account{})
	return result.RowsAffected, result.Error
}

func (r *Repository) DeleteAbnormalAccounts(ctx context.Context) (int64, error) {
	result := r.db.WithContext(ctx).Where("status = ?", "异常").Delete(&Account{})
	return result.RowsAffected, result.Error
}

func (r *Repository) UpdateAccount(ctx context.Context, email string, values map[string]any) (Account, error) {
	result := r.db.WithContext(ctx).Model(&Account{}).Where("email = ?", email).Updates(values)
	if result.Error != nil {
		return Account{}, result.Error
	}
	if result.RowsAffected == 0 {
		return Account{}, ErrNotFound
	}
	return r.AccountByEmail(ctx, email)
}

func (r *Repository) ReplaceAccountToken(ctx context.Context, email string, item Account) (Account, error) {
	values := map[string]any{
		"access_token":    item.AccessToken,
		"refresh_token":   item.RefreshToken,
		"id_token":        item.IDToken,
		"email":           item.Email,
		"user_id":         item.UserID,
		"account_id":      item.AccountID,
		"type":            item.Type,
		"is_codex":        item.IsCodex,
		"proxy":           item.Proxy,
		"last_refresh_at": item.LastRefreshAt,
		"last_error":      item.LastError,
	}
	result := r.db.WithContext(ctx).Model(&Account{}).Where("email = ?", email).Updates(values)
	if result.Error != nil {
		return Account{}, result.Error
	}
	if result.RowsAffected == 0 {
		return Account{}, ErrNotFound
	}
	return r.AccountByEmail(ctx, email)
}

func (r *Repository) TouchAccount(ctx context.Context, email string, now string) error {
	result := r.db.WithContext(ctx).Model(&Account{}).Where("email = ?", email).Update("last_used_at", now)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) AcquireImageAccount(ctx context.Context, routes []string, plans []string, concurrency int, attempted map[string]bool, hasReferenceImages bool) (Account, bool, error) {
	var candidates []Account
	now := time.Now().UTC()
	eligible := imageAccountEligibility(r.db.WithContext(ctx), routes, plans, now.Unix())
	db := imageUploadEligibility(eligible, routes, hasReferenceImages, now.Unix()).
		Where("image_inflight < ?", concurrency)
	db = excludeAttemptedImageAccounts(db, attempted)
	if err := db.Select("id", "email").Order("last_used_at ASC, id ASC").Limit(100).Find(&candidates).Error; err != nil {
		return Account{}, false, err
	}
	for _, candidate := range candidates {
		claim := imageAccountEligibility(r.db.WithContext(ctx), routes, plans, now.Unix()).
			Model(&Account{}).Where("id = ? AND image_inflight < ?", candidate.ID, concurrency)
		claim = imageUploadEligibility(claim, routes, hasReferenceImages, now.Unix())
		result := claim.Updates(map[string]any{"image_inflight": gorm.Expr("image_inflight + ?", 1), "last_used_at": now.Format(time.RFC3339)})
		if result.Error != nil {
			return Account{}, false, result.Error
		}
		if result.RowsAffected == 0 {
			continue
		}
		item, err := r.AccountByID(ctx, candidate.ID)
		if err != nil {
			// The claim succeeded even if the request was cancelled before the read.
			r.ReleaseImageAccountByID(context.WithoutCancel(ctx), candidate.ID)
			return Account{}, false, err
		}
		return item, true, nil
	}
	return Account{}, false, nil
}

// ImageAccountAvailable 判断是否还有本次请求未尝试过、当前可用的图片账号。
// 被并发占满但仍能轮到的账号算可用（调用方应继续等待）；已尝试过的账号不算，
// 避免账号都试过一遍后还在空转。
func (r *Repository) ImageAccountAvailable(ctx context.Context, routes []string, plans []string, attempted map[string]bool, hasReferenceImages bool) (bool, error) {
	now := time.Now().Unix()
	db := imageAccountEligibility(r.db.WithContext(ctx).Model(&Account{}), routes, plans, now)
	db = imageUploadEligibility(db, routes, hasReferenceImages, now)
	db = excludeAttemptedImageAccounts(db, attempted)
	var count int64
	if err := db.Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func excludeAttemptedImageAccounts(db *gorm.DB, attempted map[string]bool) *gorm.DB {
	if len(attempted) == 0 {
		return db
	}
	emails := make([]string, 0, len(attempted))
	for email := range attempted {
		emails = append(emails, email)
	}
	return db.Where("email NOT IN ?", emails)
}

func imageAccountEligibility(db *gorm.DB, routes []string, plans []string, now int64) *gorm.DB {
	return imageAccountScope(db, routes, plans).Where(imageAccountAvailableCondition, now)
}

func imageAccountScope(db *gorm.DB, routes []string, plans []string) *gorm.DB {
	db = db.Where("email IS NOT NULL")
	if !slices.Contains(routes, "web") {
		db = db.Where("is_codex = ?", true)
	}
	if len(plans) > 0 {
		db = db.Where("type IN ?", plans)
	}
	return db
}

func imageUploadEligibility(db *gorm.DB, routes []string, hasReferenceImages bool, now int64) *gorm.DB {
	if !hasReferenceImages {
		return db
	}
	if slices.Contains(routes, "codex") {
		// Codex sends references inline. Only Web uploads use the files endpoint.
		return db.Where("(is_codex = ? OR image_upload_blocked_until <= ?)", true, now)
	}
	return db.Where("image_upload_blocked_until <= ?", now)
}

func (r *Repository) ImageUploadRetryAt(ctx context.Context, routes []string, plans []string) (time.Time, error) {
	now := time.Now().Unix()
	db := imageAccountEligibility(r.db.WithContext(ctx).Model(&Account{}), routes, plans, now).
		Where("image_upload_blocked_until > ?", now)
	if slices.Contains(routes, "codex") {
		db = db.Where("is_codex = ?", false)
	}
	var until int64
	if err := db.Select("coalesce(min(image_upload_blocked_until), 0)").Scan(&until).Error; err != nil || until == 0 {
		return time.Time{}, err
	}
	return time.Unix(until, 0), nil
}

func (r *Repository) ImageQuotaRetryAt(ctx context.Context, routes []string, plans []string, hasReferenceImages bool) (time.Time, error) {
	db := imageAccountScope(r.db.WithContext(ctx).Model(&Account{}), routes, plans).
		Where("status = ? AND quota > 0 AND image_quota_blocked_until > ?", "正常", time.Now().Unix())
	unblock := "image_quota_blocked_until"
	var args []any
	if hasReferenceImages {
		condition := "image_upload_blocked_until > image_quota_blocked_until"
		if slices.Contains(routes, "codex") {
			condition += " AND is_codex = ?"
			args = append(args, false)
		}
		unblock = "CASE WHEN " + condition + " THEN image_upload_blocked_until ELSE image_quota_blocked_until END"
	}
	var until int64
	if err := db.Select("coalesce(min("+unblock+"), 0)", args...).Scan(&until).Error; err != nil || until == 0 {
		return time.Time{}, err
	}
	return time.Unix(until, 0), nil
}

func (r *Repository) ReleaseImageAccount(ctx context.Context, email string, success bool, now string) (Account, error) {
	values := map[string]any{
		"image_inflight": gorm.Expr("CASE WHEN image_inflight > 0 THEN image_inflight - 1 ELSE 0 END"),
		"last_used_at":   now,
	}
	if success {
		values["success"] = gorm.Expr("success + 1")
		values["quota"] = gorm.Expr("CASE WHEN quota > 0 THEN quota - 1 ELSE 0 END")
		values["remaining"] = gorm.Expr("CASE WHEN remaining > 0 THEN remaining - 1 ELSE 0 END")
		values["status"] = gorm.Expr("CASE WHEN quota <= 1 THEN ? WHEN status = ? THEN ? ELSE status END", "限流", "限流", "正常")
	} else {
		values["fail"] = gorm.Expr("fail + 1")
	}
	result := r.db.WithContext(ctx).Model(&Account{}).Where("email = ?", email).Updates(values)
	if result.Error != nil {
		return Account{}, result.Error
	}
	if result.RowsAffected == 0 {
		return Account{}, ErrNotFound
	}
	return r.AccountByEmail(ctx, email)
}

func (r *Repository) ReleaseImageAccountByID(ctx context.Context, id int64) error {
	result := r.db.WithContext(ctx).Model(&Account{}).Where("id = ?", id).Update("image_inflight", gorm.Expr("CASE WHEN image_inflight > 0 THEN image_inflight - 1 ELSE 0 END"))
	return result.Error
}

func (r *Repository) BlockImageQuota(ctx context.Context, id int64, until time.Time) error {
	return r.db.WithContext(ctx).Model(&Account{}).
		Where("id = ? AND image_quota_blocked_until < ?", id, until.Unix()).
		Update("image_quota_blocked_until", until.Unix()).Error
}

func (r *Repository) BlockImageUpload(ctx context.Context, id int64, until time.Time) error {
	return r.db.WithContext(ctx).Model(&Account{}).
		Where("id = ? AND image_upload_blocked_until < ?", id, until.Unix()).
		Update("image_upload_blocked_until", until.Unix()).Error
}

func (r *Repository) ResetAccountImageInflight(ctx context.Context) error {
	return r.db.WithContext(ctx).Model(&Account{}).Where("image_inflight > 0").Update("image_inflight", 0).Error
}

func (r *Repository) AccountSummary(ctx context.Context) (map[string]int64, error) {
	var rows []struct {
		Status              string
		Count               int64
		Quota               int64
		Inflight            int64
		ImageAvailable      int64
		ImageAvailableQuota int64
		ImagePaused         int64
		UploadPaused        int64
	}
	now := time.Now().Unix()
	if err := r.db.WithContext(ctx).Model(&Account{}).
		Select("status, count(*) AS count, coalesce(sum(remaining), 0) AS quota, "+
			"sum(image_inflight) AS inflight, "+
			"sum(case when "+imageAccountAvailableCondition+" then 1 else 0 end) AS image_available, "+
			"sum(case when "+imageAccountAvailableCondition+" then quota else 0 end) AS image_available_quota, "+
			"sum(case when image_quota_blocked_until > ? then 1 else 0 end) AS image_paused, "+
			"sum(case when image_upload_blocked_until > ? then 1 else 0 end) AS upload_paused", now, now, now, now).
		Group("status").Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := map[string]int64{
		"total": 0, "active": 0, "limited": 0, "abnormal": 0, "disabled": 0, "quota": 0,
		"inflight": 0, "image_available": 0, "image_available_quota": 0, "image_paused": 0, "upload_paused": 0,
	}
	for _, row := range rows {
		result["total"] += row.Count
		result["inflight"] += row.Inflight
		result["image_available"] += row.ImageAvailable
		result["image_available_quota"] += row.ImageAvailableQuota
		result["image_paused"] += row.ImagePaused
		result["upload_paused"] += row.UploadPaused
		switch row.Status {
		case "正常":
			result["active"], result["quota"] = row.Count, row.Quota
		case "限流":
			result["limited"] = row.Count
		case "异常":
			result["abnormal"] = row.Count
		case "禁用":
			result["disabled"] = row.Count
		}
	}
	return result, nil
}
