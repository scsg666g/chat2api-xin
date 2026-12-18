package service

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestImageOutcomeAcrossReports(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	cfg, limiter := queueFixture(t, 1, 60)
	const policy = "content_policy_violation"
	const timeout = "image_poll_timeout"
	for _, tc := range []struct {
		codes   []string
		partial bool
		status  string
	}{
		{[]string{policy}, false, "blocked"},
		{[]string{policy, policy}, true, "blocked"},
		{[]string{policy, timeout}, false, "failed"},
		{[]string{timeout, policy}, false, "failed"},
		{[]string{"", policy}, true, "partial"},
		{[]string{"", policy}, false, "blocked"},
		{[]string{"", ""}, false, "success"},
		{[]string{"invalid_image_request"}, false, "invalid"},
	} {
		slot, err := limiter.ReserveRequest(RequestInfo{Kind: "image_generation"})
		if err != nil {
			t.Fatal(err)
		}
		call := NewLogService(repo).NewCallLog(slot.Context(), Identity{}, "/v1/images/generations", "test", "图片生成", "", time.Now())
		p, stop := (&AIService{config: cfg}).imagePlan(slot.Context(), call, len(tc.codes))
		p.partial = tc.partial
		results, first := p.run(len(tc.codes), call, func(_ context.Context, i int, _ map[string]bool, _ imageRetry, _ *int) (ImageResult, bool, *ImageError) {
			if code := tc.codes[i]; code != "" {
				return ImageResult{}, false, &ImageError{Code: code, Err: errors.New(code), Status: 400}
			}
			return ImageResult{URL: "ok"}, false, nil
		})
		delivered, failure := p.finish(call, len(tc.codes), results, first)
		stop()
		slot.Release()
		if call.detail["status"] != tc.status || (len(delivered) > 0) != (tc.status == "success" || tc.status == "partial") {
			t.Fatalf("%v: %+v", tc.codes, call.detail)
		}
		if len(delivered) == 0 && (first == nil || failure != first) {
			t.Fatal("changed API failure")
		}
	}
	rows, err := repo.ImageMetrics(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	q := SummarizeImages(rows)
	if q.Total != 8 || q.Blocked != 3 || q.Invalid != 1 || q.Partial != 1 || q.Success != 1 || q.Failed != 2 ||
		q.RequestedImages != 14 || q.BlockedImages != 7 || q.GeneratedImages != 4 || q.FailedImages != 2 || q.InvalidImages != 1 ||
		q.Reasons[timeout] != 2 || q.Reasons[policy] != 0 {
		t.Fatalf("quality: %+v", q)
	}
	report, err := NewOverviewService(repo, cfg).Calls(t.Context(), "24h", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Models) != 1 {
		t.Fatal(report.Models)
	}
	for _, c := range []CallCounts{report.Summary, report.Models[0].CallCounts, report.Trend[len(report.Trend)-1].CallCounts} {
		if c.Total != 8 || c.Blocked != 3 || c.Invalid != 1 || c.Partial != 1 || c.SuccessRate == nil || *c.SuccessRate != 25 || c.FailureRate == nil || *c.FailureRate != 50 {
			t.Fatalf("overview: %+v", c)
		}
	}
}

func TestLegacyImageReports(t *testing.T) {
	const policy = "content_policy_violation"
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	for _, id := range []string{"pure", "mixed"} {
		detail := map[string]any{"status": "failed", "error_code": policy, "model": id}
		if id == "mixed" {
			detail["events"] = []any{map[string]any{"message": "单图失败", "detail": map[string]any{"error_code": "image_poll_timeout"}}}
		}
		if err := repo.SaveLog(t.Context(), repository.Log{ID: id, Time: time.Now(), Detail: detail}); err != nil {
			t.Fatal(err)
		}
	}
	o, err := NewOverviewService(repo, &config.Config{ImageModelName: "image"}).Calls(t.Context(), "24h", true)
	if err != nil || o.Summary.Blocked != 1 || o.Summary.Failed != 1 {
		t.Fatal(err, o.Summary)
	}
	for _, m := range o.Models {
		if m.Model == "pure" && (m.SuccessRate != nil || m.FailureRate != nil) {
			t.Fatal(m)
		}
	}
	q := SummarizeImages([]repository.ImageMetric{{Status: "failed", Reason: policy, Retries: 2}, {Status: "failed", Reason: "image_stream_error"}})
	if q.RequestedImages != 0 || q.Blocked != 1 || q.Failed != 1 || q.RetryExcluded != 1 || q.RetryFailed != 0 {
		t.Fatal(q)
	}
}
