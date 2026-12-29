package repository

import (
	"path/filepath"
	"testing"
	"time"
)

func TestReplyRuleUsage(t *testing.T) {
	repo := openTestRepo(t)
	now := time.Now().Truncate(time.Second)
	for i, row := range []struct{ id, version, status string }{
		{"ongoing", "current", "running"}, {"current", "current", "partial"},
		{"old", "old", "failed"}, {"legacy", "", "blocked"}, {"older", "current", "success"},
	} {
		d := map[string]any{"status": row.status, "reply_rule_version": row.version, "events": []any{
			map[string]any{"detail": map[string]any{"reply_rule_index": 2}},
			map[string]any{"detail": map[string]any{"reply_rule_candidate": 3}},
			map[string]any{"detail": map[string]any{"reply_rule_index": 2}},
		}}
		if err := repo.SaveLog(t.Context(), Log{ID: row.id, Time: now.Add(-time.Duration(i) * time.Minute), Detail: d}); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := repo.ReplyRuleUsage(t.Context(), "current")
	if err != nil || len(stats) != 1 || stats[2].Count != 4 || stats[2].Requests != 2 ||
		stats[2].Outcomes["partial"] != 1 || stats[2].Outcomes["success"] != 1 || !stats[2].Last.Equal(now.Add(-time.Minute)) {
		t.Fatal(stats, err)
	}
}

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

func TestExpiredLogsInBatches(t *testing.T) {
	repo := openTestRepo(t)
	cutoff := time.Now().Truncate(time.Second)
	err := repo.db.Exec(`WITH RECURSIVE ids(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM ids WHERE i<405)
		INSERT INTO logs (id,time,status,summary,detail)
		SELECT i,?,'failed','','{}' FROM ids`, cutoff.Add(-time.Hour)).Error
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []Log{
		{ID: "running", Time: cutoff.Add(-time.Hour), Detail: map[string]any{"status": "running"}},
		{ID: "new", Time: cutoff, Detail: map[string]any{"status": "failed"}},
	} {
		if err := repo.SaveLog(t.Context(), item); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.DeleteLogsBefore(t.Context(), cutoff); err != nil {
		t.Fatal(err)
	}
	rows, total, err := repo.Logs(t.Context(), "", "", 1, 10)
	if err != nil || total != 2 || rows[0].ID != "new" || rows[1].ID != "running" {
		t.Fatal(rows, total, err)
	}
}
