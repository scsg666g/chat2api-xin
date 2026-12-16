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
	for _, bad := range []map[string]any{{"image_api_budget_secs": 10}, {"image_result_reserve_secs": 360}, {"image_poll_retries": 1.5}, {"image_api_partial": "true"}, {"image_retry_min_secs": -1}, {"image_poll_interval_secs": 0}} {
		if _, err = cfg.Update(bad); !errors.Is(err, ErrImageSchedule) || before != cfg.ImageSnapshot() {
			t.Fatal(err)
		}
	}
	_, err = cfg.Update(map[string]any{"image_poll_timeout_secs": 90, "image_api_partial": true, "image_task_partial": false, "image_download_retries": 0, "image_save_retries": 0})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.ImageSnapshot()
	if !got.APIPartial || got.TaskPartial || got.DownloadRetries != 0 || got.SaveRetries != 0 || got.APIBudget != 240 || got.TaskBudget != 360 || got != cfg.ImageSnapshot() {
		t.Fatal("round-trip changed settings")
	}
}
