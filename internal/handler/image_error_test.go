package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestWriteImageErrorPrepareRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writeImageError(context, &service.ImageError{
		Err:    errors.New(`/backend-api/f/conversation/prepare failed: HTTP 422: {"detail":"Invalid conversation body"}`),
		Status: http.StatusUnprocessableEntity,
		Type:   "invalid_request_error",
		Code:   "upstream_prepare_rejected",
	})
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d", recorder.Code)
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "upstream_prepare_rejected" {
		t.Fatalf("code = %q", body.Error.Code)
	}
	if strings.Contains(body.Error.Message, "backend-api") || strings.Contains(body.Error.Message, "Invalid conversation body") {
		t.Fatalf("message leaks upstream detail: %q", body.Error.Message)
	}
	if !strings.Contains(body.Error.Message, "reference images") {
		t.Fatalf("message should explain the reference image limit: %q", body.Error.Message)
	}
}

func TestWriteImageErrorUploadRateLimited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	retryAt := time.Date(2026, 12, 10, 7, 22, 5, 0, time.UTC)
	message := "上游参考图上传已达上限，预计 2026-12-10 15:22:05（北京时间）后可重试"
	writeImageError(context, &service.ImageError{
		Err: errors.New(message), Status: http.StatusTooManyRequests,
		Type: "rate_limit_error", Code: "image_upload_rate_limited", RetryAt: retryAt,
	})
	if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != retryAt.Format(http.TimeFormat) {
		t.Fatalf("status = %d, Retry-After = %q", recorder.Code, recorder.Header().Get("Retry-After"))
	}
	if body := recorder.Body.String(); !strings.Contains(body, message) || !strings.Contains(body, "image_upload_rate_limited") {
		t.Fatalf("unexpected response: %s", body)
	}
}
