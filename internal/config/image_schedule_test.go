package config

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestImageScheduleUpdate(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-only")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	before := cfg.ImageSnapshot()
	if !before.Async4QuickConfirm || cfg.Public()["image_async_4_quick_confirm"] != true {
		t.Fatal("missing quick confirmation default")
	}
	if !before.PollRecheck || !before.SharedRetries || before.RecheckWait != 3 || !before.AdaptivePoll || before.ActivePollExtend != 15 || before.RetryPollExtend != 0 || before.MultiRetries != 0 {
		t.Fatal("missing schedule defaults")
	}
	for _, bad := range []map[string]any{
		{"image_async_4_quick_confirm": "false"},
		{"image_cleanup_mb": -1}, {"image_cleanup_mb": 1.5}, {"image_cleanup_mb": nil},
		{"image_cleanup_mb": "10000"}, {"image_cleanup_mb": float64(1 << 43)},
		{"image_account_daily_limit": -1}, {"image_account_daily_limit": 1.5},
		{"image_adaptive_poll_enabled": 1}, {"image_active_poll_extend_secs": 61},
		{"image_retry_poll_extend_secs": -1}, {"image_active_poll_extend_secs": 1.5},
		{"image_poll_recheck": 1}, {"image_shared_retries": "true"},
		{"image_multi_retries": 101}, {"image_multi_retries": 1.5},
		{"image_recheck_wait_secs": 31}, {"image_recheck_wait_secs": -1},
		{"image_api_budget_secs": 10}, {"image_result_reserve_secs": 360}, {"image_poll_retries": 1.5},
		{"image_api_partial": "true"}, {"image_retry_min_secs": -1}, {"image_poll_interval_secs": 0},
	} {
		if _, err = cfg.Update(bad); !errors.Is(err, ErrImageSchedule) || before != cfg.ImageSnapshot() {
			t.Fatal(err)
		}
	}
	_, err = cfg.Update(map[string]any{
		"image_async_4_quick_confirm": false, "image_account_daily_limit": 17,
		"image_adaptive_poll_enabled": false, "image_active_poll_extend_secs": 0, "image_retry_poll_extend_secs": 8,
		"image_poll_recheck": false, "image_recheck_wait_secs": 0,
		"image_shared_retries": false, "image_multi_retries": 4,
		"image_poll_timeout_secs": 90, "image_api_partial": true, "image_task_partial": false,
		"image_download_retries": 0, "image_save_retries": 0,
		"image_cleanup_mb": float64(10000),
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.ImageSnapshot()
	pub := loaded.Public()
	if before.CleanupMB != 0 || got.CleanupMB != 10000 || pub["image_cleanup_mb"] != 10000 {
		t.Fatal("image cleanup threshold did not round-trip")
	}
	if before.AccountDailyLimit != 0 || got.AccountDailyLimit != 17 || pub["image_account_daily_limit"] != 17 {
		t.Fatal("daily limit did not round-trip")
	}
	if got.Async4QuickConfirm || pub["image_async_4_quick_confirm"] != false {
		t.Fatal("quick confirmation setting did not round-trip")
	}
	if got.AdaptivePoll || got.ActivePollExtend != 0 || got.RetryPollExtend != 8 || pub["image_adaptive_poll_enabled"] != false || pub["image_active_poll_extend_secs"] != 0 || pub["image_retry_poll_extend_secs"] != 8 {
		t.Fatal("adaptive settings did not round-trip")
	}
	if got.PollRecheck || got.SharedRetries || got.RecheckWait != 0 || got.MultiRetries != 4 || !got.APIPartial || got.TaskPartial || got.DownloadRetries != 0 || got.SaveRetries != 0 || got.APIBudget != 240 || got.TaskBudget != 360 || got != cfg.ImageSnapshot() {
		t.Fatal("round-trip changed settings")
	}
}
