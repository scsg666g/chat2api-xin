package repository

import (
	"context"
	"time"

	"gorm.io/gorm"
)

type QuotaReading struct {
	Known      bool
	Remaining  int
	ResetAfter string
}

const quotaFreshness = 15 * time.Minute

func (a Account) quotaScope() string { return a.Type + ":" + a.AccountID }

func (a Account) sameQuotaWindow(now time.Time) bool {
	age := now.Sub(time.Unix(a.QuotaCheckedAt, 0))
	if a.QuotaCheckedAt <= 0 || a.QuotaScope != a.quotaScope() || age < 0 || age >= 24*time.Hour {
		return false
	}
	if a.ResetAfter != nil {
		if reset, err := time.Parse(time.RFC3339, *a.ResetAfter); err == nil && !now.Before(reset) {
			return false
		}
	}
	return true
}

func (a Account) FreshQuota(now time.Time) bool {
	return a.sameQuotaWindow(now) && now.Sub(time.Unix(a.QuotaCheckedAt, 0)) < quotaFreshness
}

// A locally depleted estimate still needs a new reading. Never use this
// confidence flag as an account eligibility or cooldown condition.
func (a Account) TrustedQuota(now time.Time) bool {
	return a.FreshQuota(now) && a.QuotaStreak >= 2 && (a.Remaining > 0 || a.QuotaSpent == 0)
}

func (a *Account) settleBalance(o ImageOutcome) {
	if o.Kind == ImageOutcomeImageCooldown && IsImageExhaustion(o.Reason) {
		a.Remaining, a.QuotaCheckedAt, a.QuotaStreak, a.QuotaSpent = 0, 0, 0, 0
		a.QuotaDueAt = o.Now.Unix() + 15 // selection also waits for cooldown expiry
		a.QuotaVersion++
		return
	}
	if o.Kind != ImageOutcomeSuccess && !o.Generated {
		return
	}
	if o.Kind != ImageOutcomeSuccess {
		day := ShanghaiDay(o.Now)
		if a.UndeliveredDay != day {
			a.UndeliveredDay, a.UndeliveredCount = day, 0
		}
		a.UndeliveredCount++
	}
	a.Remaining = max(0, a.Remaining-1)
	a.QuotaSpent++
	a.QuotaVersion++
	a.QuotaUsedAt = max(a.QuotaUsedAt, o.Now.Unix())
	// Coalesce concurrent images. Unverified/empty balances get a faster check;
	// repeated mismatches should not cause a request per generated image.
	interval := int64(60)
	if a.QuotaStreak <= -2 {
		interval = 1800
	} else if a.Remaining == 0 {
		interval = 15
	} else if a.QuotaStreak >= 2 {
		interval = 300
	}
	a.QuotaDueAt = max(a.QuotaUsedAt+15, a.QuotaCheckedAt+interval)
}

// Compare independent intervals with actual consumption, never repeated
// dashboard refreshes. A refill, reset or plan change starts a new baseline.
func (a Account) balanceUpdates(reading QuotaReading, now time.Time) map[string]any {
	values := map[string]any{
		"quota_version": gorm.Expr("quota_version + 1"), "quota_due_at": 0,
		"quota_checked_at": 0, "quota_streak": 0, "quota_spent": 0,
		"quota_scope": a.quotaScope(), "reset_after": nil,
	}
	if !reading.Known {
		// Preserve the local estimate, but do not count it as a verified zero.
		return values
	}
	raw := reading.Remaining
	local, streak := raw, 0
	if a.sameQuotaWindow(now) && raw <= a.Quota {
		switch {
		case a.QuotaSpent == 0 && raw == a.Quota:
			streak = a.QuotaStreak
		case a.QuotaSpent > 0 && a.Quota >= a.QuotaSpent && raw == a.Quota-a.QuotaSpent:
			streak = min(2, max(0, a.QuotaStreak)+1)
		case a.QuotaSpent > 0:
			streak = max(-2, min(0, a.QuotaStreak)-1)
		}
		// A lagging or constant upstream value must not undo the local debit.
		if streak < 2 {
			local = min(raw, a.Remaining)
		}
	}
	if reading.ResetAfter != "" {
		values["reset_after"] = reading.ResetAfter
		if reset, err := time.Parse(time.RFC3339, reading.ResetAfter); raw == 0 && err == nil && reset.After(now) {
			values["quota_due_at"] = reset.Add(15 * time.Second).Unix()
		}
	}
	values["quota"], values["remaining"] = raw, local
	values["quota_checked_at"], values["quota_streak"] = now.Unix(), streak
	return values
}

// A response is only valid for the same identity and settlement revision.
// Never hold a DB transaction while waiting for the upstream response.
func (a Account) applyQuotaReading(db *gorm.DB, reading QuotaReading) error {
	if a.ImageInflight != 0 {
		return nil
	}
	return db.Model(&Account{}).
		Where("id = ? AND access_token = ? AND type = ? AND account_id = ?", a.ID, a.AccessToken, a.Type, a.AccountID).
		Where("quota_version = ? AND image_inflight = 0", a.QuotaVersion).
		Updates(a.balanceUpdates(reading, time.Now())).Error
}

func (r *Repository) RecordQuotaReading(ctx context.Context, a Account, reading QuotaReading) error {
	return a.applyQuotaReading(r.db.WithContext(ctx).Where("status = ?", "正常"), reading)
}

// Only settled accounts can enter this queue. A short reservation keeps two
// workers from checking the same revision; a failed fetch gets bounded retries.
func (r *Repository) DueQuotaChecks(ctx context.Context, now time.Time, limit int) ([]Account, error) {
	var items []Account
	due := func() *gorm.DB {
		return r.db.WithContext(ctx).Model(&Account{}).
			Where("status = ? AND image_inflight = 0 AND image_cooldown_until <= ?", "正常", now.Unix()).
			Where("quota_due_at > 0 AND quota_due_at <= ?", now.Unix())
	}
	if err := due().Order("quota_due_at ASC, id ASC").Limit(limit).Find(&items).Error; err != nil {
		return nil, err
	}
	claimed := items[:0]
	for _, a := range items {
		retry := int64(0)
		if a.QuotaUsedAt > now.Add(-15*time.Minute).Unix() {
			retry = now.Add(5 * time.Minute).Unix()
		}
		res := due().Where("id = ? AND quota_version = ? AND quota_due_at = ?", a.ID, a.QuotaVersion, a.QuotaDueAt).
			Update("quota_due_at", retry)
		if res.Error != nil {
			return claimed, res.Error
		}
		if res.RowsAffected > 0 {
			claimed = append(claimed, a)
		}
	}
	return claimed, nil
}
