package repository

import (
	"testing"
	"time"
)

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
}

func TestHourlyQuotaErrorsCountsFinalRequests(t *testing.T) {
	repo := openTestRepo(t)
	now := time.Now().Truncate(time.Second)
	for _, row := range []ImageMetric{
		{Finished: now.Unix(), Status: "failed", Reason: "insufficient_quota", Retries: 9},
		{Finished: now.Unix() - 3599, Status: "partial", Reason: "insufficient_quota"},
		{Finished: now.Unix(), Status: "failed", Reason: "rate_limit_exceeded"},
		{Finished: now.Unix(), Status: "success", Retries: 3},
		{Finished: now.Unix() - 3600, Status: "failed", Reason: "insufficient_quota"},
		{Finished: now.Unix() + 1, Status: "failed", Reason: "insufficient_quota"},
	} {
		if err := repo.SaveImageMetric(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	if total, errors, err := repo.HourlyQuotaErrors(t.Context(), now); err != nil || total != 4 || errors != 2 {
		t.Fatalf("total=%d errors=%d err=%v", total, errors, err)
	}
}
