package repository

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteSaveLogUpsert(t *testing.T) {
	repo := openTestRepo(t)
	item := Log{ID: "same-id", Time: time.Now(), Detail: map[string]any{"status": "running", "model": "first"}}
	if err := repo.SaveLog(t.Context(), item); err != nil {
		t.Fatal(err)
	}
	item.Summary = "调用完成"
	item.Detail = map[string]any{"status": "success", "model": "second", "duration_ms": int64(23)}
	if err := repo.SaveLog(t.Context(), item); err != nil {
		t.Fatal(err)
	}
	row, err := repo.RequestLog(t.Context(), item.ID)
	if err != nil || row.Summary != item.Summary || row.Status != "success" || row.DurationMS != 23 ||
		row.Model != "second" || row.Detail["model"] != row.Model {
		t.Fatal(row, err)
	}
}

func TestUpgradeImageDiagnostics(t *testing.T) {
	dsn := "sqlite:///" + filepath.Join(t.TempDir(), "upgrade.db")
	repo, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveImageMetric(t.Context(), ImageMetric{Status: "success", Saved: 2}); err != nil {
		t.Fatal(err)
	}
	for _, col := range []string{"connection_resets", "text_refusals", "queued_requests", "queue_wait_ms"} {
		if err := repo.db.Exec("ALTER TABLE image_metrics DROP COLUMN " + col).Error; err != nil {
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
	rows, err := upgraded.ImageMetrics(t.Context(), 0)
	if err != nil || len(rows) != 1 || rows[0].Saved != 2 || rows[0].PollMetrics != (PollMetrics{}) {
		t.Fatal(rows, err)
	}
	if err := upgraded.SaveImageMetric(t.Context(), ImageMetric{PollMetrics: PollMetrics{ConnectionResets: 1}}); err != nil {
		t.Fatal(err)
	}
}
