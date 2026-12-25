package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestOverviewMatchesLogsAcrossPeriods(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	ctx := context.Background()
	now := time.Now()
	for _, entry := range []struct {
		id, status, model string
		age               time.Duration
		duration          int64
	}{
		{"success", "success", "gpt-image-2.5", time.Hour, 2000},
		{"fast-failure", "failed", "gpt-image-2", time.Hour, 0},
		{"stale", "running", "gpt-image-2", 2 * time.Hour, 75000},
		{"last-week", "success", "gpt-image-2.5", 48 * time.Hour, 8000},
		{"unknown-model", "failed", "gpt-image-unknown", time.Hour, 1000},
		{"too-old", "success", "gpt-image-2", 8 * 24 * time.Hour, 100000},
	} {
		item := repository.Log{
			ID: entry.id, Time: now.Add(-entry.age), Summary: entry.id,
			Detail: map[string]any{"status": entry.status, "model": entry.model, "duration_ms": entry.duration, "events": []any{}},
		}
		if err := repo.SaveLog(ctx, item); err != nil {
			t.Fatal(err)
		}
	}

	for range 2 {
		if err := repo.InterruptRunningLogs(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	logs := NewLogService(repo)
	call := logs.NewCallLog(ctx, Identity{}, "/v1/images/edits", "gpt-image-2.5", "图生图", "", now)
	stats := NewOverviewService(repo, &config.Config{
		ImageModelName: "gpt-image-2",
		ModelAliases:   map[string]string{"gpt-image-2.5": "gpt-image-2"},
	})
	result, err := stats.Calls(ctx, "24h", false)
	if err != nil {
		t.Fatal(err)
	}
	want := CallCounts{Total: 5, Success: 1, Failed: 2, Running: 1, Interrupted: 1}
	got := result.Summary
	if got.Total != want.Total || got.Success != want.Success || got.Failed != want.Failed || got.Running != want.Running || got.Interrupted != want.Interrupted {
		t.Fatalf("unexpected summary: %+v", got)
	}
	if got.SuccessRate == nil || *got.SuccessRate != 100 || got.TechnicalFailed != 0 || got.AverageDurationMS == nil || *got.AverageDurationMS != 1000 {
		t.Fatalf("incorrect success rate or duration: %+v", got)
	}
	if len(result.Models) != 3 ||
		result.Models[0].Model != "gpt-image-2" || result.Models[0].Total != 2 ||
		result.Models[1].Model != "gpt-image-2.5" || result.Models[1].Total != 2 ||
		result.Models[2].Model != "gpt-image-unknown" || result.Models[2].Total != 1 {
		t.Fatalf("unexpected models: %+v", result.Models)
	}
	var trendTotal, trendFailed int
	for _, bucket := range result.Trend {
		trendTotal += bucket.Total
		trendFailed += bucket.Failed
	}
	if len(result.Trend) != 24 || trendTotal != got.Total || trendFailed != got.Failed {
		t.Fatalf("trend: %d total and %d failed across %d buckets", trendTotal, trendFailed, len(result.Trend))
	}

	call.FinishIfRunning()
	fresh, err := stats.Calls(ctx, "24h", true)
	if err != nil || fresh.Summary.Running != 0 || fresh.Summary.Failed != 3 || fresh.Summary.TechnicalFailed != 1 || fresh.Summary.SuccessRate == nil || *fresh.Summary.SuccessRate != 50 {
		t.Fatalf("forced refresh returned %+v, %v", fresh.Summary, err)
	}
	week, err := stats.Calls(ctx, "7d", false)
	if err != nil || week.Summary.Total != fresh.Summary.Total+1 || len(week.Trend) != 28 {
		t.Fatalf("7-day summary returned %+v, %v", week.Summary, err)
	}
	if rate := week.Summary.SuccessRate; rate == nil || *rate != 200.0/3 {
		t.Fatalf("unexpected 7-day success rate: %v", rate)
	}

	items, _, err := repo.Logs(ctx, "", "", 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID == "stale" {
			if item.Detail["status"] != "interrupted" || item.Detail["error_code"] != "service_restarted" ||
				len(item.Detail["events"].([]any)) != 1 {
				t.Fatalf("failed to reconcile log exactly once: %+v", item.Detail)
			}
		}
		if item.ID == "success" && item.Detail["model"] != "gpt-image-2.5" {
			t.Fatalf("requested model was overwritten: %+v", item.Detail)
		}
	}
}
