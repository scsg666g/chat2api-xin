package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestNewImageErrorPrepareRejection(t *testing.T) {
	err := &chatgpt.UpstreamHTTPError{Context: "/backend-api/f/conversation/prepare", StatusCode: http.StatusUnprocessableEntity, Body: `{"detail":"Invalid conversation body"}`}
	imageErr := newImageError(err)
	if imageErr.Status != http.StatusBadRequest || imageErr.Type != "invalid_request_error" || imageErr.Code != "upstream_prepare_rejected" {
		t.Fatalf("status=%d type=%q code=%q", imageErr.Status, imageErr.Type, imageErr.Code)
	}
	if imageRetryable(imageErr) {
		t.Fatal("prepare rejection must not switch accounts")
	}
}

func TestStructuredImageUserErrors(t *testing.T) {
	for _, tc := range []struct {
		path, body, code string
		status           int
	}{
		{"/backend-api/f/conversation/prepare", `{"error":{"type":"image_generation_user_error","code":"moderation_blocked"}}`, "content_policy_violation", 400},
		{"/backend-api/f/conversation", `{"error":{"type":"image_generation_user_error","code":"moderation_blocked"}}`, "content_policy_violation", 400},
		{"/backend-api/f/conversation", `{"error":{"type":"image_generation_user_error","message":"request needs changes"}}`, "invalid_image_request", 400},
		{"/backend-api/f/conversation", `{"error":{"type":"image_generation_user_error","code":"invalid_image_format"}}`, "invalid_image_reference", 400},
	} {
		got := newImageError(&chatgpt.UpstreamHTTPError{Context: tc.path, StatusCode: 400, Body: tc.body})
		if got.Code != tc.code || got.Status != tc.status || imageRetryable(got) {
			t.Errorf("%s: %d %s retry=%v", tc.body, got.Status, got.Code, imageRetryable(got))
		}
	}
}

func TestImageQuotaRetriesOnlyAccountDenials(t *testing.T) {
	until := time.Now().Add(time.Hour)
	for _, test := range []struct {
		err  ImageError
		want bool
	}{
		{ImageError{Code: "insufficient_quota", AccountEmail: "account@example.com", RetryAt: until}, true},
		{ImageError{Code: "insufficient_quota", RetryAt: until}, false},
		{ImageError{Code: "insufficient_quota", AccountEmail: "account@example.com"}, false},
		{ImageError{Code: "image_upload_rate_limited", AccountEmail: "account@example.com", RetryAt: until}, false},
		{ImageError{Code: "content_policy_violation"}, false},
	} {
		if got := imageRetryable(&test.err); got != test.want {
			t.Errorf("%+v: retryable = %v, want %v", test.err, got, test.want)
		}
	}
}

func TestImageCooldownMessages(t *testing.T) {
	until := time.Date(2026, 12, 20, 6, 5, 39, 0, time.UTC)
	const raw = "图片请求频率过高，请等待 16 小时后重试"
	for _, tc := range []struct {
		failure *ImageError
		message string
	}{
		{newImageUploadRateLimitError(until), "参考图片上传暂时受限，请稍后重试"},
		{newImageError(withBusinessReply(chatgpt.ErrImageQuota, raw)), "当前图片生成额度暂时不足，请稍后重试"},
		{newImageError(withImageReply(chatgpt.ErrImageRateLimit, raw, "AI 最终回复")), "图片生成请求暂时受限，请稍后重试"},
		{newImageError(&chatgpt.UpstreamHTTPError{Context: "/backend-api/conversation/id", StatusCode: 429, Body: raw}), "图片结果查询暂时受限，请稍后重试"},
	} {
		e := tc.failure
		part := e.failure(1)
		if part.Status != 429 || part.Error.Message != tc.message || part.Error.Code != e.Code || e.PublicMessage() != tc.message {
			t.Errorf("unexpected public message for %s: %+v", e.Code, part)
		}
		log := &CallLog{started: time.Now(), detail: map[string]any{}}
		p := imagePlan{result: t.Context(), arrived: log.started}
		_, err := p.finish(log, 1, nil, e)
		if err != e || log.detail["public_message"] != tc.message || log.detail["message_source"] != "系统提示" {
			t.Errorf("incorrect caller hint for %s: %v", e.Code, log.detail)
		}
		if e.Code == "image_upload_rate_limited" && (log.detail["retry_at"] != until.Format(time.RFC3339) || log.detail["error"] != e.Error()) {
			t.Fatal("admin diagnostics lost", log.detail)
		}
	}
}

func TestNewImageErrorKeepsOtherUpstreamErrors(t *testing.T) {
	err := &chatgpt.UpstreamHTTPError{Context: "/backend-api/f/conversation", StatusCode: http.StatusUnprocessableEntity, Body: "unexpected"}
	imageErr := newImageError(err)
	if imageErr.Status != http.StatusBadGateway || imageErr.Code != "upstream_error" {
		t.Fatalf("status=%d code=%q", imageErr.Status, imageErr.Code)
	}
	if !imageRetryable(imageErr) {
		t.Fatal("generic upstream failure should stay retryable")
	}
}

func TestImageRetryUsesConfiguredLimit(t *testing.T) {
	denial := &ImageError{Code: "insufficient_quota", AccountEmail: "account@example.com", RetryAt: time.Now().Add(time.Hour)}
	for _, maxRetries := range []int{0, 1, 3, 5} {
		retry := imageRetry{limit: maxRetries}
		for i := 1; i <= maxRetries; i++ {
			if !retry.advance(context.Background(), denial, imageRetryable(denial)) || retry.number != i || retry.previous != denial {
				t.Fatalf("limit %d: failed to advance to retry %d", maxRetries, i)
			}
		}
		if retry.advance(context.Background(), denial, imageRetryable(denial)) {
			t.Fatalf("advanced beyond limit %d", maxRetries)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	retry := imageRetry{limit: 3}
	if retry.advance(ctx, denial, true) || retry.advance(context.Background(), denial, false) {
		t.Fatal("advanced despite cancellation or a permanent failure")
	}
}

func TestImageUpstreamClassification(t *testing.T) {
	for _, tc := range []struct {
		status     int
		path, body string
		want       int
		code       string
	}{
		{422, "/backend-api/f/conversation/prepare", "unknown", 502, "upstream_error"},
		{422, "", `{"error":{"type":"invalid_request_error","code":"image_edit_not_supported"}}`, 422, "image_capability_mismatch"},
		{400, "", `{"error":{"code":"invalid_prompt"}}`, 400, "invalid_image_prompt"},
		{429, "", `{"error":{"code":"insufficient_quota"}}`, 429, "insufficient_quota"},
		{429, "", "rate limited", 429, "image_rate_limited"},
		{429, "/backend-api/conversation/id", "", 429, "upstream_image_poll_rate_limited"},
		{502, "", "content policy service unavailable", 502, "upstream_error"},
		{504, "", "timeout", 504, "upstream_timeout"},
	} {
		got := newImageError(&chatgpt.UpstreamHTTPError{StatusCode: tc.status, Context: tc.path, Body: tc.body})
		if got.Status != tc.want || got.Code != tc.code || (got.Status < 500 && imageRetryable(got)) {
			t.Errorf("%d %s: got %d %s", tc.status, tc.body, got.Status, got.Code)
		}
	}
}
