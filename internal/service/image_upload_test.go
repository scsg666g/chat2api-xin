package service

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

func TestImageUploadRetryTime(t *testing.T) {
	now := time.Date(2026, 12, 10, 4, 22, 5, 0, time.UTC)
	const reason = "upload_protection_limit_exceeded"
	const path = "/backend-api/files"
	const status = http.StatusTooManyRequests
	const fallback = 30 * time.Minute
	for _, test := range []struct {
		name, path, reason, message, retryAfter string
		status                                  int
		wait                                    time.Duration
	}{
		{"screenshot response", path, reason, "你已达到文件上传上限。请3小时 内重试。", "", status, 3 * time.Hour},
		{"retry seconds", path, reason, "", "120", status, 2 * time.Minute},
		{"retry date", path, reason, "", now.Add(time.Hour).Format(http.TimeFormat), status, time.Hour},
		{"use later time", path, reason, "Please try again in 45 minutes.", "120", status, 45 * time.Minute},
		{"unusable hints", path, reason, "Try again later.", "99999999999999999999", status, fallback},
		{"other 429 reason", path, "other", "Please try again in 3 hours.", "120", status, 0},
		{"upload transport", "image upload", reason, "", "120", status, 0},
		{"conversation polling", "/backend-api/conversation/123", reason, "", "120", status, 0},
		{"not a 429", path, reason, "", "120", http.StatusBadGateway, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := fmt.Errorf("upload references: %w", &chatgpt.UpstreamHTTPError{
				Context: test.path, StatusCode: test.status, RetryAfter: test.retryAfter,
				Body: fmt.Sprintf(`{"detail":{"code":"throttled","error_code":"throttled","message":%q,"type":"throttled","reason":%q}}`, test.message, test.reason),
			})
			want := time.Time{}
			if test.wait > 0 {
				want = now.Add(test.wait)
			}
			if got, accountOnly := imageUploadCooldown(err, now, fallback); !got.Equal(want) || accountOnly {
				t.Fatalf("retry time = %v, want %v", got, want)
			}
		})
	}
}
