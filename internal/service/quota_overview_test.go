package service

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestQuotaOverviewSeparatesCooldownSnapshotAndEstimate(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 5, 0, 0, time.UTC)
	today := repository.ShanghaiDay(now)
	quota, rate, upload := "生图额度不足（09:00后恢复）", "上游 HTTP 429 限流", "文件上传限流"
	accounts := []repository.Account{
		{ID: 1, DailyImageDate: today, DailyImageCount: 1},
		{ID: 2, DailyImageDate: "2026-12-24", DailyImageCount: 9, ImageCooldownUntil: now.Unix()},
		{ID: 3, ImageCooldownUntil: now.Add(time.Hour).Unix(), CooldownReason: &quota},
		{ID: 4, ImageCooldownUntil: now.Add(6 * time.Hour).Unix(), CooldownReason: &rate},
		{ID: 5, ImageCooldownUntil: now.Add(7 * time.Hour).Unix(), CooldownReason: &upload},
		{ID: 6, UploadCooldownUntil: now.Add(time.Hour).Unix()},
		{ID: 7, DailyImageDate: today, DailyImageCount: 2},
		{ID: 8},
		{ID: 9, Type: "plus", DailyImageDate: today, DailyImageCount: 1},
	}
	h := &repository.ImageHistory{Days: map[int64]map[string]int{}, LastSave: map[int64]time.Time{
		2: now.Add(-time.Hour), 3: now.Add(-3 * time.Hour), 8: now.Add(-24 * time.Hour),
	}}
	for i := range accounts {
		accounts[i].Remaining = 120
		accounts[i].Status = "正常"
		if i < 5 {
			h.Days[accounts[i].ID] = map[string]int{"2026-12-24": 3}
		}
	}
	q := summarizeQuota(accounts, h, 2, now)
	if q.Normal != 9 || q.Cooling != 3 || q.Exhausted != 1 || q.RateLimited != 1 || q.Recover1h != 1 || q.Recover6h != 2 ||
		q.RecentSuccess != 5 || q.Unverified != 1 || q.TodayImages != 4 ||
		q.SnapshotRemaining != 480 || q.LocalRemaining == nil || *q.LocalRemaining != 6 ||
		q.Estimate == nil || *q.Estimate != 3 || q.Covered != 2 {
		t.Fatalf("overview: %+v", q)
	}
	q = summarizeQuota(accounts, h, 0, now)
	if q.LocalRemaining != nil || q.Estimate == nil || *q.Estimate != 6 || q.Covered != 3 {
		t.Fatalf("unlimited: %+v", q)
	}
	delete(h.Days, 1)
	if q := summarizeQuota(accounts, h, 0, now); q.Estimate != nil || q.Covered != 0 {
		t.Fatalf("insufficient samples: %+v", q)
	}
	if q := summarizeQuota(accounts, nil, 0, now); !q.HistoryUnavailable || q.Estimate != nil || q.TodayImages != 4 {
		t.Fatalf("history failure: %+v", q)
	}
}

func TestQuotaOverviewRefreshAndPrivacy(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "quota.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	svc := NewOverviewService(repo, &config.Config{Image: config.ImageSettings{AccountDailyLimit: 3}})
	email, disabled := "example@test.invalid", "disabled@test.invalid"
	_, _, err = repo.SaveAccounts(t.Context(), []repository.Account{
		{Email: &email, AccessToken: "private-token", Remaining: 120},
		{Email: &disabled, Status: "禁用", Remaining: 120},
	})
	if err != nil {
		t.Fatal(err)
	}
	q, err := svc.Quota(t.Context(), false)
	if err != nil || q.Normal != 1 || q.SnapshotRemaining != 120 || q.LocalRemaining == nil || *q.LocalRemaining != 3 || q.Estimate != nil {
		t.Fatalf("quota: %+v err=%v", q, err)
	}
	raw, err := json.Marshal(q)
	if err != nil || strings.Contains(string(raw), email) || strings.Contains(string(raw), "private-token") {
		t.Fatal("invalid aggregate response")
	}
	if _, err = repo.UpdateAccount(t.Context(), email, map[string]any{"remaining": 42}); err != nil {
		t.Fatal(err)
	}
	if cached, err := svc.Quota(t.Context(), false); err != nil || cached.SnapshotRemaining != 120 {
		t.Fatalf("cache: %+v %v", cached, err)
	}
	if fresh, err := svc.Quota(t.Context(), true); err != nil || fresh.SnapshotRemaining != 42 {
		t.Fatalf("refresh: %+v %v", fresh, err)
	}
}

