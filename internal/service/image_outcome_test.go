package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

func TestImageCancellationDeadlineLog(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	cancel()
	p := imagePlan{result: ctx, arrived: time.Now()}
	call := &CallLog{started: p.arrived, detail: map[string]any{}}
	_, err := p.finish(call, 1, nil, nil)
	left, ok := call.detail["result_remaining_ms"].(int64)
	var failure *ImageError
	if !errors.As(err, &failure) || failure.Code != "request_context_cancelled" || call.detail["status"] != "interrupted" || !ok || left <= 0 || left > 60000 {
		t.Fatalf("err=%v detail=%v", err, call.detail)
	}
}

func TestImageOutcomeAcrossReports(t *testing.T) {
	repo, err := repository.Open("sqlite:///" + filepath.Join(t.TempDir(), "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	cfg, limiter := queueFixture(t, 1, 60)
	const policy = "content_policy_violation"
	const timeout = "image_poll_timeout"
	const save = "image_save_failed"
	// Use a file as the parent directory to force a real local storage error.
	root := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(root, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, local := (&ImageService{root: root}).saveAt(t.Context(), nil, "", time.Now(), config.ImageStorage{})
	if local == nil {
		t.Fatal("expected a storage error")
	}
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
		{[]string{"", timeout, save, save}, true, "partial"},
		{[]string{policy, save}, false, "failed"},
		{[]string{save}, true, "failed"}, // WebDAV, same public code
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
				if code == save && len(tc.codes) > 1 {
					return ImageResult{}, false, &ImageError{Code: code, Err: local, Status: 502}
				}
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
	if q.Total != 11 || q.Blocked != 3 || q.Invalid != 1 || q.Partial != 2 || q.Success != 1 || q.Failed != 4 ||
		q.RequestedImages != 21 || q.BlockedImages != 8 || q.GeneratedImages != 5 || q.FailedImages != 7 || q.InvalidImages != 1 ||
		q.TechnicalFailed != 2 || q.TechnicalFailedImages != 3 || q.Reasons[timeout] != 3 || q.Reasons[policy] != 0 {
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
		if c.Total != 11 || c.Blocked != 3 || c.Invalid != 1 || c.Partial != 2 || c.TechnicalFailed != 2 || c.SuccessRate == nil || *c.SuccessRate != 100.0/3 || c.FailureRate == nil || *c.FailureRate != 200.0/3 {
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
		if m.SuccessRate != nil || m.FailureRate != nil {
			t.Fatal(m)
		}
	}
	q := SummarizeImages([]repository.ImageMetric{{Status: "failed", Reason: policy, Retries: 2}, {Status: "failed", Reason: "image_stream_error"}})
	if q.RequestedImages != 0 || q.Blocked != 1 || q.Failed != 1 || q.RetryExcluded != 1 || q.RetryFailed != 0 {
		t.Fatal(q)
	}
}

func TestTechnicalRetryAttribution(t *testing.T) {
	rows := []repository.ImageMetric{
		{Status: "success", Retries: 2},
		{Status: "partial", Requested: 3, Saved: 1, ProjectFailedImages: 1, Reason: "upstream_timeout", Retries: 1},
		{Status: "failed", Reason: "image_temp_storage_error"},
		{Status: "failed", Reason: "image_temp_storage_full"},
	}
	external := []string{"image_generation_unavailable", "image_reference_unavailable", "image_rate_limited",
		"image_capability_mismatch", "insufficient_quota", "image_poll_timeout", "image_not_generated",
		"image_stream_error", "upstream_error", "image_save_failed", "request_budget_exceeded", "unknown", ""}
	for _, code := range external {
		rows = append(rows, repository.ImageMetric{Status: "failed", Reason: code, Retries: 1})
	}
	q := SummarizeImages(rows)
	if q.TechnicalFailed != 3 || q.TechnicalFailedImages != 1 || q.RetryTechnicalFailed != 1 ||
		q.Recovered != 1 || q.RetryExcluded != len(external) || q.RetryFailed != len(external) || q.Reasons["image_rate_limited"] != 1 {
		t.Fatal(q)
	}
}
