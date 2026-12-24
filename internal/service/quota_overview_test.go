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
