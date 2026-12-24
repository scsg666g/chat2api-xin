package repository

import (
	"path/filepath"
	"testing"
	"time"
)

func TestQuotaUpgradePreservesExistingDailyUsage(t *testing.T) {
	dsn := "sqlite:///" + filepath.Join(t.TempDir(), "quota-upgrade.db")
	repo, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	email := "legacy@example.test"
	if _, _, err = repo.SaveAccounts(t.Context(), []Account{{Email: &email, DailyImageDate: "2026-12-01", DailyImageCount: 3}}); err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"first_image_plan", "first_image_at", "first_image_count", "first_exhausted_at", "last_image_at"} {
		if err := repo.db.Exec("ALTER TABLE accounts DROP COLUMN " + col).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	rows, err := upgraded.QuotaAccounts(t.Context())
	if err != nil || len(rows) != 1 || rows[0].DailyImageCount != 3 || rows[0].FirstImagePlan != "" || rows[0].FirstImageCount != 0 {
		t.Fatalf("upgrade changed legacy usage or invented a sample: %v", err)
	}
}

func TestPriorImageHistoryTracksSavesAcrossRetriesAndMidnight(t *testing.T) {
	repo := openTestRepo(t)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, ShanghaiZone)
	midnight := now.Add(-12 * time.Hour)
	a, b, c := "a@example.test", "b@example.test", "c@example.test"
	accounts := []Account{{ID: 1, Email: &a}, {ID: 2, Email: &b}, {ID: 3, Email: &c}}
	event := func(message string, position int, email string, elapsed int) map[string]any {
		return map[string]any{"message": message, "elapsed_ms": elapsed, "detail": map[string]any{
			"position": position, "account_email": email,
		}}
	}
	for id, start := range map[string]time.Time{
		"yesterday": midnight.Add(-2 * time.Second).UTC(),
		"today":     midnight.Add(time.Second),
		"too-old":   midnight.Add(-8 * 24 * time.Hour),
	} {
		err := repo.SaveLog(t.Context(), Log{ID: id, Time: start, Detail: map[string]any{
			"status": "partial", "account_email": a, "request_text": "图片已保存",
			"events": []any{
				event("已选择上游账号", 0, a, 0),
				event("已选择上游账号", 1, b, 10),
				event("已选择上游账号", 0, c, 100),
				event("图片已保存", 1, "", 500),
				event("图片已保存", 0, "", 1000),
				event("已选择上游账号", 2, a, 1500),
				event("图片已保存", 2, "", 2000),
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	h, err := repo.PriorImageHistory(t.Context(), accounts, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Days) != 2 || h.Days[2]["2026-12-23"] != 1 || h.Days[3]["2026-12-23"] != 1 ||
		!h.LastSave[3].Equal(midnight.Add(-time.Second)) || h.Truncated {
		t.Fatalf("history: %+v", h)
	}
	// First day of rollout: use a snapshot instead of adding the same log
	// again, but retain earlier saves by accounts with no snapshot yet.
	accounts[1].Type = "free"
	accounts[1].DailyImageDate, accounts[1].DailyImageCount = "2026-12-23", 3
	accounts[1].LastImageAt = midnight.Add(-time.Second).Unix()
	if err := saveQuotaSample(repo.db, accounts[1], midnight.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	h, err = repo.PriorImageHistory(t.Context(), accounts, now)
	if err != nil || h.Days[2]["2026-12-23"] != 3 || h.Days[3]["2026-12-23"] != 1 || len(h.Archived) != 0 {
		t.Fatalf("unexpected migration overlap: %v %+v", err, h)
	}
	if err := repo.DeleteLogsBefore(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	h, err = repo.PriorImageHistory(t.Context(), accounts, now)
	if err != nil || h.Days[2]["2026-12-23"] != 3 || len(h.Days) != 1 {
		t.Fatalf("lost persistent samples on log cleanup: %v %+v", err, h)
	}
}

func TestHourlyQuotaStatsCountsFinalRequestsAndImages(t *testing.T) {
	repo := openTestRepo(t)
	now := time.Now().Truncate(time.Second)
	for _, row := range []ImageMetric{
		{Finished: now.Unix(), Status: "failed", Reason: "insufficient_quota", Retries: 9},
		{Finished: now.Unix() - 3599, Status: "partial", Reason: "insufficient_quota", Saved: 2},
		{Finished: now.Unix(), Status: "failed", Reason: "rate_limit_exceeded"},
		{Finished: now.Unix(), Status: "success", Retries: 3, Saved: 3, PollMetrics: PollMetrics{StoredImages: 3}},
		{Finished: now.Unix() - 3600, Status: "failed", Reason: "insufficient_quota", Saved: 9},
		{Finished: now.Unix() + 1, Status: "failed", Reason: "insufficient_quota"},
	} {
		if err := repo.SaveImageMetric(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	if total, errors, images, err := repo.HourlyQuotaStats(t.Context(), now); err != nil || total != 4 || errors != 2 || images != 5 {
		t.Fatalf("total=%d errors=%d images=%d err=%v", total, errors, images, err)
	}
}

func TestQuotaFirstCyclePersistsAcrossMidnightReimportAndProbe(t *testing.T) {
	repo := openTestRepo(t)
	ctx := t.Context()
	email := "sample@example.test"
	account := Account{Email: &email, Type: "free"}
	if _, _, err := repo.SaveAccounts(ctx, []Account{account}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 24, 23, 59, 30, 0, ShanghaiZone)
	finish := func(at time.Time, kind ImageOutcomeKind, reason string) Account {
		t.Helper()
		lease, ok, err := repo.AcquireImageAccount(ctx, ImageSelectFilter{NowUnix: at.Unix()}, 1)
		if err != nil || !ok {
			t.Fatalf("acquire: ok=%v err=%v", ok, err)
		}
		outcome := ImageOutcome{Kind: kind, Reason: reason, Now: at, CooldownUntil: at.Add(time.Minute).Unix()}
		a, err := repo.FinishImageLease(ctx, lease, outcome)
		if err != nil {
			t.Fatal(err)
		}
		// A duplicate settlement without an outstanding lease must have no effect.
		if _, err = repo.FinishImageLease(ctx, lease, outcome); err != nil {
			t.Fatal(err)
		}
		return a
	}
	finish(now, ImageOutcomeSuccess, "")
	finish(now.Add(time.Minute), ImageOutcomeImageCooldown, "生图频率限流")
	a := finish(now.Add(2*time.Minute), ImageOutcomeSuccess, "")
	if a.DailyImageCount != 1 || a.FirstImageCount != 2 || a.FirstExhaustedAt != 0 {
		t.Fatalf("daily=%d first=%d exhausted=%d", a.DailyImageCount, a.FirstImageCount, a.FirstExhaustedAt)
	}
	end := now.Add(3 * time.Minute)
	finish(end, ImageOutcomeImageCooldown, "生图额度不足（10:00后恢复）")
	if _, _, err := repo.SaveAccounts(ctx, []Account{account}); err != nil {
		t.Fatal(err)
	}
	finish(end.Add(time.Minute), ImageOutcomeSuccess, "")
	finish(end.Add(2*time.Minute), ImageOutcomeImageCooldown, "生图套餐额度不足")
	rows, err := repo.QuotaAccounts(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("accounts=%d err=%v", len(rows), err)
	}
	a = rows[0]
	if a.FirstImageAt != now.Unix() || a.FirstImagePlan != "free" || a.FirstImageCount != 2 ||
		a.FirstExhaustedAt != end.Unix() || a.LastImageAt != end.Add(time.Minute).Unix() {
		t.Fatal("first cycle changed after reimport, cooldown recovery or duplicate settlement")
	}
}

func TestQuotaFirstCycleRejectsAmbiguousEvidence(t *testing.T) {
	now := time.Now()
	a := Account{Type: "free"}
	for _, outcome := range []ImageOutcome{
		{Kind: ImageOutcomeUploadCooldown, Reason: "生图额度不足", Now: now},
		{Kind: ImageOutcomeImageCooldown, Reason: "上游 HTTP 429 限流", Now: now},
		{Kind: ImageOutcomeFail, Reason: "insufficient_quota", Now: now},
	} {
		a.observeImageQuota(ImageLease{}, outcome)
	}
	if a.FirstImagePlan != "" || a.FirstExhaustedAt != 0 {
		t.Fatal("classified an ambiguous failure as exhaustion")
	}
	a.observeImageQuota(ImageLease{}, ImageOutcome{Kind: ImageOutcomeImageCooldown, Reason: "生图套餐额度不足", Now: now})
	a.observeImageQuota(ImageLease{ImageProbing: true, AcquiredAt: now.Add(time.Hour).Unix()}, ImageOutcome{Kind: ImageOutcomeSuccess, Now: now.Add(time.Hour)})
	if a.FirstImageCount != 0 || a.FirstExhaustedAt != now.Unix() || a.LastImageAt == 0 {
		t.Fatal("recovery should not turn a zero-output trial into a successful one")
	}
	old := Account{Type: "free", DailyImageDate: "2026-12-01", DailyImageCount: 3}
	old.observeImageQuota(ImageLease{}, ImageOutcome{Kind: ImageOutcomeSuccess, Now: now})
	if old.FirstImageCount != 0 || old.LastImageAt != now.Unix() {
		t.Fatal("legacy output is not a fresh first cycle")
	}
}

func TestQuotaSampleFailureDoesNotStrandLease(t *testing.T) {
	repo := openTestRepo(t)
	ctx := t.Context()
	email := "isolation@example.test"
	if _, _, err := repo.SaveAccounts(ctx, []Account{{Email: &email}}); err != nil {
		t.Fatal(err)
	}
	lease, ok, err := repo.AcquireImageAccount(ctx, ImageSelectFilter{}, 1)
	if err != nil || !ok {
		t.Fatal("missing test lease", err)
	}
	if err := repo.db.Migrator().DropTable(&quotaSample{}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FinishImageLease(ctx, lease, ImageOutcome{Kind: ImageOutcomeSuccess}); err != nil {
		t.Fatal(err)
	}
	a, err := repo.AccountByID(ctx, lease.AccountID)
	if err != nil || a.ImageInflight != 0 || a.DailyImageCount != 1 {
		t.Fatal("sample failure affected lease settlement", err)
	}
}
