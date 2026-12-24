package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
)

var imageUploadWait = regexp.MustCompile(`(?i)(?:请\s*(?:等待\s*)?|等待\s*|\b(?:retry|try again|wait)\s+(?:(?:in|after|for)\s+)?)([0-9]+)\s*(秒|分钟|小时|天|seconds?\b|minutes?\b|hours?\b|days?\b)`)

// A recovery time alone does not establish the scope of a protection limit.
func imageUploadCooldown(err error, now time.Time, fallback time.Duration) (time.Time, bool) {
	var upstreamErr *chatgpt.UpstreamHTTPError
	if !errors.As(err, &upstreamErr) || upstreamErr.Context != "/backend-api/files" || upstreamErr.StatusCode != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	var response struct {
		Detail struct {
			Reason  string
			Message string
			Scope   json.RawMessage // An unknown scope format must not discard the cooldown.
		}
	}
	if json.Unmarshal([]byte(upstreamErr.Body), &response) != nil || response.Detail.Reason != "upload_protection_limit_exceeded" {
		return time.Time{}, false
	}

	var until time.Time
	header := strings.TrimSpace(upstreamErr.RetryAfter)
	if seconds, err := strconv.ParseUint(header, 10, 64); err == nil && seconds > 0 && seconds <= math.MaxInt64/uint64(time.Second) {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else if date, err := http.ParseTime(header); err == nil && date.After(now) {
		until = date
	}

	if match := imageUploadWait.FindStringSubmatch(response.Detail.Message); match != nil {
		unit := time.Second
		switch strings.ToLower(match[2]) {
		case "分钟", "minute", "minutes":
			unit = time.Minute
		case "小时", "hour", "hours":
			unit = time.Hour
		case "天", "day", "days":
			unit = 24 * time.Hour
		}
		if count, err := strconv.ParseUint(match[1], 10, 64); err == nil && count > 0 && count <= math.MaxInt64/uint64(unit) {
			if messageUntil := now.Add(time.Duration(count) * unit); messageUntil.After(until) {
				until = messageUntil
			}
		}
	}

	if until.IsZero() {
		until = now.Add(fallback)
	}
	// Round up to the second used for persisted account cooldowns.
	return until.Add(time.Second - time.Nanosecond).Truncate(time.Second).UTC(), string(response.Detail.Scope) == `"account"`
}

func newImageUploadRateLimitError(retryAt time.Time) *ImageError {
	return &ImageError{
		Err:     fmt.Errorf("上游参考图上传已达上限，预计 %s（北京时间）后可重试", retryAt.In(imageQuotaClockZone).Format("2006-01-02 15:04:05")),
		Status:  http.StatusTooManyRequests,
		Type:    "rate_limit_error",
		Code:    "image_upload_rate_limited",
		RetryAt: retryAt,
	}
}