func TestQuotaEstimatesFromCurrentCyclesWithoutHistory(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 30, 0, 0, repository.ShanghaiZone)
	first, end := now.Add(-time.Hour).Unix(), now.Add(-time.Minute).Unix()
	cooling := now.Add(time.Hour).Unix()
	var accounts []repository.Account
	for i := 0; i < 5; i++ {
		accounts = append(accounts, repository.Account{Type: "free", FirstImagePlan: "free",
			FirstImageAt: first, FirstImageCount: i + 2, FirstExhaustedAt: end, LastImageAt: end, ImageCooldownUntil: cooling})
	}
	accounts = append(accounts,
		// Two zero-output trials, one verified open cycle across midnight: 6/8 effective.
		repository.Account{Type: "free", FirstImagePlan: "free", FirstExhaustedAt: end},
		repository.Account{Type: "free", FirstImagePlan: "free", FirstExhaustedAt: end, ImageCooldownUntil: cooling},
		repository.Account{Type: "free", FirstImagePlan: "free", FirstImageAt: first, FirstImageCount: 2, LastImageAt: first},
		repository.Account{Type: "free", Remaining: 120}, repository.Account{Type: "free", Remaining: 120},
		repository.Account{Type: "free", DailyImageDate: "2026-12-16", DailyImageCount: 2},
		repository.Account{Type: "free", UploadCooldownUntil: cooling},
		repository.Account{Type: "plus", Remaining: 120},
	)
	for i := range accounts {
		accounts[i].ID = int64(i + 1)
		accounts[i].Status = "正常"
	}
	q := summarizeQuota(accounts, nil, 0, now)
	if len(q.Plans) != 2 || q.Plans[0].Source != "first" || q.Plans[1].Source != "insufficient" ||
		q.Plans[0].Completed != 5 || q.Plans[0].FirstAverage != 4 || q.Plans[0].Successful != 6 || q.Plans[0].Decided != 8 {
		t.Fatalf("plans=%+v", q.Plans)
	}
	if q.Eligible != 6 || q.Unused != 3 || q.Covered != 1 || q.PotentialCovered != 2 ||
		q.Estimate == nil || *q.Estimate != 2 || q.Potential == nil || *q.Potential != 6 || q.Combined == nil || *q.Combined != 8 {
		t.Fatalf("overview=%+v", q)
	}
	q = summarizeQuota(accounts, nil, 2, now)
	if q.Combined == nil || *q.Combined != 5 {
		t.Fatal("daily cap must limit potential without penalizing yesterday's output twice")
	}
	accounts[0].FirstImageAt = now.Add(-26 * time.Hour).Unix()
	q = summarizeQuota(accounts, nil, 0, now)
	if q.Combined != nil || q.Potential != nil || q.Estimate != nil || q.Plans[0].Completed != 4 {
		t.Fatal("a multi-day cycle must not satisfy the minimum sample size")
	}
}

func TestQuotaHistoricalFallbackDoesNotAssumeUnusedCapacity(t *testing.T) {
	now := time.Now()
	h := &repository.ImageHistory{Days: map[int64]map[string]int{}}
	accounts := []repository.Account{{ID: 10, Type: "free", Status: "正常"}}
	for id := int64(1); id <= 5; id++ {
		h.Days[id] = map[string]int{"2026-12-20": 2}
		accounts = append(accounts, repository.Account{ID: id, Type: "free", Status: "正常",
			DailyImageDate: repository.ShanghaiDay(now), DailyImageCount: 3})
	}
	q := summarizeQuota(accounts, h, 0, now)
	if q.Plans[0].Source != "daily" || q.Covered != 5 || q.Potential != nil || q.Combined == nil || *q.Combined != 0 {
		t.Fatalf("zero remaining should differ from unknown potential: %+v", q)
	}
}

func TestQuotaSamplesSurviveLogCleanupRetirementAndRestart(t *testing.T) {
	ctx := t.Context()
	dsn := "sqlite:///" + filepath.Join(t.TempDir(), "samples.db")
	repo, err := repository.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if repo != nil {
			repo.Close()
		}
	}()
	now := time.Date(2026, 12, 25, 0, 10, 0, 0, repository.ShanghaiZone)
	// Two saves yesterday, exhaustion today. Settle twice to ensure that
	// repeat callbacks cannot create extra samples.
	for _, email := range []string{"a@test", "b@test", "c@test", "d@test", "e@test"} {
		if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{Email: &email}}); err != nil {
			t.Fatal(err)
		}
		for i, kind := range []repository.ImageOutcomeKind{repository.ImageOutcomeSuccess, repository.ImageOutcomeSuccess, repository.ImageOutcomeImageCooldown} {
			at := now.Add(time.Duration(i*10-25) * time.Minute)
			lease, ok, err := repo.AcquireImageAccount(ctx, repository.ImageSelectFilter{NowUnix: at.Unix()}, 1)
			if !ok || err != nil {
				t.Fatal("failed to acquire test lease", err)
			}
			for range 2 {
				if _, err := repo.FinishImageLease(ctx, lease, repository.ImageOutcome{Kind: kind, Now: at, Reason: "生图额度不足"}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if n, err := repo.DeleteAccounts(ctx, []string{email}); err != nil || n != 1 {
			t.Fatal("failed to retire test account", err)
		}
	}
	email := "fresh@test"
	if _, _, err := repo.SaveAccounts(ctx, []repository.Account{{Email: &email}}); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteLogsBefore(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := repo.Close(); err != nil {
		t.Fatal(err)
	}
	repo, err = repository.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := repo.QuotaAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	check := func(at time.Time) QuotaOverview {
		t.Helper()
		h, err := repo.PriorImageHistory(ctx, accounts, at)
		if err != nil {
			t.Fatal(err)
		}
		return summarizeQuota(accounts, h, 0, at)
	}
	q := check(now)
	if q.Normal != 1 || q.Eligible != 1 || q.TodayImages != 0 || q.Combined == nil || *q.Combined != 2 ||
		len(q.Plans) != 1 || q.Plans[0].Completed != 5 || q.Plans[0].DailyAccounts != 5 || q.Plans[0].DailyAverage != 2 {
		t.Fatalf("archive inflated pool or lost samples: %+v", q)
	}
	if q := check(now.AddDate(0, 0, 8)); q.Combined != nil || q.Plans[0].Decided != 0 {
		t.Fatal("expired samples were counted")
	}
}
