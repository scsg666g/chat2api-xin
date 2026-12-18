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
	if imageErr.Status != http.StatusUnprocessableEntity || imageErr.Type != "invalid_request_error" || imageErr.Code != "upstream_prepare_rejected" {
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
		{"/backend-api/f/conversation", `{"error":{"type":"image_generation_user_error","message":"request needs changes"}}`, "invalid_image_request", 422},
		{"/backend-api/f/conversation", `{"error":{"type":"image_generation_user_error","code":"invalid_image_format"}}`, "invalid_image_request", 422},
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
